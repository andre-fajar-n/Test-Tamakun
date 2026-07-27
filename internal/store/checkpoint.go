// Package store provides the bbolt-backed checkpoint store that makes a
// campaign run resumable and, across runs, dedup-correct.
//
// Writes are synchronous and per-email from the caller's point of view:
// SetSent and SetFailed each block until their record is durably committed
// before returning. There is no application-level "pending" state and no
// dedicated writer goroutine or channel — workers call SetSent/SetFailed
// directly and concurrently.
//
// Internally, writes go through bbolt's own DB.Batch, not DB.Update. A first
// benchmark using db.Update measured ~125 emails/sec: bbolt serializes all
// writers behind a single fsync per transaction, so with one Update-backed
// commit per email that fsync latency became the bottleneck, not the send
// path. DB.Batch coalesces concurrent calls arriving within its delay window
// (default 10ms, bbolt's own bounded default — far tighter than the ~200ms
// custom batching design that an earlier revision of this store was rejected
// for) into a single fsync, while still blocking each caller until its own
// write has committed. This is why the batch function passed to db.Batch must
// be idempotent — bbolt may invoke it more than once if a batch fails and
// falls back to retrying members individually — and Put is naturally
// idempotent, so this is safe. The caller-visible durability guarantee is
// unchanged: a call to SetSent/SetFailed does not return until that specific
// record is committed.
//
// The consequence is the store's correctness boundary: a record is either sent,
// failed (retries exhausted), or absent. A crash can only duplicate a send if it
// lands in the window between provider.Send returning and the SetSent commit
// finishing, bounded by the number of in-flight workers at that instant.
package store

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"time"

	bolt "go.etcd.io/bbolt"

	"emailcampaign/internal/validate"
)

// Status is the terminal outcome recorded for a recipient.
type Status string

const (
	// StatusSent means the provider accepted the email; it must never be resent.
	StatusSent Status = "sent"
	// StatusFailed means every retry was exhausted; it is reported, not resent.
	StatusFailed Status = "failed"
)

// StatusInfo is the detail recorded alongside a status, and is what the
// failed-report is built from.
type StatusInfo struct {
	// Name is the recipient's name from the CSV, kept for the failed-report
	// since it cannot be derived from the key.
	Name string
	// Email is populated on read. On write it is ignored: the normalized key
	// passed to SetSent/SetFailed is authoritative.
	Email string
	// Attempts is the number of provider.Send calls made for this recipient.
	Attempts int
	// LastError is the error text from the final attempt, empty when sent.
	LastError string
	// UpdatedAt defaults to the current UTC time when left zero.
	UpdatedAt time.Time
}

// CheckpointStore is the surface the pipeline depends on, so the bbolt
// implementation can be swapped without touching orchestration code.
type CheckpointStore interface {
	Get(email string) (Status, StatusInfo, bool, error)
	SetSent(email string, info StatusInfo) error
	SetFailed(email string, info StatusInfo) error
	LoadSentSet() (map[string]struct{}, error)
	ExportFailed(w io.Writer) error
	Close() error
}

var _ CheckpointStore = (*Store)(nil)

// bucketName holds one key per normalized email address.
var bucketName = []byte("checkpoints")

// Stored values are a single status tag byte followed by the JSON-encoded
// record. The tag lets LoadSentSet and ExportFailed classify a key by looking
// at one byte, so a full-bucket scan over ~1M keys only unmarshals the records
// it actually returns.
const (
	tagSent   byte = 's'
	tagFailed byte = 'f'
)

// openTimeout bounds the wait for the file lock so a second run against a
// state DB that is still open fails with a clear error instead of hanging.
const openTimeout = 5 * time.Second

type record struct {
	Name      string    `json:"name,omitempty"`
	Attempts  int       `json:"attempts"`
	LastError string    `json:"last_error,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Store is a bbolt-backed CheckpointStore. All methods are safe for concurrent
// use by multiple goroutines.
type Store struct {
	db *bolt.DB
}

// Open opens (creating if absent) the checkpoint database at path and ensures
// the checkpoint bucket exists.
func Open(path string) (*Store, error) {
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: openTimeout})
	if err != nil {
		return nil, fmt.Errorf("open checkpoint db %q: %w", path, err)
	}
	err = db.Update(func(tx *bolt.Tx) error {
		_, err := tx.CreateBucketIfNotExists(bucketName)
		return err
	})
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("create checkpoint bucket: %w", err)
	}
	return &Store{db: db}, nil
}

// Close releases the database file and its lock.
func (s *Store) Close() error {
	return s.db.Close()
}

// Get reports the recorded status for email, if any. Callers are expected to
// pass an already-normalized address; the key is normalized again here so the
// store behaves consistently regardless of caller discipline.
func (s *Store) Get(email string) (Status, StatusInfo, bool, error) {
	key := []byte(validate.Normalize(email))

	var (
		status Status
		info   StatusInfo
		found  bool
	)
	err := s.db.View(func(tx *bolt.Tx) error {
		v := tx.Bucket(bucketName).Get(key)
		if v == nil {
			return nil
		}
		st, rec, err := decode(v)
		if err != nil {
			return err
		}
		status, info, found = st, rec.statusInfo(string(key)), true
		return nil
	})
	if err != nil {
		return "", StatusInfo{}, false, fmt.Errorf("get checkpoint %q: %w", email, err)
	}
	return status, info, found, nil
}

// SetSent records email as sent in a single synchronous, fully-committed
// transaction. It is called by worker goroutines immediately after a successful
// send and may be called concurrently.
func (s *Store) SetSent(email string, info StatusInfo) error {
	return s.put(email, tagSent, info)
}

// SetFailed records email as failed after its retries were exhausted, with the
// same synchronous commit guarantee as SetSent.
func (s *Store) SetFailed(email string, info StatusInfo) error {
	return s.put(email, tagFailed, info)
}

func (s *Store) put(email string, tag byte, info StatusInfo) error {
	key := []byte(validate.Normalize(email))
	if info.UpdatedAt.IsZero() {
		info.UpdatedAt = time.Now().UTC()
	}

	payload, err := json.Marshal(record{
		Name:      info.Name,
		Attempts:  info.Attempts,
		LastError: info.LastError,
		UpdatedAt: info.UpdatedAt,
	})
	if err != nil {
		return fmt.Errorf("encode checkpoint %q: %w", email, err)
	}

	value := make([]byte, 0, len(payload)+1)
	value = append(value, tag)
	value = append(value, payload...)

	err = s.db.Batch(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketName).Put(key, value)
	})
	if err != nil {
		return fmt.Errorf("write checkpoint %q: %w", email, err)
	}
	return nil
}

// LoadSentSet scans the whole bucket and returns the set of emails already
// marked sent. The pipeline calls it once at startup to seed resume state, so
// no already-sent address is handed to a worker again.
func (s *Store) LoadSentSet() (map[string]struct{}, error) {
	sent := make(map[string]struct{})
	err := s.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(bucketName).Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			if len(v) > 0 && v[0] == tagSent {
				sent[string(k)] = struct{}{}
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("load sent set: %w", err)
	}
	return sent, nil
}

// exportHeader is the CSV header of the failed-report written by ExportFailed.
var exportHeader = []string{"email", "name", "attempts", "last_error", "updated_at"}

// ExportFailed writes every failed record to w as CSV with a header row:
// email, name, attempts, last_error, updated_at (RFC 3339 with nanoseconds).
func (s *Store) ExportFailed(w io.Writer) error {
	cw := csv.NewWriter(w)
	if err := cw.Write(exportHeader); err != nil {
		return fmt.Errorf("write failed-report header: %w", err)
	}

	err := s.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(bucketName).Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			if len(v) == 0 || v[0] != tagFailed {
				continue
			}
			_, rec, err := decode(v)
			if err != nil {
				return err
			}
			row := []string{
				string(k),
				rec.Name,
				strconv.Itoa(rec.Attempts),
				rec.LastError,
				rec.UpdatedAt.Format(time.RFC3339Nano),
			}
			if err := cw.Write(row); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("export failed records: %w", err)
	}

	cw.Flush()
	if err := cw.Error(); err != nil {
		return fmt.Errorf("flush failed-report: %w", err)
	}
	return nil
}

func decode(v []byte) (Status, record, error) {
	var status Status
	switch v[0] {
	case tagSent:
		status = StatusSent
	case tagFailed:
		status = StatusFailed
	default:
		return "", record{}, fmt.Errorf("unknown status tag %q", v[0])
	}

	var rec record
	if err := json.Unmarshal(v[1:], &rec); err != nil {
		return "", record{}, fmt.Errorf("decode checkpoint record: %w", err)
	}
	return status, rec, nil
}

func (r record) statusInfo(email string) StatusInfo {
	return StatusInfo{
		Name:      r.Name,
		Email:     email,
		Attempts:  r.Attempts,
		LastError: r.LastError,
		UpdatedAt: r.UpdatedAt,
	}
}
