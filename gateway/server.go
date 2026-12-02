package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

type server struct {
	cfg     config
	db      *store
	limiter RateLimiter
}

func newServer(cfg config, db *store, limiter RateLimiter) *server {
	return &server{cfg: cfg, db: db, limiter: limiter}
}
func (s *server) health(w http.ResponseWriter, r *http.Request) {
	if err := s.limiter.Ping(r.Context()); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "DOWN", "redis": "unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "UP", "redis": "up"})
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
	mux.HandleFunc("GET /health", s.health)
	mux.HandleFunc("POST /v1/chat/completions", s.chat)
	return mux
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
	decision, err := s.limiter.Allow(r.Context(), identity.KeyID)
	if err != nil {
		rec.RejectionReason = "RATE_LIMIT_UNAVAILABLE"
		respondError(503, "rate limit service unavailable")
		return
	}
	if !decision.Allowed {
		retry := (decision.RetryAfter + time.Second - 1) / time.Second
		w.Header().Set("Retry-After", strconv.FormatInt(int64(retry), 10))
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
