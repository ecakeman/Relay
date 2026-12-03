package main

import (
	"encoding/binary"
	"encoding/json"
	"os"
	"time"

	bolt "go.etcd.io/bbolt"
)

type journalStatus struct {
	State         string     `json:"state"`
	Reason        string     `json:"reason,omitempty"`
	Pending       int64      `json:"pending_events"`
	PendingBytes  int64      `json:"pending_bytes"`
	Inflight      int64      `json:"inflight_requests"`
	Reserved      int64      `json:"reserved_bytes"`
	DBBytes       int64      `json:"db_bytes"`
	DiskFree      int64      `json:"disk_free_bytes"`
	LastPublished *time.Time `json:"last_published_at"`
	Oldest        *time.Time `json:"oldest_pending_at"`
	WriteFailures int64      `json:"write_failures"`
	LastFailure   *time.Time `json:"last_write_failure_at"`
	RetryPending  int64      `json:"terminal_retries_pending"`
	Rejected      int64      `json:"admissions_refused"`
	Skipped       int64      `json:"observations_skipped"`
}

func (s *journalStatus) consider(p pendingMessage) {
	t := p.At
	if t.IsZero() {
		var native struct {
			Finished time.Time `json:"finished_at"`
			Observed time.Time `json:"observed_at"`
		}
		if json.Unmarshal(p.Body, &native) == nil {
			t = native.Finished
			if t.IsZero() {
				t = native.Observed
			}
		}
	}
	if !t.IsZero() && (s.Oldest == nil || t.Before(*s.Oldest)) {
		s.Oldest = &t
	}
}

func (j *journal) status() journalStatus {
	s := journalStatus{State: "normal", WriteFailures: j.writeFailures.Load(), RetryPending: j.retryCount.Load(), Rejected: j.refused.Load(), Skipped: j.skippedSamples.Load()}
	if n := j.lastWriteFailure.Load(); n != 0 {
		t := time.Unix(0, n).UTC()
		s.LastFailure = &t
	}
	last := j.lastPublished.Load()
	var q queueCounts
	err := j.db.View(func(tx *bolt.Tx) error {
		q = counts(tx)
		s.Pending = q.Requests + q.Samples
		s.PendingBytes = q.Bytes + q.SampleBytes
		s.Inflight = q.Inflight
		s.Reserved = q.Reserved
		if data := tx.Bucket([]byte("metrics")).Get([]byte("last_publish")); len(data) == 8 {
			last = max(last, int64(binary.BigEndian.Uint64(data)))
		}
		_, old := tx.Bucket([]byte("outbox")).Cursor().First()
		if old != nil {
			var p pendingMessage
			if err := json.Unmarshal(old, &p); err != nil {
				return err
			}
			s.consider(p)
		}
		return tx.Bucket([]byte("acks")).ForEach(func(_, v []byte) error {
			var p pendingMessage
			if err := json.Unmarshal(v, &p); err != nil {
				return err
			}
			s.Pending++
			s.PendingBytes += int64(len(v))
			s.consider(p)
			return nil
		})
	})
	j.mu.Lock()
	if p := j.latestHeartbeat; p != nil {
		s.Pending++
		s.PendingBytes += int64(len(p.Body))
		s.consider(*p)
	}
	j.mu.Unlock()
	if last != 0 {
		t := time.Unix(0, last).UTC()
		s.LastPublished = &t
	}
	file, statErr := os.Stat(j.db.Path())
	if statErr == nil {
		s.DBBytes = file.Size()
	}
	free, diskErr := j.diskFree()
	if diskErr == nil {
		s.DiskFree = free
	}
	needed := j.limits.free + diskHeadroom + 2*(q.Reserved+terminalReservation(nil))
	switch {
	case err != nil || statErr != nil || diskErr != nil || j.writeBlocked.Load() || s.RetryPending > 0:
		s.State, s.Reason = "throttled", "storage_unavailable"
	case free < needed:
		s.State, s.Reason = "throttled", "disk_space"
	case !j.room(q, terminalReservation(nil)):
		s.State, s.Reason = "throttled", "queue_capacity"
	case 5*(q.Requests+q.Inflight) >= 4*j.limits.events || 5*(q.Bytes+q.Reserved) >= 4*j.limits.bytes || free < needed+diskHeadroom:
		s.State = "warning"
	}
	return s
}
