package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	bolt "go.etcd.io/bbolt"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	pb "relay/gateway/generated/gatewayv1"
)

const fixtureKey = "local-user-key-used-only-in-tests"
const fixtureToken = "local-sync-token-used-only-in-tests"

type fixture struct {
	gateway *httptest.Server
	store   *store
	key     keyState
	path    string
	control pb.GatewayControlClient
}

func setup(t *testing.T, upstream http.Handler, timeout time.Duration, rate int) *fixture {
	t.Helper()
	return setupWithLimiter(t, upstream, timeout, rate, unlimitedTestLimiter{})
}

func setupWithLimiter(t *testing.T, upstream http.Handler, timeout time.Duration, rate int, limiter RateLimiter) *fixture {
	t.Helper()
	u := httptest.NewServer(upstream)
	t.Cleanup(u.Close)
	providers := make(map[string]provider)
	for _, name := range []string{"openai", "anthropic"} {
		providers[name] = testChannel(t, name, u.URL)
	}
	return setupWithProviders(t, providers, timeout, rate, limiter)
}

func testChannel(t *testing.T, name, base string) *channel {
	t.Helper()
	client := providerClient(true)
	t.Cleanup(client.CloseIdleConnections)
	return &channel{name: name, base: base, key: "test-provider-key", client: client}
}

func setupWithProviders(t *testing.T, providers map[string]provider, timeout time.Duration, rate int, limiter RateLimiter) *fixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gateway.db")
	db, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.db.Close() })
	open := route{Provider: "openai", Model: "mock-gpt"}
	ant := route{Provider: "anthropic", Model: "mock-claude"}
	cfg := config{Token: fixtureToken, Timeout: timeout, Rate: rate, Routes: map[string][]route{"relay-chat": {open, ant}, "relay-messages": {ant, open}}, Providers: providers}
	srv := httptest.NewServer(newServer(cfg, db, limiter).handler())
	t.Cleanup(srv.Close)
	control, err := newControlServer(db, fixtureToken, "", "")
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = control.Serve(listener) }()
	t.Cleanup(func() { stopControl(control, time.Second) })
	conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return &fixture{srv, db, keyState{17, 23, "personal", hashKey(fixtureKey), true, 1}, path, pb.NewGatewayControlClient(conn)}
}
func (f *fixture) request(t *testing.T, method, path, token string, body any) (int, []byte) {
	t.Helper()
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	req, err := http.NewRequest(method, f.gateway.URL+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := f.gateway.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, b
}
func rpcContext(token string) (context.Context, context.CancelFunc) {
	return context.WithTimeout(metadata.AppendToOutgoingContext(context.Background(), controlTokenHeader, token), 3*time.Second)
}

func (f *fixture) syncKey(t *testing.T, key keyState, want codes.Code) {
	t.Helper()
	ctx, cancel := rpcContext(fixtureToken)
	defer cancel()
	_, err := f.control.ApplyKeyState(ctx, &pb.KeyState{KeyId: key.KeyID, UserId: key.UserID, ProjectId: key.ProjectID, KeyHash: key.KeyHash, Enabled: &key.Enabled, Version: key.Version})
	if status.Code(err) != want {
		t.Fatalf("apply key = %v, want %s", err, want)
	}
}

func (f *fixture) syncModel(t *testing.T, alias string, state modelState, want codes.Code) {
	t.Helper()
	ctx, cancel := rpcContext(fixtureToken)
	defer cancel()
	_, err := f.control.ApplyModelState(ctx, &pb.ModelState{Alias: alias, Enabled: &state.Enabled, Version: state.Version})
	if status.Code(err) != want {
		t.Fatalf("apply model = %v, want %s", err, want)
	}
}
func (f *fixture) enable(t *testing.T) {
	t.Helper()
	f.syncKey(t, f.key, codes.OK)
	for _, m := range []string{"relay-chat", "relay-messages"} {
		f.syncModel(t, m, modelState{true, 1}, codes.OK)
	}
}
func input(model, text string, stream bool) map[string]any {
	return map[string]any{"model": model, "stream": stream, "messages": []any{map[string]any{"role": "user", "content": text}}, "stream_options": map[string]any{"include_usage": true}}
}
func (f *fixture) chat(t *testing.T, key, model, text string, stream bool) (int, []byte) {
	t.Helper()
	return f.request(t, "POST", "/v1/chat/completions", key, input(model, text, stream))
}
func (f *fixture) records(t *testing.T, after int64, limit int) page {
	t.Helper()
	ctx, cancel := rpcContext(fixtureToken)
	defer cancel()
	reply, err := f.control.ReadUsagePage(ctx, &pb.ReadUsagePageRequest{After: after, Limit: int32(limit)})
	if err != nil {
		t.Fatal(err)
	}
	p := page{NextCursor: reply.NextCursor}
	for _, item := range reply.Items {
		var r record
		if err := json.Unmarshal(item.RawPayload, &r); err != nil {
			t.Fatal(err)
		}
		if r.Cursor != item.Cursor || r.RequestID != item.RequestId {
			t.Fatal("journal identity changed")
		}
		p.Items = append(p.Items, r)
	}
	return p
}

func TestSyncAuthAndIsolation(t *testing.T) {
	f := setup(t, mockHandler(), time.Second, 20)
	ctx, cancel := rpcContext("wrong")
	defer cancel()
	if _, err := f.control.ApplyKeyState(ctx, &pb.KeyState{}); status.Code(err) != codes.Unauthenticated {
		t.Fatal(err)
	}
	if code, _ := f.request(t, "GET", "/internal/usage", fixtureToken, nil); code != 404 {
		t.Fatal(code)
	}
	f.syncKey(t, f.key, codes.OK)
	if code, _ := f.chat(t, fixtureKey, "relay-chat", "hi", false); code != 403 {
		t.Fatal(code)
	}
	f.enable(t)
	if code, _ := f.chat(t, fixtureKey, "relay-chat", "hi", false); code != 200 {
		t.Fatal(code)
	}
	disabled := f.key
	disabled.Enabled = false
	disabled.Version = 3
	f.syncKey(t, disabled, codes.OK)
	f.syncKey(t, f.key, codes.OK)
	f.syncKey(t, disabled, codes.OK)
	conflict := disabled
	conflict.Enabled = true
	f.syncKey(t, conflict, codes.FailedPrecondition)
	if code, _ := f.chat(t, fixtureKey, "relay-chat", "hi", false); code != 401 {
		t.Fatal(code)
	}
	rotated := f.key
	rotated.KeyHash = hashKey("rotated-test")
	rotated.Version = 4
	f.syncKey(t, rotated, codes.OK)
	if code, _ := f.chat(t, fixtureKey, "relay-chat", "hi", false); code != 401 {
		t.Fatal(code)
	}
	if code, _ := f.chat(t, "rotated-test", "relay-chat", "hi", false); code != 200 {
		t.Fatal(code)
	}
	f.syncModel(t, "relay-chat", modelState{false, 2}, codes.OK)
	f.syncModel(t, "relay-chat", modelState{true, 1}, codes.OK)
	if code, _ := f.chat(t, "rotated-test", "relay-chat", "hi", false); code != 403 {
		t.Fatal(code)
	}
	raw, err := os.ReadFile(f.path)
	if err != nil || bytes.Contains(raw, []byte(fixtureKey)) {
		t.Fatal("plaintext key persisted", err)
	}
}

func TestProviderProtocolsAndUsage(t *testing.T) {
	f := setup(t, mockHandler(), 5*time.Second, 100)
	f.enable(t)
	var cursor int64
	for _, m := range []string{"relay-chat", "relay-messages"} {
		for _, stream := range []bool{false, true} {
			code, b := f.chat(t, fixtureKey, m, "ping", stream)
			if code != 200 || !bytes.Contains(b, []byte("Echo: ping")) || !bytes.Contains(b, []byte(m)) {
				t.Fatalf("%s stream=%v: %d %s", m, stream, code, b)
			}
			if stream && !bytes.Contains(b, []byte("data: [DONE]")) {
				t.Fatal(string(b))
			}
			p := f.records(t, cursor, 1)
			if len(p.Items) != 1 {
				t.Fatal(p)
			}
			item := p.Items[0]
			cursor = p.NextCursor
			want := "openai"
			if m == "relay-messages" {
				want = "anthropic"
			}
			if item.Source != "REPORTED" || item.Provider != want || item.Status != "SUCCESS" || item.Code != 200 || item.UserID != 23 || item.KeyID != 17 || item.ProjectID != "personal" || item.Model != m || len(item.Attempts) != 1 || item.Input == nil || *item.Input != 4 || item.Output == nil || *item.Output != 10 || item.Total == nil || *item.Total != 14 || uuid.Validate(item.RequestID) != nil {
				t.Fatalf("incorrect record: %+v", item)
			}
		}
	}
	for _, tc := range []struct{ marker, status string }{{"[fixture:missing]", "MISSING"}, {"[fixture:partial]", "PARTIAL"}, {"[fixture:zero]", "REPORTED"}} {
		code, b := f.chat(t, fixtureKey, "relay-chat", tc.marker, true)
		if code != 200 {
			t.Fatal(code, string(b))
		}
		p := f.records(t, cursor, 1)
		item := p.Items[0]
		cursor = p.NextCursor
		if item.Source != tc.status {
			t.Fatalf("%s: %+v", tc.marker, item)
		}
		if tc.status == "MISSING" && (item.Input != nil || item.Output != nil || item.Total != nil) {
			t.Fatal("invented usage")
		}
		if tc.status == "REPORTED" && (item.Input == nil || *item.Input != 0 || item.Output == nil || *item.Output != 0) {
			t.Fatal("explicit zero lost")
		}
	}
	p := f.records(t, cursor, 1)
	if len(p.Items) != 0 || p.NextCursor != cursor {
		t.Fatal(p)
	}
}

func TestMockPrimaryErrorAndInterruptedStream(t *testing.T) {
	f := setup(t, mockHandler(), 2*time.Second, 30)
	f.enable(t)
	code, _ := f.chat(t, fixtureKey, "relay-chat", "[fixture:primary-503]", false)
	if code != 503 {
		t.Fatal(code)
	}
	code, _ = f.chat(t, fixtureKey, "relay-messages", "[fixture:primary-503]", false)
	if code != 200 {
		t.Fatal(code)
	}
	code, b := f.chat(t, fixtureKey, "relay-chat", "[fixture:interrupt]", true)
	if code != 200 || !bytes.Contains(b, []byte("interrupted")) || bytes.Contains(b, []byte("[DONE]")) {
		t.Fatalf("truncated stream %d %s", code, b)
	}
	p := f.records(t, 0, 10)
	if len(p.Items) != 3 {
		t.Fatal(p)
	}
	first, second, third := p.Items[0], p.Items[1], p.Items[2]
	if first.Provider != "openai" || first.Status != "FAILED" || len(first.Attempts) != 1 || first.Attempts[0].Code != 503 || second.Provider != "anthropic" || second.Source != "REPORTED" || len(second.Attempts) != 1 || third.Status != "FAILED" || len(third.Attempts) != 1 {
		t.Fatal(p)
	}
}

func TestTimeoutAndClientCancellation(t *testing.T) {
	cancelled := make(chan bool, 2)
	var secondCalls atomic.Int32
	up := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/messages" {
			secondCalls.Add(1)
		}
		var req chatInput
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"model\":\"model\",\"choices\":[{\"delta\":{\"content\":\"first\"}}]}\n\n")
			_ = http.NewResponseController(w).Flush()
		}
		<-r.Context().Done()
		cancelled <- true
	})
	f := setup(t, up, 300*time.Millisecond, 20)
	f.enable(t)
	code, _ := f.chat(t, fixtureKey, "relay-chat", "slow", false)
	if code != 504 {
		t.Fatal(code)
	}
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("timeout did not cancel upstream")
	}
	b, _ := json.Marshal(input("relay-chat", "bye", true))
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "POST", f.gateway.URL+"/v1/chat/completions", bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+fixtureKey)
	resp, err := f.gateway.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	resp.Body.Close()
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("disconnect did not cancel upstream")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		p := f.records(t, 0, 5)
		if len(p.Items) == 2 {
			if p.Items[0].Status != "TIMEOUT" || len(p.Items[0].Attempts) != 1 || p.Items[1].Status != "CANCELLED" || len(p.Items[1].Attempts) != 1 || secondCalls.Load() != 0 {
				t.Fatal(p)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("disconnect was not journaled")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestCursorAndRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	s, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	const n = 32
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := record{RequestID: uuid.NewString(), Started: time.Now().UTC(), Attempts: []attempt{}, usage: usage{Source: "MISSING"}}
			if e := s.pending(&r); e != nil {
				t.Error(e)
				return
			}
			r.complete("SUCCESS", 200, "")
			if e := s.finish(&r); e != nil {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	orphan := record{RequestID: uuid.NewString(), Model: "relay-chat", Started: time.Now().UTC(), usage: usage{Source: "MISSING"}, Attempts: []attempt{{Provider: "openai", Started: time.Now().UTC()}}}
	if err = s.pending(&orphan); err != nil {
		t.Fatal(err)
	}
	if err = s.db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	seen := map[string]bool{}
	var after int64
	for {
		p, e := s.page(after, 3)
		if e != nil {
			t.Fatal(e)
		}
		if len(p.Items) == 0 {
			break
		}
		for _, r := range p.Items {
			if r.Cursor != after+1 || seen[r.RequestID] {
				t.Fatal("unstable pagination", r)
			}
			after = r.Cursor
			seen[r.RequestID] = true
			if r.RequestID == orphan.RequestID && (r.Status != "FAILED" || r.Source != "MISSING" || r.Attempts[0].Ended == nil) {
				t.Fatal(r)
			}
		}
		if p.NextCursor != after {
			t.Fatal(p)
		}
	}
	if len(seen) != n+1 || !seen[orphan.RequestID] {
		t.Fatal(len(seen))
	}
}

func TestInvalidCursor(t *testing.T) {
	f := setup(t, mockHandler(), time.Second, 1)
	f.enable(t)
	ctx, cancel := rpcContext(fixtureToken)
	defer cancel()
	for _, v := range []int32{-1, 0, 1001} {
		if _, err := f.control.ReadUsagePage(ctx, &pb.ReadUsagePageRequest{Limit: v}); status.Code(err) != codes.InvalidArgument {
			t.Fatal(err)
		}
	}
}

func TestAliasMatchesCatalog(t *testing.T) {
	f := setup(t, mockHandler(), time.Second, 5)
	f.enable(t)
	alias := "chat-v2." + strings.Repeat("a", 92)
	s := newServer(config{Rate: 5, Timeout: time.Second, Token: fixtureToken, Routes: map[string][]route{alias: {{Provider: "openai", Model: "model"}}}}, f.store, unlimitedTestLimiter{})
	u := httptest.NewServer(mockHandler())
	defer u.Close()
	s.cfg.Providers = map[string]provider{"openai": &channel{name: "openai", base: u.URL, key: "test", client: u.Client()}}
	gw := httptest.NewServer(s.handler())
	defer gw.Close()
	f.gateway = gw
	f.syncModel(t, "chat:v2", modelState{true, 1}, codes.InvalidArgument)
	f.syncModel(t, alias+"a", modelState{true, 1}, codes.InvalidArgument)
	f.syncModel(t, alias, modelState{true, 1}, codes.OK)
	if code, body := f.chat(t, fixtureKey, alias, "alias", false); code != 200 {
		t.Fatalf("100-character alias %d: %s", code, body)
	}
}

func TestStreamUsageCheckpointRecovery(t *testing.T) {
	release := make(chan struct{})
	up := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"model\":\"metered\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"first\"}}],\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":3,\"total_tokens\":12}}\n\n")
		_ = http.NewResponseController(w).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	f := setup(t, up, 5*time.Second, 10)
	defer close(release)
	f.enable(t)
	payload, _ := json.Marshal(input("relay-chat", "first", true))
	req, _ := http.NewRequest("POST", f.gateway.URL+"/v1/chat/completions", bytes.NewReader(payload))
	req.Header.Set("Authorization", "Bearer "+fixtureKey)
	resp, err := f.gateway.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	// Copy the committed file while the upstream is parked immediately after the first frame.
	// Opening that copy runs the same recovery transaction as a restarted gateway.
	path := filepath.Join(t.TempDir(), "snapshot.db")
	if err := f.store.db.View(func(tx *bolt.Tx) error { return tx.CopyFile(path, 0600) }); err != nil {
		t.Fatal(err)
	}
	recovered, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.db.Close()
	p, err := recovered.page(0, 10)
	if err != nil || len(p.Items) != 1 {
		t.Fatalf("recovery %+v %v", p, err)
	}
	r := p.Items[0]
	if r.RequestID != resp.Header.Get("X-Request-ID") || r.Source != "PARTIAL" || r.Status != "FAILED" || r.Input == nil || *r.Input != 9 || r.Output == nil || *r.Output != 3 || len(r.Attempts) != 1 || r.Attempts[0].Source != "PARTIAL" || r.Attempts[0].Ended == nil {
		t.Fatalf("lost streamed checkpoint: %+v", r)
	}
}

func TestConflictingUpstreamTotalIsRetained(t *testing.T) {
	input, output, total := int64(9), int64(3), int64(5)
	var u usage
	u.observe(&wireUsage{Prompt: &input, Completion: &output, Total: &total}, "openai")
	if u.Source != "PARTIAL" || u.Total == nil || *u.Total != 5 {
		t.Fatalf("contradictory upstream data was promoted to reported: %+v", u)
	}
}
