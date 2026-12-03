package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
)

func TestResponsePrivacySSEMetadata(t *testing.T) {
	const idValue = "fixture-resume-value"
	const commentValue = "fixture-comment-value"
	const bodyValue = "fixture-diagnostic-value"
	const id = "id: " + idValue + "\r\n"
	const comment = ": " + commentValue + "\r\n"
	const errorEventLine = "event: error\r\n"
	const errorData = "data: {\"error\":\r\ndata: {\"code\":\"bad_input\",\"message\":\"" + bodyValue + "\"}}\r\n"
	const successData = "data: {\"choices\":[\r\ndata: {\"delta\":{\"content\":\"" + bodyValue + "\"}}]}\r\n\r\ndata: [DONE]\r\n\r\n"
	for _, tc := range []struct {
		name, wire string
		failed     bool
	}{
		{"id before named error", id + errorEventLine + errorData + "\r\n", true},
		{"comment before late error", comment + errorData + errorEventLine + "\r\n", true},
		{"metadata before data-only error", id + comment + errorData + "\r\n", true},
		{"multiline JSON before late error", errorData + errorEventLine + "\r\n", true},
		{"successful metadata and multiline JSON", id + comment + successData, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := nativeObserver{protocol: "chat", native: &nativeResult{}, credentials: []string{idValue, commentValue, bodyValue}}
			w := httptest.NewRecorder()
			if err := copyProtectedStream(w, iotest.OneByteReader(strings.NewReader(tc.wire)), &o, false); err != nil {
				t.Fatal(err)
			}
			wire := w.Body.String()
			if o.failed != tc.failed || !o.terminal {
				t.Fatalf("unexpected outcome: failed=%v terminal=%v", o.failed, o.terminal)
			}
			if !tc.failed {
				if wire != tc.wire {
					t.Fatal("successful SSE metadata or payload changed")
				}
				return
			}
			for _, value := range o.credentials {
				if strings.Contains(wire, value) {
					t.Error("error frame retained a credential")
				}
			}
			var lines []string
			for line := range strings.SplitSeq(wire, "\n") {
				if value, ok := strings.CutPrefix(strings.TrimSuffix(line, "\r"), "data:"); ok {
					lines = append(lines, strings.TrimPrefix(value, " "))
				}
			}
			var payload struct{ Error struct{ Code string } }
			if err := json.Unmarshal([]byte(strings.Join(lines, "\n")), &payload); err != nil || payload.Error.Code != "bad_input" {
				t.Fatal("multiline error data lost its native JSON or code", err)
			}
		})
	}
}

func TestLargeSSEFrameWithLateErrorProtectsCredential(t *testing.T) {
	const secret = "fixture-oversized-diagnostic"
	const prefix = `data: {"message":"`
	const suffix = "\"}\nevent: error\n\n"
	wire := prefix + secret + strings.Repeat("a", evidenceLimit) + suffix
	o := nativeObserver{protocol: "chat", native: &nativeResult{}, credentials: []string{secret}}
	w := httptest.NewRecorder()
	if err := copyProtectedStream(w, strings.NewReader(wire), &o, false); err != nil {
		t.Fatal(err)
	}
	got := w.Body.Bytes()
	if !o.failed || !o.terminal || bytes.Contains(got, []byte(secret)) {
		t.Fatal("lost the late error or forwarded its credential beyond the observation window")
	}
	if len(got) != len(wire)-len(secret)+1 || !bytes.HasPrefix(got, []byte(prefix+"*")) || !bytes.HasSuffix(got, []byte(suffix)) {
		t.Fatal("oversized error lost its SSE framing or surrounding data")
	}
}
