package component

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGryphonLocalDiagnostics(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		body   string
		code   string
	}{
		{"authorization", 502, "{\"error\":\"kernel_http_401\",\"detail\":\"private-value\"}", "kernel_http_401"},
		{"scope", 502, "{\"error\":\"kernel_http_403\"}", "kernel_http_403"},
		{"route", 502, "{\"error\":\"kernel_http_404\"}", "kernel_http_404"},
		{"upstream", 502, "{\"error\":\"kernel_http_503\"}", "kernel_http_503"},
		{"deadline", 502, "{\"error\":\"kernel_timeout\"}", "kernel_timeout"},
		{"invalid code", 500, "{\"error\":\"kernel_http_503 private-value\"}", ""},
		{"opaque failure", 503, "{\"detail\":\"private-value\"}", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			socket := serveGryphonTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte(test.body))
			}))
			_, err := gryphonLocal(context.Background(), socket, "POST", "/v1/bots", nil)
			var failure *GryphonError
			if !errors.As(err, &failure) || failure.Failure.HTTPStatus != test.status || failure.Failure.Code != test.code {
				t.Fatalf("unexpected diagnostic: %v", err)
			}
			if strings.Contains(err.Error(), "private-value") {
				t.Fatal("copied upstream text into diagnostic")
			}
		})
	}
}

func TestGryphonLocalDeadlineAndPartialSuccess(t *testing.T) {
	socket := serveGryphonTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	_, err := gryphonLocal(ctx, socket, "POST", "/v1/bots/id/link", nil)
	var failure *GryphonError
	if !errors.As(gryphonStage(err, "pair"), &failure) || failure.Failure.Code != "timeout" ||
		!strings.Contains(failure.Error(), "registered the bot, but could not issue a pairing code") {
		t.Fatalf("missing partial success diagnostic: %v", err)
	}
}

func serveGryphonTest(t *testing.T, handler http.Handler) string {
	t.Helper()
	directory, err := os.MkdirTemp("", "gryphon-http-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	socket := filepath.Join(directory, "admin.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler}
	t.Cleanup(func() { _ = server.Close() })
	go func() { _ = server.Serve(listener) }()
	return socket
}
