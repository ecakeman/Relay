package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type unlimitedTestLimiter struct{}

func (unlimitedTestLimiter) Allow(context.Context, int64) (RateDecision, error) {
	return RateDecision{Allowed: true}, nil
}

func (unlimitedTestLimiter) Ping(context.Context) error { return nil }

func runDocker(t *testing.T, args ...string) string {
	t.Helper()
	ctx, stop := context.WithTimeout(context.Background(), time.Minute)
	defer stop()
	output, err := exec.CommandContext(ctx, "docker", args...).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("docker %s: %v: %s", args[0], err, exit.Stderr)
		}
		t.Fatal(err)
	}
	return strings.TrimSpace(string(output))
}

func newTestRedis(t *testing.T, addr string, limit int) *redisRateLimiter {
	t.Helper()
	limiter := newRedisRateLimiter(addr, limit, 500*time.Millisecond)
	t.Cleanup(func() { limiter.client.Close() })
	return limiter
}

func waitRedis(t *testing.T, l *redisRateLimiter) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; {
		err := l.Ping(t.Context())
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func waitForWindow(t *testing.T, l *redisRateLimiter, minimumLeft time.Duration) {
	t.Helper()
	now, err := l.client.Time(t.Context()).Result()
	if err != nil {
		t.Fatal(err)
	}
	left := now.Truncate(l.window).Add(l.window).Sub(now)
	if left < minimumLeft {
		time.Sleep(left + time.Millisecond)
	}
}

func TestRedisGatewayLimit(t *testing.T) {
	id := runDocker(t, "run", "--detach", "--publish", "127.0.0.1::6379", "redis:8.12.0-trixie", "redis-server", "--save", "", "--appendonly", "no")
	t.Cleanup(func() { runDocker(t, "rm", "--force", "--volumes", id) })
	addr := runDocker(t, "port", id, "6379/tcp")
	const limit = 7
	l1 := newTestRedis(t, addr, limit)
	l2 := newTestRedis(t, addr, limit)
	waitRedis(t, l1)
	t.Run("shared concurrent quota and gateway restart", func(t *testing.T) {
		var upstreamCalls atomic.Int32
		mock := mockHandler()
		upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			upstreamCalls.Add(1)
			mock.ServeHTTP(w, r)
		})
		gateways := []*fixture{setupWithLimiter(t, upstream, 2*time.Second, limit, l1), setupWithLimiter(t, upstream, 2*time.Second, limit, l2)}
		for _, gateway := range gateways {
			gateway.enable(t)
		}
		waitForWindow(t, l1, 8*time.Second)
		const requests = 32
		start := make(chan struct{})
		codes := make(chan int, requests)
		var group sync.WaitGroup
		for i := range requests {
			group.Go(func() {
				<-start
				code, _ := gateways[i%len(gateways)].chat(t, fixtureKey, "relay-chat", "concurrent", false)
				codes <- code
			})
		}
		close(start)
		group.Wait()
		close(codes)
		counts := map[int]int{}
		for code := range codes {
			counts[code]++
		}
		if counts[200] != limit || counts[429] != requests-limit || upstreamCalls.Load() != limit {
			t.Fatalf("statuses %v, upstream calls %d", counts, upstreamCalls.Load())
		}
		var seen int
		for _, gateway := range gateways {
			p, err := gateway.store.page(0, requests)
			if err != nil {
				t.Fatal(err)
			}
			for _, record := range p.Items {
				seen++
				if record.Code == 429 && (record.Status != "FAILED" || len(record.Attempts) != 0 || record.Source != "MISSING") {
					t.Fatalf("incorrect rejection evidence: %+v", record)
				}
			}
		}
		if seen != requests {
			t.Fatalf("journaled %d/%d requests", seen, requests)
		}
		restarted := setupWithLimiter(t, upstream, 2*time.Second, limit, newTestRedis(t, addr, limit))
		restarted.enable(t)
		if code, _ := restarted.chat(t, fixtureKey, "relay-chat", "same quota", false); code != 429 {
			t.Fatalf("fresh gateway status = %d", code)
		}
		if decision, err := l1.Allow(t.Context(), 999); err != nil || !decision.Allowed {
			t.Fatalf("independent key: %+v %v", decision, err)
		}
	})
	t.Run("window expires", func(t *testing.T) {
		l := newTestRedis(t, addr, 1)
		l.window = 500 * time.Millisecond
		waitForWindow(t, l, 350*time.Millisecond)
		if decision, err := l.Allow(t.Context(), 76); err != nil || !decision.Allowed {
			t.Fatalf("first request: %+v %v", decision, err)
		}
		decision, err := l.Allow(t.Context(), 76)
		if err != nil || decision.Allowed || decision.RetryAfter <= 0 || decision.RetryAfter > l.window {
			t.Fatalf("second request: %+v %v", decision, err)
		}
		keys, err := l.client.Keys(t.Context(), "relay:rate:{76}:*").Result()
		if err != nil || len(keys) != 1 {
			t.Fatalf("window keys: %v %v", keys, err)
		}
		time.Sleep(decision.RetryAfter + 10*time.Millisecond)
		if count, err := l.client.Exists(t.Context(), keys[0]).Result(); err != nil || count != 0 {
			t.Fatalf("old counter survived expiry: %d %v", count, err)
		}
		if decision, err := l.Allow(t.Context(), 76); err != nil || !decision.Allowed {
			t.Fatalf("new window: %+v %v", decision, err)
		}
	})
	t.Run("unavailable and recovered", func(t *testing.T) {
		var calls atomic.Int32
		mock := mockHandler()
		g := setupWithLimiter(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			mock.ServeHTTP(w, r)
		}), time.Second, limit, l1)
		g.key.KeyID = 37
		// This fixture uses a separate local journal and an unused shared Redis key ID.
		g.enable(t)
		runDocker(t, "pause", id)
		paused := true
		t.Cleanup(func() {
			if paused {
				runDocker(t, "unpause", id)
			}
		})
		if status, _ := g.request(t, "GET", "/health", "", nil); status != 503 {
			t.Fatalf("health while paused: %d", status)
		}
		if code, _ := g.chat(t, fixtureKey, "relay-chat", "outage", false); code != 503 {
			t.Fatalf("chat while paused: %d", code)
		}
		p, err := g.store.page(0, 1)
		if err != nil || len(p.Items) != 1 || calls.Load() != 0 {
			t.Fatalf("outage calls=%d page=%v error=%v", calls.Load(), p, err)
		}
		r := p.Items[0]
		if r.Status != "FAILED" || r.Code != 503 || r.RejectionReason != "RATE_LIMIT_UNAVAILABLE" || len(r.Attempts) != 0 || r.Provider != "" || r.UpstreamModel != "" || r.Source != "MISSING" || r.Input != nil || r.Output != nil || r.Total != nil || r.Cost != nil {
			t.Fatalf("incorrect Redis outage evidence: %+v", r)
		}
		runDocker(t, "unpause", id)
		paused = false
		waitRedis(t, l1)
		if status, _ := g.request(t, "GET", "/health", "", nil); status != 200 {
			t.Fatalf("health after recovery: %d", status)
		}
		if code, _ := g.chat(t, fixtureKey, "relay-chat", "recovered", false); code != 200 || calls.Load() != 1 {
			t.Fatalf("recovered chat: %d, calls=%d", code, calls.Load())
		}
	})
}

func TestRedisConnectionRefused(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	l := newTestRedis(t, net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 1)
	if decision, err := l.Allow(t.Context(), 1); err == nil || decision.Allowed {
		t.Fatalf("connection refused: %+v %v", decision, err)
	}
}
