package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"sync/atomic"
	"testing"
	"time"
)

func countedProvider(t *testing.T, name string, handler http.Handler) (*channel, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	u := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			calls.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(u.Close)
	return testChannel(t, name, u.URL), &calls
}

func gatewayWithBackup(t *testing.T, first *channel) (*fixture, *atomic.Int32, string) {
	t.Helper()
	alias, backup := "relay-chat", "anthropic"
	if first.name == "anthropic" {
		alias, backup = "relay-messages", "openai"
	}
	second, calls := countedProvider(t, backup, mockHandler())
	f := setupWithProviders(t, map[string]provider{first.name: first, backup: second}, 3*time.Second, 10, unlimitedTestLimiter{})
	f.enable(t)
	return f, calls, alias
}

func onlyFailedAttempt(t *testing.T, f *fixture, provider, status string, code, attemptCode int) record {
	t.Helper()
	page := f.records(t, 0, 5)
	if len(page.Items) != 1 {
		t.Fatalf("expected one logical request: %+v", page)
	}
	r := page.Items[0]
	if r.Status != status || r.Code != code || r.Provider != provider || len(r.Attempts) != 1 {
		t.Fatalf("expected one failed %s attempt, HTTP %d: %+v", provider, code, r)
	}
	a := r.Attempts[0]
	if a.Provider != provider || a.Model != r.UpstreamModel || a.Code != attemptCode || a.Started.IsZero() || a.Ended == nil || a.Error == nil || *a.Error == "" {
		t.Fatalf("incomplete failed attempt: %+v", a)
	}
	return r
}

func TestHTTPResponseStopsDispatch(t *testing.T) {
	for _, tc := range []struct {
		name, provider string
		code           int
		body           string
		stream         bool
		truncated      bool
		wantReported   bool
		wantInput      int64
		wantCost       string
	}{
		{name: "openai unmetered 503", provider: "openai", code: 503, body: `{"error":{"message":"busy"}}`},
		{name: "anthropic unmetered 503", provider: "anthropic", code: 503, body: `{"type":"error","error":{"type":"overloaded_error"}}`, stream: true},
		{name: "request timeout response", provider: "openai", code: 408},
		{name: "rate limited response", provider: "anthropic", code: 429},
		{name: "invalid error JSON", provider: "openai", code: 500, body: `{"usage":`},
		{name: "truncated error body", provider: "openai", code: 503, body: `{"usage":`, truncated: true},
		{name: "usage field cut mid-number", provider: "openai", code: 503, body: `{"error":{},"usage":{"prompt_tokens":9,"cost":0.125,"completion_tokens":12`, truncated: true, wantInput: 9, wantCost: "0.125"},
		{name: "truncated cost is unknown", provider: "anthropic", code: 503, body: `{"usage":{"cost":0.12`, truncated: true},
		{name: "cost without tokens", provider: "openai", code: 503, body: `{"usage":{"cost":{"total_cost":0.25}}}`, wantCost: "0.25"},
		{name: "reported usage", provider: "anthropic", code: 503, body: `{"usage":{"input_tokens":3,"output_tokens":1}}`, wantReported: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, hits := countedProvider(t, tc.provider, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.truncated {
					w.Header().Set("Content-Length", "512")
				}
				w.WriteHeader(tc.code)
				fmt.Fprint(w, tc.body)
			}))
			f, backup, alias := gatewayWithBackup(t, first)
			code, _ := f.chat(t, fixtureKey, alias, "ping", tc.stream)
			if code != tc.code || hits.Load() != 1 || backup.Load() != 0 {
				t.Fatalf("HTTP %d, primary hits %d, backup hits %d", code, hits.Load(), backup.Load())
			}
			r := onlyFailedAttempt(t, f, first.name, "FAILED", tc.code, tc.code)
			for _, u := range []usage{r.usage, r.Attempts[0].usage} {
				if tc.wantReported {
					if u.Source != "REPORTED" || u.Input == nil || *u.Input != 3 || u.Output == nil || *u.Output != 1 || u.Total == nil || *u.Total != 4 {
						t.Fatalf("lost reported usage: %+v", u)
					}
				} else if tc.wantInput != 0 {
					if u.Source != "PARTIAL" || u.Input == nil || *u.Input != tc.wantInput || u.Output != nil || u.Total != nil {
						t.Fatalf("incorrect partially received usage: %+v", u)
					}
				} else if u.Source != "MISSING" || u.Input != nil || u.Output != nil || u.Total != nil {
					t.Fatalf("invented token usage: %+v", u)
				}
				if tc.wantCost != "" {
					if u.Cost == nil || u.Cost.String() != tc.wantCost {
						t.Fatalf("lost upstream cost: %+v", u)
					}
				} else if u.Cost != nil {
					t.Fatalf("invented upstream cost: %s", u.Cost)
				}
			}
		})
	}
}

func TestErrorBodyDeadlineKeepsResponseStatusAndReceivedUsage(t *testing.T) {
	first, hits := countedProvider(t, "openai", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(503)
		fmt.Fprint(w, `{"usage":{"prompt_tokens":3,"completion_tokens":1,"cost":0.125},"error":`)
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
		}
		<-r.Context().Done()
	}))
	second, backup := countedProvider(t, "anthropic", mockHandler())
	f := setupWithProviders(t, map[string]provider{"openai": first, "anthropic": second}, 350*time.Millisecond, 10, unlimitedTestLimiter{})
	f.enable(t)
	code, _ := f.chat(t, fixtureKey, "relay-chat", "ping", false)
	if code != 504 || hits.Load() != 1 || backup.Load() != 0 {
		t.Fatalf("HTTP %d, primary %d, backup %d", code, hits.Load(), backup.Load())
	}
	r := onlyFailedAttempt(t, f, "openai", "TIMEOUT", code, 503)
	if *r.Attempts[0].Error != "upstream returned HTTP 503" {
		t.Fatalf("lost original upstream failure: %+v", r.Attempts[0])
	}
	for _, u := range []usage{r.usage, r.Attempts[0].usage} {
		if u.Source != "REPORTED" || u.Input == nil || *u.Input != 3 || u.Output == nil || *u.Output != 1 || u.Total == nil || *u.Total != 4 || u.Cost == nil || u.Cost.String() != "0.125" {
			t.Fatalf("lost received metering: %+v", u)
		}
	}
}

func TestRedirectStopsDispatch(t *testing.T) {
	var redirected atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected.Add(1) }))
	t.Cleanup(target.Close)
	for _, status := range []int{302, 307} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			first, hits := countedProvider(t, "openai", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL, status)
			}))
			f, backup, alias := gatewayWithBackup(t, first)
			code, _ := f.chat(t, fixtureKey, alias, "ping", false)
			if code != 502 || hits.Load() != 1 || redirected.Load() != 0 || backup.Load() != 0 {
				t.Fatalf("HTTP %d, primary %d, redirect %d, backup %d", code, hits.Load(), redirected.Load(), backup.Load())
			}
			r := onlyFailedAttempt(t, f, first.name, "FAILED", code, status)
			if *r.Attempts[0].Error != fmt.Sprintf("upstream returned HTTP %d", status) {
				t.Fatal(r.Attempts[0])
			}
		})
	}
}

func TestLostResponseAfterUpstreamReadStopsDispatch(t *testing.T) {
	for _, reuse := range []bool{false, true} {
		t.Run(fmt.Sprintf("reused=%t", reuse), func(t *testing.T) {
			addresses := make(chan string, 2)
			first, hits := countedProvider(t, "openai", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				addresses <- r.RemoteAddr
				if r.Method == http.MethodGet {
					w.WriteHeader(204)
					return
				}
				body, err := io.ReadAll(r.Body)
				if err != nil || !bytes.Contains(body, []byte("chargeable prompt")) {
					t.Errorf("primary did not receive the full POST: %q, %v", body, err)
				}
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				conn.Close()
			}))
			var warmAddr string
			if reuse {
				resp, err := first.client.Get(first.base + "/health")
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
				warmAddr = <-addresses
			}
			f, backup, alias := gatewayWithBackup(t, first)
			code, _ := f.chat(t, fixtureKey, alias, "chargeable prompt", false)
			if code != 502 || hits.Load() != 1 || backup.Load() != 0 {
				t.Fatalf("HTTP %d, primary %d, backup %d", code, hits.Load(), backup.Load())
			}
			if addr := <-addresses; reuse && addr != warmAddr {
				t.Fatalf("connections differed: %s, %s", warmAddr, addr)
			}
			onlyFailedAttempt(t, f, first.name, "FAILED", code, code)
		})
	}
}

func TestConnectionFailureCanUseBackup(t *testing.T) {
	for _, phase := range []string{"TCP refused", "DNS", "TLS handshake"} {
		t.Run(phase, func(t *testing.T) {
			var primaryHits atomic.Int32
			handler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { primaryHits.Add(1) })
			var first *channel
			switch phase {
			case "TCP refused":
				u := httptest.NewServer(handler)
				u.Close()
				first = testChannel(t, "openai", u.URL)
			case "DNS":
				first = testChannel(t, "anthropic", "http://no-upstream.invalid.")
				resolver := &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
					return nil, errors.New("fixture DNS offline")
				}}
				first.client.Transport.(*http.Transport).DialContext = (&net.Dialer{Resolver: resolver}).DialContext
			case "TLS handshake":
				u := httptest.NewTLSServer(handler)
				t.Cleanup(u.Close)
				first = testChannel(t, "openai", u.URL)
			}
			f, backup, alias := gatewayWithBackup(t, first)
			code, body := f.chat(t, fixtureKey, alias, "ping", false)
			if code != 200 || !bytes.Contains(body, []byte("Echo: ping")) || primaryHits.Load() != 0 || backup.Load() != 1 {
				t.Fatalf("HTTP %d, primary %d, backup %d: %s", code, primaryHits.Load(), backup.Load(), body)
			}
			page := f.records(t, 0, 4)
			if len(page.Items) != 1 || len(page.Items[0].Attempts) != 2 {
				t.Fatalf("expected two attempts on one request: %+v", page)
			}
			r := page.Items[0]
			a, b := r.Attempts[0], r.Attempts[1]
			if r.Status != "SUCCESS" || r.Provider == first.name || a.Provider != first.name || a.Code != 502 || a.Ended == nil || a.Error == nil || a.Source != "MISSING" || a.Input != nil || a.Output != nil || a.Total != nil || a.Cost != nil || b.Provider != r.Provider || b.Code != 200 || b.Ended == nil || b.Source != "REPORTED" || b.Total == nil || *b.Total != 14 || r.Total == nil || *r.Total != 14 {
				t.Fatalf("incorrect attempt evidence: %+v", r)
			}
		})
	}
}

type testRoundTripper func(*http.Request) (*http.Response, error)

func (f testRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestIncompleteTransportEvidenceStopsDispatch(t *testing.T) {
	dialErr := &net.OpError{Op: "dial", Err: errors.New("fixture dial error")}
	for _, tc := range []struct {
		name  string
		trace func(*httptrace.ClientTrace)
		err   error
	}{
		{"no acquisition trace", func(*httptrace.ClientTrace) {}, dialErr},
		{"unknown failure", func(t *httptrace.ClientTrace) { t.GetConn("fixture") }, errors.New("unknown phase")},
		{"received data", func(t *httptrace.ClientTrace) { t.GetConn("fixture"); t.GotFirstResponseByte() }, dialErr},
		{"request written", func(t *httptrace.ClientTrace) { t.GetConn("fixture"); t.WroteRequest(httptrace.WroteRequestInfo{}) }, dialErr},
		{"new dial after reuse", func(t *httptrace.ClientTrace) {
			t.GetConn("fixture")
			t.GotConn(httptrace.GotConnInfo{Reused: true})
			t.GetConn("fixture")
		}, dialErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := testChannel(t, "openai", "http://fixture.invalid")
			first.client.Transport = testRoundTripper(func(req *http.Request) (*http.Response, error) {
				req.Body.Close()
				if req.GetBody != nil {
					t.Error("billable POST can be replayed by the transport")
				}
				tc.trace(httptrace.ContextClientTrace(req.Context()))
				return nil, tc.err
			})
			f, backup, alias := gatewayWithBackup(t, first)
			code, _ := f.chat(t, fixtureKey, alias, "ping", false)
			if code != 502 || backup.Load() != 0 {
				t.Fatalf("HTTP %d, backup %d", code, backup.Load())
			}
			onlyFailedAttempt(t, f, first.name, "FAILED", code, code)
		})
	}
}
