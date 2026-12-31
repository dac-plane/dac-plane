package websearchadapter

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	bolt "go.etcd.io/bbolt"
)

var (
	errAbsent = errors.New("record not found")
	bucket    = []byte("websearch")
)

// Store is the adapter's durable state: its connections and each call's
// recorded result. It holds no credential. bbolt locks the file, so one
// process owns it and a call without a result is known to have been
// interrupted, not to be running elsewhere.
type Store struct{ db *bolt.DB }

// OpenStore opens or creates the state file, readable only by its owner.
func OpenStore(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, errors.New("cannot open the state file; one process may own it at a time")
	}
	err = os.Chmod(path, 0o600)
	if err == nil {
		err = db.Update(func(tx *bolt.Tx) error {
			_, err := tx.CreateBucketIfNotExists(bucket)
			return err
		})
	}
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return &Store{db: db}, nil
}

// Close releases the state file.
func (s *Store) Close() error { return s.db.Close() }

func get(tx *bolt.Tx, key string, out any) error {
	raw := tx.Bucket(bucket).Get([]byte(key))
	if raw == nil {
		return errAbsent
	}
	return json.Unmarshal(raw, out)
}

func put(tx *bolt.Tx, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return tx.Bucket(bucket).Put([]byte(key), raw)
}

func remove(tx *bolt.Tx, key string) error { return tx.Bucket(bucket).Delete([]byte(key)) }
