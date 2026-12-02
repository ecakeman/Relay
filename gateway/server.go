package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

type server struct {
	cfg     config
	db      chatJournal
	limiter RateLimiter
}

func newServer(cfg config, db chatJournal, limiter RateLimiter) *server {
	return &server{cfg: cfg, db: db, limiter: limiter}
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.health)
	mux.HandleFunc("POST /v1/chat/completions", s.handleChat)
	return mux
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
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Debug("client JSON write failed", "error", err)
	}
}

type gatewayError struct {
	Message string `json:"message"`
	Type    string `json:"type"`
}

type gatewayErrorResponse struct {
	Error gatewayError `json:"error"`
}

func errorBody(msg string) gatewayErrorResponse {
	return gatewayErrorResponse{Error: gatewayError{Message: msg, Type: "relay_error"}}
}

func problem(w http.ResponseWriter, code int, msg string) { writeJSON(w, code, errorBody(msg)) }

type chatRequest struct {
	input chatInput
	body  []byte
	err   error
}

func (s *server) handleChat(w http.ResponseWriter, r *http.Request) {
	start := time.Now().UTC()
	id := uuid.NewString()
	w.Header().Set("X-Request-ID", id)
	scheme, key, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || key == "" || strings.ContainsAny(key, " \t\r\n") {
		problem(w, http.StatusUnauthorized, "invalid API key")
		return
	}
	var req chatRequest
	req.body, req.err = limited(r.Body, 4<<20)
	if req.err == nil {
		req.err = json.Unmarshal(req.body, &req.input)
	}
	keyState, modelEnabled, err := s.db.authorize(key, req.input.Model)
	if err != nil {
		slog.Error("gateway authorization read failed", "requestId", id, "error", err)
		problem(w, http.StatusServiceUnavailable, "gateway state unavailable")
		return
	}
	if keyState.KeyID == 0 {
		problem(w, http.StatusUnauthorized, "invalid API key")
		return
	}
	alias := req.input.Model
	if !identifier.MatchString(alias) {
		alias = ""
	}
	rec := record{RequestID: id, Started: start, UserID: keyState.UserID, KeyID: keyState.KeyID,
		ProjectID: keyState.ProjectID, Model: alias, Attempts: []attempt{}, usage: usage{Source: "MISSING"}}
	if err := s.db.pending(&rec); err != nil {
		slog.Error("usage journal open failed", "requestId", id, "error", err)
		problem(w, http.StatusServiceUnavailable, journalUnavailable)
		return
	}
	reply := chatReply{writer: w, controller: http.NewResponseController(w)}
	if req.input.Stream {
		defer reply.controller.SetWriteDeadline(time.Time{})
	}
	o := s.runChat(r.Context(), &rec, keyState, modelEnabled, req, &reply)
	if req.input.Stream {
		// Allow the timeout or journal failure to be reported after the provider deadline.
		_ = reply.controller.SetWriteDeadline(time.Now().Add(time.Second))
	}
	if err := reply.finish(&rec, o, req.input.Stream); err != nil {
		slog.Warn("client response write failed", "requestId", id, "error", err)
	}
}

type chatReply struct {
	writer     http.ResponseWriter
	controller *http.ResponseController
	started    bool
}

func (r *chatReply) emit(frame json.RawMessage) error {
	if !r.started {
		h := r.writer.Header()
		h.Set("Content-Type", "text/event-stream")
		h.Set("Cache-Control", "no-cache")
		h.Set("X-Accel-Buffering", "no")
		r.started = true
	}
	if _, err := fmt.Fprintf(r.writer, "data: %s\n\n", frame); err != nil {
		return err
	}
	return r.controller.Flush()
}

func (r *chatReply) finish(rec *record, o outcome, stream bool) error {
	if rec.Status != "SUCCESS" {
		if rec.Error == nil {
			return errors.New("request failed without a reason")
		}
		body := errorBody(*rec.Error)
		if r.started {
			frame, err := json.Marshal(body)
			if err != nil {
				return err
			}
			return r.emit(frame)
		}
		if o.retryAfter > 0 && rec.Code == http.StatusTooManyRequests {
			seconds := (o.retryAfter + time.Second - 1) / time.Second
			r.writer.Header().Set("Retry-After", strconv.FormatInt(int64(seconds), 10))
		}
		r.writer.Header().Set("Content-Type", "application/json")
		r.writer.WriteHeader(rec.Code)
		return json.NewEncoder(r.writer).Encode(body)
	}
	if stream {
		return r.emit([]byte("[DONE]"))
	}
	r.writer.Header().Set("Content-Type", "application/json")
	_, err := r.writer.Write(o.response)
	return err
}
