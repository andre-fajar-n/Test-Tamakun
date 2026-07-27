package store

import (
	"encoding/csv"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func openTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "checkpoint.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

func TestSetSentGetRoundtrip(t *testing.T) {
	s, _ := openTestStore(t)

	now := time.Now().UTC().Truncate(time.Millisecond)
	want := StatusInfo{Name: "Ada", Attempts: 1, UpdatedAt: now}
	if err := s.SetSent("ada@example.com", want); err != nil {
		t.Fatalf("SetSent: %v", err)
	}

	status, got, found, err := s.Get("ada@example.com")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !found {
		t.Fatal("Get: record not found after SetSent")
	}
	if status != StatusSent {
		t.Errorf("status = %q, want %q", status, StatusSent)
	}
	if got.Name != "Ada" || got.Email != "ada@example.com" || got.Attempts != 1 {
		t.Errorf("info = %+v, want name=Ada email=ada@example.com attempts=1", got)
	}
	if !got.UpdatedAt.Equal(now) {
		t.Errorf("UpdatedAt = %v, want %v", got.UpdatedAt, now)
	}
	if got.LastError != "" {
		t.Errorf("LastError = %q, want empty for a sent record", got.LastError)
	}
}

func TestSetFailedGetRoundtrip(t *testing.T) {
	s, _ := openTestStore(t)

	info := StatusInfo{Name: "Grace", Attempts: 3, LastError: "provider timeout"}
	if err := s.SetFailed("grace@example.com", info); err != nil {
		t.Fatalf("SetFailed: %v", err)
	}

	status, got, found, err := s.Get("grace@example.com")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !found {
		t.Fatal("Get: record not found after SetFailed")
	}
	if status != StatusFailed {
		t.Errorf("status = %q, want %q", status, StatusFailed)
	}
	if got.Attempts != 3 || got.LastError != "provider timeout" {
		t.Errorf("info = %+v, want attempts=3 lastError=%q", got, "provider timeout")
	}
	if got.UpdatedAt.IsZero() {
		t.Error("UpdatedAt is zero, want it stamped by the store")
	}
}

func TestGetMissing(t *testing.T) {
	s, _ := openTestStore(t)

	_, _, found, err := s.Get("nobody@example.com")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if found {
		t.Error("found = true for an address that was never written")
	}
}

func TestKeysAreNormalized(t *testing.T) {
	s, _ := openTestStore(t)

	if err := s.SetSent("  Mixed.Case@Example.COM  ", StatusInfo{Attempts: 1}); err != nil {
		t.Fatalf("SetSent: %v", err)
	}

	_, info, found, err := s.Get("mixed.case@example.com")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !found {
		t.Fatal("a non-normalized write was not readable under its normalized key")
	}
	if info.Email != "mixed.case@example.com" {
		t.Errorf("Email = %q, want the normalized key", info.Email)
	}

	sent, err := s.LoadSentSet()
	if err != nil {
		t.Fatalf("LoadSentSet: %v", err)
	}
	if _, ok := sent["mixed.case@example.com"]; !ok || len(sent) != 1 {
		t.Errorf("sent set = %v, want exactly the normalized key", sent)
	}
}

func TestSetSentOverwritesEarlierRecord(t *testing.T) {
	s, _ := openTestStore(t)

	if err := s.SetFailed("retry@example.com", StatusInfo{Attempts: 2, LastError: "boom"}); err != nil {
		t.Fatalf("SetFailed: %v", err)
	}
	if err := s.SetSent("retry@example.com", StatusInfo{Attempts: 3}); err != nil {
		t.Fatalf("SetSent: %v", err)
	}

	status, info, _, err := s.Get("retry@example.com")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if status != StatusSent || info.Attempts != 3 || info.LastError != "" {
		t.Errorf("status=%q info=%+v, want the sent record to replace the failed one", status, info)
	}
}

// TestLoadSentSetAfterPartialRun mirrors resume state after a run that ended
// mid-campaign: some addresses sent, some failed, some never attempted.
func TestLoadSentSetAfterPartialRun(t *testing.T) {
	s, _ := openTestStore(t)

	sentEmails := []string{"a@example.com", "b@example.com", "c@example.com"}
	failedEmails := []string{"d@example.com", "e@example.com"}
	untouched := []string{"f@example.com", "g@example.com"}

	for _, e := range sentEmails {
		if err := s.SetSent(e, StatusInfo{Attempts: 1}); err != nil {
			t.Fatalf("SetSent(%s): %v", e, err)
		}
	}
	for _, e := range failedEmails {
		if err := s.SetFailed(e, StatusInfo{Attempts: 3, LastError: "exhausted"}); err != nil {
			t.Fatalf("SetFailed(%s): %v", e, err)
		}
	}

	sent, err := s.LoadSentSet()
	if err != nil {
		t.Fatalf("LoadSentSet: %v", err)
	}
	if len(sent) != len(sentEmails) {
		t.Fatalf("sent set size = %d, want %d (%v)", len(sent), len(sentEmails), sent)
	}
	for _, e := range sentEmails {
		if _, ok := sent[e]; !ok {
			t.Errorf("sent set is missing %q", e)
		}
	}
	// A failed address must be absent so it is reported, and an untouched one
	// absent so it is attempted on resume.
	for _, e := range append(append([]string{}, failedEmails...), untouched...) {
		if _, ok := sent[e]; ok {
			t.Errorf("sent set unexpectedly contains %q", e)
		}
	}
}

func TestLoadSentSetEmpty(t *testing.T) {
	s, _ := openTestStore(t)

	sent, err := s.LoadSentSet()
	if err != nil {
		t.Fatalf("LoadSentSet: %v", err)
	}
	if len(sent) != 0 {
		t.Errorf("sent set = %v, want empty for a fresh store", sent)
	}
}

func TestExportFailed(t *testing.T) {
	s, _ := openTestStore(t)

	ts := time.Date(2026, 7, 26, 10, 30, 0, 0, time.UTC)
	if err := s.SetSent("sent@example.com", StatusInfo{Name: "Sent", Attempts: 1, UpdatedAt: ts}); err != nil {
		t.Fatalf("SetSent: %v", err)
	}
	failures := map[string]StatusInfo{
		"fail1@example.com": {Name: "Alice", Attempts: 3, LastError: "connection refused", UpdatedAt: ts},
		"fail2@example.com": {Name: "Bob, Jr.", Attempts: 5, LastError: `rejected: "bad recipient"`, UpdatedAt: ts},
	}
	for email, info := range failures {
		if err := s.SetFailed(email, info); err != nil {
			t.Fatalf("SetFailed(%s): %v", email, err)
		}
	}

	var buf strings.Builder
	if err := s.ExportFailed(&buf); err != nil {
		t.Fatalf("ExportFailed: %v", err)
	}

	rows, err := csv.NewReader(strings.NewReader(buf.String())).ReadAll()
	if err != nil {
		t.Fatalf("failed-report is not well-formed CSV: %v\n%s", err, buf.String())
	}
	if len(rows) != len(failures)+1 {
		t.Fatalf("got %d CSV rows, want %d (header + failures)", len(rows), len(failures)+1)
	}
	wantHeader := []string{"email", "name", "attempts", "last_error", "updated_at"}
	for i, h := range wantHeader {
		if rows[0][i] != h {
			t.Errorf("header[%d] = %q, want %q", i, rows[0][i], h)
		}
	}

	for _, row := range rows[1:] {
		want, ok := failures[row[0]]
		if !ok {
			t.Errorf("unexpected row for %q (only failed records belong in the report)", row[0])
			continue
		}
		if row[1] != want.Name {
			t.Errorf("%s: name = %q, want %q", row[0], row[1], want.Name)
		}
		if row[2] != fmt.Sprint(want.Attempts) {
			t.Errorf("%s: attempts = %q, want %d", row[0], row[2], want.Attempts)
		}
		if row[3] != want.LastError {
			t.Errorf("%s: last_error = %q, want %q", row[0], row[3], want.LastError)
		}
		got, err := time.Parse(time.RFC3339Nano, row[4])
		if err != nil {
			t.Errorf("%s: updated_at %q is not RFC3339: %v", row[0], row[4], err)
		} else if !got.Equal(ts) {
			t.Errorf("%s: updated_at = %v, want %v", row[0], got, ts)
		}
	}
}

func TestExportFailedNoFailures(t *testing.T) {
	s, _ := openTestStore(t)

	if err := s.SetSent("sent@example.com", StatusInfo{Attempts: 1}); err != nil {
		t.Fatalf("SetSent: %v", err)
	}

	var buf strings.Builder
	if err := s.ExportFailed(&buf); err != nil {
		t.Fatalf("ExportFailed: %v", err)
	}

	rows, err := csv.NewReader(strings.NewReader(buf.String())).ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(rows) != 1 {
		t.Errorf("got %d rows, want just the header when nothing failed", len(rows))
	}
}

// TestConcurrentSetSent is the load-bearing test for the plan's central
// assumption: workers call SetSent directly and concurrently, with no external
// mutex or writer goroutine, relying on bbolt to serialize Update internally.
// If that assumption is wrong, writes are lost or the file is corrupted here.
func TestConcurrentSetSent(t *testing.T) {
	s, _ := openTestStore(t)

	const goroutines = 100
	emails := make([]string, goroutines)
	for i := range emails {
		emails[i] = fmt.Sprintf("worker%03d@example.com", i)
	}

	start := make(chan struct{})
	errs := make(chan error, goroutines)
	var wg sync.WaitGroup
	for i, email := range emails {
		wg.Add(1)
		go func(i int, email string) {
			defer wg.Done()
			<-start
			if err := s.SetSent(email, StatusInfo{
				Name:      fmt.Sprintf("Worker %d", i),
				Attempts:  i%3 + 1,
				UpdatedAt: time.Now().UTC(),
			}); err != nil {
				errs <- err
			}
		}(i, email)
	}
	close(start)
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("concurrent SetSent: %v", err)
	}

	sent, err := s.LoadSentSet()
	if err != nil {
		t.Fatalf("LoadSentSet: %v", err)
	}
	if len(sent) != goroutines {
		t.Fatalf("sent set size = %d, want %d — writes were lost", len(sent), goroutines)
	}
	for i, email := range emails {
		if _, ok := sent[email]; !ok {
			t.Errorf("sent set is missing %q", email)
		}
		status, info, found, err := s.Get(email)
		if err != nil {
			t.Fatalf("Get(%s): %v", email, err)
		}
		if !found || status != StatusSent {
			t.Errorf("%s: status=%q found=%v, want a sent record", email, status, found)
			continue
		}
		// Each goroutine wrote a distinct payload; mismatched fields would mean
		// records were interleaved or partially written.
		if wantName := fmt.Sprintf("Worker %d", i); info.Name != wantName {
			t.Errorf("%s: name = %q, want %q — record corruption", email, info.Name, wantName)
		}
		if wantAttempts := i%3 + 1; info.Attempts != wantAttempts {
			t.Errorf("%s: attempts = %d, want %d — record corruption", email, info.Attempts, wantAttempts)
		}
	}
}

// TestConcurrentMixedOperations runs writers of both statuses alongside readers,
// the way the pipeline actually exercises the store.
func TestConcurrentMixedOperations(t *testing.T) {
	s, _ := openTestStore(t)

	const writers = 50
	var wg sync.WaitGroup
	errs := make(chan error, writers*3)

	for i := 0; i < writers; i++ {
		wg.Add(3)
		go func(i int) {
			defer wg.Done()
			if err := s.SetSent(fmt.Sprintf("ok%03d@example.com", i), StatusInfo{Attempts: 1}); err != nil {
				errs <- err
			}
		}(i)
		go func(i int) {
			defer wg.Done()
			if err := s.SetFailed(fmt.Sprintf("bad%03d@example.com", i), StatusInfo{Attempts: 3, LastError: "boom"}); err != nil {
				errs <- err
			}
		}(i)
		go func(i int) {
			defer wg.Done()
			if _, _, _, err := s.Get(fmt.Sprintf("ok%03d@example.com", i)); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("concurrent operation: %v", err)
	}

	sent, err := s.LoadSentSet()
	if err != nil {
		t.Fatalf("LoadSentSet: %v", err)
	}
	if len(sent) != writers {
		t.Errorf("sent set size = %d, want %d", len(sent), writers)
	}

	var buf strings.Builder
	if err := s.ExportFailed(&buf); err != nil {
		t.Fatalf("ExportFailed: %v", err)
	}
	rows, err := csv.NewReader(strings.NewReader(buf.String())).ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(rows) != writers+1 {
		t.Errorf("failed-report has %d rows, want %d", len(rows), writers+1)
	}
}

// TestCloseAndReopen is the store-level resume scenario: everything committed
// before the process ended must still be there when a fresh run opens the same
// file, which is what keeps a resumed campaign from double-sending.
func TestCloseAndReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "resume.db")

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ts := time.Date(2026, 7, 26, 9, 0, 0, 0, time.UTC)
	if err := s.SetSent("kept@example.com", StatusInfo{Name: "Kept", Attempts: 1, UpdatedAt: ts}); err != nil {
		t.Fatalf("SetSent: %v", err)
	}
	if err := s.SetFailed("lost@example.com", StatusInfo{Name: "Lost", Attempts: 3, LastError: "gave up", UpdatedAt: ts}); err != nil {
		t.Fatalf("SetFailed: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()

	sent, err := reopened.LoadSentSet()
	if err != nil {
		t.Fatalf("LoadSentSet after reopen: %v", err)
	}
	if len(sent) != 1 {
		t.Fatalf("sent set = %v, want exactly kept@example.com", sent)
	}
	if _, ok := sent["kept@example.com"]; !ok {
		t.Error("sent set lost kept@example.com across reopen — a resume would resend it")
	}

	status, info, found, err := reopened.Get("kept@example.com")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !found || status != StatusSent || info.Name != "Kept" || !info.UpdatedAt.Equal(ts) {
		t.Errorf("kept record after reopen: status=%q info=%+v found=%v", status, info, found)
	}

	status, info, found, err = reopened.Get("lost@example.com")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !found || status != StatusFailed || info.Attempts != 3 || info.LastError != "gave up" {
		t.Errorf("failed record after reopen: status=%q info=%+v found=%v", status, info, found)
	}

	// New writes must land alongside the pre-existing ones, not replace them.
	if err := reopened.SetSent("second-run@example.com", StatusInfo{Attempts: 1}); err != nil {
		t.Fatalf("SetSent after reopen: %v", err)
	}
	sent, err = reopened.LoadSentSet()
	if err != nil {
		t.Fatalf("LoadSentSet: %v", err)
	}
	if len(sent) != 2 {
		t.Errorf("sent set size = %d, want 2 after the resumed run added one", len(sent))
	}
}
