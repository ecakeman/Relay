package main

import (
	"bytes"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Match the decoded character but keep its wire width. Zero width asks for
// the next read, including when a UTF-8 sequence or surrogate pair was split.
func wireRune(p []byte, quoted bool) (rune, int) {
	if !quoted || p[0] != '\\' {
		if p[0] < utf8.RuneSelf {
			return rune(p[0]), 1
		}
		if !utf8.FullRune(p) {
			return 0, 0
		}
		return utf8.DecodeRune(p)
	}
	if len(p) == 1 {
		return 0, 0
	}
	switch p[1] {
	case '\\', '"', '/':
		return rune(p[1]), 2
	case 'b':
		return '\b', 2
	case 'f':
		return '\f', 2
	case 'n':
		return '\n', 2
	case 'r':
		return '\r', 2
	case 't':
		return '\t', 2
	case 'u':
		if len(p) < 6 {
			return 0, 0
		}
		n, err := strconv.ParseUint(string(p[2:6]), 16, 16)
		if err != nil {
			return utf8.RuneError, 1
		}
		r := rune(n)
		if !utf16.IsSurrogate(r) {
			return r, 6
		}
		if r <= 0xdbff {
			rest := p[6:]
			if len(rest) < 2 && bytes.HasPrefix([]byte(`\u`), rest) {
				return 0, 0
			}
			if bytes.HasPrefix(rest, []byte(`\u`)) {
				if len(rest) < 6 {
					return 0, 0
				}
				low, err := strconv.ParseUint(string(rest[2:6]), 16, 16)
				if err == nil && low >= 0xdc00 && low <= 0xdfff {
					return utf16.DecodeRune(r, rune(low)), 12
				}
			}
		}
		return utf8.RuneError, 6
	}
	return utf8.RuneError, 2
}

type privacyField uint8

const (
	fieldStart privacyField = iota
	fieldData
	fieldEvent
	fieldText
)

// Keep the four SSE field names and the comment delimiter structural. Other
// fields, including a diagnostic line with no colon, can contain credentials.
func readPrivacyField(line []byte) (privacyField, int, bool) {
	if line[0] == ':' {
		return fieldText, 1, false
	}
	for _, known := range [...]struct {
		name string
		kind privacyField
	}{{"data", fieldData}, {"event", fieldEvent}, {"id", fieldText}, {"retry", fieldText}} {
		n := len(known.name)
		if len(line) <= n && bytes.HasPrefix([]byte(known.name), line) {
			return fieldText, 0, true
		}
		if len(line) > n && bytes.HasPrefix(line, []byte(known.name)) {
			switch line[n] {
			case ':':
				return known.kind, n + 1, false
			case '\r', '\n':
				return fieldText, n, false
			}
		}
	}
	return fieldText, 0, false
}

type streamPrivacy struct {
	byFirst  [utf8.RuneSelf][]string
	nonASCII map[rune][]string
	tail     []byte // unclassified suffix spanning two reads, including partial JSON escapes
	inText   bool
	field    privacyField // Field names are structural. Values and comments may echo credentials.
	dataKind byte         // first data byte determines whether strings use JSON escaping
	labels   []string     // protocol keys/discriminators overlapping a short credential
	stack    [128]byte
	depth    int
	prev     byte
	tag      bool
}

func newStreamPrivacy(secrets []string) *streamPrivacy {
	f := &streamPrivacy{}
	for _, s := range secrets {
		if s == "" {
			continue
		}
		r, _ := utf8.DecodeRuneInString(s)
		if r < utf8.RuneSelf {
			f.byFirst[r] = append(f.byFirst[r], s)
		} else {
			if f.nonASCII == nil {
				f.nonASCII = make(map[rune][]string)
			}
			f.nonASCII[r] = append(f.nonASCII[r], s)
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
func (f *streamPrivacy) label(p []byte) (int, bool) {
	key := f.depth > 0 && f.depth <= len(f.stack) && f.stack[f.depth-1] == '{' && (f.prev == '{' || f.prev == ',')
	for _, name := range f.labels {
		if !(key && nativeErrorField(name)) && !(f.prev == ':' && f.tag && (name == "error" || name == "response.failed" || name == "failed")) {
			continue
		}
		n, partial := wireMatch(p[1:], name, true)
		if partial || n != 0 && n+1 == len(p) {
			return 0, true
		}
		if n != 0 && p[n+1] == '"' {
			f.tag = key && (name == "type" || name == "status")
			return n + 2, false
		}
	}
	return 0, false
}

// Error event names are part of the protocol even if a short credential has
// the same spelling. A longer provider-supplied name still needs inspection.
func nativeEventLabel(p []byte) (int, bool) {
	for _, field := range []string{"error\n", "error\r\n", "response.failed\n", "response.failed\r\n"} {
		if bytes.HasPrefix(p, []byte(field)) {
			return len(field) - 1, false // Leave the LF to reset the current field.
		}
		if bytes.HasPrefix([]byte(field), p) {
			return 0, true
		}
	}
	return 0, false
}

func wireMatch(p []byte, secret string, quoted bool) (size int, partial bool) {
	for _, want := range secret {
		if size == len(p) {
			return 0, true
		}
		if p[size] == '\n' || quoted && p[size] == '"' {
			return 0, false
		}
		r, width := wireRune(p[size:], quoted)
		if width == 0 {
			return 0, true
		}
		if r != want {
			return 0, false
		}
		size += width
	}
	return size, false
}

// Return the two wire representations and the offset of the first difference.
// A possible match at a read boundary is carried into the next read.
func (f *streamPrivacy) scan(p []byte, final bool) (raw, masked []byte, firstMatch int) {
	if len(f.tail) > 0 {
		p = append(f.tail, p...)
		f.tail = nil
	}
	var clean bytes.Buffer
	firstMatch = -1
	start, i := 0, 0
scanning:
	for i < len(p) {
		if p[i] == '\n' {
			f.inText = false
			f.field = fieldStart
			i++
			continue
		}
		switch f.field {
		case fieldStart:
			kind, n, partial := readPrivacyField(p[i:])
			if partial && !final {
				break scanning
			}
			f.field = kind
			i += n
			continue
		case fieldEvent:
			if p[i] == ' ' {
				i++
				continue
			}
			if len(f.labels) != 0 {
				n, partial := nativeEventLabel(p[i:])
				if partial && !final {
					break scanning
				}
				i += n
			}
			f.field = fieldText
			continue
		}
		if f.field == fieldData && f.dataKind == 0 {
			if p[i] <= ' ' {
				i++
				continue
			}
			f.dataKind = p[i]
		}
		jsonData := f.field == fieldData && (f.dataKind == '{' || f.dataKind == '[' || f.dataKind == '"')
		if jsonData && p[i] == '"' {
			if !f.inText && len(f.labels) > 0 {
				label, partial := f.label(p[i:])
				if partial && !final {
					break
				}
				if label != 0 {
					i += label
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
		c, size := wireRune(p[i:], f.inText)
		if size == 0 {
			if !final {
				break
			}
			size = 1
		}
		best, partial := 0, false
		var candidates []string
		if c < utf8.RuneSelf {
			candidates = f.byFirst[c]
		} else {
			candidates = f.nonASCII[c]
		}
		for _, secret := range candidates {
			n, more := wireMatch(p[i:], secret, f.inText)
			best = max(best, n)
			partial = partial || more
		}
		if partial && !final {
			break
		}
		if best == 0 {
			i += size
			continue
		}
		if firstMatch < 0 {
			firstMatch = i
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
		start = i
	}
	if i < len(p) {
		f.tail = bytes.Clone(p[i:])
	}
	if final {
		f.field, f.dataKind, f.depth, f.prev, f.tag, f.inText = fieldStart, 0, 0, 0, false, false
	}
	raw = p[:i]
	if firstMatch < 0 {
		return raw, raw, -1
	}
	clean.Write(p[start:i])
	return raw, clean.Bytes(), firstMatch
}
