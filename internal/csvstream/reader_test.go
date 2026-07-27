package csvstream

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeTempCSV(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "customers.csv")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("failed to write temp CSV: %v", err)
	}
	return path
}

func TestStream_BasicAndMalformedRows(t *testing.T) {
	content := "name,email\n" +
		"Ada Lovelace,ada@example.com\n" +
		"malformed,row,with,too,many,columns\n" +
		"Grace Hopper,grace@example.com\n"
	path := writeTempCSV(t, content)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	customers, errs := Stream(ctx, path)

	var got []string
	for c := range customers {
		got = append(got, c.Email)
	}
	for err := range errs {
		t.Fatalf("unexpected fatal error: %v", err)
	}

	want := []string{"ada@example.com", "grace@example.com"}
	if len(got) != len(want) {
		t.Fatalf("got %d customers, want %d: %v", len(got), len(want), got)
	}
	for i, email := range want {
		if got[i] != email {
			t.Errorf("customer[%d] = %q, want %q", i, got[i], email)
		}
	}
}

func TestStream_ContextCancellation(t *testing.T) {
	content := "name,email\n" +
		"Ada Lovelace,ada@example.com\n" +
		"Grace Hopper,grace@example.com\n" +
		"Alan Turing,alan@example.com\n"
	path := writeTempCSV(t, content)

	ctx, cancel := context.WithCancel(context.Background())
	customers, errs := Stream(ctx, path)

	cancel()

	done := make(chan struct{})
	go func() {
		for range customers {
		}
		for range errs {
		}
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Stream did not stop cleanly after context cancellation")
	}
}

func TestStream_NonexistentFile(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	customers, errs := Stream(ctx, "/nonexistent/path/customers.csv")

	for range customers {
		t.Fatal("expected no customers from a nonexistent file")
	}

	var gotErr error
	for err := range errs {
		gotErr = err
	}
	if gotErr == nil {
		t.Fatal("expected an error for a nonexistent file")
	}
}
