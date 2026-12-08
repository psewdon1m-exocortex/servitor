package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"servitor/internal/component"
	"servitor/internal/config"
	"servitor/internal/engine"
	"servitor/internal/imagecache"
	"servitor/internal/model"
	"servitor/internal/state"
)

type Server struct {
	Version        string
	Runtime        config.Runtime
	Store          *state.Store
	Engine         *engine.Engine
	ImageCache     *imagecache.Cache
	OnReady        func()
	Prepare        func() error
	RecoveryEnroll func(context.Context, string, map[string]string) (map[string]config.RecoveryIdentity, error)
	// Host-owned operator transport. Never derived from service request fields.
	WyvernSocket  string
	WyvernManager *component.WyvernManager
}

func (s Server) Handler() http.Handler {
	mux := http.NewServeMux()
	s.protocol(mux)
	s.componentUpdates(mux)
	s.lifecycle(mux)
	s.backupSpools(mux)
	s.mastermind(mux)
	mux.HandleFunc("POST /v1/releases/check", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		var input struct {
			HeadID string `json:"head_id"`
		}
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input); err != nil {
			writeError(w, 400, err)
			return
		}
		if err := s.authorize(r, input.HeadID); err != nil {
			writeError(w, 401, err)
			return
		}
		result, err := s.Engine.Check(input.HeadID)
		if err != nil {
			writeError(w, 502, err)
			return
		}
		writeJSON(w, 200, result)
	})
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"status": "ok", "service": "updater", "version": s.Version, "busy": s.Engine.Busy() || s.Store.HasActiveOperation(), "update_protocol": 2, "backup_policy": "operator-copy",
			"capabilities": []string{"mastermind.components.v1", "mastermind.spool.v1", "mastermind.saved-copy.v2", "mastermind.enrollment.v1"},
		})
	})
	mux.HandleFunc("GET /v1/version", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"service": "updater", "version": s.Version})
	})
	mux.HandleFunc("GET /v1/services", func(w http.ResponseWriter, request *http.Request) {
		if err := s.authorize(request, request.URL.Query().Get("head_id")); err != nil {
			writeError(w, 401, err)
			return
		}
		registry, err := config.LoadRegistry(s.Runtime.RegistryPath)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		items := make([]map[string]string, 0, len(registry.Heads))
		for id, head := range registry.Heads {
			_ = head
			if id == request.URL.Query().Get("head_id") {
				items = append(items, map[string]string{"id": id})
			}
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"services": items})
	})
	mux.HandleFunc("GET /v1/jobs", func(w http.ResponseWriter, request *http.Request) {
		headID := request.URL.Query().Get("head_id")
		if err := s.authorize(request, headID); err != nil {
			writeError(w, 401, err)
			return
		}
		jobs := []model.Job{}
		for _, job := range s.Store.List() {
			if job.HeadID == headID {
				latest, _ := s.Store.Get(job.ID)
				jobs = append(jobs, latest)
			}
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"jobs": jobs})
	})
	mux.HandleFunc("GET /v1/jobs/{id}", func(w http.ResponseWriter, request *http.Request) {
		job, ok := s.Store.Get(request.PathValue("id"))
		if !ok {
			writeError(w, http.StatusNotFound, errors.New("job not found"))
			return
		}
		if err := s.authorize(request, job.HeadID); err != nil {
			writeError(w, http.StatusUnauthorized, err)
			return
		}
		writeJSON(w, http.StatusOK, job)
	})
	mux.HandleFunc("POST /v1/components/neptune-linux/update", func(w http.ResponseWriter, request *http.Request) {
		writeError(w, http.StatusForbidden, errors.New("Update the backup worker through the Servitor release"))
	})
	registerBackupRoute(mux, http.MethodPost, "/initialize", func(w http.ResponseWriter, request *http.Request) {
		request.Body = http.MaxBytesReader(w, request.Body, 64*1024)
		var payload model.NeptuneInitializationRequest
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			writeError(w, http.StatusBadRequest, fmt.Errorf("invalid backup initialization request: %w", err))
			return
		}
		if err := s.authorize(request, payload.HeadID); err != nil {
			writeError(w, http.StatusUnauthorized, err)
			return
		}
		job, err := component.StartNeptuneInitialization(s.Runtime, s.Store, payload)
		if err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "already running") {
				status = http.StatusConflict
			}
			writeError(w, status, err)
			return
		}
		writeJSON(w, http.StatusAccepted, job)
	})
	registerBackupRoute(mux, http.MethodPost, "/unlink", func(w http.ResponseWriter, request *http.Request) {
		request.Body = http.MaxBytesReader(w, request.Body, 4096)
		var payload component.NeptuneUnlinkRequest
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			writeError(w, http.StatusBadRequest, fmt.Errorf("invalid backup unlink request: %w", err))
			return
		}
		if err := s.authorize(request, payload.HeadID); err != nil {
			writeError(w, http.StatusUnauthorized, err)
			return
		}
		job, err := component.StartNeptuneUnlink(s.Runtime, s.Store, payload)
		if err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "already running") {
				status = http.StatusConflict
			}
			writeError(w, status, err)
			return
		}
		writeJSON(w, http.StatusAccepted, job)
	})
	registerBackupRoute(mux, http.MethodGet, "/initializations/{id}", func(w http.ResponseWriter, request *http.Request) {
		headID := request.URL.Query().Get("head_id")
		if err := s.authorize(request, headID); err != nil {
			writeError(w, http.StatusUnauthorized, err)
			return
		}
		job, ok := s.Store.Get(request.PathValue("id"))
		if !ok || job.HeadID != headID || job.Service != "neptune-initialization" {
			writeError(w, http.StatusNotFound, errors.New("backup initialization job not found"))
			return
		}
		writeJSON(w, http.StatusOK, job)
	})
	mux.HandleFunc("POST /v1/agent/neptune-linux/update", func(w http.ResponseWriter, request *http.Request) {
		request.Body = http.MaxBytesReader(w, request.Body, 64*1024)
		var payload struct {
			HeadID  string `json:"head_id"`
			Version string `json:"version"`
		}
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			writeError(w, http.StatusBadRequest, fmt.Errorf("invalid Neptune Linux compatibility update request: %w", err))
			return
		}
		if err := authorizeNeptuneAgent(request); err != nil {
			writeError(w, http.StatusUnauthorized, err)
			return
		}
		if err := s.exclusive(func() error { return component.UpdateNeptune(s.Runtime, payload.HeadID, payload.Version) }); err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "already running") {
				status = http.StatusConflict
			}
			writeError(w, status, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"updated": true, "version": payload.Version})
	})
	mux.HandleFunc("POST /v1/components/neptune-linux/check", func(w http.ResponseWriter, request *http.Request) {
		writeError(w, http.StatusForbidden, errors.New("Check backup worker updates with sudo servitor tui"))
	})
	mux.HandleFunc("POST /v1/components/gryphon-linux/update", func(w http.ResponseWriter, request *http.Request) {
		writeError(w, http.StatusForbidden, errors.New("Update the shared Gryphon gateway with sudo servitor tui"))
	})
	mux.HandleFunc("POST /v1/components/gryphon-linux/check", func(w http.ResponseWriter, request *http.Request) {
		writeError(w, http.StatusForbidden, errors.New("Check shared Gryphon releases with sudo servitor tui"))
	})
	mux.HandleFunc("POST /v1/jobs/{id}/rollback", func(w http.ResponseWriter, request *http.Request) {
		existing, ok := s.Store.Get(request.PathValue("id"))
		if !ok {
			writeError(w, http.StatusNotFound, errors.New("job not found"))
			return
		}
		if err := s.authorize(request, existing.HeadID); err != nil {
			writeError(w, http.StatusUnauthorized, err)
			return
		}
		job, err := s.Engine.Rollback(request.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusConflict, err)
			return
		}
		writeJSON(w, http.StatusAccepted, job)
	})
	return withLocalHeaders(mux)
}

func registerBackupRoute(mux *http.ServeMux, method, path string, handler http.HandlerFunc) {
	mux.HandleFunc(method+" /v1/components/servitor-backup"+path, handler)
	mux.HandleFunc(method+" /v1/components/neptune-linux"+path, handler)
}

func (s Server) authorize(request *http.Request, headID string) error {
	head, err := config.LoadHead(s.Runtime, headID)
	if err != nil {
		return err
	}
	provided := request.Header.Get("X-Servitor-Token")
	if provided == "" {
		provided = request.Header.Get("X-Updater-Token")
	}
	if len(provided) != len(head.ControlToken) ||
		subtle.ConstantTimeCompare([]byte(provided), []byte(head.ControlToken)) != 1 {
		return errors.New("invalid Servitor control token")
	}
	return nil
}

func authorizeNeptuneAgent(request *http.Request) error {
	path := strings.TrimSpace(os.Getenv("NEPTUNE_UPDATER_TOKEN_FILE"))
	if path == "" {
		path = "/etc/neptune/updater-agent.token"
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return errors.New("Neptune Linux compatibility bridge is not configured")
	}
	expected := strings.TrimSpace(string(body))
	provided := request.Header.Get("X-Neptune-Updater-Token")
	if len(provided) != len(expected) || subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) != 1 {
		return errors.New("invalid Neptune Linux compatibility bridge token")
	}
	return nil
}

func (s Server) ListenAndServe() error {
	if err := os.MkdirAll(filepath.Dir(s.Runtime.SocketPath), 0o750); err != nil {
		return err
	}
	if _, err := os.Stat(s.Runtime.SocketPath); err == nil {
		existing, dialErr := net.DialTimeout(
			"unix",
			s.Runtime.SocketPath,
			500*time.Millisecond,
		)
		if dialErr == nil {
			_ = existing.Close()
			return fmt.Errorf(
				"another Servitor instance is already listening on %s",
				s.Runtime.SocketPath,
			)
		}
		if removeErr := os.Remove(s.Runtime.SocketPath); removeErr != nil {
			return fmt.Errorf("remove stale Servitor socket: %w", removeErr)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	listener, err := net.Listen("unix", s.Runtime.SocketPath)
	if err != nil {
		return err
	}
	defer listener.Close()
	// Reconcile/migrate only after claiming the socket. A rejected second daemon
	// must not mark the first daemon's active jobs interrupted or remove its data.
	if s.Prepare != nil {
		if err := s.Prepare(); err != nil {
			return err
		}
	}
	if err := os.Chmod(s.Runtime.SocketPath, 0o660); err != nil {
		return err
	}
	var operator net.Listener
	if s.Runtime.OperatorSocketPath != "" {
		operator, err = listenOperator(s.Runtime.OperatorSocketPath, s.Runtime.SocketPath)
		if err != nil {
			return err
		}
		defer operator.Close()
	}
	if s.OnReady != nil {
		s.OnReady()
	}
	server := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    32 * 1024,
	}
	if operator == nil {
		return server.Serve(listener)
	}
	admin := &http.Server{Handler: s.operatorHandler(), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}
	defer admin.Close()
	defer server.Close()
	errors := make(chan error, 2)
	go func() { errors <- admin.Serve(operator) }()
	go func() { errors <- server.Serve(listener) }()
	return <-errors
}

func withLocalHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow, noarchive, nosnippet, noimageindex")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if request.Host != "updater.local" && request.Host != "" {
			writeError(w, http.StatusBadRequest, errors.New("invalid Servitor request host"))
			return
		}
		next.ServeHTTP(w, request)
	})
}

func writeJSON(w http.ResponseWriter, status int, value interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func DecodeResponse(response *http.Response, target interface{}) error {
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 4*1024*1024))
	if err != nil {
		return err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		var payload map[string]string
		if json.Unmarshal(body, &payload) == nil && payload["error"] != "" {
			return errors.New(payload["error"])
		}
		return fmt.Errorf("Servitor returned HTTP %d", response.StatusCode)
	}
	return json.Unmarshal(body, target)
}
