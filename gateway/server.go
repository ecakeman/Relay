package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

type upstreamClient interface {
	Do(*http.Request) (*http.Response, error)
}
type operation struct{ protocol, name, suffix string }
type modelInput struct {
	model, previous string
	stream, tools   bool
	body            map[string]json.RawMessage
}

func parseInput(w http.ResponseWriter, r *http.Request, op operation) (modelInput, error) {
	var in modelInput
	// MaxBytesReader needs the original net/http writer to mark oversized
	// HTTP/1 requests for connection close; that hook is a private interface.
	b, err := io.ReadAll(http.MaxBytesReader(unwrapResponseWriter(w), r.Body, 32<<20))
	if err != nil {
		return in, err
	}
	if err = json.Unmarshal(b, &in.body); err != nil || in.body == nil {
		return in, errors.New("invalid JSON")
	}
	if err = json.Unmarshal(in.body["model"], &in.model); err != nil || in.model == "" || len(in.model) > 255 {
		return in, errors.New("model is required")
	}
	if v := in.body["stream"]; v != nil {
		if err = json.Unmarshal(v, &in.stream); err != nil {
			return in, errors.New("invalid stream flag")
		}
	}
	if v := in.body["tools"]; v != nil {
		var tools []json.RawMessage
		if err = json.Unmarshal(v, &tools); err != nil {
			return in, errors.New("invalid tools")
		}
		in.tools = len(tools) > 0
	}
	if op.protocol == "responses" {
		if raw := in.body["previous_response_id"]; raw != nil {
			if err = json.Unmarshal(raw, &in.previous); err != nil || len(in.previous) > 256 {
				return in, errors.New("invalid response reference")
			}
		}
		if raw := in.body["conversation"]; len(raw) > 0 && string(raw) != "null" {
			return in, errors.New("stored conversation references are unsupported")
		}
		var items []struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(in.body["input"], &items)
		for _, i := range items {
			switch i.Type {
			case "item_reference":
				return in, errors.New("stored item references are unsupported")
			case "function_call_output", "function_call":
				in.tools = true
			}
		}
	}
	if op.protocol == "chat" || op.protocol == "messages" {
		var messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		_ = json.Unmarshal(in.body["messages"], &messages)
		for _, m := range messages {
			if m.Role == "tool" {
				in.tools = true
			}
			var parts []struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal(m.Content, &parts)
			for _, part := range parts {
				if part.Type == "tool_use" || part.Type == "tool_result" {
					in.tools = true
				}
			}
		}
	}
	return in, nil
}

func (in modelInput) capable(m mapping) bool {
	return (!in.stream || slices.Contains(m.Capabilities, "stream")) && (!in.tools || slices.Contains(m.Capabilities, "tools")) && (in.previous == "" || slices.Contains(m.Capabilities, "stateful"))
}

func writeJSON(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}
func localError(w http.ResponseWriter, protocol string, status int, code string) {
	err := map[string]string{"type": code, "message": strings.ReplaceAll(code, "_", " ")}
	if protocol == "messages" {
		writeJSON(w, status, map[string]any{"type": "error", "error": err})
	} else {
		writeJSON(w, status, map[string]any{"error": err})
	}
}

func (g *gateway) handler() http.Handler {
	routes := []httpRoute{{http.MethodGet, "/healthz", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, map[string]string{"status": "ok"}) }}}
	routes = append(routes, httpRoute{http.MethodGet, "/readyz", func(w http.ResponseWriter, r *http.Request) {
		v := g.view.Load()
		status := g.journal.status()
		code := 200
		state := "ready"
		var version int64
		if v != nil {
			version = v.version
		}
		if v == nil || status.State == "throttled" || g.coord.db.Ping(r.Context()).Err() != nil {
			code = 503
			state = "not_ready"
		}
		writeJSON(w, code, map[string]any{"status": state, "version": version, "instance_id": g.instance, "boot_id": g.journal.boot.BootID, "journal": status})
	}})
	routes = append(routes, httpRoute{http.MethodGet, "/v1/models", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Relay-Request-Id", uuid.NewString())
		view := g.view.Load()
		if view == nil {
			localError(w, "", 503, "not_ready")
			return
		}
		if _, ok := view.authenticate(r.Header); !ok {
			localError(w, "", 401, "invalid_api_key")
			return
		}
		rows := make([]map[string]any, 0, len(view.published))
		for _, name := range view.published {
			rows = append(rows, map[string]any{"id": name, "object": "model", "created": 0, "owned_by": "relay"})
		}
		writeJSON(w, 200, map[string]any{"object": "list", "data": rows})
	}})
	for _, op := range []operation{{"chat", "generate", "/chat/completions"}, {"responses", "generate", "/responses"}, {"messages", "generate", "/messages"}, {"messages", "count_tokens", "/messages/count_tokens"}} {
		routes = append(routes, httpRoute{http.MethodPost, "/v1" + op.suffix, func(w http.ResponseWriter, r *http.Request) { g.serveModel(w, r, op) }})
	}
	return newHTTPRouter(routes)
}

func (g *gateway) serveModel(w http.ResponseWriter, r *http.Request, op operation) {
	id := uuid.NewString()
	w.Header().Set("X-Relay-Request-Id", id)
	v := g.view.Load()
	if v == nil {
		localError(w, op.protocol, 503, "not_ready")
		return
	}
	key, ok := v.authenticate(r.Header)
	if !ok {
		localError(w, op.protocol, 401, "invalid_api_key")
		return
	}
	rec := requestRecord{envelope: eventHeader("request_finished", g.instance), RequestID: id, MemberID: key.MemberID, KeyID: key.ID, Started: time.Now().UTC(), Protocol: op.protocol, Operation: op.name, ConfigVersion: v.version}
	if err := g.journal.remember(rec); err != nil {
		reason := "request_journal_unavailable"
		if errors.Is(err, errJournalFull) {
			reason = "journal_full"
		}
		localError(w, op.protocol, 503, reason)
		return
	}
	defer func() {
		if err := g.journal.finish(rec); err != nil {
			slog.Error("request journal write failed", "request_id", id)
		}
	}()
	reject := func(status int, reason string) {
		rec.complete("rejected", reason, status)
		localError(w, op.protocol, status, reason)
	}
	in, err := parseInput(w, r, op)
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			reject(413, "payload_too_large")
		} else {
			reject(400, "invalid_request")
		}
		return
	}
	rec.ModelName = in.model
	m, ok := v.models[in.model]
	if !ok {
		reject(404, "model_not_found")
		return
	}
	rec.ModelID = m.ID
	routes := v.routes[[2]string{in.model, op.protocol}]
	session := r.Header.Get("X-Relay-Session-Id")
	if len(session) > 256 {
		reject(400, "invalid_session")
		return
	}
	required := ""
	if in.previous != "" {
		required, err = g.coord.responseScope(r.Context(), key.MemberID, in.previous)
		if errors.Is(err, errUnknownRef) {
			reject(404, "unknown_response_reference")
			return
		}
		if err != nil {
			reject(503, "coordination_unavailable")
			return
		}
	}
	selected, l, count, err := g.coord.choose(r.Context(), v, routes, key.MemberID, in.model, session, required, in.capable)
	if err != nil {
		if errors.Is(err, errNoCapacity) {
			reject(503, "no_available_account")
		} else {
			reject(503, "coordination_unavailable")
		}
		return
	}
	ctx, stop := context.WithCancelCause(r.Context())
	holding := l.hold(ctx, stop)
	defer func() {
		stop(nil)
		<-holding
		cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		n, err := l.release(cleanup)
		if err != nil {
			slog.Warn("lease release deferred to expiry", "request_id", id)
			return
		}
		g.sample(cleanup, "account", selected, &n)
	}()
	if session != "" {
		if err := g.coord.db.SetNX(ctx, affinityKey(key.MemberID, in.model, session), selected.account.ID, 24*time.Hour).Err(); err != nil {
			reject(503, "coordination_unavailable")
			return
		}
	}
	rec.PoolID, rec.AccountID, rec.OwnerID = selected.pool.ID, selected.account.ID, selected.account.OwnerID
	if err := g.journal.remember(rec); err != nil {
		rec.PoolID, rec.AccountID, rec.OwnerID = "", "", ""
		reason := "request_journal_unavailable"
		if errors.Is(err, errJournalFull) {
			reason = "journal_full"
		}
		reject(503, reason)
		return
	}
	g.sample(ctx, "account", selected, &count)
	g.forward(ctx, w, r, op, in, selected, &rec)
}

func (g *gateway) forward(ctx context.Context, w http.ResponseWriter, incoming *http.Request, op operation, in modelInput, selected route, rec *requestRecord) {
	req, err := buildUpstreamRequest(ctx, incoming, op, in, selected)
	if err != nil {
		code, reason := http.StatusServiceUnavailable, "invalid_pool"
		if errors.Is(err, errUpstreamBody) {
			code, reason = http.StatusBadRequest, "invalid_request"
		}
		rec.complete("rejected", reason, code)
		localError(w, op.protocol, code, reason)
		return
	}
	resp, err := g.httpClient.Do(req)
	if err != nil {
		status, class, code := "interrupted", "upstream_transport", 502
		if incoming.Context().Err() != nil {
			status, class, code = "cancelled", "client_cancelled", 499
		} else if errors.Is(context.Cause(ctx), errLeaseLost) {
			class, code = "lease_lost", 503
		} else {
			g.markHealth(ctx, selected, "pool", "degraded", 15*time.Second)
		}
		rec.complete(status, class, code)
		localError(w, op.protocol, code, class)
		return
	}
	defer resp.Body.Close()

	o := nativeObserver{
		protocol:    op.protocol,
		operation:   op.name,
		native:      &rec.Native,
		credentials: responseCredentials(incoming.Header, selected),
		bind: func(id string) {
			if err := g.coord.bindResponse(ctx, rec.MemberID, id, selected.scope); err != nil {
				slog.Warn("could not bind upstream response", "request_id", rec.RequestID)
			}
		},
	}
	err = writeUpstreamResponse(w, resp, &o)
	g.finishUpstreamResponse(ctx, incoming, selected, resp, rec, &o, err)
}

var errUpstreamBody = errors.New("cannot encode model request")

func buildUpstreamRequest(ctx context.Context, incoming *http.Request, op operation, in modelInput, selected route) (*http.Request, error) {
	modelName, _ := json.Marshal(selected.mapping.Upstream)
	in.body["model"] = modelName
	body, err := json.Marshal(in.body)
	if err != nil {
		return nil, errUpstreamBody
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(selected.pool.BaseURL, "/")+op.suffix, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.GetBody = nil // A generation POST is dispatched once, including when a pooled connection dies.
	req.Header.Set("Content-Type", "application/json")
	if in.stream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}
	for k, v := range selected.pool.Headers {
		req.Header.Set(k, v)
	}
	// An explicit empty value suppresses net/http's synthetic Go User-Agent.
	req.Header.Set("User-Agent", incoming.UserAgent())
	if op.protocol == "messages" {
		for _, h := range []string{"Anthropic-Version", "Anthropic-Beta"} {
			if values := incoming.Header.Values(h); len(values) > 0 {
				req.Header.Del(h)
				for _, v := range values {
					req.Header.Add(h, v)
				}
			}
		}
		if req.Header.Get("Anthropic-Version") == "" {
			req.Header.Set("Anthropic-Version", "2023-06-01")
		}
	} else {
		if beta := incoming.Header.Get("OpenAI-Beta"); beta != "" {
			req.Header.Set("OpenAI-Beta", beta)
		}
	}
	for name, value := range selected.pool.secretHeaders {
		req.Header.Set(name, value)
	}
	if op.protocol == "messages" {
		req.Header.Set("X-Api-Key", selected.secret)
	} else {
		req.Header.Set("Authorization", "Bearer "+selected.secret)
	}
	return req, nil
}

func responseCredentials(headers http.Header, selected route) []string {
	_, bearer, _ := strings.Cut(headers.Get("Authorization"), " ")
	credentials := []string{selected.secret, bearer, headers.Get("X-Api-Key")}
	for _, value := range selected.pool.secretHeaders {
		credentials = append(credentials, value)
		wireValue := strings.TrimSpace(value) // net/http trims surrounding whitespace on the wire.
		if wireValue != value {
			credentials = append(credentials, wireValue)
		}
		if scheme, token, ok := strings.Cut(wireValue, " "); ok && (strings.EqualFold(scheme, "Bearer") || strings.EqualFold(scheme, "Basic")) {
			credentials = append(credentials, strings.TrimSpace(token))
		}
	}
	return credentials
}

func writeUpstreamResponse(w http.ResponseWriter, resp *http.Response, o *nativeObserver) error {
	o.native.HTTPStatus = resp.StatusCode
	for _, h := range []string{"X-Request-Id", "Request-Id"} {
		if rid := o.token(resp.Header.Get(h)); rid != "" {
			o.native.RequestID = rid
			break
		}
	}
	for _, h := range []string{"Content-Type", "Cache-Control", "Retry-After", "X-Request-Id", "Request-Id"} {
		if value := resp.Header.Get(h); value != "" && !o.containsCredential(value) {
			w.Header().Set(h, value)
		}
	}
	stream := strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream")
	httpFailure := resp.StatusCode < 200 || resp.StatusCode >= 300
	if httpFailure && !stream {
		return copyProtectedHTTPError(w, resp, o)
	}
	if stream {
		w.Header().Set("X-Accel-Buffering", "no")
	}
	w.WriteHeader(resp.StatusCode)
	if stream {
		_ = http.NewResponseController(w).Flush()
		return copyProtectedStream(w, resp.Body, o, httpFailure)
	}
	return copySuccessfulBody(w, resp.Body, o)
}

func (g *gateway) finishUpstreamResponse(ctx context.Context, incoming *http.Request, selected route, resp *http.Response, rec *requestRecord, o *nativeObserver, copyErr error) {
	switch {
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		rec.complete("upstream_error", "upstream_http", resp.StatusCode)
	case o.failed:
		rec.complete("upstream_error", "upstream_protocol_error", resp.StatusCode)
	case incoming.Context().Err() != nil && !o.terminal:
		rec.complete("cancelled", "client_cancelled", resp.StatusCode)
	case errors.Is(context.Cause(ctx), errLeaseLost):
		rec.complete("interrupted", "lease_lost", resp.StatusCode)
	case copyErr != nil || !o.terminal:
		rec.complete("interrupted", "upstream_interrupted", resp.StatusCode)
	case o.incomplete:
		rec.complete("interrupted", "upstream_incomplete", resp.StatusCode)
	default:
		rec.complete("succeeded", "", resp.StatusCode)
	}
	if rec.Status == "upstream_error" {
		g.upstreamHealth(ctx, selected, resp, rec.Native.Error)
	} else if rec.Status == "succeeded" {
		g.sample(ctx, "pool", selected, nil)
	}
}

func (g *gateway) sample(ctx context.Context, kind string, r route, count *int64) {
	h, err := g.coord.readHealth(ctx, kind, r)
	if err != nil {
		return
	}
	id := r.pool.ID
	if kind == "account" {
		id = r.account.ID
	}
	evt := observation{envelope: eventHeader("resource_observed", g.instance), ResourceType: kind, ResourceID: id, Status: h.Status, Health: h.Score, Until: h.Until, Current: count, Observed: time.Now().UTC()}
	if err := g.journal.emit(eventTopic, id, evt); err != nil {
		slog.Warn("resource observation journal unavailable", "resource", id)
	}
}

func (g *gateway) markHealth(ctx context.Context, r route, kind, value string, ttl time.Duration) {
	if err := g.coord.db.Set(ctx, healthKey(kind, r), value, ttl).Err(); err == nil {
		g.sample(ctx, kind, r, nil)
	}
}
func retryAfter(header string) time.Duration {
	if n, err := strconv.ParseInt(header, 10, 32); err == nil && n >= 0 {
		return max(time.Second, time.Duration(n)*time.Second)
	}
	if t, err := http.ParseTime(header); err == nil {
		return max(time.Second, time.Until(t))
	}
	return 10 * time.Second
}
func (g *gateway) upstreamHealth(ctx context.Context, r route, resp *http.Response, e map[string]any) {
	typ := stringValue(e["type"])
	switch {
	case resp.StatusCode == 401 || typ == "authentication_error":
		g.markHealth(ctx, r, "account", "unavailable", 0)
	case resp.StatusCode == 429 || typ == "rate_limit_error":
		ttl := retryAfter(resp.Header.Get("Retry-After"))
		g.markHealth(ctx, r, "account", strconv.FormatInt(time.Now().Add(ttl).UnixMilli(), 10), ttl)
	case resp.StatusCode >= 500 || typ == "overloaded_error" || typ == "api_error":
		g.markHealth(ctx, r, "pool", "degraded", 15*time.Second)
	}
}
