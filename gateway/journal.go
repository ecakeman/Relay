package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/google/uuid"
	bolt "go.etcd.io/bbolt"
)

const configTopic = "relay.config"
const eventTopic = "relay.runtime-events"
const ackTopic = "relay.config-ack"

type envelope struct {
	Schema   int    `json:"schema_version"`
	EventID  string `json:"event_id"`
	Kind     string `json:"kind"`
	Instance string `json:"instance_id"`
}

func eventHeader(kind, instance string) envelope {
	return envelope{1, uuid.NewString(), kind, instance}
}

type nativeResult struct {
	HTTPStatus   int            `json:"http_status,omitempty"`
	RequestID    string         `json:"request_id,omitempty"`
	Usage        map[string]any `json:"usage,omitempty"`
	Error        map[string]any `json:"error,omitempty"`
	FinishReason string         `json:"finish_reason,omitempty"`
}

type requestRecord struct {
	envelope
	RequestID     string       `json:"request_id"`
	MemberID      string       `json:"member_id"`
	KeyID         string       `json:"key_id"`
	ModelID       string       `json:"model_id,omitempty"`
	ModelName     string       `json:"model_name,omitempty"`
	PoolID        string       `json:"pool_id,omitempty"`
	AccountID     string       `json:"account_id,omitempty"`
	OwnerID       string       `json:"owner_id,omitempty"`
	Protocol      string       `json:"protocol"`
	Operation     string       `json:"operation"`
	Status        string       `json:"status"`
	ErrorClass    string       `json:"error_class,omitempty"`
	Started       time.Time    `json:"started_at"`
	Finished      time.Time    `json:"finished_at"`
	Latency       int64        `json:"latency_ms"`
	HTTPStatus    int          `json:"http_status"`
	ConfigVersion int64        `json:"config_version"`
	Native        nativeResult `json:"native"`
}

func (r *requestRecord) complete(status, class string, code int) {
	r.Status = status
	r.ErrorClass = class
	r.HTTPStatus = code
	r.Finished = time.Now().UTC()
	r.Latency = max(int64(0), r.Finished.Sub(r.Started).Milliseconds())
}

type configAck struct {
	envelope
	bootIdentity
	Version  int64     `json:"version"`
	Status   string    `json:"status"`
	Observed time.Time `json:"observed_at"`
	Error    string    `json:"error,omitempty"`
}
type bootIdentity struct {
	BootID        string    `json:"boot_id"`
	BootStartedAt time.Time `json:"boot_started_at"`
}
type heartbeat struct {
	envelope
	bootIdentity
	Version  int64     `json:"config_version"`
	Observed time.Time `json:"observed_at"`
}
type observation struct {
	envelope
	ResourceType string     `json:"resource_type"`
	ResourceID   string     `json:"resource_id"`
	Status       string     `json:"status"`
	Health       float64    `json:"health"`
	Current      *int64     `json:"current_concurrency,omitempty"`
	Until        *time.Time `json:"cooldown_until,omitempty"`
	Observed     time.Time  `json:"observed_at"`
}

type pendingMessage struct {
	Topic  string          `json:"topic"`
	Key    string          `json:"key"`
	Body   json.RawMessage `json:"body"`
	At     time.Time       `json:"at"`
	Sample string          `json:"sample,omitempty"`
}

// Native usage is capped at 32 KiB. The reservation also covers diagnostics,
// JSON encoding of the request identity, and the outbox envelope.
const terminalHeadroom int64 = 64 << 10
const diskHeadroom int64 = 4 << 20 // COW pages for the current config, control messages and drains
const sampleBacklogSlots int64 = 1024
const samplesPerRequest int64 = 2 // one pool and one account
const maxPendingACKs = 32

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

func packet(topic, key string, value any) (pendingMessage, error) {
	body, err := json.Marshal(value)
	return pendingMessage{Topic: topic, Key: key, Body: body, At: time.Now().UTC()}, err
}
func appendPacket(b *bolt.Bucket, data []byte) ([]byte, error) {
	seq, err := b.NextSequence()
	if err != nil {
		return nil, err
	}
	key := binary.BigEndian.AppendUint64(nil, seq)
	return key, b.Put(key, data)
}
func (j *journal) notify() {
	select {
	case j.wake <- struct{}{}:
	default:
	}
}
func (j *journal) emit(topic, key string, evt any) error {
	p, err := packet(topic, key, evt)
	if err != nil {
		return err
	}
	if h, ok := evt.(heartbeat); ok {
		j.mu.Lock()
		j.latestHeartbeat = &p
		j.heartbeatID = h.EventID
		j.mu.Unlock()
		j.notify()
		return nil
	}
	err = j.db.Update(func(tx *bolt.Tx) error {
		if a, ok := evt.(configAck); ok {
			return putAck(tx, p, a)
		}
		q := counts(tx)
		if obs, ok := evt.(observation); ok {
			p.Sample = obs.ResourceType + ":" + obs.ResourceID
			index := tx.Bucket([]byte("sample-index"))
			b := tx.Bucket([]byte("outbox"))
			sampleKey := []byte(p.Sample)
			oldID := index.Get(sampleKey)
			if oldID != nil {
				old := b.Get(oldID)
				var prev pendingMessage
				if err := json.Unmarshal(old, &prev); err != nil {
					return err
				}
				var last observation
				if err := json.Unmarshal(prev.Body, &last); err != nil {
					return err
				}
				if !obs.Observed.After(last.Observed) {
					return nil
				}
				q.Samples--
				q.SampleBytes -= int64(len(old))
				if err := b.Delete(oldID); err != nil {
					return err
				}
			} else if q.Samples >= j.limits.sampleLimit() {
				j.skippedSamples.Add(1)
				return nil
			}
			free, err := j.diskFree()
			if err != nil {
				return err
			}
			if free < j.limits.free+diskHeadroom+2*q.Reserved {
				return errJournalFull
			}
			buf, err := json.Marshal(p)
			if err != nil {
				return err
			}
			seq, err := appendPacket(b, buf)
			if err != nil {
				return err
			}
			if err = index.Put(sampleKey, seq); err != nil {
				return err
			}
			q.Samples++
			q.SampleBytes += int64(len(buf))
			return q.save(tx)
		}
		buf, err := json.Marshal(p)
		if err != nil {
			return err
		}
		if !j.room(q, int64(len(buf))) {
			return errJournalFull
		}
		if _, err = appendPacket(tx.Bucket([]byte("outbox")), buf); err != nil {
			return err
		}
		q.Requests++
		q.Bytes += int64(len(buf))
		return q.save(tx)
	})
	if err == nil {
		j.notify()
	}
	return err
}

// Keep control traffic independent from the request FIFO. A new ACK of the
// same boot/version supersedes its earlier unpublished copy. A bounded window
// also preserves recent rejections during configuration bursts.
func putAck(tx *bolt.Tx, p pendingMessage, a configAck) error {
	b := tx.Bucket([]byte("acks"))
	c := b.Cursor()
	_, last := c.Last()
	if last != nil {
		var old pendingMessage
		var prev configAck
		if err := json.Unmarshal(last, &old); err != nil {
			return err
		}
		if err := json.Unmarshal(old.Body, &prev); err != nil {
			return err
		}
		if prev.BootID == a.BootID && prev.Version == a.Version {
			if err := c.Delete(); err != nil {
				return err
			}
		}
	}
	if b.Stats().KeyN >= maxPendingACKs {
		key, _ := c.First()
		if key != nil {
			if err := c.Delete(); err != nil {
				return err
			}
		}
	}
	buf, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = appendPacket(b, buf)
	return err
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

func (j *journal) noteFailure() {
	j.writeFailures.Add(1)
	j.lastWriteFailure.Store(time.Now().UnixNano())
	j.writeBlocked.Store(true)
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
func (j *journal) next() ([]byte, pendingMessage, error) {
	var id []byte
	var msg pendingMessage
	start := int((j.turn.Add(1) - 1) % 3)
	err := j.db.View(func(tx *bolt.Tx) error {
		for i := range 3 {
			lane := (start + i) % 3
			if lane == 0 {
				j.mu.Lock()
				if j.latestHeartbeat != nil {
					id = append([]byte{'H'}, j.heartbeatID...)
					msg = *j.latestHeartbeat
				}
				j.mu.Unlock()
				if id != nil {
					return nil
				}
				continue
			}
			bucket, prefix := "acks", byte('A')
			if lane == 2 {
				bucket, prefix = "outbox", 'D'
			}
			k, v := tx.Bucket([]byte(bucket)).Cursor().First()
			if k != nil {
				id = append([]byte{prefix}, k...)
				return json.Unmarshal(v, &msg)
			}
		}
		return nil
	})
	return id, msg, err
}
func (j *journal) sent(id []byte) error {
	if len(id) == 0 {
		return errors.New("empty journal cursor")
	}
	now := time.Now().UTC().UnixNano()
	if id[0] == 'H' {
		j.mu.Lock()
		if j.heartbeatID == string(id[1:]) {
			j.latestHeartbeat = nil
		}
		j.mu.Unlock()
		j.lastPublished.Store(now)
		return nil
	}
	err := j.db.Update(func(tx *bolt.Tx) error {
		if id[0] == 'A' {
			if err := tx.Bucket([]byte("acks")).Delete(id[1:]); err != nil {
				return err
			}
		} else {
			b := tx.Bucket([]byte("outbox"))
			v := b.Get(id[1:])
			if v != nil {
				var p pendingMessage
				if err := json.Unmarshal(v, &p); err != nil {
					return err
				}
				q := counts(tx)
				if p.Sample != "" {
					q.Samples--
					q.SampleBytes -= int64(len(v))
					if err := tx.Bucket([]byte("sample-index")).Delete([]byte(p.Sample)); err != nil {
						return err
					}
				} else {
					q.Requests--
					q.Bytes -= int64(len(v))
				}
				if err := b.Delete(id[1:]); err != nil {
					return err
				}
				if err := q.save(tx); err != nil {
					return err
				}
			}
		}
		return tx.Bucket([]byte("metrics")).Put([]byte("last_publish"), binary.BigEndian.AppendUint64(nil, uint64(now)))
	})
	if err == nil {
		j.lastPublished.Store(now)
	} else {
		j.noteFailure()
	}
	return err
}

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
