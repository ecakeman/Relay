package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	bolt "go.etcd.io/bbolt"
)

// Native usage is capped at 32 KiB. The reservation also covers diagnostics,
// JSON encoding of the request identity, and the outbox envelope.
const terminalHeadroom int64 = 64 << 10

const diskHeadroom int64 = 4 << 20 // COW pages for the current config, control messages and drains

const sampleBacklogSlots int64 = 1024

const samplesPerRequest int64 = 2 // one pool and one account

func terminalReservation(stored []byte) int64 {
	return terminalHeadroom + max(2048, int64(len(stored)))
}

var errJournalFull = errors.New("journal capacity unavailable")

type journalLimits struct{ events, bytes, free int64 }

func (l journalLimits) sampleLimit() int64 {
	maxInflight := min(l.events, l.bytes/terminalReservation(nil))
	return sampleBacklogSlots + samplesPerRequest*maxInflight
}

func loadJournalLimits() (journalLimits, error) {
	limits := journalLimits{10000, 256 << 20, 128 << 20}
	for _, setting := range []struct {
		name   string
		target *int64
		min    int64
	}{{"JOURNAL_MAX_EVENTS", &limits.events, 1}, {"JOURNAL_MAX_BYTES", &limits.bytes, terminalHeadroom + 2048}, {"JOURNAL_MIN_FREE_BYTES", &limits.free, 0}} {
		if raw, ok := os.LookupEnv(setting.name); ok {
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || n < setting.min || n > 1<<50 {
				return limits, fmt.Errorf("invalid %s", setting.name)
			}
			*setting.target = n
		}
	}
	return limits, nil
}

func (j *journal) diskFree() (int64, error) {
	var s syscall.Statfs_t
	err := syscall.Statfs(filepath.Dir(j.db.Path()), &s)
	return int64(s.Bavail) * int64(s.Bsize), err
}

func (j *journal) room(q queueCounts, bytes int64) bool {
	// Each dispatched request can touch at most one pool and one account.
	// Reserve both identities until the terminal commit, so an unseen resource
	// can still publish its health while the broker is unavailable.
	return q.Requests+q.Inflight < j.limits.events && q.Bytes+q.Reserved+bytes <= j.limits.bytes && q.Samples+samplesPerRequest*(q.Inflight+1) <= j.limits.sampleLimit()
}

func (j *journal) remember(r requestRecord) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	err = j.db.Update(func(tx *bolt.Tx) error {
		bucket := tx.Bucket([]byte("inflight"))
		id := []byte(r.RequestID)
		q := counts(tx)
		if old := bucket.Get(id); old != nil {
			q.Inflight--
			q.Reserved -= terminalReservation(old)
		}
		reserve := terminalReservation(b)
		free, err := j.diskFree()
		if err != nil {
			return err
		}
		if j.retryCount.Load() > 0 || !j.room(q, reserve) || free < j.limits.free+diskHeadroom+2*(q.Reserved+reserve) {
			return errJournalFull
		}
		if err = bucket.Put(id, b); err != nil {
			return err
		}
		q.Inflight++
		q.Reserved += reserve
		return q.save(tx)
	})
	if errors.Is(err, errJournalFull) {
		j.refused.Add(1)
	} else if err != nil {
		j.noteFailure()
	} else {
		j.writeBlocked.Store(false)
	}
	return err
}

func (j *journal) writeTerminal(r requestRecord) error {
	p, err := packet(eventTopic, r.RequestID, r)
	if err != nil {
		return err
	}
	buf, err := json.Marshal(p)
	if err != nil {
		return err
	}
	update := j.db.Update
	if j.terminalUpdate != nil {
		update = j.terminalUpdate
	}
	err = update(func(tx *bolt.Tx) error {
		id := []byte(r.RequestID)
		active := tx.Bucket([]byte("inflight"))
		old := active.Get(id)
		if old == nil {
			return nil
		}
		reserve := terminalReservation(old)
		if int64(len(buf)) > reserve {
			return errors.New("terminal record exceeded reservation")
		}
		if _, err := appendPacket(tx.Bucket([]byte("outbox")), buf); err != nil {
			return err
		}
		if err := active.Delete(id); err != nil {
			return err
		}
		q := counts(tx)
		q.Inflight--
		q.Reserved -= reserve
		q.Requests++
		q.Bytes += int64(len(buf))
		return q.save(tx)
	})
	if err == nil {
		j.writeBlocked.Store(false)
		j.notify()
	}
	return err
}

func (j *journal) finish(r requestRecord) error {
	var err error
	for attempt := range 3 {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 10 * time.Millisecond)
		}
		err = j.writeTerminal(r)
		if err == nil {
			return nil
		}
		j.noteFailure()
	}
	// The original dispatch is still durable. Retain the exact terminal result
	// until storage recovers; the admission reservations bound this memory.
	j.mu.Lock()
	j.retries[r.RequestID] = r
	j.retryCount.Store(int64(len(j.retries)))
	j.mu.Unlock()
	return err
}

func (j *journal) retryTerminals(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		// Readiness can fail before any request obtains its reservation. Probe
		// storage so a recovered volume can become ready without client traffic.
		if j.writeBlocked.Load() && j.retryCount.Load() == 0 {
			if err := j.db.Update(func(tx *bolt.Tx) error {
				return tx.Bucket([]byte("metrics")).Put([]byte("probe"), binary.BigEndian.AppendUint64(nil, uint64(time.Now().UnixNano())))
			}); err != nil {
				j.noteFailure()
			} else {
				j.writeBlocked.Store(false)
			}
		}
		for j.retryCount.Load() > 0 && ctx.Err() == nil {
			j.mu.Lock()
			var r requestRecord
			for _, v := range j.retries {
				if r.RequestID == "" || v.Finished.Before(r.Finished) {
					r = v
				}
			}
			j.mu.Unlock()
			if r.RequestID == "" {
				break
			}
			if err := j.writeTerminal(r); err != nil {
				j.noteFailure()
				break
			}
			j.mu.Lock()
			delete(j.retries, r.RequestID)
			j.retryCount.Store(int64(len(j.retries)))
			j.mu.Unlock()
		}
	}
}
