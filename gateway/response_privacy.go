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

func copyProtectedHTTPError(w http.ResponseWriter, resp *http.Response, o *nativeObserver) error {
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody+1))
	generic := readErr != nil || len(data) > maxErrorBody
	if generic {
		data = genericNativeError(o)
	} else {
		o.observe(data, "", false)
		data, generic = inspectErrorData(data, o)
	}
	if generic {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(resp.StatusCode)
	_, writeErr := w.Write(data)
	if readErr != nil {
		return readErr
	}
	return writeErr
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
	body, _ := inspectErrorData(data, o)
	return body
}

// generic distinguishes a gateway-generated error from preserved or redacted upstream data.
func inspectErrorData(data []byte, o *nativeObserver) (body []byte, generic bool) {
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
					return genericNativeError(o), true
				}
				return clean, false
			}
			return data, false
		}
	}
	trimmed := bytes.TrimSpace(data)
	looksJSON := len(trimmed) > 0 && bytes.IndexByte([]byte(`{["`), trimmed[0]) >= 0
	if looksJSON || o.containsCredential(string(data)) || bytes.ContainsRune(data, '\\') {
		return genericNativeError(o), true
	}
	return data, false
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
