package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
)

// Non-success responses can be HTML or arbitrary provider diagnostics. Withhold
// an uninspectable response rather than forwarding an unverified fragment.
const maxErrorBody = 256 << 10

func copyProtectedHTTPError(w http.ResponseWriter, body io.Reader, o *nativeObserver) error {
	data, err := io.ReadAll(io.LimitReader(body, maxErrorBody+1))
	if err != nil || len(data) > maxErrorBody {
		_, writeErr := w.Write(genericNativeError(o))
		if err != nil {
			return err
		}
		return writeErr
	}
	o.observe(data, "", false)
	_, err = w.Write(protectErrorData(data, o))
	return err
}

func genericNativeError(o *nativeObserver) []byte {
	if o.protocol == "messages" {
		return []byte(`{"type":"error","error":{"type":"api_error","message":"Upstream error"}}`)
	}
	if o.protocol == "responses" {
		switch o.eventName {
		case "response.failed":
			return []byte(`{"type":"response.failed","response":{"status":"failed","error":{"code":"upstream_error","message":"Upstream error"}}}`)
		case "error":
			return []byte(`{"type":"error","code":"upstream_error","message":"Upstream error","param":null}`)
		}
	}
	return []byte(`{"error":{"type":"upstream_error","message":"Upstream error"}}`)
}

func protectErrorData(data []byte, o *nativeObserver) []byte {
	var value any
	if json.Valid(data) {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		if dec.Decode(&value) == nil {
			// Re-encode a possible match even when it occurred only in an
			// earlier duplicate key that the decoded object discarded.
			if updated, changed := redactErrorValue(value, o); changed || o.containsCredential(string(data)) || bytes.ContainsRune(data, '\\') {
				clean, err := json.Marshal(updated)
				if err != nil {
					return genericNativeError(o)
				}
				return clean
			}
			return data
		}
	}
	trimmed := bytes.TrimSpace(data)
	looksJSON := len(trimmed) > 0 && bytes.IndexByte([]byte(`{["`), trimmed[0]) >= 0
	if looksJSON || o.containsCredential(string(data)) || bytes.ContainsRune(data, '\\') {
		return genericNativeError(o)
	}
	return data
}

func redactErrorValue(v any, o *nativeObserver) (any, bool) {
	changed := false
	switch value := v.(type) {
	case map[string]any:
		for key, item := range value {
			if o.containsCredential(key) && !nativeErrorField(key) {
				delete(value, key)
				changed = true
				continue
			}
			s := stringValue(item)
			if key == "type" && (s == "error" || s == "response.failed") || key == "status" && s == "failed" {
				continue
			}
			if clean, masked := redactErrorValue(item, o); masked {
				value[key] = clean
				changed = true
			}
		}
	case []any:
		for i, item := range value {
			if clean, masked := redactErrorValue(item, o); masked {
				value[i] = clean
				changed = true
			}
		}
	case string:
		if o.containsCredential(value) {
			return "", true
		}
	case json.Number:
		if o.containsCredential(value.String()) {
			return nil, true
		}
	}
	return v, changed
}

func nativeErrorField(s string) bool {
	switch s {
	case "error", "type", "code", "message", "param", "status", "response", "id", "request_id", "sequence_number":
		return true
	}
	return false
}
