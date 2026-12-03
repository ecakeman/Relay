package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestSecretPoolHeadersAndRealUserAgent(t *testing.T) {
	const secret = "opaque-test-tenant"
	var agent string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.UserAgent() != agent || r.Header.Get("X-Tenant-Token") != secret || r.Header.Get("Authorization") != "Bearer fixture-0" {
			t.Error("upstream did not receive the expected headers")
		}
		w.Header().Set("X-Request-Id", secret)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		fmt.Fprintf(w, `{"error":{"type":"%s","code":"%s"}}`, secret, secret)
	}))
	defer up.Close()
	g, s := testGateway(t, up.URL, 1)
	p := &s.Pools[0]
	p.Headers = map[string]string{"X-Tenant-Token": secret}
	if err := p.sealLegacyHeaders(g.aead); err != nil {
		t.Fatal(err)
	}
	s.Version++
	if err := applySnapshot(t, g, s); err != nil {
		t.Fatal(err)
	}
	for _, ua := range []string{"", "Relay client/2.1 (integration)"} {
		agent = ua
		result := invoke(g.handler(), "/v1/responses", `{"model":"model"}`, map[string]string{"User-Agent": ua, "X-Tenant-Token": "client-input"})
		if result.Code != 400 || result.Header().Get("X-Request-Id") != "" {
			t.Fatal("unexpected upstream response headers")
		}
		if strings.Contains(result.Body.String(), secret) || !json.Valid(result.Body.Bytes()) {
			t.Fatal("HTTP error exposed a configured header or lost its native JSON structure")
		}
	}
	records, _ := fetchEvents(t, g.journal)
	for _, r := range records {
		b, _ := json.Marshal(r)
		if bytes.Contains(b, []byte(secret)) {
			t.Fatal("secret in event")
		}
	}
	stored, err := os.ReadFile(g.journal.db.Path())
	if err != nil || bytes.Contains(stored, []byte(secret)) {
		t.Fatal("secret in journal", err)
	}
	for _, name := range []string{"X-Password", "X-ACCESS_KEY", "X-Credential", "Account-Auth", "User-Agent", "X-FORWARDED-FOR"} {
		p.Headers = map[string]string{name: "test"}
		if _, err := s.compile(g.aead); err == nil {
			t.Fatal("accepted public", name)
		}
	}
	p.Headers = map[string]string{"X-Tenant": "fixture"}
	if err := p.sealLegacyHeaders(g.aead); err != nil {
		t.Fatal(err)
	}
	p.Headers = map[string]string{"x-tenant": "other"}
	if _, err := s.compile(g.aead); err == nil {
		t.Fatal("accepted duplicate across fields")
	}
	p.Headers = nil
	p.ID = "other"
	if err := p.openHeaders(g.aead); err == nil {
		t.Fatal("accepted ciphertext for another pool")
	}
	for _, raw := range []string{`{"Foo":"a","foo":"b"}`, `{"Foo":"a","Foo":"b"}`, `{"Authorization":"test"}`, `{"Foo":null}`} {
		if _, err := decodeHeaders([]byte(raw)); err == nil {
			t.Fatal("accepted invalid header set")
		}
	}
}

func TestProtectedNativeErrorBodies(t *testing.T) {
	const token = `fixture/pool"credential`
	const escaped = `\u0066ixture\/pool\"credential`
	errorBody := `{"error":{"type":"invalid_request_error","code":"invalid_header","message":"` + escaped + `","message":"bad input","extension":{"` + escaped + `":"echo","values":["Bearer ` + escaped + `"]}}}`
	success := "{  \"choices\": [{\"message\":{\"content\":\"" + escaped + "\"}}]  }\n"
	for _, tc := range []struct {
		path, mime, body string
		code             int
	}{
		{"chat/completions", "application/json", errorBody, 400},
		{"messages", "text/plain", "provider diagnostic " + token, 403},
		{"responses", "application/json", strings.Repeat("x", maxErrorBody+10) + token, 400},
		{"chat/completions", "application/json", success, 200},
		{"messages", "text/event-stream", "event: error\r\ndata: " + errorBody + "\r\n\r\n", 200},
		{"responses", "text/event-stream", "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"invalid_header\",\"message\":\"" + escaped + "\"}}}\n\n", 200},
		{"chat/completions", "text/event-stream", "data: " + errorBody + "\n\n", 200},
	} {
		t.Run(fmt.Sprintf("%s-%d-%s", tc.path, tc.code, tc.mime), func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.mime)
				w.WriteHeader(tc.code)
				io.WriteString(w, tc.body)
			}))
			defer up.Close()
			g, s := testGateway(t, up.URL, 1)
			s.Pools[0].Headers = map[string]string{"X-Tenant-Token": "Bearer " + token}
			if err := s.Pools[0].sealLegacyHeaders(g.aead); err != nil {
				t.Fatal(err)
			}
			s.Version++
			if err := applySnapshot(t, g, s); err != nil {
				t.Fatal(err)
			}
			result := invoke(g.handler(), "/v1/"+tc.path, `{"model":"model"}`, nil)
			if result.Code != tc.code {
				t.Fatal("changed upstream HTTP status", result.Code)
			}
			wire := result.Body.String()
			if tc.body == success {
				if wire != success {
					t.Fatal("successful body changed")
				}
				return
			}
			if strings.Contains(wire, escaped) || strings.Contains(wire, token) {
				t.Fatal("upstream error exposed configured credential")
			}
			data := wire
			if tc.mime == "text/event-stream" {
				_, data, _ = strings.Cut(wire, "data: ")
				if !strings.HasPrefix(wire, strings.Split(tc.body, "data:")[0]) {
					t.Fatal("SSE event name was lost")
				}
			}
			if !json.Valid([]byte(data)) || strings.Contains(tc.body, "invalid_header") && !strings.Contains(data, "invalid_header") {
				t.Fatal("lost native error structure")
			}
			records, _ := fetchEvents(t, g.journal)
			if len(records) != 1 || records[0].Status != "upstream_error" {
				t.Fatal("missing upstream failure observation")
			}
		})
	}
}

func TestProtectedStreamFlushAndSplitCredential(t *testing.T) {
	const secret = "synthetic-sensitive-pool-value"
	const prefix = ": heartbeat\n\ndata: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"function\":{\"arguments\":\"some input"
	const rest = "\"}}]}}]}\n\n"
	advance := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, prefix)
		w.(http.Flusher).Flush()
		select {
		case <-advance:
		case <-r.Context().Done():
			return
		}
		fmt.Fprint(w, rest+"data: {\"error\":{\"message\":\"synthetic-sensitive-")
		w.(http.Flusher).Flush()
		fmt.Fprint(w, "pool-value\",\"code\":\"bad_header\"}}\n\n")
	}))
	defer up.Close()
	g, s := testGateway(t, up.URL, 1)
	s.Pools[0].Headers = map[string]string{"X-Secret": secret}
	if err := s.Pools[0].sealLegacyHeaders(g.aead); err != nil {
		t.Fatal(err)
	}
	s.Version++
	if err := applySnapshot(t, g, s); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(g.handler())
	defer server.Close()
	client := &http.Client{Timeout: 5 * time.Second}
	req, _ := http.NewRequest(http.MethodPost, server.URL+"/v1/chat/completions", strings.NewReader(`{"model":"model","stream":true}`))
	req.Header.Set("X-Api-Key", "relay-test-key")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	seen := make([]byte, len(prefix))
	if _, err := io.ReadFull(resp.Body, seen); err != nil || string(seen) != prefix {
		t.Fatal("normal bytes were buffered or altered", err)
	}
	close(advance)
	remaining, err := io.ReadAll(resp.Body)
	if err != nil || !bytes.HasPrefix(remaining, []byte(rest)) || bytes.Contains(remaining, []byte(secret)) || !bytes.Contains(remaining, []byte("bad_header")) {
		t.Fatal("invalid stream after the split secret", err)
	}
}

func TestProtectedStreamLargeSuccessfulFrame(t *testing.T) {
	const secret = "opaque-testing-value"
	delta := "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"function\":{\"arguments\":\"" + strings.Repeat("a", evidenceLimit+1) + "\"}}]}}]}\n\ndata: [DONE]\n\n"
	observer := nativeObserver{protocol: "chat", native: &nativeResult{}, credentials: []string{secret}}
	w := httptest.NewRecorder()
	if err := copyProtectedStream(w, strings.NewReader(delta), &observer, false); err != nil || !observer.terminal || w.Body.String() != delta {
		t.Fatal("failed to relay a successful tool delta larger than the evidence budget", err)
	}
}

func TestProtectedShortValuePreservesNativeLabels(t *testing.T) {
	const data = `{"type":"error","error":{"code":"bad_input","message":"error"}}`
	const event = "event: error\r\ndata: "
	o := nativeObserver{protocol: "messages", native: &nativeResult{}, credentials: []string{"error"}}
	w := httptest.NewRecorder()
	if err := copyProtectedStream(w, iotest.OneByteReader(strings.NewReader(event+data+"\r\n\r\n")), &o, false); err != nil || !o.failed {
		t.Fatal("native error observation", err)
	}
	check := func(data []byte) {
		t.Helper()
		obj := jsonObject(data)
		e := object(obj["error"])
		if obj["type"] != "error" || e["code"] != "bad_input" || e["message"] == "error" {
			t.Fatal("native structure or short credential was not handled correctly", obj)
		}
	}
	if !strings.HasPrefix(w.Body.String(), event) {
		t.Fatal("event name or data field changed")
	}
	check(w.Body.Bytes()[len(event):])
	check(protectErrorData([]byte(data), &o))
}

func TestProtectedExplicitSSEErrorData(t *testing.T) {
	const token = "835104"
	for _, tc := range []struct {
		name, wire  string
		httpFailure bool
		want        string
	}{
		{"plain", "event: error\r\nid: public-id\r\ndata: rejected " + token + "\r\n\r\n", false, "Upstream error"},
		{"number", "event: error\ndata: {\"error\":\ndata: {\"code\":\"bad_input\",\"detail\":" + token + "}}\n\n", false, `"detail":null`},
		{"http", "event: diagnostic\ndata: rejected " + token + "\n\n", true, "Upstream error"},
		{"late", "data: rejected " + token + "\nevent: error\n\n", false, "data: rejected *\nevent: error\n\n"},
		{"data-number", "data: {\"error\":{\"code\":\"bad_input\",\"detail\":" + token + "}}\n\n", false, `"detail":1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := nativeObserver{protocol: "messages", native: &nativeResult{}, credentials: []string{token}}
			w := httptest.NewRecorder()
			err := copyProtectedStream(w, iotest.OneByteReader(strings.NewReader(tc.wire)), &o, tc.httpFailure)
			wire := w.Body.String()
			if err != nil || strings.Contains(wire, token) || !strings.Contains(wire, tc.want) {
				t.Fatalf("protected SSE error: %q, %v", wire, err)
			}
			prefix, _, _ := strings.Cut(tc.wire, "data: ")
			if !strings.HasPrefix(wire, prefix) || !tc.httpFailure && !o.failed {
				t.Fatal("lost native event metadata or failure state")
			}
		})
	}
}

func TestPublishedModelsIndependentOfCapacity(t *testing.T) {
	g, s := testGateway(t, "http://unused.invalid", 0)
	s.Models = append(s.Models, model{"other", "unmapped", true}, model{"disabled", "disabled", false})
	s.Version++
	if err := applySnapshot(t, g, s); err != nil {
		t.Fatal(err)
	}
	catalog := func() string {
		r := httptest.NewRequest("GET", "/v1/models", nil)
		r.Header.Set("X-Api-Key", "relay-test-key")
		w := httptest.NewRecorder()
		g.handler().ServeHTTP(w, r)
		return w.Body.String()
	}
	list := catalog()
	if !strings.Contains(list, `"id":"model"`) || strings.Contains(list, "unmapped") || strings.Contains(list, "disabled") {
		t.Fatal(list)
	}
	if w := invoke(g.handler(), "/v1/responses", `{"model":"model"}`, nil); w.Code != 503 {
		t.Fatal(w.Code)
	}
	s.Pools[0].Enabled = false
	s.Version++
	if err := applySnapshot(t, g, s); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(catalog(), `"id":"model"`) {
		t.Fatal("disabled site published a model")
	}
	s.Pools[0].Enabled = true
	for i := range s.Mappings {
		s.Mappings[i].Enabled = false
	}
	s.Version++
	if err := applySnapshot(t, g, s); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(catalog(), `"id":"model"`) {
		t.Fatal("disabled mapping published a model")
	}
}

func TestUpgradeCachedPlaintextAndRetainBindings(t *testing.T) {
	g, s := testGateway(t, "https://site.invalid", 1)
	const secret = "v2-unclassified-tenant-value"
	s.Pools[0].Headers = map[string]string{"X-Project": secret}
	data, _ := json.Marshal(s)
	data = bytes.Replace(data, []byte(`,"secret_headers_enc":""`), nil, 1)
	if err := g.journal.saveConfig(data); err != nil {
		t.Fatal(err)
	}
	if err := g.restore(); err != nil {
		t.Fatal(err)
	}
	r := g.view.Load().routes[[2]string{"model", "responses"}][0]
	if r.pool.secretHeaders["X-Project"] != secret || len(r.pool.Headers) != 0 {
		t.Fatal("value not migrated")
	}
	rawScope, err := json.Marshal([]any{r.account.ID, r.pool.ID, r.pool.BaseURL, map[string]string{"X-Project": secret}, digest(r.secret), r.model.ID, r.mapping.Protocol, r.mapping.Upstream})
	if err != nil || r.scope != digest(string(rawScope)) {
		t.Fatal("migrating the header changed the scope of an existing response binding", err)
	}
	stored, err := os.ReadFile(g.journal.db.Path())
	if err != nil || bytes.Contains(stored, []byte(secret)) {
		t.Fatal("old cache still contains value", err)
	}
	readyFile, err := os.Stat(g.journal.db.Path())
	if err != nil {
		t.Fatal(err)
	}
	if err := g.restore(); err != nil {
		t.Fatal(err)
	}
	again, err := os.Stat(g.journal.db.Path())
	if err != nil || !os.SameFile(readyFile, again) {
		t.Fatal("a migrated cache was copied again", err)
	}
}
