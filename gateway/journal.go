package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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
	Version  int64     `json:"version"`
	Status   string    `json:"status"`
	Observed time.Time `json:"observed_at"`
	Error    string    `json:"error,omitempty"`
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
	Topic string          `json:"topic"`
	Key   string          `json:"key"`
	Body  json.RawMessage `json:"body"`
}
type journal struct {
	db   *bolt.DB
	wake chan struct{}
}

func openJournal(dir string) (*journal, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	db, err := bolt.Open(filepath.Join(dir, "gateway.db"), 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, err
	}
	j := &journal{db: db, wake: make(chan struct{}, 1)}
	err = db.Update(func(tx *bolt.Tx) error {
		for _, name := range []string{"config", "outbox", "inflight", "invalid-config"} {
			if _, err := tx.CreateBucketIfNotExists([]byte(name)); err != nil {
				return err
			}
		}
		bucket := tx.Bucket([]byte("inflight"))
		cur := bucket.Cursor()
		var ids [][]byte
		for k, v := cur.First(); k != nil; k, v = cur.Next() {
			var r requestRecord
			if err := json.Unmarshal(v, &r); err != nil {
				return err
			}
			r.complete("interrupted", "gateway_restarted", 0)
			if err := enqueue(tx, eventTopic, r.RequestID, r); err != nil {
				return err
			}
			ids = append(ids, bytes.Clone(k))
		}
		for _, id := range ids {
			if err := bucket.Delete(id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	return j, nil
}

func enqueue(tx *bolt.Tx, topic, key string, value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	buf, err := json.Marshal(pendingMessage{topic, key, body})
	if err != nil {
		return err
	}
	b := tx.Bucket([]byte("outbox"))
	seq, err := b.NextSequence()
	if err != nil {
		return err
	}
	return b.Put(binary.BigEndian.AppendUint64(nil, seq), buf)
}
func (j *journal) notify() {
	select {
	case j.wake <- struct{}{}:
	default:
	}
}
func (j *journal) emit(topic, key string, evt any) error {
	err := j.db.Update(func(tx *bolt.Tx) error { return enqueue(tx, topic, key, evt) })
	if err == nil {
		j.notify()
	}
	return err
}

func (j *journal) remember(r requestRecord) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return j.db.Update(func(tx *bolt.Tx) error { return tx.Bucket([]byte("inflight")).Put([]byte(r.RequestID), b) })
}
func (j *journal) finish(r requestRecord) error {
	err := j.db.Update(func(tx *bolt.Tx) error {
		if err := enqueue(tx, eventTopic, r.RequestID, r); err != nil {
			return err
		}
		return tx.Bucket([]byte("inflight")).Delete([]byte(r.RequestID))
	})
	if err == nil {
		j.notify()
	}
	return err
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
		if ack.Version > 0 {
			return enqueue(tx, ackTopic, ack.Instance, ack)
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
	err := j.db.View(func(tx *bolt.Tx) error {
		k, v := tx.Bucket([]byte("outbox")).Cursor().First()
		if k == nil {
			return nil
		}
		id = bytes.Clone(k)
		return json.Unmarshal(v, &msg)
	})
	return id, msg, err
}
func (j *journal) sent(id []byte) error {
	if len(id) == 0 {
		return errors.New("empty journal cursor")
	}
	return j.db.Update(func(tx *bolt.Tx) error { return tx.Bucket([]byte("outbox")).Delete(id) })
}
