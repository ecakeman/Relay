package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	bolt "go.etcd.io/bbolt"
)

const poolHeaderFormat = "pool-header-format-1"

// Old caches can also contain superseded headers in freed pages. Mark the live
// data once, then compact into an owner-only file and atomically replace it.
func (g *gateway) upgradeCachedHeaders(s *snapshot) error {
	changed := false
	for i := range s.Pools {
		if s.Pools[i].legacyHeaders {
			if err := s.Pools[i].sealLegacyHeaders(g.aead); err != nil {
				return err
			}
			changed = true
		}
	}
	j := g.journal
	var upgraded bool
	if err := j.db.View(func(tx *bolt.Tx) error {
		upgraded = tx.Bucket([]byte("config")).Get([]byte(poolHeaderFormat)) != nil
		return nil
	}); err != nil {
		return err
	}
	if upgraded && !changed {
		return nil
	}
	if changed {
		data, err := json.Marshal(s)
		if err != nil {
			return err
		}
		if err := j.saveConfig(data); err != nil {
			return err
		}
	}
	file := j.db.Path()
	dir := filepath.Dir(file)
	// A fixed private name also allows reclaiming a partial copy after a crash.
	tmp := file + ".header-upgrade"
	if err := os.Remove(tmp); err != nil && !os.IsNotExist(err) {
		return err
	}
	defer os.Remove(tmp)
	copyDB, err := bolt.Open(tmp, 0600, nil)
	if err != nil {
		return err
	}
	err = bolt.Compact(copyDB, j.db, 4<<20)
	if err == nil {
		err = copyDB.Update(func(tx *bolt.Tx) error { return tx.Bucket([]byte("config")).Put([]byte(poolHeaderFormat), []byte{1}) })
	}
	closeErr := copyDB.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(tmp, file); err != nil {
		return err
	}
	if err := j.db.Close(); err != nil {
		return err
	}
	j.db, err = bolt.Open(file, 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return err
	}
	j.db.AllocSize = 64 << 10
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
