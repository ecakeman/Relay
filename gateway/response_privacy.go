package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// Non-success responses can be HTML or arbitrary provider diagnostics. Withhold
// an uninspectable response rather than forwarding an unverified fragment.
const maxErrorBody = 256 << 10

func copyProtectedHTTPError(w http.ResponseWriter, body io.Reader, o *nativeObserver) error {
	data, err := io.ReadAll(io.LimitReader(body, maxErrorBody+1))
	if err != nil || len(data) > maxErrorBody {
		_, writeErr := w.Write(genericNativeError(o.protocol))
		if err != nil {
			return err
		}
		return writeErr
	}
	o.observe(data, "", false)
	_, err = w.Write(protectErrorData(data, o))
	return err
}

func genericNativeError(protocol string) []byte {
	if protocol == "messages" {
		return []byte(`{"type":"error","error":{"type":"api_error","message":"Upstream error"}}`)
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
					return genericNativeError(o.protocol)
				}
				return clean
			}
			return data
		}
	}
	if o.containsCredential(string(data)) || bytes.ContainsRune(data, '\\') {
		return genericNativeError(o.protocol)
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

// JSON permits any printable header character to be written as \u00xx, and
// quotes, slashes and backslashes also have short escapes. Keep the raw spans
// so an ordinary delta never needs to be re-encoded.
func wireByte(p []byte) (byte, int) {
	if p[0] != '\\' {
		return p[0], 1
	}
	if len(p) == 1 {
		return 0, 0
	}
	switch p[1] {
	case '\\', '"', '/':
		return p[1], 2
	case 'u':
		var v int
		for i := 2; i < min(len(p), 6); i++ {
			c := p[i]
			switch {
			case c >= '0' && c <= '9':
				v = v*16 + int(c-'0')
			case c|32 >= 'a' && c|32 <= 'f':
				v = v*16 + int((c|32)-'a') + 10
			default:
				return 0, 1
			}
		}
		if len(p) < 6 {
			return 0, 0
		}
		if v >= 32 && v < 127 {
			return byte(v), 6
		}
		return 0, 6
	}
	return 0, 2
}

type streamPrivacy struct {
	byFirst  [128][]string
	tail     []byte
	inText   bool
	fieldAt  int
	dataKind byte
	labels   []string
	stack    [128]byte
	depth    int
	prev     byte
	tag      bool
}

func newStreamPrivacy(secrets []string) *streamPrivacy {
	f := &streamPrivacy{}
	for _, s := range secrets {
		if s != "" && s[0] < 128 {
			f.byFirst[s[0]] = append(f.byFirst[s[0]], s)
		}
	}
	// A short credential may coincide with part of a wire-protocol label.
	for _, label := range []string{"error", "type", "code", "message", "param", "status", "response", "id", "request_id", "sequence_number", "response.failed", "failed"} {
		for _, secret := range secrets {
			if secret != "" && strings.Contains(label, secret) {
				f.labels = append(f.labels, label)
				break
			}
		}
	}
	if len(f.labels) > 0 {
		f.labels = append(f.labels, "type", "status")
	}
	return f
}

// Preserve structural keys and type/status discriminators when their spelling
// happens to overlap a configured value. Diagnostic string values still match.
func (f *streamPrivacy) label(p []byte) (string, bool) {
	key := f.depth > 0 && f.depth <= len(f.stack) && f.stack[f.depth-1] == '{' && (f.prev == '{' || f.prev == ',')
	for _, name := range f.labels {
		if !(key && nativeErrorField(name)) && !(f.prev == ':' && f.tag && (name == "error" || name == "response.failed" || name == "failed")) {
			continue
		}
		quoted := `"` + name + `"`
		if bytes.HasPrefix(p, []byte(quoted)) {
			f.tag = key && (name == "type" || name == "status")
			return quoted, false
		}
		if len(p) < len(quoted) && bytes.HasPrefix([]byte(quoted), p) {
			return "", true
		}
	}
	return "", false
}

// Return the raw prefix safe to release and its masked alternative. A possible
// match at a read boundary is the only suffix carried into the next read.
func (f *streamPrivacy) scan(p []byte, final bool) (raw, masked []byte, matched bool) {
	if len(f.tail) > 0 {
		p = append(f.tail, p...)
		f.tail = nil
	}
	var clean bytes.Buffer
	start, i := 0, 0
	for i < len(p) {
		if p[i] == '\n' {
			f.inText = false
			f.fieldAt = 0
			i++
			continue
		}
		const dataField = "data:"
		if f.fieldAt != len(dataField) {
			if f.fieldAt >= 0 && p[i] == dataField[f.fieldAt] {
				f.fieldAt++
			} else {
				f.fieldAt = -1
			}
			i++
			continue
		}
		if f.dataKind == 0 {
			if p[i] <= ' ' {
				i++
				continue
			}
			f.dataKind = p[i]
		}
		jsonData := f.dataKind == '{' || f.dataKind == '[' || f.dataKind == '"'
		if jsonData && p[i] == '"' {
			if !f.inText && len(f.labels) > 0 {
				label, partial := f.label(p[i:])
				if partial && !final {
					break
				}
				if label != "" {
					i += len(label)
					f.prev = '"'
					continue
				}
				f.tag = false
			}
			f.inText = !f.inText
			f.prev = '"'
			i++
			continue
		}
		if jsonData && !f.inText {
			if len(f.labels) > 0 {
				switch p[i] {
				case '{', '[':
					if f.depth < len(f.stack) {
						f.stack[f.depth] = p[i]
					}
					f.depth++
				case '}', ']':
					f.depth = max(0, f.depth-1)
				}
				if p[i] > ' ' {
					f.prev = p[i]
				}
			}
			if (p[i] < '0' || p[i] > '9') && p[i] != '-' {
				i++
				continue
			}
		}
		c, size := p[i], 1
		if f.inText {
			c, size = wireByte(p[i:])
		}
		if size == 0 {
			if !final {
				break
			}
			size = 1
		}
		best, partial := 0, false
		if c < 128 {
			for _, secret := range f.byFirst[c] {
				pos := i + size
				for k := 1; k <= len(secret); k++ {
					if k == len(secret) {
						best = max(best, pos-i)
						break
					}
					if pos == len(p) {
						partial = true
						break
					}
					if p[pos] == '\n' || f.inText && p[pos] == '"' {
						break
					}
					b, n := p[pos], 1
					if f.inText {
						b, n = wireByte(p[pos:])
					}
					if n == 0 {
						partial = true
						break
					}
					if b != secret[k] {
						break
					}
					pos += n
				}
			}
		}
		if partial && !final {
			break
		}
		if best == 0 {
			i += size
			continue
		}
		clean.Write(p[start:i])
		if jsonData && !f.inText {
			if p[i] == '1' {
				clean.WriteByte('2')
			} else {
				clean.WriteByte('1')
			}
		} else {
			clean.WriteByte('*')
		}
		i += best
		start, matched = i, true
	}
	if i < len(p) {
		f.tail = bytes.Clone(p[i:])
	}
	if final {
		f.fieldAt, f.dataKind, f.depth, f.prev, f.tag, f.inText = 0, 0, 0, 0, false, false
	}
	raw = p[:i]
	if !matched {
		return raw, raw, false
	}
	clean.Write(p[start:i])
	return raw, clean.Bytes(), true
}

func errorEvent(name string) bool { return name == "error" || name == "response.failed" }

// An explicit error can carry plain diagnostics, numbers or several data lines.
// The native observer already joins those lines under its bounded evidence budget.
func writeErrorEventData(w io.Writer, o *nativeObserver, newline []byte) error {
	if len(o.frame) == 0 && !o.largeFrame {
		return nil
	}
	data := genericNativeError(o.protocol)
	if !o.largeFrame && len(o.frame) <= maxErrorBody {
		data = protectErrorData(o.frame, o)
	}
	var wire bytes.Buffer
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		wire.WriteString("data: ")
		wire.Write(line)
		wire.Write(newline)
	}
	_, err := wire.WriteTo(w)
	return err
}

func copyErrorEventPart(w io.Writer, o *nativeObserver, part []byte, end bool) error {
	var err error
	if end {
		name := o.eventName
		hasData := len(o.frame) > 0 || o.largeFrame
		newline := part
		if bytes.Equal(o.line, []byte{'\r'}) { // CR and LF arrived in separate reads.
			newline = []byte("\r\n")
		}
		err = writeErrorEventData(w, o, newline)
		if err == nil {
			_, err = w.Write(newline)
		}
		o.feed(part)
		if hasData && errorEvent(name) && !o.failed {
			o.protocolError(nil, name)
		}
		return err
	}
	if part[len(part)-1] == '\n' && !o.largeLine && len(o.line)+len(part) <= maxErrorBody {
		line := append(o.line, part...)
		field, value, _ := bytes.Cut(line, []byte{':'})
		nativeLabel := bytes.Equal(field, []byte("event")) && errorEvent(string(bytes.TrimSpace(value)))
		if !bytes.Equal(field, []byte("data")) && (nativeLabel || !o.containsCredential(string(line))) {
			_, err = w.Write(line)
		}
	}
	o.feed(part)
	return err
}

// Only a frame that actually contains a configured value needs to wait for
// classification. Limit that wait to a small tail, even for huge tool calls.
func copyProtectedStream(w http.ResponseWriter, body io.Reader, o *nativeObserver, httpFailure bool) error {
	f := newStreamPrivacy(o.credentials)
	var original, protected bytes.Buffer
	var masking, captureErrorFrame bool
	controller := http.NewResponseController(w)
	write := func(p []byte, end, failed bool) error {
		raw, clean, match := f.scan(p, end)
		if masking || failed || original.Len()+len(raw) > maxErrorBody && original.Len() > 0 {
			masking = true
			if protected.Len() > 0 {
				if _, err := w.Write(protected.Bytes()); err != nil {
					return err
				}
				original.Reset()
				protected.Reset()
			}
			raw = clean
		} else if match || original.Len() > 0 {
			original.Write(raw)
			protected.Write(clean)
			if !end {
				return nil
			}
			raw = original.Bytes()
			original.Reset()
			protected.Reset()
		}
		if end {
			masking = false
		}
		if len(raw) > 0 {
			_, err := w.Write(raw)
			return err
		}
		return nil
	}
	buf := make([]byte, 32<<10)
	for {
		n, readErr := body.Read(buf)
		for chunk := buf[:n]; len(chunk) > 0; {
			lineEnd := bytes.IndexByte(chunk, '\n')
			part := chunk
			if lineEnd >= 0 {
				part = chunk[:lineEnd+1]
			}
			chunk = chunk[len(part):]
			end := !o.largeLine && (bytes.Equal(part, []byte("\n")) && (len(o.line) == 0 || bytes.Equal(o.line, []byte("\r"))) || bytes.Equal(part, []byte("\r\n")) && len(o.line) == 0)
			var err error
			// When a late event field follows data already forwarded, finish that
			// frame with the streaming filter instead of sending its data twice.
			captureErrorFrame = captureErrorFrame || httpFailure || errorEvent(o.eventName) && len(o.frame) == 0 && !o.largeFrame
			if captureErrorFrame {
				if original.Len() > 0 || len(f.tail) > 0 {
					err = write(nil, true, true)
				}
				if err == nil {
					err = copyErrorEventPart(w, o, part, end)
				}
			} else {
				name := o.eventName
				unclassified := end && o.largeFrame
				o.feed(part)
				if end && errorEvent(name) && !o.failed {
					o.protocolError(nil, name)
				}
				err = write(part, end, o.failed || unclassified)
			}
			if end {
				captureErrorFrame = false
			}
			if err != nil {
				return err
			}
			if o.terminal {
				return controller.Flush()
			}
		}
		if n > 0 {
			if err := controller.Flush(); err != nil {
				return err
			}
		}
		if readErr != nil {
			if httpFailure || captureErrorFrame {
				if len(o.line) > 0 || o.largeLine {
					if err := copyErrorEventPart(w, o, []byte{'\n'}, false); err != nil {
						return err
					}
				}
				if err := writeErrorEventData(w, o, []byte{'\n'}); err != nil {
					return err
				}
			}
			if err := write(nil, true, true); err != nil {
				return err
			}
			if readErr == io.EOF {
				return nil
			}
			return readErr
		}
	}
}
