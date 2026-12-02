package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

type server struct {
	cfg    config
	db     *store
	mu     sync.Mutex
	rates  map[int64]int
	minute int64
}

func newServer(cfg config, db *store) *server {
	return &server{cfg: cfg, db: db, rates: make(map[int64]int)}
}
func (s *server) permitted(id int64) bool {
	minute := time.Now().Unix() / 60
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.minute != minute {
		clear(s.rates)
		s.minute = minute
	}
	if s.rates[id] >= s.cfg.Rate {
		return false
	}
	s.rates[id]++
	return true
}
func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
func errorBody(msg string) map[string]any {
	return map[string]any{"error": map[string]string{"message": msg, "type": "relay_error"}}
}
func problem(w http.ResponseWriter, code int, msg string) { writeJSON(w, code, errorBody(msg)) }
func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]string{"status": "UP"}) })
	mux.HandleFunc("POST /v1/chat/completions", s.chat)
	internal := http.NewServeMux()
	internal.HandleFunc("PUT /internal/keys/{id}", s.keys)
	internal.HandleFunc("PUT /internal/models/{alias}", s.models)
	internal.HandleFunc("GET /internal/usage", s.usagePage)
	expected := sha256.Sum256([]byte(s.cfg.Token))
	mux.Handle("/internal/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		provided := sha256.Sum256([]byte(r.Header.Get("X-Internal-Token")))
		if subtle.ConstantTimeCompare(expected[:], provided[:]) != 1 {
			problem(w, 401, "internal authentication required")
			return
		}
		internal.ServeHTTP(w, r)
	}))
	return mux
}
func readState(r *http.Request, dst any) error {
	b, err := limited(r.Body, 16<<10)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}
func syncResult(w http.ResponseWriter, err error) {
	if errors.Is(err, errConflict) {
		problem(w, 409, "revision conflicts with current state")
		return
	}
	if err != nil {
		problem(w, 503, "gateway state unavailable")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
func (s *server) keys(w http.ResponseWriter, r *http.Request) {
	var dto struct {
		KeyID     int64  `json:"keyId"`
		UserID    int64  `json:"userId"`
		ProjectID string `json:"projectId"`
		KeyHash   string `json:"keyHash"`
		Enabled   *bool  `json:"enabled"`
		Version   int64  `json:"version"`
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || readState(r, &dto) != nil || id != dto.KeyID || id < 1 || dto.UserID < 1 || dto.ProjectID == "" || len(dto.ProjectID) > 128 || dto.Version < 1 || dto.Enabled == nil {
		problem(w, 400, "invalid key revision")
		return
	}
	digest, err := hex.DecodeString(dto.KeyHash)
	if err != nil || len(digest) != sha256.Size {
		problem(w, 400, "invalid key hash")
		return
	}
	syncResult(w, s.db.syncKey(keyState{KeyID: id, UserID: dto.UserID, ProjectID: dto.ProjectID, KeyHash: dto.KeyHash, Enabled: *dto.Enabled, Version: dto.Version}))
}
func (s *server) models(w http.ResponseWriter, r *http.Request) {
	alias := r.PathValue("alias")
	var dto struct {
		Enabled *bool `json:"enabled"`
		Version int64 `json:"version"`
	}
	if !identifier.MatchString(alias) || readState(r, &dto) != nil || dto.Enabled == nil || dto.Version < 1 {
		problem(w, 400, "invalid model revision")
		return
	}
	syncResult(w, s.db.syncModel(alias, modelState{*dto.Enabled, dto.Version}))
}
func (s *server) usagePage(w http.ResponseWriter, r *http.Request) {
	after := int64(0)
	limit := 100
	var err error
	q := r.URL.Query()
	if q.Has("after") {
		after, err = strconv.ParseInt(q.Get("after"), 10, 64)
	}
	if err == nil && q.Has("limit") {
		limit, err = strconv.Atoi(q.Get("limit"))
	}
	if err != nil || after < 0 || limit < 1 || limit > 1000 {
		problem(w, 400, "after must be nonnegative and limit must be 1 to 1000")
		return
	}
	p, err := s.db.page(after, limit)
	if err != nil {
		problem(w, 503, "usage journal unavailable")
		return
	}
	writeJSON(w, 200, p)
}

func (s *server) chat(w http.ResponseWriter, r *http.Request) {
	start := time.Now().UTC()
	id := uuid.NewString()
	w.Header().Set("X-Request-ID", id)
	scheme, key, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || key == "" || strings.ContainsAny(key, " \t\r\n") {
		problem(w, 401, "invalid API key")
		return
	}
	var in chatInput
	body, readErr := limited(r.Body, 4<<20)
	var parseErr error
	if readErr == nil {
		parseErr = json.Unmarshal(body, &in)
	}
	identity, enabled, err := s.db.authorize(key, in.Model)
	if err != nil {
		problem(w, 503, "gateway state unavailable")
		return
	}
	if identity.KeyID == 0 {
		problem(w, 401, "invalid API key")
		return
	}
	requested := in.Model
	if !identifier.MatchString(requested) {
		requested = ""
	}
	rec := record{RequestID: id, KeyID: identity.KeyID, UserID: identity.UserID, ProjectID: identity.ProjectID, Model: requested, Started: start, Attempts: []attempt{}, usage: usage{Source: "MISSING"}}
	if err := s.db.pending(&rec); err != nil {
		problem(w, 503, "usage journal unavailable")
		return
	}
	respondError := func(code int, msg string) {
		rec.complete("FAILED", code, msg)
		if err := s.db.finish(&rec); err != nil {
			problem(w, 503, "usage journal unavailable")
			return
		}
		problem(w, code, msg)
	}
	if !identity.Enabled {
		respondError(401, "API key disabled")
		return
	}
	if readErr != nil {
		respondError(413, "unable to read chat request within size limit")
		return
	}
	if parseErr != nil || requested == "" || len(in.Messages) == 0 {
		respondError(400, "model and nonempty messages are required")
		return
	}
	if !enabled {
		respondError(403, "model is not enabled")
		return
	}
	if !s.permitted(identity.KeyID) {
		respondError(429, "request rate limit exceeded")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.cfg.Timeout)
	defer cancel()
	controller := http.NewResponseController(w)
	if deadline, ok := ctx.Deadline(); ok && in.Stream {
		_ = controller.SetWriteDeadline(deadline)
		defer controller.SetWriteDeadline(time.Time{})
	}
	var streaming bool
	emit := func(b json.RawMessage) error {
		if !streaming {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("X-Accel-Buffering", "no")
			streaming = true
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
			return err
		}
		return controller.Flush()
	}
	last := outcome{code: 503, message: "no enabled channel for model", usage: usage{Source: "MISSING"}}
	for _, rt := range s.cfg.Routes[in.Model] {
		ch := s.cfg.Providers[rt.Provider]
		if rt.Disabled || ch == nil {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		rec.Provider, rec.UpstreamModel = rt.Provider, rt.Model
		rec.Attempts = append(rec.Attempts, attempt{Provider: rt.Provider, Model: rt.Model, Started: time.Now().UTC(), usage: usage{Source: "MISSING"}})
		if err := s.db.pending(&rec); err != nil {
			last = outcome{code: 503, message: "usage journal unavailable", usage: usage{Source: "MISSING"}}
			break
		}
		var lastCheckpoint time.Time
		checkpoint := func(snapshot usage, model string, terminal bool) error {
			if !terminal && time.Since(lastCheckpoint) < time.Second {
				return nil
			}
			if snapshot.Source == "MISSING" && snapshot.Cost == nil {
				return nil
			}
			// Recovery cannot know whether a later frame increased the total.
			snapshot.Source = "PARTIAL"
			rec.usage, rec.UpstreamModel = snapshot, model
			a := &rec.Attempts[len(rec.Attempts)-1]
			a.usage, a.Model = snapshot, model
			if err := s.db.pending(&rec); err != nil {
				return err
			}
			lastCheckpoint = time.Now()
			return nil
		}
		last = ch.call(ctx, rt, in, body, streamCallbacks{emit: emit, checkpoint: checkpoint})
		_, code, msg := classify(ctx, last)
		ended := time.Now().UTC()
		a := &rec.Attempts[len(rec.Attempts)-1]
		a.Ended = &ended
		a.Code = code
		a.usage = last.usage
		a.Model = last.model
		if msg != "" {
			a.Error = &msg
		}
		rec.UpstreamModel = last.model
		if !last.retry || streaming || ctx.Err() != nil {
			break
		}
	}
	status, code, msg := classify(ctx, last)
	rec.usage = last.usage
	wireCode := code
	if streaming {
		wireCode = 200
	}
	rec.complete(status, wireCode, msg)
	if err := s.db.finish(&rec); err != nil {
		slog.Error("usage commit failed", "requestId", id)
		if !streaming {
			problem(w, 503, "usage journal unavailable")
		}
		return
	}
	if status != "SUCCESS" {
		if streaming {
			payload, _ := json.Marshal(errorBody(msg))
			_ = emit(payload)
		} else {
			problem(w, code, msg)
		}
		return
	}
	if in.Stream {
		if !streaming {
			w.Header().Set("Content-Type", "text/event-stream")
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		_ = http.NewResponseController(w).Flush()
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(last.response)
}
func classify(ctx context.Context, o outcome) (string, int, string) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "TIMEOUT", 504, "upstream request timed out"
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return "CANCELLED", 499, "client disconnected"
	}
	if o.code == 200 {
		return "SUCCESS", 200, ""
	}
	return "FAILED", o.code, o.message
}
