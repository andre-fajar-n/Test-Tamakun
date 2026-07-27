package metrics

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"
)

func TestCountersAndSummary(t *testing.T) {
	m := New()

	m.IncTotal()
	m.IncTotal()
	m.IncTotal()
	m.IncSuccess()
	m.IncSuccess()
	m.IncFail()
	m.IncInvalid()
	m.IncDuplicate()

	total, success, fail, invalid, duplicate := m.Counts()
	if total != 3 || success != 2 || fail != 1 || invalid != 1 || duplicate != 1 {
		t.Fatalf("unexpected counts: total=%d success=%d fail=%d invalid=%d duplicate=%d",
			total, success, fail, invalid, duplicate)
	}

	summary := m.Summary()
	if summary == "" {
		t.Fatal("Summary() returned empty string")
	}
}

func TestReporterStartStop(t *testing.T) {
	m := New()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	r := NewReporter(m, logger, 5*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	r.Start(ctx)
	time.Sleep(20 * time.Millisecond)
	r.Stop()
}
