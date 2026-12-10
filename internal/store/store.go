// Package store keeps the last synced state of every file, per folder pair.
package store

import (
	"encoding/json"
	"time"

	bolt "go.etcd.io/bbolt"
)

// Rec is what both sides looked like right after the last successful sync of a path.
type Rec struct {
	Dir    bool   `json:"d,omitempty"`
	LSize  int64  `json:"ls,omitempty"`
	LMtime int64  `json:"lm,omitempty"` // unix nanoseconds
	RVer   string `json:"rv,omitempty"` // server ETag, or size+time when the server sends none
}

type DB struct{ b *bolt.DB }

// Open locks the database file. Only one engine can hold it, so wait is also
// how long a second instance waits before it gives up.
func Open(path string, wait time.Duration) (*DB, error) {
	b, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: wait})
	if err != nil {
		return nil, err
	}
	return &DB{b}, nil
}

func (d *DB) Close() error { return d.b.Close() }

func (d *DB) Load(pair string) (map[string]Rec, error) {
	m := map[string]Rec{}
	err := d.b.View(func(tx *bolt.Tx) error {
		bk := tx.Bucket([]byte(pair))
		if bk == nil {
			return nil
		}
		return bk.ForEach(func(k, v []byte) error {
			var r Rec
			if err := json.Unmarshal(v, &r); err != nil {
				return err
			}
			m[string(k)] = r
			return nil
		})
	})
	return m, err
}

func (d *DB) Put(pair, key string, r Rec) error {
	v, _ := json.Marshal(r)
	return d.b.Update(func(tx *bolt.Tx) error {
		bk, err := tx.CreateBucketIfNotExists([]byte(pair))
		if err != nil {
			return err
		}
		return bk.Put([]byte(key), v)
	})
}

func (d *DB) Delete(pair, key string) error {
	return d.b.Update(func(tx *bolt.Tx) error {
		if bk := tx.Bucket([]byte(pair)); bk != nil {
			return bk.Delete([]byte(key))
		}
		return nil
	})
}

func (d *DB) DropPair(pair string) error {
	return d.b.Update(func(tx *bolt.Tx) error {
		if tx.Bucket([]byte(pair)) == nil {
			return nil
		}
		return tx.DeleteBucket([]byte(pair))
	})
}

// notes holds small facts the engine learned, outside any pair's file state.
var notes = []byte("\x00notes")

// Note reads a learned fact. It reports false when there is none.
func (d *DB) Note(key string, into any) bool {
	found := false
	d.b.View(func(tx *bolt.Tx) error {
		if bk := tx.Bucket(notes); bk != nil {
			if v := bk.Get([]byte(key)); v != nil {
				found = json.Unmarshal(v, into) == nil
			}
		}
		return nil
	})
	return found
}

// SetNote saves a learned fact.
func (d *DB) SetNote(key string, value any) error {
	v, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return d.b.Update(func(tx *bolt.Tx) error {
		bk, err := tx.CreateBucketIfNotExists(notes)
		if err != nil {
			return err
		}
		return bk.Put([]byte(key), v)
	})
}
