package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

var testRedisAddr string

// Use a disposable real Redis database so Lua, server time and expiry semantics
// match the deployed service. A supplied address must belong to a test database.
func TestMain(m *testing.M) {
	testRedisAddr = os.Getenv("RELAY_TEST_REDIS_ADDR")
	container := ""
	if testRedisAddr == "" {
		cmd := exec.Command("docker", "run", "-d", "--rm", "-p", "127.0.0.1::6379", env("RELAY_TEST_REDIS_IMAGE", "redis:7.4.2"))
		// A first-time pull reports progress on stderr; stdout contains the ID.
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		if err != nil {
			fmt.Fprintln(os.Stderr, "start test Redis:", string(out), err)
			os.Exit(1)
		}
		container = strings.TrimSpace(string(out))
		out, err = exec.Command("docker", "port", container, "6379/tcp").Output()
		if err != nil {
			_ = exec.Command("docker", "rm", "-f", container).Run()
			os.Exit(1)
		}
		testRedisAddr = strings.TrimSpace(string(out))
	}
	ready := false
	until := time.Now().Add(15 * time.Second)
	for time.Now().Before(until) {
		conn, err := net.DialTimeout("tcp", testRedisAddr, 200*time.Millisecond)
		if err == nil {
			conn.Close()
			ready = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	code := 1
	if ready {
		code = m.Run()
	}
	if container != "" {
		_ = exec.Command("docker", "rm", "-f", container).Run()
	}
	os.Exit(code)
}

func testCoord(t *testing.T) *coordinator {
	t.Helper()
	db := redis.NewClient(&redis.Options{Addr: testRedisAddr, DB: 14})
	t.Cleanup(func() { db.Close() })
	if err := db.FlushDB(t.Context()).Err(); err != nil {
		t.Fatal(err)
	}
	return &coordinator{db: db, ttl: time.Second}
}

func TestAtomicCapacityRenewRelease(t *testing.T) {
	c := testCoord(t)
	v := &catalog{version: 1, accounts: []account{{ID: "a", Limit: 1, Enabled: true}}}
	if err := c.install(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	keys := []string{limitKey, accountLeaseKey("a")}
	var wg sync.WaitGroup
	got := make(chan string, 20)
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id := uuid.NewString()
			n, err := acquireLease.Run(t.Context(), c.db, keys, 1, "a", id, 1000).Int64()
			if err != nil {
				t.Error(err)
			}
			if n == 1 {
				got <- id
			}
		}()
	}
	wg.Wait()
	close(got)
	if len(got) != 1 {
		t.Fatalf("got %d holders", len(got))
	}
	id := <-got
	l := lease{c, keys[1], id}
	ctx, stop := context.WithCancelCause(t.Context())
	done := l.hold(ctx, stop)
	time.Sleep(1200 * time.Millisecond)
	if n, err := acquireLease.Run(t.Context(), c.db, keys, 1, "a", "stranger", 1000).Int64(); err != nil || n != 0 {
		t.Fatalf("long stream lost lease: %d %v", n, err)
	}
	stop(nil)
	<-done
	for range 2 {
		if n, err := l.release(t.Context()); err != nil || n != 0 {
			t.Fatalf("release: %d %v", n, err)
		}
	}
	if _, err := acquireLease.Run(t.Context(), c.db, keys, 1, "a", "old", 100).Result(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(160 * time.Millisecond)
	if n, err := acquireLease.Run(t.Context(), c.db, keys, 1, "a", "new", 1000).Int64(); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	old := lease{c, keys[1], "old"}
	if n, _ := old.release(t.Context()); n != 1 {
		t.Fatal("stale owner released new lease")
	}
	if n, _ := renewLease.Run(t.Context(), c.db, keys[1:], "old", 1000).Int64(); n != 0 {
		t.Fatal("stale renewal")
	}
	v.version = 2
	v.accounts[0].Enabled = false
	if err := c.install(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	if n, _ := acquireLease.Run(t.Context(), c.db, keys, 1, "a", "soon", 1000).Int64(); n != -1 {
		t.Fatal("stale version admitted")
	}
}

func TestConfigurationRecovery(t *testing.T) {
	g, s := testGateway(t, "http://localhost/v1", 2)
	if c := g.view.Load(); c.version != 1 || len(c.routes[[2]string{"model", "chat"}]) != 2 {
		t.Fatal("initial config")
	}
	s.Version = 3
	s.Accounts = s.Accounts[:1]
	if err := applySnapshot(t, g, s); err != nil {
		t.Fatal(err)
	}
	s.Version = 2
	s.Accounts = nil
	if err := applySnapshot(t, g, s); err != nil {
		t.Fatal(err)
	}
	if got := len(g.view.Load().routes[[2]string{"model", "chat"}]); got != 1 {
		t.Fatal(got)
	}
	s.Version = 4
	s.Pools[0].Headers = map[string]string{"AUTHORIZATION": "sensitive"}
	if err := applySnapshot(t, g, s); err != nil {
		t.Fatal(err)
	}
	if g.view.Load().version != 3 {
		t.Fatal("invalid snapshot applied")
	}
	if err := g.apply(t.Context(), []byte("invalid"), 91); err != nil {
		t.Fatal(err)
	}
	g.view.Store(nil)
	if err := g.restore(); err != nil || g.view.Load().version != 3 {
		t.Fatal(err)
	}
	record := requestRecord{envelope: eventHeader("request_finished", "gateway"), RequestID: uuid.NewString(), Started: time.Now().UTC(), MemberID: "m"}
	if err := g.journal.remember(record); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	j, err := openJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = j.remember(record); err != nil {
		t.Fatal(err)
	}
	j.db.Close()
	j, err = openJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer j.db.Close()
	_, msg, err := j.next()
	if err != nil {
		t.Fatal(err)
	}
	var finished requestRecord
	if err = json.Unmarshal(msg.Body, &finished); err != nil || finished.ErrorClass != "gateway_restarted" || finished.Status != "interrupted" {
		t.Fatal(err, finished.Status)
	}
}

func TestMemberReferenceIsolation(t *testing.T) {
	c := testCoord(t)
	if err := c.bindResponse(t.Context(), "one", "rsp", "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.responseScope(t.Context(), "two", "rsp"); !errors.Is(err, errUnknownRef) {
		t.Fatal(err)
	}
	if a, err := c.responseScope(t.Context(), "one", "rsp"); err != nil || a != "a" {
		t.Fatal(a, err)
	}
	if err := c.bindResponse(t.Context(), "one", "rsp", "b"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.responseScope(t.Context(), "one", "rsp"); !errors.Is(err, errUnknownRef) {
		t.Fatal(err)
	}
}

func TestSessionWeightAndRemainingCapacity(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"finish_reason":"stop"}]}`)
	}))
	defer up.Close()
	g, s := testGateway(t, up.URL, 2)
	g.coord.ttl = 2 * time.Minute
	for i := range s.Accounts {
		s.Accounts[i].Limit = 4
	}
	s.Version++
	if err := applySnapshot(t, g, s); err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	view := g.view.Load()
	routes := view.routes[[2]string{"model", "chat"}]
	session := "tool-work"
	call := func() string {
		t.Helper()
		resp := invoke(g.handler(), "/v1/chat/completions", `{"model":"model"}`, map[string]string{"X-Relay-Session-Id": session})
		if resp.Code != 200 {
			t.Fatalf("session HTTP status %d", resp.Code)
		}
		records, _ := fetchEvents(t, g.journal)
		if len(records) != 1 {
			t.Fatalf("got %d request records", len(records))
		}
		return records[0].AccountID
	}
	first := call()
	var initial, other route
	for _, r := range routes {
		if r.account.ID == first {
			initial = r
		} else {
			other = r
		}
	}
	if initial.account.ID == "" || other.account.ID == "" {
		t.Fatal("missing routed account")
	}
	capable := func(mapping) bool { return true }
	// In both scenarios the expected share is 4/(4+1). Each draw exercises the
	// actual Redis occupancy lookup and acquires and releases its selected lease.
	checkShare := func(sessionID, preferred string) {
		t.Helper()
		const samples = 1024
		selected := 0
		for range samples {
			r, l, _, err := g.coord.choose(ctx, view, routes, "member", "model", sessionID, "", capable)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = l.release(ctx); err != nil {
				t.Fatal(err)
			}
			if r.account.ID == preferred {
				selected++
			}
		}
		t.Logf("session=%q account=%s selected %d/%d", sessionID, preferred, selected, samples)
		if selected < 745 || selected > 885 {
			t.Fatalf("expected about 80%% of %d draws, got %d", samples, selected)
		}
	}
	checkShare(session, first)

	var held []lease
	holdInitial := func() {
		t.Helper()
		_, l, _, err := g.coord.choose(ctx, view, []route{initial}, "member", "model", "", "", capable)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, l)
	}
	defer func() {
		for _, l := range held {
			if _, err := l.release(ctx); err != nil {
				t.Error(err)
			}
		}
	}()
	for range 3 {
		holdInitial()
	}
	// Equal configured limits, one free slot on the initial account and four
	// free slots on the other. A stateless call favors the latter.
	checkShare("", other.account.ID)
	holdInitial()
	if got := call(); got != other.account.ID {
		t.Fatalf("full initial account selected: %s", got)
	}
	pinned, err := g.coord.db.Get(ctx, affinityKey("member", "model", session)).Result()
	if err != nil || pinned != first {
		t.Fatalf("fallback changed session affinity: got %q, %v", pinned, err)
	}
}
