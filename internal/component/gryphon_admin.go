package component

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"time"

	"servitor/internal/model"
)

var gryphonKernelHTTPCode = regexp.MustCompile(`^kernel_http_[45][0-9]{2}$`)

func validGryphonCode(code string) bool {
	switch code {
	case "kernel_dns_failed", "kernel_tls_failed", "kernel_timeout", "kernel_connection_failed",
		"kernel_redirect_rejected", "kernel_response_invalid", "kernel_origin_invalid",
		"kernel_not_configured", "kernel_token_unavailable", "kernel_token_invalid",
		"public_origin_not_configured", "invalid_bot_alias", "invalid_bot_token",
		"telegram_identity_is_not_bot", "bot_identity_changed", "bot_token_rotation_required":
		return true
	}
	return gryphonKernelHTTPCode.MatchString(code)
}

type GryphonError struct {
	Failure model.GryphonFailure
}

func (e *GryphonError) Error() string {
	if text := GryphonFailureSummary(e.Failure); text != "" {
		return text
	}
	return "Gryphon request failed"
}

// GryphonFailureSummary verifies persisted fields before they reach the operator UI.
func GryphonFailureSummary(failure model.GryphonFailure) string {
	var stage string
	switch failure.Stage {
	case "register":
		stage = "Gryphon bot registration failed"
	case "pair":
		stage = "Gryphon registered the bot, but could not issue a pairing code"
	case "":
		stage = "Gryphon request failed"
	default:
		return ""
	}
	if failure.HTTPStatus >= 300 && failure.HTTPStatus <= 599 {
		if validGryphonCode(failure.Code) {
			return fmt.Sprintf("%s (HTTP %d, %s)", stage, failure.HTTPStatus, failure.Code)
		}
		return fmt.Sprintf("%s (HTTP %d)", stage, failure.HTTPStatus)
	}
	switch failure.Code {
	case "timeout":
		return stage + ": request timed out"
	case "unavailable":
		return stage + ": local Gryphon API is unavailable"
	case "invalid_response":
		return stage + ": invalid response from Gryphon"
	}
	return ""
}

func gryphonLocal(ctx context.Context, socket, method, route string, body any) (map[string]any, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "unix", socket)
	}}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, method, "http://gryphon.local"+route, bytes.NewReader(encoded))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			return nil, &GryphonError{Failure: model.GryphonFailure{Code: "timeout"}}
		}
		return nil, &GryphonError{Failure: model.GryphonFailure{Code: "unavailable"}}
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 65537))
	if err != nil || len(data) > 65536 {
		return nil, &GryphonError{Failure: model.GryphonFailure{Code: "invalid_response"}}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		failure := model.GryphonFailure{HTTPStatus: response.StatusCode}
		var problem struct {
			Code string `json:"error"`
		}
		if json.Unmarshal(data, &problem) == nil && validGryphonCode(problem.Code) {
			failure.Code = problem.Code
		}
		return nil, &GryphonError{Failure: failure}
	}
	var result map[string]any
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, &GryphonError{Failure: model.GryphonFailure{Code: "invalid_response"}}
	}
	return result, nil
}

func gryphonHealth(ctx context.Context) error {
	_, err := gryphonLocal(ctx, gryphonSocket, "GET", "/v1/health", nil)
	return err
}

// Bot registration belongs to the host Gryphon instance, not to a client service.
type GryphonPairing struct {
	Command     string
	ExpiresAt   string
	BotUsername string
}

func gryphonStage(err error, stage string) error {
	var typed *GryphonError
	failure := model.GryphonFailure{Stage: stage, Code: "invalid_response"}
	if errors.As(err, &typed) {
		failure = typed.Failure
		failure.Stage = stage
	}
	return &GryphonError{Failure: failure}
}

func ConnectGryphonBot(alias, token string) (GryphonPairing, error) {
	if !regexp.MustCompile(`^[a-z][a-z0-9-]{1,47}$`).MatchString(alias) || !regexp.MustCompile(`^[0-9]{5,}:[A-Za-z0-9_-]{20,200}$`).MatchString(token) {
		return GryphonPairing{}, errors.New("invalid bot alias or token")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	created, err := gryphonLocal(ctx, "/run/gryphon-admin/admin.sock", "POST", "/v1/bots", map[string]string{"alias": alias, "botToken": token})
	if err != nil {
		return GryphonPairing{}, gryphonStage(err, "register")
	}
	bot, ok := created["bot"].(map[string]any)
	if !ok {
		return GryphonPairing{}, &GryphonError{Failure: model.GryphonFailure{Stage: "register", Code: "invalid_response"}}
	}
	id, ok := bot["id"].(string)
	if !ok || !regexp.MustCompile(`^[0-9a-f-]{36}$`).MatchString(id) {
		return GryphonPairing{}, &GryphonError{Failure: model.GryphonFailure{Stage: "register", Code: "invalid_response"}}
	}
	if created["paired"] == true {
		return GryphonPairing{}, nil
	}
	challenge, err := gryphonLocal(ctx, "/run/gryphon-admin/admin.sock", "POST", "/v1/bots/"+id+"/link", map[string]string{})
	if err != nil {
		return GryphonPairing{}, gryphonStage(err, "pair")
	}
	command, _ := challenge["command"].(string)
	expires, _ := challenge["expiresAt"].(string)
	username, _ := challenge["botUsername"].(string)
	if !regexp.MustCompile(`^/link [A-HJ-NP-Z2-9]{8}$`).MatchString(command) || expires == "" {
		return GryphonPairing{}, &GryphonError{Failure: model.GryphonFailure{Stage: "pair", Code: "invalid_response"}}
	}
	return GryphonPairing{Command: command, ExpiresAt: expires, BotUsername: username}, nil
}
