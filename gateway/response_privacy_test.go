package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
)

type privacyUpstream func(*http.Request) (*http.Response, error)

func (send privacyUpstream) Do(r *http.Request) (*http.Response, error) { return send(r) }

func TestHTTPErrorContentType(t *testing.T) {
	const account = "fixture-0"
	const generic = `{"error":{"type":"upstream_error","message":"Upstream error"}}`
	const safeText = "temporarily unavailable\n"
	const plain = "text/plain; charset=utf-8"
	const problem = "application/problem+json"
	const sse = "text/event-stream; charset=utf-8"
	for _, tc := range []struct {
		name, upstreamType, body, wantType, wantBody string
		readErr                                      bool
	}{
		{"HTML echoes account key", "text/html", "<p>" + account + "</p>", "application/json", generic, false},
		{"oversized plain text", "text/plain", strings.Repeat("x", maxErrorBody+1), "application/json", generic, false},
		{"unreadable plain text", plain, "partial", "application/json", generic, true},
		{"safe plain text", plain, safeText, plain, safeText, false},
		{"upstream body equals fallback", plain, generic, plain, generic, false},
		{"redacted provider JSON", problem, `{"error":{"message":"` + account + `"}}`, problem, `{"error":{"message":""}}`, false},
		{"SSE generic error", sse, "event: error\ndata: " + account + "\n\n", sse, "event: error\ndata: " + generic + "\n\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, _ := testGateway(t, "http://mock.invalid", 1)
			g.httpClient = privacyUpstream(func(*http.Request) (*http.Response, error) {
				var body io.Reader = strings.NewReader(tc.body)
				if tc.readErr {
					body = io.MultiReader(body, iotest.ErrReader(io.ErrUnexpectedEOF))
				}
				return &http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{"Content-Type": {tc.upstreamType}}, Body: io.NopCloser(body)}, nil
			})
			w := invoke(g.handler(), "/v1/chat/completions", `{"model":"model"}`, nil)
			resp := w.Result()
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusInternalServerError {
				t.Errorf("status = %d, want 500", resp.StatusCode)
			}
			if got := resp.Header.Get("Content-Type"); got != tc.wantType {
				t.Errorf("Content-Type = %q, want %q", got, tc.wantType)
			}
			if w.Body.String() != tc.wantBody {
				t.Error("unexpected response body")
			}
		})
	}
}

func TestResponsePrivacyAtGateway(t *testing.T) {
	const account = "fixture-0"
	const caller = "relay-test-key"
	const basic = "fixture-basic-payload"
	const unicodeAccount = "\u79df\u6237-\U0001f511"
	const diagnostic = "upstream-detail"
	errorJSON := func(value string) string {
		return `{"error":{"code":"bad_input","message":"` + diagnostic + ` ` + value + `"}}`
	}
	successJSON := "{ \"choices\": [{\"message\":{\"content\":\"" + caller + " " + account + "\"}}] }\n"
	successStream := "data: {\"choices\":[{\"delta\":{\"content\":\"" + caller + "\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"function\":{\"arguments\":\"" + account + strings.Repeat("a", maxErrorBody+1024) + "\"}}]}}]}\n\ndata: [DONE]\n\n"
	for _, tc := range []struct {
		name, path, body, secret  string
		poolValue, accountKey     string
		status                    int
		stream, oneByte, readErr  bool
		xAPIKey, success, generic bool
	}{
		{name: "HTTP 400 account", path: "responses", status: 400, body: errorJSON(account), secret: account},
		{name: "HTTP 401 bearer", path: "responses", status: 401, body: errorJSON(caller), secret: caller},
		{name: "HTTP 500 X-Api-Key", path: "messages", status: 500, body: errorJSON(caller), secret: caller, xAPIKey: true},
		{name: "Basic header payload", path: "messages", status: 400, body: errorJSON(basic), secret: basic, poolValue: "Basic " + basic},
		{name: "trimmed Pool header", path: "responses", status: 400, body: errorJSON("fixture-pool-padding"), secret: "fixture-pool-padding", poolValue: "  fixture-pool-padding  "},
		{name: "error event in single byte reads", path: "messages", status: 200, stream: true, oneByte: true,
			body: "event: error\r\ndata: " + errorJSON(account) + "\r\n\r\n", secret: account},
		{name: "response.failed event", path: "responses", status: 200, stream: true, oneByte: true,
			body: "event: response.failed\ndata: {\"response\":{\"status\":\"failed\",\"error\":{\"message\":\"" + caller + "\"}}}\n\n", secret: caller},
		{name: "native data-only error", path: "chat/completions", status: 200, stream: true, oneByte: true,
			body: "data: " + errorJSON(account) + "\n\n", secret: account},
		{name: "split UTF-8 credential", path: "chat/completions", status: 200, stream: true, oneByte: true,
			body: "data: " + errorJSON(unicodeAccount) + "\n\n", secret: unicodeAccount, accountKey: unicodeAccount},
		{name: "split Unicode escapes and surrogate pair", path: "chat/completions", status: 200, stream: true, oneByte: true,
			body: "data: " + errorJSON(`\u79df\u6237-\ud83d\udd11`) + "\n\n", secret: unicodeAccount, accountKey: unicodeAccount},
		{name: "exact successful JSON", path: "chat/completions", status: 200, body: successJSON, success: true},
		{name: "exact successful SSE text and large tool argument", path: "chat/completions", status: 200, stream: true, body: successStream, success: true},
		{name: "oversized HTTP error", path: "responses", status: 500, body: errorJSON(account + strings.Repeat("x", maxErrorBody)), secret: account, generic: true},
		{name: "unreadable HTTP error", path: "responses", status: 500, body: diagnostic + " " + account[:5], secret: account, readErr: true, generic: true},
		{name: "malformed JSON error at EOF", path: "responses", status: 500, body: `{"error":{"message":"` + diagnostic + " " + account[:5], secret: account, generic: true},
		{name: "oversized SSE error", path: "responses", status: 200, stream: true,
			body: "event: response.failed\ndata: " + errorJSON(account+strings.Repeat("x", maxErrorBody)) + "\n\n", secret: account, generic: true},
		{name: "Responses error fallback", path: "responses", status: 200, stream: true,
			body: "event: error\ndata: " + errorJSON(account+strings.Repeat("x", maxErrorBody)) + "\n\n", secret: account, generic: true},
		{name: "truncated named SSE diagnostic", path: "messages", status: 200, stream: true, oneByte: true,
			body: "event: error\ndata: " + diagnostic + " " + account[:5], secret: account, readErr: true, generic: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, s := testGateway(t, "http://mock.invalid", 1)
			if tc.poolValue != "" {
				s.Pools[0].Headers = map[string]string{"X-Tenant-Token": tc.poolValue}
				if err := s.Pools[0].sealLegacyHeaders(g.aead); err != nil {
					t.Fatal(err)
				}
			}
			if tc.accountKey != "" {
				s.Accounts[0].SecretEnc = encryptFixture(t, g.aead, tc.accountKey)
			}
			if tc.poolValue != "" || tc.accountKey != "" {
				s.Version++
				if err := applySnapshot(t, g, s); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			g.httpClient = privacyUpstream(func(*http.Request) (*http.Response, error) {
				calls++
				var body io.Reader = strings.NewReader(tc.body)
				if tc.oneByte {
					body = iotest.OneByteReader(body)
				}
				if tc.readErr {
					body = io.MultiReader(body, iotest.ErrReader(io.ErrUnexpectedEOF))
				}
				mime := "application/json"
				if tc.stream {
					mime = "text/event-stream"
				}
				return &http.Response{StatusCode: tc.status, Header: http.Header{"Content-Type": {mime}}, Body: io.NopCloser(body)}, nil
			})
			var headers map[string]string
			if tc.xAPIKey {
				headers = map[string]string{"Authorization": "", "X-Api-Key": caller}
			}
			w := invoke(g.handler(), "/v1/"+tc.path, `{"model":"model"}`, headers)
			records, _ := fetchEvents(t, g.journal)
			if w.Code != tc.status || calls != 1 || len(records) != 1 || records[0].Native.HTTPStatus != tc.status {
				t.Fatal("upstream status, single dispatch or request record changed")
			}
			wire := w.Body.String()
			if tc.success {
				if wire != tc.body || records[0].Status != "succeeded" {
					t.Fatal("successful response bytes or outcome changed")
				}
				return
			}
			if strings.Contains(wire, tc.secret) {
				t.Fatal("upstream credential visible in error")
			}
			data := wire
			if tc.stream {
				_, data, _ = strings.Cut(wire, "data: ")
				if !strings.HasSuffix(wire, "\n\n") && !strings.HasSuffix(wire, "\r\n\r\n") {
					t.Fatal("error event lacks a dispatching blank line")
				}
			}
			var payload map[string]any
			if json.Unmarshal([]byte(data), &payload) != nil || tc.generic && (strings.Contains(data, diagnostic) || !strings.Contains(data, "Upstream error")) {
				t.Fatal("unsafe or invalid native error body")
			}
			decoded, _ := json.Marshal(payload)
			if strings.Contains(string(decoded), tc.secret) {
				t.Fatal("upstream credential visible after JSON decoding")
			}
			if tc.generic && strings.HasPrefix(tc.body, "event: response.failed") && (payload["type"] != "response.failed" || object(payload["response"])["status"] != "failed") {
				t.Fatal("missing native Responses failure envelope")
			}
			if tc.generic && tc.path == "responses" && strings.HasPrefix(tc.body, "event: error") && (payload["type"] != "error" || payload["message"] != "Upstream error") {
				t.Fatal("missing native Responses error event")
			}
			if !tc.readErr && records[0].Status != "upstream_error" {
				t.Fatal("lost upstream failure observation")
			}
		})
	}
}

func TestResponsePrivacyLateErrorAtEOF(t *testing.T) {
	const secret = "fixture-partial-frame"
	const data = `{"error":{"code":"bad_input","message":"` + secret + `"}}`
	for _, ending := range []string{"\n", "\r\n"} {
		wire := "X-" + secret + ": extension" + ending + secret + ending + "data: " + data + ending + "event: error" + ending
		o := nativeObserver{protocol: "chat", native: &nativeResult{}, credentials: []string{secret}}
		w := httptest.NewRecorder()
		if err := copyProtectedStream(w, iotest.OneByteReader(strings.NewReader(wire)), &o, false); err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.ReplaceAll(w.Body.String(), "\r\n", "\n"), "\n")
		if len(lines) != 6 || lines[3] != "event: error" || lines[4] != "" || lines[5] != "" || !strings.HasPrefix(lines[2], "data: ") {
			t.Fatal("missing a single complete SSE error event at EOF")
		}
		obj := jsonObject([]byte(strings.TrimPrefix(lines[2], "data: ")))
		if object(obj["error"])["code"] != "bad_input" || strings.Contains(w.Body.String(), secret) {
			t.Fatal("late event corrupted its native payload or retained a credential")
		}
		if o.failed || o.terminal {
			t.Fatal("missing upstream dispatch was recorded as a complete upstream event")
		}
	}
}
