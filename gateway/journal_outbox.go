package main

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"time"

	bolt "go.etcd.io/bbolt"
)

const maxPendingACKs = 32

type pendingMessage struct {
	Topic  string          `json:"topic"`
	Key    string          `json:"key"`
	Body   json.RawMessage `json:"body"`
	At     time.Time       `json:"at"`
	Sample string          `json:"sample,omitempty"`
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
