package main

import (
	"bytes"
	"context"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/segmentio/kafka-go"
)

func encryptFixture(t *testing.T, aead cipher.AEAD, credential string) string {
	t.Helper()
	nonce := make([]byte, aead.NonceSize())
	if _, e := rand.Read(nonce); e != nil {
		t.Fatal(e)
	}
	return base64.StdEncoding.EncodeToString(aead.Seal(nonce, nonce, []byte(credential), nil))
}
func applySnapshot(t *testing.T, g *gateway, s snapshot) error {
	t.Helper()
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return g.apply(t.Context(), data, s.Version)
}
func testGateway(t *testing.T, upstream string, count int) (*gateway, snapshot) {
	t.Helper()
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	aead, err := newAEAD(base64.StdEncoding.EncodeToString(key))
	if err != nil {
		t.Fatal(err)
	}
	j, err := openJournal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.db.Close() })
	c := testCoord(t)
	g := &gateway{instance: "g", aead: aead, coord: c, journal: j, httpClient: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	s := snapshot{Schema: 1, Version: 1, Kind: "snapshot", EventID: uuid.NewString(), CreatedAt: time.Now(), Members: []member{{"member", true}}, Keys: []apiKey{{"key", "member", digest("relay-test-key"), true}}, Pools: []pool{{ID: "pool", Name: "source", BaseURL: upstream, Headers: map[string]string{"X-Site-Setting": "fixed"}, Enabled: true}}, Models: []model{{"model-id", "model", true}}}
	for i := range count {
		s.Accounts = append(s.Accounts, account{ID: fmt.Sprint(i), PoolID: "pool", OwnerID: "member", SecretEnc: encryptFixture(t, aead, fmt.Sprintf("fixture-%d", i)), Limit: 1, Enabled: true})
	}
	for _, protocol := range []string{"chat", "responses", "messages"} {
		s.Mappings = append(s.Mappings, mapping{ID: protocol, PoolID: "pool", ModelID: "model-id", Protocol: protocol, Upstream: "up-model", Enabled: true, Capabilities: []string{"tools", "stream", "stateful"}})
	}
	if err := applySnapshot(t, g, s); err != nil {
		t.Fatal(err)
	}
	return g, s
}

func invoke(h http.Handler, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "http://relay"+path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer relay-test-key")
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
func fetchEvents(t *testing.T, j *journal) ([]requestRecord, []configAck) {
	t.Helper()
	var reqs []requestRecord
	var acks []configAck
	for {
		seq, msg, err := j.next()
		if err != nil {
			t.Fatal(err)
		}
		if seq == nil {
			break
		}
		var head envelope
		if err = json.Unmarshal(msg.Body, &head); err != nil {
			t.Fatal(err)
		}
		switch head.Kind {
		case "request_finished":
			var rec requestRecord
			if err = json.Unmarshal(msg.Body, &rec); err != nil {
				t.Fatal(err)
			}
			reqs = append(reqs, rec)
		case "config_ack":
			var ack configAck
			json.Unmarshal(msg.Body, &ack)
			acks = append(acks, ack)
		}
		if err = j.sent(seq); err != nil {
			t.Fatal(err)
		}
	}
	return reqs, acks
}

func TestNativeRoutesAndEvidence(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["model"] != "up-model" || r.Header.Get("X-Site-Setting") != "fixed" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Relay-Session-Id") != "" {
			t.Error("invalid outbound request")
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-Id", "native-id")
		switch r.URL.Path {
		case "/v1/chat/completions":
			if r.Header.Get("Authorization") != "Bearer fixture-0" {
				t.Error("credential")
			}
			fmt.Fprint(w, `{"choices":[{"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":4}}`)
		case "/v1/responses":
			fmt.Fprint(w, `{"id":"resp_a","status":"completed","usage":{"input_tokens":10,"output_tokens":4}}`)
		case "/v1/messages", "/v1/messages/count_tokens":
			if r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "fixture-0" || r.Header.Get("Anthropic-Beta") != "fixture-beta" {
				t.Error("native headers")
			}
			if r.URL.Path == "/v1/messages/count_tokens" {
				fmt.Fprint(w, `{"input_tokens":10}`)
			} else {
				fmt.Fprint(w, `{"type":"message","stop_reason":"tool_use","usage":{"input_tokens":10,"output_tokens":4}}`)
			}
		default:
			t.Error("bad endpoint")
		}
	}))
	defer up.Close()
	g, s := testGateway(t, up.URL+"/v1", 1)
	h := g.handler()
	req := httptest.NewRequest("GET", "/v1/models", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
	req.Header.Set("X-Api-Key", "relay-test-key")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if !strings.Contains(w.Body.String(), `"id":"model"`) {
		t.Fatal(w.Body.String())
	}
	for _, path := range []string{"/v1/chat/completions", "/v1/messages", "/v1/messages/count_tokens", "/v1/responses"} {
		w = invoke(h, path, `{"model":"model"}`, map[string]string{"Cookie": "private", "Anthropic-Beta": "fixture-beta", "X-Relay-Session-Id": "first"})
		if w.Code != 200 || w.Header().Get("X-Relay-Request-Id") == "" {
			t.Fatal(path, w.Code, w.Body.String())
		}
	}
	if a, err := g.coord.responseScope(t.Context(), "member", "resp_a"); err != nil || a != g.view.Load().routes[[2]string{"model", "responses"}][0].scope {
		t.Fatal(a, err)
	}
	s.Version++
	s.Mappings[0].Capabilities = nil
	if err := applySnapshot(t, g, s); err != nil {
		t.Fatal(err)
	}
	w = invoke(h, "/v1/chat/completions", `{"model":"model","tools":[{}]}`, nil)
	if w.Code != 503 {
		t.Fatal("incompatible tools accepted")
	}
	records, acks := fetchEvents(t, g.journal)
	if len(acks) != 2 || len(records) != 5 {
		t.Fatal(len(acks), len(records))
	}
	for _, rec := range records[:4] {
		if rec.Status != "succeeded" || rec.OwnerID != "member" || rec.Native.RequestID != "native-id" || rec.Native.Usage == nil {
			t.Fatalf("bad record: %#v", rec)
		}
	}
	if records[4].AccountID != "" || records[4].Status != "rejected" {
		t.Fatal(records[4])
	}
}

func TestNativeFailureNoRetry(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(429)
		fmt.Fprint(w, `{"error":{"type":"rate_limit_error","code":"rate_limited","message":"sensitive input"}}`)
	}))
	defer up.Close()
	g, _ := testGateway(t, up.URL+"/v1", 2)
	w := invoke(g.handler(), "/v1/responses", `{"model":"model"}`, nil)
	if calls.Load() != 1 || w.Code != 429 {
		t.Fatal(calls.Load(), w.Code)
	}
	records, _ := fetchEvents(t, g.journal)
	if len(records) != 1 || records[0].Status != "upstream_error" || records[0].Native.Error["code"] != "rate_limited" {
		t.Fatal(records)
	}
	if _, ok := records[0].Native.Error["message"]; ok {
		t.Fatal("sensitive error body in journal")
	}
	routes := g.view.Load().routes[[2]string{"model", "responses"}]
	for _, r := range routes {
		health, err := g.coord.readHealth(t.Context(), "account", r)
		if err != nil {
			t.Fatal(err)
		}
		if (health.Score == 0) != (r.account.ID == records[0].AccountID) {
			t.Fatal(health, r.account.ID)
		}
	}
}

func TestStreamingOccupancyAndCancellation(t *testing.T) {
	stopped := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, ": ping\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(stopped)
	}))
	defer up.Close()
	g, _ := testGateway(t, up.URL+"/v1", 1)
	server := httptest.NewServer(g.handler())
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", server.URL+"/v1/responses", strings.NewReader(`{"model":"model","stream":true}`))
	req.Header.Set("X-Api-Key", "relay-test-key")
	rsp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer rsp.Body.Close()
	b := make([]byte, 8)
	if _, err = io.ReadFull(rsp.Body, b); err != nil || string(b) != ": ping\n\n" {
		t.Fatal(string(b), err)
	}
	w := invoke(g.handler(), "/v1/responses", `{"model":"model"}`, nil)
	if w.Code != 503 {
		t.Fatal(w.Code)
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream was not cancelled")
	}
	server.Close()
	records, _ := fetchEvents(t, g.journal)
	if len(records) != 2 || records[1].Status != "cancelled" {
		t.Fatal(records)
	}
}

func TestNativeStreamTerminalAndUsage(t *testing.T) {
	streams := []struct {
		protocol, body, reason string
		failed                 bool
	}{
		{"messages", "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":9}}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":4}}\n\ndata: {\"type\":\"message_stop\"}\n\n", "tool_use", false},
		{"responses", "event: response.failed\r\ndata: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_bad\",\"status\":\"failed\",\"error\":{\"code\":\"server_error\"}}}\r\n\r\n", "failed", true},
		{"chat", "data: {\"choices\":[{\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n", "tool_calls", false}}
	for _, s := range streams {
		var n nativeResult
		o := nativeObserver{protocol: s.protocol, native: &n}
		for i := range len(s.body) {
			o.feed([]byte{s.body[i]})
		}
		if !o.terminal || o.failed != s.failed || n.FinishReason != s.reason {
			t.Fatal(s.protocol, o, n)
		}
		if s.protocol == "messages" && (n.Usage["input_tokens"] != int64(9) || n.Usage["output_tokens"] != int64(4)) {
			t.Fatal(n.Usage)
		}
	}
}

type replayWriter struct {
	first     atomic.Bool
	delivered chan kafka.Message
}

func (w *replayWriter) WriteMessages(ctx context.Context, msg ...kafka.Message) error {
	if !w.first.Swap(true) {
		return errors.New("offline")
	}
	select {
	case w.delivered <- msg[0]:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func TestOutboxRetainsEventsOnSendFailure(t *testing.T) {
	j, err := openJournal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer j.db.Close()
	if err = j.emit(eventTopic, "id", map[string]string{"value": "test"}); err != nil {
		t.Fatal(err)
	}
	p := &replayWriter{delivered: make(chan kafka.Message, 1)}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { j.publish(ctx, p); close(done) }()
	select {
	case msg := <-p.delivered:
		if string(msg.Key) != "id" || msg.Topic != eventTopic || !bytes.Contains(msg.Value, []byte("test")) {
			t.Fatal(msg)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("retry timed out")
	}
	cancel()
	<-done
}

func TestConfigurationProtection(t *testing.T) {
	g, s := testGateway(t, "http://local.invalid/v1", 1)
	for _, name := range []string{"Authorization", "x-API-Key", "X-Forwarded-For", "Connection", "Transfer-Encoding", "X-Relay-Session-Id", "bad header"} {
		if safeFixedHeader(name, "value") {
			t.Fatal(name)
		}
	}
	c := g.view.Load()
	k, ok := c.authenticate(http.Header{"Authorization": []string{"Bearer relay-test-key"}})
	if !ok || k.ID != "key" {
		t.Fatal(k)
	}
	if _, ok := c.authenticate(http.Header{"Authorization": []string{"Bearer relay-test-key"}, "X-Api-Key": []string{"different"}}); ok {
		t.Fatal("ambiguous auth")
	}
	s.Accounts[0].SecretEnc = base64.StdEncoding.EncodeToString([]byte("invalid"))
	if _, err := s.compile(g.aead); err == nil {
		t.Fatal("invalid credential accepted")
	}
	data, err := os.ReadFile(g.journal.db.Path())
	if err != nil || slices.ContainsFunc([]string{"fixture-0", "relay-test-key"}, func(s string) bool { return bytes.Contains(data, []byte(s)) }) {
		t.Fatal("credential persisted in plaintext", err)
	}
}

func TestResponseReferenceIsBoundToOriginalUpstream(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"resp_state","status":"completed"}`)
	}))
	defer up.Close()
	g, s := testGateway(t, up.URL+"/v1", 1)
	h := g.handler()
	first := invoke(h, "/v1/responses", `{"model":"model"}`, nil)
	if first.Code != 200 {
		t.Fatal(first.Code)
	}
	resume := `{"model":"model","previous_response_id":"resp_state"}`
	if got := invoke(h, "/v1/responses", resume, nil); got.Code != 200 {
		t.Fatal(got.Code)
	}
	for _, change := range []string{"base_url", "headers", "credential", "upstream_model"} {
		current := s
		current.Pools = slices.Clone(s.Pools)
		current.Accounts = slices.Clone(s.Accounts)
		current.Mappings = slices.Clone(s.Mappings)
		current.Version = g.view.Load().version + 1
		switch change {
		case "base_url":
			current.Pools[0].BaseURL = up.URL + "/another-app/v1"
		case "headers":
			current.Pools[0].Headers = map[string]string{"X-Application": "other-app"}
		case "credential":
			current.Accounts[0].SecretEnc = encryptFixture(t, g.aead, "rotated-credential")
		case "upstream_model":
			current.Mappings[1].Upstream = "new-upstream-model"
		}
		if err := applySnapshot(t, g, current); err != nil {
			t.Fatal(err)
		}
		if got := invoke(h, "/v1/responses", resume, nil); got.Code != 503 || calls.Load() != 2 {
			t.Fatal(change, got.Code, calls.Load())
		}
	}
}

func TestNativeDiagnosticsRedactSecrets(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-Id", "fixture-0")
		w.WriteHeader(400)
		fmt.Fprint(w, `{"type":"error","error":{"type":"invalid_request_error","code":"fixture-0","param":"model","status":400,"message":"private conversation and credential"}}`)
	}))
	defer up.Close()
	g, _ := testGateway(t, up.URL+"/v1", 1)
	w := invoke(g.handler(), "/v1/responses", `{"model":"model"}`, nil)
	if !strings.Contains(w.Body.String(), "private conversation") {
		t.Fatal("native error changed on wire")
	}
	records, _ := fetchEvents(t, g.journal)
	n := records[0].Native
	if n.RequestID != "" || n.Error["param"] != "model" || n.Error["event_type"] != "error" || n.Error["type"] != "invalid_request_error" || n.Error["status"] != float64(400) {
		t.Fatal(n)
	}
	data, err := json.Marshal(n)
	if err != nil || bytes.Contains(data, []byte("fixture-0")) || bytes.Contains(data, []byte("private conversation")) {
		t.Fatal(string(data))
	}
	o := nativeObserver{}
	for _, s := range []string{"Bearer-test", "sk-live-example", "rk_credential", "eyJhbGc.abc.xyz", "relay-test-key"} {
		if o.token(s) != "" {
			t.Fatal(s)
		}
	}
}

func TestConfigurationAndRuntimeEventSizeBoundaries(t *testing.T) {
	g, s := testGateway(t, "http://localhost/v1", 1)
	for _, bad := range []string{"User-Agent", "X-Relay-Local", "X-Forwarded-Host", "Proxy-Authenticate", "Idempotency-Key", "x-idempotency-key"} {
		if safeFixedHeader(bad, "static") {
			t.Fatal(bad)
		}
	}
	for _, bad := range []string{"tab\t", "北京市", strings.Repeat("x", 2049)} {
		if safeFixedHeader("X-Site", bad) {
			t.Fatal("invalid header value")
		}
	}
	s.Pools[0].Headers = map[string]string{"X-Site": "a", "x-site": "b"}
	if _, err := s.compile(g.aead); err == nil {
		t.Fatal("case-insensitive duplicate pool header accepted")
	}
	raw := []byte(`{"version":2,"padding":"` + strings.Repeat("a", 901<<10) + `"}`)
	if err := g.apply(t.Context(), raw, 20); err != nil {
		t.Fatal(err)
	}
	_, acks := fetchEvents(t, g.journal)
	if len(acks) != 2 || acks[1].Status != "rejected" || acks[1].Version != 2 || g.view.Load().version != 1 {
		t.Fatalf("bad oversized snapshot handling: %+v", acks)
	}
	var state nativeResult
	o := nativeObserver{native: &state}
	for frame := range 100 {
		extensions := map[string]any{}
		for i := range 60 {
			extensions[fmt.Sprintf("detail_%02d_%080d", i, i)] = json.Number("13")
		}
		o.usage(map[string]any{fmt.Sprintf("frame_%d", frame): extensions})
		if frame == 0 {
			o.usage(map[string]any{"input_tokens": json.Number("17")})
		}
	}
	o.usage(map[string]any{"output_tokens": json.Number("23")})
	record, err := json.Marshal(state)
	if err != nil || len(record) > maxNativeUsageBytes+100 || state.Usage["input_tokens"] != int64(17) || state.Usage["output_tokens"] != int64(23) {
		t.Fatalf("event size %d input %v output %v err %v", len(record), state.Usage["input_tokens"], state.Usage["output_tokens"], err)
	}
	state.Usage = nil
	o.usage(map[string]any{"input_tokens": json.Number("3")})
	for i := range 63 {
		o.usage(map[string]any{fmt.Sprintf("counter_%d", i): json.Number("1")})
	}
	o.usage(map[string]any{"output_tokens": json.Number("5")})
	if len(state.Usage) > 64 || state.Usage["input_tokens"] != int64(3) || state.Usage["output_tokens"] != int64(5) {
		t.Fatal("standard counts lost in flat cross-frame usage", state.Usage)
	}
}
