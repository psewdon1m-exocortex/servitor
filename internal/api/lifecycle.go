package api

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"
	"servitor/internal/component"
	"servitor/internal/config"
	"servitor/internal/model"
)

type lifecycleRequest struct {
	HeadID    string `json:"head_id"`
	RequestID string `json:"request_id,omitempty"`
	Alias     string `json:"alias,omitempty"`
	BotToken  string `json:"bot_token,omitempty"`
}

var lifecycleStart sync.Mutex

func (s Server) lifecycle(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/lifecycle/updater-self-update", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, 403, errors.New("Update Servitor with sudo servitor tui"))
	})
	for _, kind := range []string{"gryphon-initialization", "neptune-installation", "wyvern-installation", "window-installation"} {
		mux.HandleFunc("POST /v1/lifecycle/"+kind, func(w http.ResponseWriter, r *http.Request) {
			if (kind == "gryphon-initialization" || kind == "wyvern-installation" || kind == "window-installation") && r.Context().Value(operatorDispatchKey{}) != true {
				writeError(w, 403, errors.New("Manage the shared gateway with sudo servitor tui"))
				return
			}
			lifecycleStart.Lock()
			defer lifecycleStart.Unlock()
			r.Body = http.MaxBytesReader(w, r.Body, 16384)
			var input lifecycleRequest
			decoder := json.NewDecoder(r.Body)
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&input); err != nil {
				writeError(w, 400, errors.New("invalid lifecycle request"))
				return
			}
			hostOperator := input.HeadID == "" && r.Context().Value(operatorDispatchKey{}) == true
			var head config.HeadConfig
			if !hostOperator {
				if err := s.authorize(r, input.HeadID); err != nil {
					writeError(w, 401, err)
					return
				}
				var err error
				head, err = config.LoadHead(s.Runtime, input.HeadID)
				if err != nil {
					writeError(w, 400, err)
					return
				}
			}
			helper := "gryphon"
			if kind == "neptune-installation" {
				helper = "neptune"
			}
			if kind == "wyvern-installation" {
				helper = "wyvern"
			}
			if kind == "window-installation" {
				helper = "window"
			}
			if !hostOperator && !component.ConsumesHelper(head.Service, helper) {
				writeError(w, 403, errors.New("head does not consume the requested helper"))
				return
			}
			if input.Alias != "" || input.BotToken != "" {
				writeError(w, 400, errors.New("unexpected bot credentials"))
				return
			}
			if input.RequestID != "" {
				if !operatorRequestID.MatchString(input.RequestID) {
					writeError(w, 400, errors.New("invalid request id"))
					return
				}
				if previous, ok := s.Store.ByRequestID(input.RequestID); ok {
					if previous.HeadID != input.HeadID || previous.Service != kind {
						writeError(w, 409, errors.New("request id is already in use"))
						return
					}
					latest, _ := s.Store.Get(previous.ID)
					writeJSON(w, 200, latest)
					return
				}
			}
			for _, listed := range s.Store.List() {
				job, _ := s.Store.Get(listed.ID)
				if job.Service == kind && job.FinishedAt == nil {
					writeError(w, 409, errors.New("component operation is already running"))
					return
				}
			}
			bytes := make([]byte, 16)
			releaseOperation, err := s.Store.BeginOperation("")
			if err != nil {
				writeError(w, 409, err)
				return
			}
			handedOff := false
			defer func() {
				if !handedOff {
					releaseOperation()
				}
			}()
			if _, err := rand.Read(bytes); err != nil {
				writeError(w, 500, err)
				return
			}
			now := time.Now().UTC()
			job := model.Job{ID: "component-" + hex.EncodeToString(bytes), RequestID: input.RequestID, HeadID: input.HeadID, Service: kind, State: "REQUESTED", CreatedAt: now, UpdatedAt: now}
			if err := s.Store.Save(job); err != nil {
				writeError(w, 500, err)
				return
			}
			handedOff = true
			go func(job model.Job, input lifecycleRequest) {
				defer releaseOperation()
				job.State = "INSTALLING"
				job.UpdatedAt = time.Now().UTC()
				_ = s.Store.Save(job)
				var err error
				if kind == "gryphon-initialization" {
					job.Version, err = component.InitializeGryphon(s.Runtime, input.HeadID)
				} else if kind == "neptune-installation" {
					job.Version, err = component.InstallLatestNeptune(s.Runtime, input.HeadID)
				} else if kind == "wyvern-installation" {
					job.Version, err = component.InstallOrLinkWyvern(s.Runtime, input.HeadID, "link-"+job.ID)
				} else if kind == "window-installation" {
					job.Version, err = component.InstallLatestWindow(s.Runtime, s.Version)
				}
				job.UpdatedAt = time.Now().UTC()
				job.FinishedAt = &job.UpdatedAt
				if err != nil {
					job.State = "FAILED"
					job.Message = err.Error()
				} else {
					job.State = "COMPLETED"
					job.Message = "Component operation completed and verified"
				}
				_ = s.Store.Save(job)
			}(job, input)
			writeJSON(w, http.StatusAccepted, job)
		})
	}
}
