package hostrecovery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"servitor/internal/config"
)

type PublishedArchive struct {
	Scope       string
	LogicalPath string
	SHA256      string
	Size        int
}

type backupCapabilities struct {
	Schema        string `json:"schema"`
	MaxChunkBytes int    `json:"maxChunkBytes"`
}

type backupRun struct {
	ID      string `json:"id"`
	Receipt *struct {
		LogicalPath string `json:"logicalPath"`
		SHA256      string `json:"sha256"`
		SizeBytes   int    `json:"sizeBytes"`
	} `json:"receipt,omitempty"`
}

type enrollmentResult struct {
	Token         string `json:"token"`
	Slug          string `json:"slug"`
	NamespaceSlug string `json:"namespaceSlug"`
}

type gatewayPublisher struct {
	base   string
	client *http.Client
	chunk  int
}

func newGatewayPublisher(ctx context.Context, raw string) (*gatewayPublisher, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("recovery Gateway URL is invalid")
	}
	client := &http.Client{Timeout: 6 * time.Minute, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	publisher := &gatewayPublisher{base: strings.TrimRight(raw, "/"), client: client}
	var capabilities backupCapabilities
	if err := publisher.json(ctx, http.MethodGet, "/api/v1/backups/capabilities", "", "", nil, &capabilities); err != nil {
		return nil, fmt.Errorf("read Saturn backup capabilities: %w", err)
	}
	if capabilities.Schema != "saturn.backup-ingest.capabilities.v1" || capabilities.MaxChunkBytes < 1 || capabilities.MaxChunkBytes > 64*1024*1024 {
		return nil, errors.New("Saturn backup capabilities are incompatible")
	}
	publisher.chunk = capabilities.MaxChunkBytes
	return publisher, nil
}

func (publisher *gatewayPublisher) request(ctx context.Context, method, path, token, idempotency string, body io.Reader, contentLength int64) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, publisher.base+path, body)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if idempotency != "" {
		request.Header.Set("Idempotency-Key", idempotency)
	}
	if body != nil {
		request.ContentLength = contentLength
		request.Header.Set("Content-Type", "application/json")
	}
	return publisher.client.Do(request)
}

type gatewayHTTPError struct {
	status int
	body   string
}

func (err *gatewayHTTPError) Error() string {
	return fmt.Sprintf("Gateway request failed with status %d: %s", err.status, err.body)
}

func responseError(response *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
	return &gatewayHTTPError{status: response.StatusCode, body: strings.TrimSpace(string(body))}
}

func retryableGatewayError(err error) bool {
	var response *gatewayHTTPError
	if errors.As(err, &response) {
		return response.status >= 500 || response.status == http.StatusRequestTimeout || response.status == http.StatusTooManyRequests
	}
	var network net.Error
	return errors.As(err, &network) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func gatewayRetryWait(ctx context.Context, attempt int) error {
	timer := time.NewTimer(time.Duration(attempt) * 250 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func retryGateway(ctx context.Context, action func() error) error {
	for attempt := 0; ; attempt++ {
		err := action()
		if err == nil || attempt == 2 || ctx.Err() != nil || !retryableGatewayError(err) {
			return err
		}
		if waitErr := gatewayRetryWait(ctx, attempt+1); waitErr != nil {
			return waitErr
		}
	}
}

func (publisher *gatewayPublisher) json(ctx context.Context, method, path, token, idempotency string, input any, output any) error {
	return retryGateway(ctx, func() error { return publisher.jsonOnce(ctx, method, path, token, idempotency, input, output) })
}

func (publisher *gatewayPublisher) jsonOnce(ctx context.Context, method, path, token, idempotency string, input any, output any) error {
	var body []byte
	var reader io.Reader
	var err error
	if input != nil {
		body, err = json.Marshal(input)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(body)
	}
	response, err := publisher.request(ctx, method, path, token, idempotency, reader, int64(len(body)))
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return responseError(response)
	}
	if output == nil {
		_, err = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		return err
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, 1024*1024))
	return decoder.Decode(output)
}

func (publisher *gatewayPublisher) uploadOffset(ctx context.Context, path, token string, expected int) (int, error) {
	var offset int
	err := retryGateway(ctx, func() error {
		var err error
		offset, err = publisher.uploadOffsetOnce(ctx, path, token, expected)
		return err
	})
	return offset, err
}

func (publisher *gatewayPublisher) uploadOffsetOnce(ctx context.Context, path, token string, expected int) (int, error) {
	response, err := publisher.request(ctx, http.MethodHead, path, token, "", nil, 0)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return 0, responseError(response)
	}
	var offset int
	if _, err := fmt.Sscan(response.Header.Get("Upload-Offset"), &offset); err != nil || offset < 0 || offset > expected {
		return 0, errors.New("Gateway returned an invalid backup upload offset")
	}
	return offset, nil
}

func (publisher *gatewayPublisher) uploadChunk(ctx context.Context, path, token string, payload []byte, offset int) (int, error) {
	end := offset + min(publisher.chunk, len(payload)-offset)
	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			if err := gatewayRetryWait(ctx, attempt); err != nil {
				return offset, err
			}
			accepted, err := publisher.uploadOffset(ctx, path, token, len(payload))
			if err != nil {
				return offset, err
			}
			if accepted == end {
				return end, nil
			} // The chunk was stored but its response was lost.
			if accepted != offset {
				return offset, errors.New("Gateway resumed offset differs from the attempted chunk")
			}
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPatch, publisher.base+path, bytes.NewReader(payload[offset:end]))
		if err != nil {
			return offset, err
		}
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/offset+octet-stream")
		request.Header.Set("Upload-Offset", fmt.Sprint(offset))
		request.ContentLength = int64(end - offset)
		response, err := publisher.client.Do(request)
		if err == nil {
			if response.StatusCode >= 200 && response.StatusCode < 300 {
				response.Body.Close()
				return end, nil
			}
			err = responseError(response)
			response.Body.Close()
		}
		var conflict *gatewayHTTPError
		resumableConflict := errors.As(err, &conflict) && conflict.status == http.StatusConflict
		if attempt == 2 || ctx.Err() != nil || (!retryableGatewayError(err) && !resumableConflict) {
			return offset, err
		}
	}
}

func enrollScopes(ctx context.Context, raw string, client *http.Client, codes map[string]string) (map[string]config.RecoveryIdentity, error) {
	base := strings.TrimRight(raw, "/")
	identities := map[string]config.RecoveryIdentity{}
	if len(codes) == 0 {
		return nil, errors.New("at least one recovery setup code is required")
	}
	for _, scope := range RecoveryScopes {
		code, selected := codes[scope]
		if !selected {
			continue
		}
		body, err := json.Marshal(map[string]string{"code": code})
		if err != nil {
			return nil, err
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v1/backup-enrollments/redeem", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		request.Header.Set("Accept", "application/json")
		request.Header.Set("Content-Type", "application/json")
		response, err := client.Do(request)
		if err != nil {
			return nil, fmt.Errorf("redeem %s recovery setup code: %w", scope, err)
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			err = responseError(response)
			response.Body.Close()
			return nil, fmt.Errorf("redeem %s recovery setup code: %w", scope, err)
		}
		var result enrollmentResult
		err = json.NewDecoder(io.LimitReader(response.Body, 64*1024)).Decode(&result)
		response.Body.Close()
		if err != nil || result.NamespaceSlug != scope || !regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`).MatchString(result.Slug) || !regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`).MatchString(result.Token) {
			return nil, fmt.Errorf("Saturn returned an invalid %s recovery identity", scope)
		}
		identities[scope] = config.RecoveryIdentity{Slug: result.Slug, Token: result.Token}
	}
	if len(identities) != len(codes) {
		return nil, errors.New("unknown recovery service setup code")
	}
	return identities, nil
}

func EnrollScopes(ctx context.Context, raw string, codes map[string]string) (map[string]config.RecoveryIdentity, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("recovery Gateway URL is invalid")
	}
	client := &http.Client{Timeout: 45 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	return enrollScopes(ctx, raw, client, codes)
}

func (publisher *gatewayPublisher) publish(ctx context.Context, archive ScopedArchive, slug, token, setID, version string, createdAt time.Time) (published PublishedArchive, publishErr error) {
	digest := sha256.Sum256(archive.Bytes)
	checksum := hex.EncodeToString(digest[:])
	filename := ScopeFilename(archive.Scope, setID)
	payload := map[string]any{
		"filename": filename, "createdAt": createdAt.UTC().Format(time.RFC3339Nano), "backupType": "helper_recovery",
		"expectedSize": len(archive.Bytes), "sha256": checksum, "sourceVersion": version, "encrypted": true,
	}
	var run backupRun
	path := "/api/v1/backups/" + slug + "/runs"
	if err := publisher.json(ctx, http.MethodPost, path, token, setID+"-"+archive.Scope, payload, &run); err != nil {
		return PublishedArchive{}, err
	}
	if run.ID == "" {
		return PublishedArchive{}, errors.New("Gateway returned an invalid backup run")
	}
	// The caller records a terminal failed job when publication returns an error.
	// Cleanup has its own bounded context, including when the upload was cancelled.
	// If Saturn cannot be reached, its incomplete-run TTL releases the reservation.
	defer func() {
		if publishErr == nil {
			return
		}
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := publisher.json(cleanupCtx, http.MethodDelete, path+"/"+url.PathEscape(run.ID), token, "", nil, nil); err != nil {
			publishErr = errors.Join(publishErr, fmt.Errorf("cancel Saturn incomplete backup: %w", err))
		}
	}()
	uploadPath := path + "/" + run.ID + "/upload"
	offset, err := publisher.uploadOffset(ctx, uploadPath, token, len(archive.Bytes))
	if err != nil {
		return PublishedArchive{}, err
	}
	for offset < len(archive.Bytes) {
		offset, err = publisher.uploadChunk(ctx, uploadPath, token, archive.Bytes, offset)
		if err != nil {
			return PublishedArchive{}, err
		}
	}
	var completed backupRun
	if err := publisher.json(ctx, http.MethodPost, path+"/"+run.ID+"/complete", token, "", map[string]any{}, &completed); err != nil {
		return PublishedArchive{}, err
	}
	if completed.Receipt == nil || completed.Receipt.SHA256 != checksum || completed.Receipt.SizeBytes != len(archive.Bytes) || !strings.HasPrefix(completed.Receipt.LogicalPath, "/backups/"+archive.Scope+"/") {
		return PublishedArchive{}, errors.New("Gateway backup receipt does not match the recovery archive")
	}
	return PublishedArchive{Scope: archive.Scope, LogicalPath: completed.Receipt.LogicalPath, SHA256: checksum, Size: len(archive.Bytes)}, nil
}

func PublishScopes(ctx context.Context, runtime config.Runtime, archives []ScopedArchive, setID string, createdAt time.Time) ([]PublishedArchive, error) {
	configuration, err := config.LoadHost(runtime)
	if err != nil {
		return nil, err
	}
	if configuration.RecoveryGatewayURL == "" {
		return nil, errors.New("recovery Gateway is not configured. Use sudo servitor tui")
	}
	publisher, err := newGatewayPublisher(ctx, configuration.RecoveryGatewayURL)
	if err != nil {
		return nil, err
	}
	result := []PublishedArchive{}
	for _, scope := range RecoveryScopes {
		if scope == "window" {
			continue // Legacy combined jobs never require a new Window identity.
		}
		var selected *ScopedArchive
		for index := range archives {
			if archives[index].Scope == scope {
				selected = &archives[index]
				break
			}
		}
		if selected == nil {
			return nil, fmt.Errorf("recovery set is missing %s", scope)
		}
		token, err := config.RecoveryToken(configuration, scope)
		if err != nil {
			return nil, err
		}
		slug := configuration.RecoverySlugs[scope]
		if slug == "" {
			return nil, fmt.Errorf("%s recovery producer slug is not configured", scope)
		}
		published, err := publisher.publish(ctx, *selected, slug, token, setID, runtime.UpdaterVersion, createdAt)
		if err != nil {
			return nil, fmt.Errorf("publish %s recovery: %w", scope, err)
		}
		result = append(result, published)
	}
	return result, nil
}

// PublishScope publishes one independently configured recovery archive. Other
// host services do not need to be installed or enrolled.
func PublishScope(ctx context.Context, runtime config.Runtime, archive ScopedArchive, setID string, createdAt time.Time) (PublishedArchive, error) {
	if !ValidScope(archive.Scope) {
		return PublishedArchive{}, errors.New("unknown helper recovery scope")
	}
	configuration, err := config.LoadHost(runtime)
	if err != nil {
		return PublishedArchive{}, err
	}
	if configuration.RecoveryGatewayURL == "" {
		return PublishedArchive{}, errors.New("recovery Gateway is not configured. Use sudo servitor tui")
	}
	publisher, err := newGatewayPublisher(ctx, configuration.RecoveryGatewayURL)
	if err != nil {
		return PublishedArchive{}, err
	}
	token, err := config.RecoveryToken(configuration, archive.Scope)
	if err != nil {
		return PublishedArchive{}, err
	}
	slug := configuration.RecoverySlugs[archive.Scope]
	if slug == "" {
		return PublishedArchive{}, fmt.Errorf("%s recovery producer slug is not configured", archive.Scope)
	}
	return publisher.publish(ctx, archive, slug, token, setID, runtime.UpdaterVersion, createdAt)
}
