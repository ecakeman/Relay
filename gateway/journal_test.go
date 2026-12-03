package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	bolt "go.etcd.io/bbolt"
)

func TestJournalKeeps513SamePoolRequestsInflight(t *testing.T) {
	t.Setenv("JOURNAL_MAX_EVENTS", "10000")
	t.Setenv("JOURNAL_MAX_BYTES", "268435456")
	t.Setenv("JOURNAL_MIN_FREE_BYTES", "0")
	j, err := openJournal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer j.db.Close()

	const concurrent = 513
	pool, account := uuid.NewString(), uuid.NewString()
	requests := make([]requestRecord, concurrent)
	for i := range requests {
		requests[i] = requestRecord{
			envelope:  eventHeader("request_finished", "test"),
			RequestID: uuid.NewString(),
			PoolID:    pool,
			AccountID: account,
			Started:   time.Now().UTC(),
		}
		if err := j.remember(requests[i]); err != nil {
			t.Fatalf("reserve request %d of %d: %v", i+1, concurrent, err)
		}
	}
	if s := j.status(); s.Inflight != concurrent || s.Reserved != concurrent*terminalReservation(nil) || s.State != "normal" {
		t.Fatalf("reservations at peak: %+v", s)
	}
	for _, r := range requests {
		r.complete("succeeded", "", 200)
		if err := j.finish(r); err != nil {
			t.Fatal(err)
		}
	}
	if s := j.status(); s.Pending != concurrent || s.Inflight != 0 || s.Reserved != 0 {
		t.Fatalf("terminal records: %+v", s)
	}
}

func TestJournalSampleLimitLeavesTwoSlotsPerAdmissibleRequest(t *testing.T) {
	minimumBytes := terminalReservation(nil)
	for _, limits := range []journalLimits{
		{events: 3, bytes: 10 * minimumBytes},
		{events: 10, bytes: 3 * minimumBytes},
	} {
		j := journal{limits: limits}
		q := queueCounts{Samples: sampleBacklogSlots, Inflight: 2, Reserved: 2 * minimumBytes}
		if limits.sampleLimit() != sampleBacklogSlots+6 || !j.room(q, minimumBytes) {
			t.Fatalf("third request cannot reserve two resource slots: %+v", limits)
		}
		q.Samples++
		if j.room(q, minimumBytes) {
			t.Fatalf("only one resource slot available for third request: %+v", limits)
		}
	}
}

func TestJournalAdmissionReservesInflightTerminal(t *testing.T) {
	t.Setenv("JOURNAL_MAX_EVENTS", "2")
	t.Setenv("JOURNAL_MAX_BYTES", "1048576")
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(entered)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"status":"completed","usage":{"input_tokens":13}}`)
	}))
	defer up.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	g, s := testGateway(t, up.URL, 1)
	s.Version++
	s.Accounts[0].Limit = 2
	if err := applySnapshot(t, g, s); err != nil {
		t.Fatal(err)
	}
	h := g.handler()
	invokeModel := func() *httptest.ResponseRecorder { return invoke(h, "/v1/responses", `{"model":"model"}`, nil) }
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- invokeModel() }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream was not dispatched")
	}
	second := invokeModel()
	if second.Code != 200 {
		t.Fatal(second.Code)
	}
	stats := g.journal.status()
	if stats.State != "throttled" || stats.Inflight != 1 || stats.Reserved < terminalHeadroom || stats.DBBytes <= 0 || stats.DiskFree <= 0 || stats.Oldest == nil {
		t.Fatal(stats)
	}
	if rejected := invokeModel(); rejected.Code != 503 || !bytes.Contains(rejected.Body.Bytes(), []byte("journal_full")) || calls.Load() != 2 {
		t.Fatal("over-capacity request reached upstream", rejected.Code, calls.Load())
	}
	ready := httptest.NewRecorder()
	h.ServeHTTP(ready, httptest.NewRequest("GET", "/readyz", nil))
	if ready.Code != 503 || !bytes.Contains(ready.Body.Bytes(), []byte(`"journal"`)) {
		t.Fatal(ready.Code)
	}
	close(release)
	var first *httptest.ResponseRecorder
	select {
	case first = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("reserved request did not finish")
	}
	if first.Code != 200 {
		t.Fatal(first.Code)
	}
	records, _ := fetchEvents(t, g.journal)
	if len(records) != 2 || records[0].RequestID != second.Header().Get("X-Relay-Request-Id") || records[1].RequestID != first.Header().Get("X-Relay-Request-Id") || records[1].Native.Usage["input_tokens"] != float64(13) {
		t.Fatal("lost or reordered accepted requests", records)
	}
	stats = g.journal.status()
	if stats.State != "normal" || stats.Pending != 0 || stats.Inflight != 0 || stats.LastPublished == nil || stats.Oldest != nil {
		t.Fatal(stats)
	}
	// Read the real filesystem's free-space metric, then require more than it
	// can provide. No disk filling or access to another instance is necessary.
	g.journal.limits.free = stats.DiskFree + 1<<20
	if refused := invokeModel(); refused.Code != 503 || calls.Load() != 2 || g.journal.status().State != "throttled" {
		t.Fatal("disk floor ignored", refused.Code)
	}
}

func TestJournalTerminalFailureRollsBackAndRetriesIdentically(t *testing.T) {
	j, err := openJournal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer j.db.Close()
	r := requestRecord{envelope: eventHeader("request_finished", "test"), RequestID: uuid.NewString(), Started: time.Now().UTC()}
	if err = j.remember(r); err != nil {
		t.Fatal(err)
	}
	r.complete("succeeded", "", 200)
	var fail atomic.Bool
	fail.Store(true)
	j.terminalUpdate = func(write func(*bolt.Tx) error) error {
		return j.db.Update(func(tx *bolt.Tx) error {
			if err := write(tx); err != nil {
				return err
			}
			if fail.Load() {
				return errors.New("injected commit failure")
			}
			return nil
		})
	}
	if j.finish(r) == nil {
		t.Fatal("expected local write failure")
	}
	s := j.status()
	if s.Inflight != 1 || s.Pending != 0 || s.WriteFailures != 3 || s.RetryPending != 1 || s.State != "throttled" {
		t.Fatal(s)
	}
	if err = j.remember(requestRecord{RequestID: "another"}); !errors.Is(err, errJournalFull) {
		t.Fatal(err)
	}
	fail.Store(false)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); j.retryTerminals(ctx) }()
	defer func() { cancel(); <-done }()
	until := time.Now().Add(4 * time.Second)
	for time.Now().Before(until) && j.status().RetryPending != 0 {
		time.Sleep(15 * time.Millisecond)
	}
	if s = j.status(); s.State != "normal" || s.RetryPending != 0 || s.Inflight != 0 || s.Pending != 1 {
		t.Fatal(s)
	}
	if err = j.finish(r); err != nil {
		t.Fatal(err)
	}
	records, _ := fetchEvents(t, j)
	if len(records) != 1 || records[0].EventID != r.EventID || records[0].Status != "succeeded" {
		t.Fatal(records)
	}
}

func TestHeartbeatsCoalesceAndUseProcessBoot(t *testing.T) {
	g, _ := testGateway(t, "http://localhost/v1", 1)
	_, acks := fetchEvents(t, g.journal)
	if len(acks) != 1 || acks[0].BootID != g.journal.boot.BootID || acks[0].BootStartedAt.IsZero() {
		t.Fatal(acks)
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); g.heartbeats(ctx, 5*time.Millisecond) }()
	defer func() { stop(); <-done }()
	readHeart := func(after string) ([]byte, heartbeat) {
		t.Helper()
		until := time.Now().Add(2 * time.Second)
		for time.Now().Before(until) {
			id, p, err := g.journal.next()
			if err != nil {
				t.Fatal(err)
			}
			if id != nil {
				var h heartbeat
				if err = json.Unmarshal(p.Body, &h); err != nil {
					t.Fatal(err)
				}
				if h.EventID != after {
					return id, h
				}
			}
			time.Sleep(2 * time.Millisecond)
		}
		t.Fatal("heartbeat did not advance")
		return nil, heartbeat{}
	}
	old, first := readHeart("")
	if _, err := uuid.Parse(first.EventID); err != nil {
		t.Fatal(err)
	}
	if first.Kind != "gateway_heartbeat" || first.BootID != acks[0].BootID || first.BootStartedAt != acks[0].BootStartedAt || first.Version != 1 || first.Observed.IsZero() {
		t.Fatal(first)
	}
	_, later := readHeart(first.EventID)
	stop()
	<-done
	if !later.Observed.After(first.Observed) || g.journal.status().Pending != 1 {
		t.Fatal(later)
	}
	if err := g.journal.sent(old); err != nil {
		t.Fatal(err)
	}
	if g.journal.status().Pending != 1 {
		t.Fatal("late Kafka ACK removed fresher heartbeat")
	}
	dir := t.TempDir()
	j, err := openJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = j.emit(eventTopic, "test", later); err != nil {
		t.Fatal(err)
	}
	priorBoot := j.boot.BootID
	j.db.Close()
	j, err = openJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer j.db.Close()
	if j.status().Pending != 0 || j.boot.BootID == priorBoot {
		t.Fatal("previous process liveness resurrected")
	}
}

func TestJournalCoalescesSamplesAndPrioritizesControl(t *testing.T) {
	j, err := openJournal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer j.db.Close()
	g := gateway{instance: "test", journal: j}
	var ids []string
	for range 10 {
		r := requestRecord{envelope: eventHeader("request_finished", g.instance), RequestID: uuid.NewString(), Started: time.Now().UTC()}
		if err = j.remember(r); err != nil {
			t.Fatal(err)
		}
		r.complete("succeeded", "", 200)
		if err = j.finish(r); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.RequestID)
	}
	base := time.Now().UTC()
	for i := range 100 {
		o := observation{envelope: eventHeader("resource_observed", g.instance), ResourceType: "account", ResourceID: "resource", Observed: base.Add(time.Duration(i) * time.Millisecond)}
		if err = j.emit(eventTopic, o.ResourceID, o); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 80 {
		a := g.ack(int64(i + 1))
		if err = j.emit(ackTopic, g.instance, a); err != nil {
			t.Fatal(err)
		}
	}
	if s := j.status(); s.Pending != int64(len(ids))+1+maxPendingACKs {
		t.Fatal(s)
	}
	var seen []string
	var firstACK, samples, maxVersion int
	for n := 1; ; n++ {
		id, p, err := j.next()
		if err != nil {
			t.Fatal(err)
		}
		if id == nil {
			break
		}
		var e envelope
		if err = json.Unmarshal(p.Body, &e); err != nil {
			t.Fatal(err)
		}
		switch e.Kind {
		case "config_ack":
			var ack configAck
			json.Unmarshal(p.Body, &ack)
			maxVersion = max(maxVersion, int(ack.Version))
			if firstACK == 0 {
				firstACK = n
			}
		case "request_finished":
			seen = append(seen, p.Key)
		case "resource_observed":
			var sample observation
			json.Unmarshal(p.Body, &sample)
			if !sample.Observed.Equal(base.Add(99 * time.Millisecond)) {
				t.Fatal("stale sample", sample)
			}
			samples++
		}
		if err = j.sent(id); err != nil {
			t.Fatal(err)
		}
	}
	if firstACK > 2 || samples != 1 || maxVersion != 80 || !slices.Equal(seen, ids) {
		t.Fatal(firstACK, samples, maxVersion, seen)
	}
}

func TestOldJournalRecoveryAndCapacityWatermarks(t *testing.T) {
	dir := t.TempDir()
	db, err := bolt.Open(filepath.Join(dir, "gateway.db"), 0600, nil)
	if err != nil {
		t.Fatal(err)
	}
	old := requestRecord{envelope: eventHeader("request_finished", "previous"), RequestID: uuid.NewString(), Started: time.Now().UTC().Add(-time.Hour)}
	old.complete("succeeded", "", 200)
	active := requestRecord{envelope: eventHeader("request_finished", "previous"), RequestID: uuid.NewString(), Started: time.Now().UTC()}
	err = db.Update(func(tx *bolt.Tx) error {
		for _, name := range []string{"config", "outbox", "inflight", "invalid-config"} {
			if _, err := tx.CreateBucket([]byte(name)); err != nil {
				return err
			}
		}
		// Old packets had no `at` timestamp and no accounting metadata.
		p, err := json.Marshal(map[string]any{"topic": eventTopic, "key": old.RequestID, "body": old})
		if err != nil {
			return err
		}
		if _, err = appendPacket(tx.Bucket([]byte("outbox")), p); err != nil {
			return err
		}
		body, err := json.Marshal(active)
		if err != nil {
			return err
		}
		return tx.Bucket([]byte("inflight")).Put([]byte(active.RequestID), body)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	j, err := openJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer j.db.Close()
	s := j.status()
	if s.Pending != 2 || s.Inflight != 0 || s.PendingBytes <= 0 || s.Oldest == nil || !s.Oldest.Equal(old.Finished) {
		t.Fatal(s)
	}
	got, _ := fetchEvents(t, j)
	if len(got) != 2 || got[0].EventID != old.EventID || got[1].EventID != active.EventID || got[1].Status != "interrupted" {
		t.Fatal(got)
	}
	j.limits.events = 5
	for range 4 {
		r := requestRecord{RequestID: uuid.NewString()}
		if err = j.remember(r); err != nil {
			t.Fatal(err)
		}
		r.complete("rejected", "invalid_request", 400)
		if err = j.finish(r); err != nil {
			t.Fatal(err)
		}
	}
	if s = j.status(); s.State != "warning" {
		t.Fatal("count warning threshold", s)
	}
	j.limits.bytes = s.PendingBytes + terminalReservation(nil) - 1
	if err = j.remember(requestRecord{RequestID: uuid.NewString()}); !errors.Is(err, errJournalFull) {
		t.Fatal("byte capacity ignored", err)
	}
	if s = j.status(); s.State != "throttled" || s.Reason != "queue_capacity" || s.Pending != 4 || s.Inflight != 0 {
		t.Fatal(s)
	}
}
