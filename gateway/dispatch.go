package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"
)

const journalUnavailable = "usage journal unavailable"

type chatJournal interface {
	authorize(raw, alias string) (keyState, bool, error)
	pending(*record) error
	checkpoint(*record) error
	finish(*record) error
}

func (s *server) runChat(ctx context.Context, rec *record, key keyState, modelEnabled bool, req chatRequest, reply *chatReply) outcome {
	o := s.admit(ctx, rec, key, modelEnabled, req)
	if o.code == 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.cfg.Timeout)
		defer cancel()
		if req.input.Stream {
			deadline, _ := ctx.Deadline()
			_ = reply.controller.SetWriteDeadline(deadline)
		}
		o = s.dispatch(ctx, rec, req, reply)
	}
	status, code, reason := classify(ctx, o)
	if reply.started {
		code = http.StatusOK
	}
	rec.complete(status, code, reason)
	if err := s.db.finish(rec); err != nil {
		slog.Error("usage journal commit failed", "requestId", rec.RequestID, "error", err)
		if !reply.started {
			code = http.StatusServiceUnavailable
		}
		rec.complete("FAILED", code, journalUnavailable)
		// Retain the actual upstream outcome if the pending bucket can still be
		// written. Recovery appends it once without sending another upstream call.
		if err := s.db.checkpoint(rec); err != nil {
			slog.Error("usage recovery checkpoint failed", "requestId", rec.RequestID, "error", err)
		}
	}
	return o
}

func (s *server) admit(ctx context.Context, rec *record, key keyState, modelEnabled bool, req chatRequest) outcome {
	switch {
	case !key.Enabled:
		return outcome{code: http.StatusUnauthorized, message: "API key disabled"}
	case errors.Is(req.err, errSizeLimit):
		return outcome{code: http.StatusRequestEntityTooLarge, message: "chat request exceeds size limit"}
	case req.err != nil || rec.Model == "" || len(req.input.Messages) == 0:
		return outcome{code: http.StatusBadRequest, message: "model and nonempty messages are required"}
	case !modelEnabled:
		return outcome{code: http.StatusForbidden, message: "model is not enabled"}
	}
	decision, err := s.limiter.Allow(ctx, rec.KeyID)
	if err != nil {
		if ctx.Err() == nil {
			rec.RejectionReason = "RATE_LIMIT_UNAVAILABLE"
		}
		return outcome{code: http.StatusServiceUnavailable, message: "rate limit service unavailable"}
	}
	if !decision.Allowed {
		return outcome{code: http.StatusTooManyRequests, message: "request rate limit exceeded", retryAfter: decision.RetryAfter}
	}
	return outcome{}
}

func (s *server) dispatch(ctx context.Context, rec *record, req chatRequest, reply *chatReply) outcome {
	last := outcome{code: http.StatusServiceUnavailable, message: "no enabled channel for model"}
	for _, rt := range s.cfg.Routes[rec.Model] {
		ch := s.cfg.Providers[rt.Provider]
		if rt.Disabled || ch == nil {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		// Publish the new attempt to the in-memory record only after its durable
		// intent commits. A rejected write must never imply an upstream call.
		next := *rec
		next.Provider, next.UpstreamModel = rt.Provider, rt.Model
		next.usage = usage{Source: "MISSING"}
		next.Attempts = append(next.Attempts, attempt{Provider: rt.Provider, Model: rt.Model, Started: time.Now().UTC(), usage: next.usage})
		if err := s.db.checkpoint(&next); err != nil {
			slog.Error("upstream dispatch checkpoint failed", "requestId", rec.RequestID, "error", err)
			return outcome{code: http.StatusServiceUnavailable, message: journalUnavailable}
		}
		*rec = next
		last = ch.call(ctx, rt, req.input, req.body, streamCallbacks{emit: reply.emit, checkpoint: s.streamCheckpoint(rec)})
		_, code, reason := classify(ctx, last)
		if last.upstreamStatus != 0 {
			code = last.upstreamStatus
			if last.message != "" {
				reason = last.message
			}
		}
		ended := time.Now().UTC()
		a := &rec.Attempts[len(rec.Attempts)-1]
		a.Ended, a.Code, a.usage, a.Model = &ended, code, last.usage, last.model
		if reason != "" {
			a.Error = &reason
		}
		rec.usage, rec.UpstreamModel = last.usage, last.model
		if !last.failedToConnect || reply.started || ctx.Err() != nil {
			break
		}
	}
	return last
}

func (s *server) streamCheckpoint(rec *record) func(usage, string, bool) error {
	var last time.Time
	return func(snapshot usage, model string, terminal bool) error {
		if (!terminal && time.Since(last) < time.Second) || (snapshot.Source == "MISSING" && snapshot.Cost == nil) {
			return nil
		}
		// A later frame may increase cumulative usage before the process restarts.
		snapshot.Source = "PARTIAL"
		rec.usage, rec.UpstreamModel = snapshot, model
		a := &rec.Attempts[len(rec.Attempts)-1]
		a.usage, a.Model = snapshot, model
		if err := s.db.checkpoint(rec); err != nil {
			slog.Error("stream usage checkpoint failed", "requestId", rec.RequestID, "error", err)
			return err
		}
		last = time.Now()
		return nil
	}
}

func classify(ctx context.Context, o outcome) (string, int, string) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "TIMEOUT", http.StatusGatewayTimeout, "upstream request timed out"
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return "CANCELLED", 499, "client disconnected"
	}
	if o.code == http.StatusOK {
		return "SUCCESS", http.StatusOK, ""
	}
	return "FAILED", o.code, o.message
}
