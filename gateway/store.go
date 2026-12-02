package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

type keyState struct {
	KeyID     int64  `json:"keyId"`
	UserID    int64  `json:"userId"`
	ProjectID string `json:"projectId"`
	KeyHash   string `json:"keyHash"`
	Enabled   bool   `json:"enabled"`
	Version   int64  `json:"version"`
}

type modelState struct {
	Enabled bool  `json:"enabled"`
	Version int64 `json:"version"`
}

type usage struct {
	reportedTotal *int64
	Input         *int64       `json:"inputTokens"`
	Output        *int64       `json:"outputTokens"`
	Total         *int64       `json:"totalTokens"`
	Source        string       `json:"usageStatus"`
	Cost          *json.Number `json:"upstreamCost"`
}

type attempt struct {
	Provider string     `json:"provider"`
	Model    string     `json:"upstreamModel"`
	Started  time.Time  `json:"startedAt"`
	Ended    *time.Time `json:"endedAt"`
	Code     int        `json:"httpStatus"`
	Error    *string    `json:"error"`
	usage
}

type record struct {
	journalRaw      []byte
	RejectionReason string    `json:"rejectionReason,omitempty"`
	Cursor          int64     `json:"cursor"`
	RequestID       string    `json:"requestId"`
	UserID          int64     `json:"userId"`
	KeyID           int64     `json:"keyId"`
	ProjectID       string    `json:"projectId"`
	Model           string    `json:"model"`
	Provider        string    `json:"provider"`
	UpstreamModel   string    `json:"upstreamModel"`
	Started         time.Time `json:"startedAt"`
	Ended           time.Time `json:"endedAt"`
	Status          string    `json:"status"`
	Code            int       `json:"httpStatus"`
	Duration        int64     `json:"durationMs"`
	Error           *string   `json:"error"`
	Attempts        []attempt `json:"attempts"`
	usage
}

var errConflict = errors.New("conflicting revision or key mapping")

type store struct{ db *bolt.DB }

func openStore(path string) (*store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	db, err := bolt.Open(path, 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, err
	}
	s := &store{db}
	err = db.Update(func(tx *bolt.Tx) error {
		for _, name := range []string{"keys", "hashes", "models", "pending", "usage"} {
			if _, err := tx.CreateBucketIfNotExists([]byte(name)); err != nil {
				return err
			}
		}
		// Process death can leave an upstream dispatch with an unknown outcome.
		pending := tx.Bucket([]byte("pending"))
		cursor := pending.Cursor()
		for key, value := cursor.First(); key != nil; key, value = cursor.Next() {
			var r record
			if err := json.Unmarshal(value, &r); err != nil {
				return err
			}
			// A final journal write may have failed after an upstream response.
			// Its saved terminal checkpoint already carries the true evidence.
			if r.Status == "" || r.Ended.IsZero() {
				r.complete("FAILED", 502, "gateway restarted before completion")
			}
			if n := len(r.Attempts); n > 0 && r.Attempts[n-1].Ended == nil {
				r.Attempts[n-1].Error = r.Error
				r.Attempts[n-1].Ended = &r.Ended
				r.Attempts[n-1].Code = 502
			}
			if err := appendRecord(tx, &r); err != nil {
				return err
			}
		}
		if err := tx.DeleteBucket([]byte("pending")); err != nil {
			return err
		}
		_, err := tx.CreateBucket([]byte("pending"))
		return err
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func numberKey(value int64) []byte { return binary.BigEndian.AppendUint64(nil, uint64(value)) }
func putJSON(b *bolt.Bucket, key []byte, val any) error {
	data, err := json.Marshal(val)
	if err != nil {
		return err
	}
	return b.Put(key, data)
}
func hashKey(raw string) string {
	digest := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(digest[:])
}

func (s *store) syncKey(ctx context.Context, state keyState) error {
	state.KeyHash = strings.ToLower(state.KeyHash)
	return s.db.Update(func(tx *bolt.Tx) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		keys, hashes := tx.Bucket([]byte("keys")), tx.Bucket([]byte("hashes"))
		id := numberKey(state.KeyID)
		if value := keys.Get(id); value != nil {
			var old keyState
			if err := json.Unmarshal(value, &old); err != nil {
				return err
			}
			if state.Version < old.Version || state == old {
				return nil
			}
			if state.Version == old.Version || state.UserID != old.UserID || state.ProjectID != old.ProjectID {
				return errConflict
			}
			if err := hashes.Delete([]byte(old.KeyHash)); err != nil {
				return err
			}
		}
		if owner := hashes.Get([]byte(state.KeyHash)); owner != nil && binary.BigEndian.Uint64(owner) != uint64(state.KeyID) {
			return errConflict
		}
		if err := hashes.Put([]byte(state.KeyHash), id); err != nil {
			return err
		}
		return putJSON(keys, id, state)
	})
}

func (s *store) syncModel(ctx context.Context, alias string, state modelState) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		b := tx.Bucket([]byte("models"))
		key := []byte(alias)
		if data := b.Get(key); data != nil {
			var old modelState
			if err := json.Unmarshal(data, &old); err != nil {
				return err
			}
			if state.Version < old.Version || state == old {
				return nil
			}
			if state.Version == old.Version {
				return errConflict
			}
		}
		return putJSON(b, key, state)
	})
}

func (s *store) authorize(raw, alias string) (keyState, bool, error) {
	var key keyState
	var model modelState
	err := s.db.View(func(tx *bolt.Tx) error {
		id := tx.Bucket([]byte("hashes")).Get([]byte(hashKey(raw)))
		if id == nil {
			return nil
		}
		if err := json.Unmarshal(tx.Bucket([]byte("keys")).Get(id), &key); err != nil {
			return err
		}
		if data := tx.Bucket([]byte("models")).Get([]byte(alias)); data != nil {
			return json.Unmarshal(data, &model)
		}
		return nil
	})
	return key, model.Enabled, err
}

func (r *record) complete(status string, code int, message string) {
	r.Ended = time.Now().UTC()
	r.Duration = r.Ended.Sub(r.Started).Milliseconds()
	r.Code, r.Status = code, status
	if message != "" {
		r.Error = &message
	}
}
func (s *store) pending(r *record) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		b, key := tx.Bucket([]byte("pending")), []byte(r.RequestID)
		if b.Get(key) != nil {
			return errors.New("request is already pending")
		}
		return putJSON(b, key, r)
	})
}

func (s *store) checkpoint(r *record) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		b, key := tx.Bucket([]byte("pending")), []byte(r.RequestID)
		if b.Get(key) == nil {
			return errors.New("request is not pending")
		}
		return putJSON(b, key, r)
	})
}
func appendRecord(tx *bolt.Tx, r *record) error {
	b := tx.Bucket([]byte("usage"))
	seq, err := b.NextSequence()
	if err != nil {
		return err
	}
	if seq > math.MaxInt64 {
		return errors.New("usage cursor exhausted")
	}
	r.Cursor = int64(seq)
	return putJSON(b, numberKey(r.Cursor), r)
}
func (s *store) finish(r *record) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		pending := tx.Bucket([]byte("pending"))
		key := []byte(r.RequestID)
		if pending.Get(key) == nil {
			return errors.New("request is not pending")
		}
		if err := appendRecord(tx, r); err != nil {
			return err
		}
		return pending.Delete(key)
	})
}

type page struct {
	Items      []record `json:"items"`
	NextCursor int64    `json:"nextCursor"`
}

func (s *store) page(after int64, limit int) (page, error) {
	p := page{Items: []record{}, NextCursor: after}
	err := s.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket([]byte("usage")).Cursor()
		k, v := c.Seek(numberKey(after))
		var payloadBytes int
		for ; k != nil && len(p.Items) < limit; k, v = c.Next() {
			if len(k) != 8 || binary.BigEndian.Uint64(k) > math.MaxInt64 {
				return errors.New("invalid usage journal key")
			}
			cursor := int64(binary.BigEndian.Uint64(k))
			if cursor <= after {
				continue
			}
			if payloadBytes+len(v) > 2<<20 && len(p.Items) != 0 {
				break
			}
			var r record
			if err := json.Unmarshal(v, &r); err != nil || r.Cursor != cursor {
				// Keep the entry available for collector quarantine even when its body is damaged.
				r = record{}
			}
			r.Cursor, r.journalRaw = cursor, bytes.Clone(v)
			p.Items = append(p.Items, r)
			p.NextCursor = cursor
			payloadBytes += len(v)
		}
		return nil
	})
	return p, err
}
