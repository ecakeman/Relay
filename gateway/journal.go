package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	bolt "go.etcd.io/bbolt"
)

type journal struct {
	db                                     *bolt.DB
	wake                                   chan struct{}
	limits                                 journalLimits
	boot                                   bootIdentity
	mu                                     sync.Mutex
	latestHeartbeat                        *pendingMessage
	heartbeatID                            string
	retries                                map[string]requestRecord
	retryCount                             atomic.Int64
	turn                                   atomic.Uint64
	writeFailures, refused, skippedSamples atomic.Int64
	lastWriteFailure                       atomic.Int64
	writeBlocked                           atomic.Bool
	lastPublished                          atomic.Int64
	terminalUpdate                         func(func(*bolt.Tx) error) error
}

func openJournal(dir string) (*journal, error) {
	limits, err := loadJournalLimits()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	db, err := bolt.Open(filepath.Join(dir, "gateway.db"), 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, err
	}
	// Small growth increments make the physical free-space check useful even
	// on small volumes. bbolt reuses released pages after the broker recovers.
	db.AllocSize = 64 << 10
	j := &journal{db: db, wake: make(chan struct{}, 1), limits: limits, boot: bootIdentity{uuid.NewString(), time.Now().UTC()}, retries: make(map[string]requestRecord)}
	err = db.Update(func(tx *bolt.Tx) error {
		newConfig := tx.Bucket([]byte("config")) == nil
		for _, name := range []string{"config", "outbox", "inflight", "invalid-config", "metrics", "sample-index", "acks"} {
			if _, err := tx.CreateBucketIfNotExists([]byte(name)); err != nil {
				return err
			}
		}
		if newConfig {
			if err := tx.Bucket([]byte("config")).Put([]byte(poolHeaderFormat), []byte{1}); err != nil {
				return err
			}
		}
		// Older journals have no counters or enqueue timestamps. Preserve their
		// existing FIFO, including their already-accepted request records.
		if tx.Bucket([]byte("metrics")).Get([]byte("counts")) == nil {
			var q queueCounts
			if err := tx.Bucket([]byte("outbox")).ForEach(func(_, v []byte) error { q.Requests++; q.Bytes += int64(len(v)); return nil }); err != nil {
				return err
			}
			if err := tx.Bucket([]byte("inflight")).ForEach(func(_, v []byte) error { q.Inflight++; q.Reserved += terminalReservation(v); return nil }); err != nil {
				return err
			}
			if err := q.save(tx); err != nil {
				return err
			}
			// Legacy invalid-config diagnostics were uncapped. Only digests and
			// rejection reasons are folded down; request records stay intact.
			bad := tx.Bucket([]byte("invalid-config"))
			extra := bad.Stats().KeyN - 32
			for range extra {
				old, _ := bad.Cursor().First()
				if err := bad.Delete(old); err != nil {
					return err
				}
			}
		}
		return nil
	})
	// Each recovery is one transaction and never replays the upstream request.
	for err == nil {
		var r requestRecord
		err = db.View(func(tx *bolt.Tx) error {
			k, v := tx.Bucket([]byte("inflight")).Cursor().First()
			if v == nil {
				return nil
			}
			if err := json.Unmarshal(v, &r); err != nil {
				return err
			}
			if r.RequestID == "" || string(k) != r.RequestID {
				return errors.New("invalid inflight journal identity")
			}
			return nil
		})
		if err != nil || r.RequestID == "" {
			break
		}
		r.complete("interrupted", "gateway_restarted", 0)
		err = j.writeTerminal(r)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return j, nil
}

type queueCounts struct{ Requests, Bytes, Inflight, Reserved, Samples, SampleBytes int64 }

func counts(tx *bolt.Tx) queueCounts {
	var q queueCounts
	b := tx.Bucket([]byte("metrics")).Get([]byte("counts"))
	if len(b) == 48 {
		for i, p := range []*int64{&q.Requests, &q.Bytes, &q.Inflight, &q.Reserved, &q.Samples, &q.SampleBytes} {
			*p = int64(binary.BigEndian.Uint64(b[i*8:]))
		}
	}
	return q
}

func (q queueCounts) save(tx *bolt.Tx) error {
	b := make([]byte, 0, 48)
	for _, n := range []int64{q.Requests, q.Bytes, q.Inflight, q.Reserved, q.Samples, q.SampleBytes} {
		b = binary.BigEndian.AppendUint64(b, uint64(n))
	}
	return tx.Bucket([]byte("metrics")).Put([]byte("counts"), b)
}

func (j *journal) noteFailure() {
	j.writeFailures.Add(1)
	j.lastWriteFailure.Store(time.Now().UnixNano())
	j.writeBlocked.Store(true)
}

func (j *journal) saveConfig(data []byte) error {
	return j.db.Update(func(tx *bolt.Tx) error { return tx.Bucket([]byte("config")).Put([]byte("snapshot"), data) })
}

func (j *journal) snapshot() ([]byte, error) {
	var data []byte
	err := j.db.View(func(tx *bolt.Tx) error {
		data = bytes.Clone(tx.Bucket([]byte("config")).Get([]byte("snapshot")))
		return nil
	})
	return data, err
}

func (j *journal) reject(offset int64, data []byte, ack configAck) error {
	err := j.db.Update(func(tx *bolt.Tx) error {
		note := map[string]any{"offset": offset, "sha256": digest(string(data)), "error": ack.Error, "version": ack.Version, "observed_at": ack.Observed}
		b, err := json.Marshal(note)
		if err != nil {
			return err
		}
		if err = tx.Bucket([]byte("invalid-config")).Put(binary.BigEndian.AppendUint64(nil, uint64(offset)), b); err != nil {
			return err
		}
		bad := tx.Bucket([]byte("invalid-config"))
		if bad.Stats().KeyN > 32 {
			old, _ := bad.Cursor().First()
			if err := bad.Delete(old); err != nil {
				return err
			}
		}
		if ack.Version > 0 {
			p, err := packet(ackTopic, ack.Instance, ack)
			if err != nil {
				return err
			}
			return putAck(tx, p, ack)
		}
		return nil
	})
	if err == nil {
		j.notify()
	}
	return err
}
