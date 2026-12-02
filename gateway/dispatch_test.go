package main

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

type failingJournal struct {
	*store
	failCheckpointAt int32
	checkpoints      atomic.Int32
	failFinish       bool
}

func (j *failingJournal) checkpoint(r *record) error {
	if j.checkpoints.Add(1) == j.failCheckpointAt {
		return errors.New("injected checkpoint error")
	}
	return j.store.checkpoint(r)
}

func (j *failingJournal) finish(r *record) error {
	if j.failFinish {
		return errors.New("injected append error")
	}
	return j.store.finish(r)
}

func journalFixture(t *testing.T, journal *failingJournal, upstream http.Handler) *fixture {
	t.Helper()
	db, err := openStore(filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.db.Close() })
	journal.store = db
	if err := db.syncKey(t.Context(), keyState{KeyID: 7, UserID: 3, ProjectID: "p", KeyHash: hashKey(fixtureKey), Version: 1, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := db.syncModel(t.Context(), "relay-chat", modelState{Enabled: true, Version: 1}); err != nil {
		t.Fatal(err)
	}
	u := httptest.NewServer(upstream)
	t.Cleanup(u.Close)
	cfg := config{Timeout: 2 * time.Second, Routes: map[string][]route{"relay-chat": {{Provider: "openai", Model: "test"}}},
		Providers: map[string]provider{"openai": &channel{name: "openai", base: u.URL, key: "test", client: u.Client()}}}
	g := httptest.NewServer(newServer(cfg, journal, unlimitedTestLimiter{}).handler())
	t.Cleanup(g.Close)
	return &fixture{gateway: g, store: db}
}

func TestDispatchJournalFailure(t *testing.T) {
	var calls atomic.Int32
	f := journalFixture(t, &failingJournal{failCheckpointAt: 1}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	code, _ := f.chat(t, fixtureKey, "relay-chat", "ping", false)
	p, err := f.store.page(0, 1)
	if code != 503 || calls.Load() != 0 || err != nil || len(p.Items) != 1 {
		t.Fatalf("HTTP %d, dispatched %d, page %+v, err %v", code, calls.Load(), p, err)
	}
	r := p.Items[0]
	if r.Status != "FAILED" || r.Code != 503 || r.Provider != "" || r.UpstreamModel != "" || len(r.Attempts) != 0 || r.Source != "MISSING" || r.RejectionReason != "" {
		t.Fatalf("record reports a dispatch or unverified reason: %+v", r)
	}
}

func TestFinalJournalFailureAndRecovery(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%v", stream), func(t *testing.T) {
			f := journalFixture(t, &failingJournal{failFinish: true}, mockHandler())
			code, body := f.chat(t, fixtureKey, "relay-chat", "ping", stream)
			wantCode := http.StatusServiceUnavailable
			if stream {
				wantCode = http.StatusOK
			}
			if code != wantCode || !bytes.Contains(body, []byte(journalUnavailable)) || bytes.Contains(body, []byte("[DONE]")) || bytes.Contains(body, []byte("Echo: ping")) != stream {
				t.Fatalf("HTTP %d, response %s", code, body)
			}
			if p, err := f.store.page(0, 5); err != nil || len(p.Items) != 0 {
				t.Fatalf("uncommitted record already exported: %+v %v", p, err)
			}
			snapshot := filepath.Join(t.TempDir(), "snapshot.db")
			if err := f.store.db.View(func(tx *bolt.Tx) error { return tx.CopyFile(snapshot, 0600) }); err != nil {
				t.Fatal(err)
			}
			var requestID string
			for range 2 {
				restarted, err := openStore(snapshot)
				if err != nil {
					t.Fatal(err)
				}
				p, err := restarted.page(0, 10)
				if err != nil || len(p.Items) != 1 {
					t.Fatalf("recovered page %+v, err %v", p, err)
				}
				r := p.Items[0]
				if r.Status != "FAILED" || r.Code != wantCode || r.Error == nil || *r.Error != journalUnavailable || r.Source != "REPORTED" || r.Input == nil || *r.Input != 4 || r.Output == nil || *r.Output != 10 || len(r.Attempts) != 1 || r.Attempts[0].Code != 200 || r.Attempts[0].Ended == nil || r.Cursor != 1 || (requestID != "" && r.RequestID != requestID) {
					t.Fatalf("lost terminal evidence: %+v", r)
				}
				if err := restarted.checkpoint(&r); err == nil {
					t.Fatal("late checkpoint recreated an already-finalized request")
				}
				requestID = r.RequestID
				if err := restarted.db.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestStreamCheckpointFailure(t *testing.T) {
	f := journalFixture(t, &failingJournal{failCheckpointAt: 2}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"model\":\"test\",\"choices\":[{\"delta\":{\"content\":\"first\"}}],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":1}}\n\n")
	}))
	code, body := f.chat(t, fixtureKey, "relay-chat", "metered", true)
	p, err := f.store.page(0, 4)
	if code != 503 || !bytes.Contains(body, []byte(journalUnavailable)) || err != nil || len(p.Items) != 1 {
		t.Fatalf("HTTP %d body %s page %+v, err %v", code, body, p, err)
	}
	r := p.Items[0]
	if r.Status != "FAILED" || r.Source != "PARTIAL" || r.Input == nil || *r.Input != 3 || len(r.Attempts) != 1 || r.Attempts[0].Code != 503 {
		t.Fatalf("incorrect failed checkpoint evidence: %+v", r)
	}
}

func TestUncertainUpstreamFailureNeverFallsBack(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		truncated  bool
	}{
		{"cost without tokens", `{"usage":{"cost":{"total_cost":0.25}}}`, false},
		{"truncated response", `{"usage":`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			f := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if tc.truncated {
					w.Header().Set("Content-Length", "512")
				}
				w.WriteHeader(503)
				fmt.Fprint(w, tc.body)
			}), time.Second, 10)
			f.enable(t)
			code, _ := f.chat(t, fixtureKey, "relay-chat", "unknown upstream charges", false)
			p, err := f.store.page(0, 1)
			if code != 503 || calls.Load() != 1 || err != nil || len(p.Items) != 1 || len(p.Items[0].Attempts) != 1 {
				t.Fatalf("HTTP %d, upstream calls %d, page %+v, err %v", code, calls.Load(), p, err)
			}
			if !tc.truncated && (p.Items[0].Cost == nil || p.Items[0].Cost.String() != "0.25") {
				t.Fatal("lost upstream cost evidence")
			}
		})
	}
}
