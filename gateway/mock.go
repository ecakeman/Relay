package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// This process implements two local upstream wire protocols for reproducible test runs.
// Its token unit is one Unicode code point, so a test can independently recompute usage.
func mockHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]string{"status": "UP"}) })
	for _, name := range []string{"openai", "anthropic"} {
		path := "/v1/chat/completions"
		if name == "anthropic" {
			path = "/v1/messages"
		}
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) { serveMock(name, w, r) })
	}
	return mux
}
func mockText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(raw, &parts)
	var result strings.Builder
	for _, p := range parts {
		result.WriteString(p.Text)
	}
	return result.String()
}
func serveMock(name string, w http.ResponseWriter, r *http.Request) {
	if name == "openai" && !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") || name == "anthropic" && (r.Header.Get("x-api-key") == "" || r.Header.Get("anthropic-version") == "") {
		problem(w, 401, "upstream credential required")
		return
	}
	var req struct {
		Model    string `json:"model"`
		Stream   bool   `json:"stream"`
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
		System json.RawMessage `json:"system"`
	}
	data, err := limited(r.Body, 4<<20)
	if err != nil || json.Unmarshal(data, &req) != nil || len(req.Messages) == 0 {
		problem(w, 400, "invalid upstream request")
		return
	}
	var input strings.Builder
	input.WriteString(mockText(req.System))
	for _, m := range req.Messages {
		input.WriteString(mockText(m.Content))
	}
	prompt := input.String()
	text := "Echo: " + mockText(req.Messages[len(req.Messages)-1].Content)
	if strings.Contains(prompt, "[fixture:error]") || name == "openai" && strings.Contains(prompt, "[fixture:primary-503]") {
		problem(w, 503, "fixture upstream unavailable")
		return
	}
	if strings.Contains(prompt, "[fixture:timeout]") {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(2 * time.Minute):
			problem(w, 504, "fixture timeout")
			return
		}
	}
	in, out := utf8.RuneCountInString(prompt), utf8.RuneCountInString(text)
	if strings.Contains(prompt, "[fixture:zero]") {
		in, out = 0, 0
	}
	id := "mock-" + uuid.NewString()
	now := time.Now().Unix()
	var u map[string]any
	if !strings.Contains(prompt, "[fixture:missing]") {
		if name == "openai" {
			u = map[string]any{"prompt_tokens": in, "completion_tokens": out, "total_tokens": in + out}
		} else {
			u = map[string]any{"input_tokens": in, "output_tokens": out}
		}
	}
	if strings.Contains(prompt, "[fixture:partial]") {
		if name == "openai" {
			u = map[string]any{"total_tokens": in + out}
		} else {
			u = map[string]any{"input_tokens": in}
		}
	}
	if !req.Stream {
		if name == "openai" {
			writeJSON(w, 200, map[string]any{"object": "chat.completion", "id": id, "created": now, "model": req.Model, "choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": text}, "finish_reason": "stop"}}, "usage": u})
		} else {
			writeJSON(w, 200, map[string]any{"type": "message", "id": id, "role": "assistant", "model": req.Model, "content": []any{map[string]any{"type": "text", "text": text}}, "stop_reason": "end_turn", "usage": u})
		}
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	event := func(kind string, v any) {
		b, _ := json.Marshal(v)
		if kind != "" {
			fmt.Fprintf(w, "event: %s\n", kind)
		}
		fmt.Fprintf(w, "data: %s\n\n", b)
		_ = http.NewResponseController(w).Flush()
	}
	if name == "openai" {
		chunk := func(delta any, reason any) map[string]any {
			return map[string]any{"id": id, "created": now, "object": "chat.completion.chunk", "model": req.Model, "choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": reason}}}
		}
		event("", chunk(map[string]any{"role": "assistant", "content": text}, nil))
		if strings.Contains(prompt, "[fixture:interrupt]") {
			return
		}
		event("", chunk(map[string]any{}, "stop"))
		if u != nil {
			event("", map[string]any{"id": id, "object": "chat.completion.chunk", "model": req.Model, "created": now, "choices": []any{}, "usage": u})
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		return
	}
	message := map[string]any{"type": "message", "id": id, "role": "assistant", "model": req.Model, "content": []any{}}
	if u != nil {
		message["usage"] = map[string]any{"input_tokens": in}
	}
	event("message_start", map[string]any{"type": "message_start", "message": message})
	event("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
	event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": text}})
	if strings.Contains(prompt, "[fixture:interrupt]") {
		return
	}
	event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	delta := map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn"}}
	if u != nil && u["output_tokens"] != nil {
		delta["usage"] = map[string]any{"output_tokens": out}
	}
	event("message_delta", delta)
	event("message_stop", map[string]any{"type": "message_stop"})
}
