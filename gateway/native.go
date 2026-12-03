package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

// Bodies, tool arguments and message text are forwarded to the caller only.
// The event contains native metering and a small set of diagnostic fields.
const evidenceLimit = 16 << 20
const maxNativeUsageBytes = 32 << 10

var diagnosticToken = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,100}$`)

type nativeObserver struct {
	protocol, operation          string
	native                       *nativeResult
	terminal, failed, incomplete bool
	bind                         func(string)
	bound                        string
	line, frame                  []byte
	largeLine, largeFrame        bool
	eventName                    string
	credentials                  []string
}

func stringValue(v any) string    { s, _ := v.(string); return s }
func object(v any) map[string]any { m, _ := v.(map[string]any); return m }
func (o *nativeObserver) token(v any) string {
	s := stringValue(v)
	if !diagnosticToken.MatchString(s) {
		return ""
	}
	if o.containsCredential(s) {
		return ""
	}
	lower := strings.ToLower(s)
	for _, prefix := range []string{"bearer", "sk-", "sk_", "rk-", "rk_", "relay-", "relay_", "ghp_", "github_pat_", "eyj", "akia", "xoxb-", "xoxp-", "aiza"} {
		if strings.HasPrefix(lower, prefix) {
			return ""
		}
	}
	return s
}

func (o *nativeObserver) containsCredential(value string) bool {
	for _, credential := range o.credentials {
		if credential != "" && strings.Contains(value, credential) {
			return true
		}
	}
	return false
}

func (o *nativeObserver) diagnosticParam(value any) string {
	p := o.token(value)
	if p == "" {
		return ""
	}
	root, _, _ := strings.Cut(p, ".")
	switch root {
	case "model", "input", "messages", "tools", "tool_choice", "max_tokens", "max_output_tokens", "max_completion_tokens", "stream", "temperature", "response_format", "previous_response_id", "metadata", "top_p", "instructions", "reasoning", "output_config":
		return p
	}
	return ""
}
func jsonObject(data []byte) map[string]any {
	var obj map[string]any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if dec.Decode(&obj) != nil {
		return nil
	}
	return obj
}

// Upstream extensions must never make one request event larger than the Kafka
// record limit and block delivery of every subsequent event in the outbox.
func (o *nativeObserver) numericUsage(value map[string]any, depth int, budget *int) map[string]any {
	if depth > 3 {
		return nil
	}
	if len(value) > 64 {
		value = coreUsage(value)
	}
	var result map[string]any
	for k, v := range value {
		if *budget <= 0 {
			break
		}
		if o.token(k) == "" {
			continue
		}
		(*budget)--
		var item any
		switch n := v.(type) {
		case json.Number:
			if i, err := n.Int64(); err == nil && i >= 0 {
				item = i
			}
		case map[string]any:
			if nested := o.numericUsage(n, depth+1, budget); len(nested) > 0 {
				item = nested
			}
		}
		if item != nil {
			if result == nil {
				result = map[string]any{}
			}
			result[k] = item
		}
	}
	return result
}

// Providers may attach arbitrarily large extensions to usage. The documented
// counters remain available even when those extensions exceed the event budget.
func coreUsage(value map[string]any) map[string]any {
	var result map[string]any
	for _, field := range []string{"input_tokens", "output_tokens", "prompt_tokens", "completion_tokens", "total_tokens", "cache_read_input_tokens", "cache_creation_input_tokens", "cached_tokens", "reasoning_tokens", "ephemeral_5m_input_tokens", "ephemeral_1h_input_tokens", "audio_tokens", "accepted_prediction_tokens", "rejected_prediction_tokens"} {
		switch number := value[field].(type) {
		case json.Number, int64:
			if result == nil {
				result = map[string]any{}
			}
			result[field] = number
		}
	}
	for _, field := range []string{"input_tokens_details", "output_tokens_details", "prompt_tokens_details", "completion_tokens_details", "cache_creation"} {
		details := object(value[field])
		if len(details) == 0 {
			continue
		}
		var selected map[string]any
		for _, key := range []string{"cached_tokens", "reasoning_tokens", "ephemeral_5m_input_tokens", "ephemeral_1h_input_tokens", "audio_tokens", "accepted_prediction_tokens", "rejected_prediction_tokens"} {
			switch number := details[key].(type) {
			case json.Number, int64:
				if selected == nil {
					selected = map[string]any{}
				}
				selected[key] = number
			}
		}
		if len(selected) > 0 {
			if result == nil {
				result = map[string]any{}
			}
			result[field] = selected
		}
	}
	return result
}

func (o *nativeObserver) usage(value map[string]any) {
	if len(value) == 0 {
		return
	}
	budget := 128
	v := o.numericUsage(value, 0, &budget)
	// Preserve standard counters when an unusually large frame exhausts its
	// structural budget before these counters are visited.
	if budget == 0 {
		coreBudget := 64
		for key, field := range o.numericUsage(coreUsage(value), 0, &coreBudget) {
			if v == nil {
				v = map[string]any{}
			}
			if nested := object(v[key]); nested != nil && object(field) != nil {
				for subkey, number := range object(field) {
					nested[subkey] = number
				}
			} else {
				v[key] = field
			}
		}
	}
	if len(v) == 0 {
		return
	}
	if o.native.Usage == nil {
		o.native.Usage = map[string]any{}
	}
	for key, field := range v {
		o.native.Usage[key] = field
	}
	// The platform retains at most 64 fields per object. A long stream can
	// exceed that limit even when its individual frames are small.
	encoded, _ := json.Marshal(o.native.Usage)
	if len(o.native.Usage) > 64 || len(encoded) > maxNativeUsageBytes {
		o.native.Usage = coreUsage(o.native.Usage)
	}
}
func (o *nativeObserver) identifier(value any) {
	id := o.token(value)
	if id != "" && id != o.bound && o.bind != nil {
		o.bind(id)
		o.bound = id
	}
}
func (o *nativeObserver) protocolError(raw map[string]any, event string) {
	o.failed = true
	o.terminal = true
	o.native.Error = map[string]any{}
	for _, key := range []string{"code", "type"} {
		if s := o.token(raw[key]); s != "" {
			o.native.Error[key] = s
		}
	}
	if param := o.diagnosticParam(raw["param"]); param != "" {
		o.native.Error["param"] = param
	}
	if status := o.token(raw["status"]); slices.Contains([]string{"failed", "error", "cancelled", "incomplete", "overloaded", "invalid_request"}, status) {
		o.native.Error["status"] = status
	} else if n, ok := raw["status"].(json.Number); ok {
		if code, err := n.Int64(); err == nil && code >= 400 && code <= 599 {
			o.native.Error["status"] = code
		}
	}
	if event == "error" || event == "response.failed" {
		o.native.Error["event_type"] = event
	}
	if message := stringValue(raw["message"]); !o.containsCredential(message) && slices.Contains([]string{"Internal server error", "Rate limit exceeded", "Service unavailable", "Overloaded", "Invalid API key", "Bad request"}, message) {
		o.native.Error["message"] = message
	}
	if len(o.native.Error) == 0 {
		o.native.Error["type"] = "upstream_error"
	}
}

func (o *nativeObserver) observe(data []byte, event string, stream bool) {
	if string(data) == "[DONE]" {
		if o.protocol == "chat" {
			o.terminal = true
		}
		return
	}
	obj := jsonObject(data)
	if obj == nil {
		return
	}
	typ := stringValue(obj["type"])
	if typ == "" {
		typ = event
	}
	if e := object(obj["error"]); e != nil {
		o.protocolError(e, typ)
	} else if typ == "error" {
		o.protocolError(obj, typ)
	}
	if o.operation == "count_tokens" {
		if _, ok := obj["input_tokens"]; ok {
			o.usage(map[string]any{"input_tokens": obj["input_tokens"]})
			o.terminal = true
		}
		return
	}
	switch o.protocol {
	case "chat":
		o.usage(object(obj["usage"]))
		choices, _ := obj["choices"].([]any)
		for _, v := range choices {
			if reason := o.token(object(v)["finish_reason"]); reason != "" {
				o.native.FinishReason = reason
			}
		}
		if !stream && len(choices) > 0 {
			o.terminal = true
		}
	case "messages":
		o.usage(object(object(obj["message"])["usage"]))
		o.usage(object(obj["usage"]))
		if reason := o.token(obj["stop_reason"]); reason != "" {
			o.native.FinishReason = reason
		}
		if reason := o.token(object(obj["delta"])["stop_reason"]); reason != "" {
			o.native.FinishReason = reason
		}
		if typ == "message_stop" || (!stream && typ == "message") {
			o.terminal = true
		}
	case "responses":
		r := object(obj["response"])
		if r == nil && !stream {
			r = obj
		}
		if r != nil {
			o.identifier(r["id"])
			o.usage(object(r["usage"]))
			if e := object(r["error"]); e != nil {
				o.protocolError(e, typ)
			}
		}
		state := o.token(r["status"])
		if state == "" && strings.HasPrefix(typ, "response.") {
			state = strings.TrimPrefix(typ, "response.")
		}
		switch state {
		case "completed":
			o.terminal = true
			o.native.FinishReason = state
		case "failed":
			o.protocolError(object(r["error"]), typ)
			o.native.FinishReason = state
		case "incomplete", "cancelled":
			o.terminal = true
			o.incomplete = true
			o.native.FinishReason = state
			if reason := o.token(object(r["incomplete_details"])["reason"]); reason != "" {
				o.native.FinishReason = reason
			}
		}
	}
}

func (o *nativeObserver) feed(chunk []byte) {
	for len(chunk) > 0 {
		n := bytes.IndexByte(chunk, '\n')
		if n < 0 {
			if len(o.line)+len(chunk) <= evidenceLimit && !o.largeLine {
				o.line = append(o.line, chunk...)
			} else {
				o.largeLine = true
				o.line = nil
			}
			return
		}
		if !o.largeLine && len(o.line)+n <= evidenceLimit {
			o.line = append(o.line, chunk[:n]...)
			o.processLine(bytes.TrimSuffix(o.line, []byte{'\r'}))
		} else {
			o.largeFrame = true
		}
		o.line = o.line[:0]
		o.largeLine = false
		chunk = chunk[n+1:]
	}
}
func (o *nativeObserver) processLine(line []byte) {
	if len(line) == 0 {
		if !o.largeFrame && len(o.frame) > 0 {
			o.observe(o.frame, o.eventName, true)
		}
		o.frame = o.frame[:0]
		o.eventName = ""
		o.largeFrame = false
		return
	}
	field, v, ok := bytes.Cut(line, []byte{':'})
	if !ok {
		return
	}
	v = bytes.TrimPrefix(v, []byte{' '})
	switch string(field) {
	case "event":
		if len(v) <= 128 {
			o.eventName = string(v)
		}
	case "data":
		if o.largeFrame {
			return
		}
		if len(o.frame)+len(v)+1 > evidenceLimit {
			o.largeFrame = true
			o.frame = nil
			return
		}
		if len(o.frame) > 0 {
			o.frame = append(o.frame, '\n')
		}
		o.frame = append(o.frame, v...)
	}
}

// Copy first bytes promptly, including SSE comments and incremental tool calls.
// A large upstream body is still forwarded even when evidence capture is capped.
func copyNative(w http.ResponseWriter, body io.Reader, stream bool, o *nativeObserver) error {
	buf := make([]byte, 32<<10)
	var evidence bytes.Buffer
	oversized := false
	for {
		n, err := body.Read(buf)
		if n > 0 {
			p := buf[:n]
			if stream {
				o.feed(p)
			} else if !oversized {
				if evidence.Len()+n > evidenceLimit {
					oversized = true
					evidence.Reset()
				} else {
					evidence.Write(p)
				}
			}
			if _, e := w.Write(p); e != nil {
				return e
			}
			if stream {
				if e := http.NewResponseController(w).Flush(); e != nil {
					return e
				}
				if o.terminal {
					return nil
				}
			}
		}
		if err != nil {
			if !stream && !oversized {
				o.observe(evidence.Bytes(), "", false)
			}
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}
