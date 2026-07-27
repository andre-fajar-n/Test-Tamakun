package pipeline

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"emailcampaign/internal/campaign"
	"emailcampaign/internal/logging"
	"emailcampaign/internal/metrics"
	"emailcampaign/internal/model"
	"emailcampaign/internal/provider"
	"emailcampaign/internal/provider/mock"
	"emailcampaign/internal/ratelimit"
	"emailcampaign/internal/store"
)

const bodyTemplate = "Hello {{.Name}}, this is a message for {{.Email}}."

// Environment variables used to drive the re-executed test binary that the
// crash-resume test kills with SIGKILL. See TestMain.
const (
	envCrashChild = "PIPELINE_CRASH_CHILD"
	envCrashCSV   = "PIPELINE_CRASH_CSV"
	envCrashDB    = "PIPELINE_CRASH_DB"
	envCrashAfter = "PIPELINE_CRASH_KILL_AFTER"
)

// TestMain re-purposes the test binary as the crashing child process. When the
// child environment variable is set it runs a single pipeline and never
// returns normally, so the parent can SIGKILL a real, separate process rather
// than simulating a crash with context cancellation.
func TestMain(m *testing.M) {
	if os.Getenv(envCrashChild) == "1" {
		runCrashChild()
		return
	}
	os.Exit(m.Run())
}

func TestRunFiltersInvalidAndDuplicateRecipients(t *testing.T) {
	rows := [][2]string{
		{"name", "email"},
	}
	unique := make([]string, 0, 10)
	for i := 1; i <= 10; i++ {
		email := fmt.Sprintf("user%d@example.com", i)
		unique = append(unique, email)
		rows = append(rows, [2]string{fmt.Sprintf("User %d", i), email})
	}
	// Duplicates, including ones that only match after normalization.
	rows = append(rows,
		[2]string{"User 1 again", " User1@Example.COM "},
		[2]string{"User 3 again", "user3@example.com"},
		[2]string{"User 7 again", "USER7@EXAMPLE.COM"},
	)
	// Malformed addresses that must never reach the provider.
	rows = append(rows,
		[2]string{"Bad 1", "not-an-email"},
		[2]string{"Bad 2", "@no-local-part.com"},
		[2]string{"Bad 3", ""},
	)

	csvPath := writeCSV(t, rows)
	st := openStore(t)
	p := mock.NewMockProvider(0, 0, 1)
	m := metrics.New()

	if err := Run(context.Background(), testConfig(t, csvPath, st, p, m, 4, 1)); err != nil {
		t.Fatalf("Run: %v", err)
	}

	total, success, fail, invalid, duplicate := m.Counts()
	if total != 16 {
		t.Errorf("total = %d, want 16 (10 unique + 3 duplicate + 3 invalid)", total)
	}
	if success != 10 {
		t.Errorf("success = %d, want 10", success)
	}
	if fail != 0 {
		t.Errorf("fail = %d, want 0", fail)
	}
	if invalid != 3 {
		t.Errorf("invalid = %d, want 3", invalid)
	}
	if duplicate != 3 {
		t.Errorf("duplicate = %d, want 3", duplicate)
	}
	if got := success + fail + invalid + duplicate; int64(got) != total {
		t.Errorf("success+fail+invalid+duplicate = %d, want total %d", got, total)
	}

	if got := p.SendCount(); got != 10 {
		t.Errorf("provider send count = %d, want 10 (one per unique valid recipient)", got)
	}

	sent, err := st.LoadSentSet()
	if err != nil {
		t.Fatalf("LoadSentSet: %v", err)
	}
	if len(sent) != len(unique) {
		t.Errorf("checkpoint holds %d sent entries, want %d", len(sent), len(unique))
	}
	for _, email := range unique {
		status, info, ok, err := st.Get(email)
		if err != nil {
			t.Fatalf("Get(%q): %v", email, err)
		}
		if !ok || status != store.StatusSent {
			t.Errorf("Get(%q) = %q, found=%v; want sent", email, status, ok)
		}
		if info.Attempts != 1 {
			t.Errorf("Get(%q).Attempts = %d, want 1", email, info.Attempts)
		}
	}

	if rows := exportedFailures(t, st); len(rows) != 0 {
		t.Errorf("failed report has %d rows, want 0: %v", len(rows), rows)
	}
}

func TestRunRecordsExhaustedFailures(t *testing.T) {
	const maxAttempts = 3

	rows := [][2]string{{"name", "email"}}
	for i := 1; i <= 6; i++ {
		rows = append(rows, [2]string{fmt.Sprintf("User %d", i), fmt.Sprintf("user%d@example.com", i)})
	}

	doomed := map[string]bool{
		"user2@example.com": true,
		"user5@example.com": true,
	}

	csvPath := writeCSV(t, rows)
	st := openStore(t)
	p := &selectiveFailer{failFor: doomed}
	m := metrics.New()

	if err := Run(context.Background(), testConfig(t, csvPath, st, p, m, 3, maxAttempts)); err != nil {
		t.Fatalf("Run: %v", err)
	}

	_, success, fail, _, _ := m.Counts()
	if success != 4 {
		t.Errorf("success = %d, want 4", success)
	}
	if fail != int64(len(doomed)) {
		t.Errorf("fail = %d, want %d", fail, len(doomed))
	}

	for email := range doomed {
		status, info, ok, err := st.Get(email)
		if err != nil {
			t.Fatalf("Get(%q): %v", email, err)
		}
		if !ok || status != store.StatusFailed {
			t.Fatalf("Get(%q) = %q, found=%v; want failed", email, status, ok)
		}
		if info.Attempts != maxAttempts {
			t.Errorf("Get(%q).Attempts = %d, want %d", email, info.Attempts, maxAttempts)
		}
		if info.LastError == "" {
			t.Errorf("Get(%q).LastError is empty, want the provider error", email)
		}
		if got := p.attempts(email); got != maxAttempts {
			t.Errorf("provider saw %d attempts for %q, want %d", got, email, maxAttempts)
		}
	}

	reported := exportedFailures(t, st)
	if len(reported) != len(doomed) {
		t.Fatalf("failed report has %d rows, want %d: %v", len(reported), len(doomed), reported)
	}
	for _, row := range reported {
		if !doomed[row[0]] {
			t.Errorf("failed report contains unexpected recipient %q", row[0])
		}
		if row[2] != strconv.Itoa(maxAttempts) {
			t.Errorf("failed report attempts for %q = %q, want %d", row[0], row[2], maxAttempts)
		}
	}
}

// TestRunResumesAfterSIGKILLWithoutDuplicates is the correctness test the whole
// design exists for. It kills a real child process mid-run with SIGKILL — no
// deferred cleanup, no context cancellation, no chance to flush anything — then
// resumes against the same checkpoint database and asserts that the number of
// provider.Send calls summed across both runs is exactly the number of unique
// valid recipients: zero duplicates, zero drops.
func TestRunResumesAfterSIGKILLWithoutDuplicates(t *testing.T) {
	const (
		uniqueCount = 20
		killAfter   = 7
	)

	rows := [][2]string{{"name", "email"}}
	unique := make([]string, 0, uniqueCount)
	for i := 1; i <= uniqueCount; i++ {
		email := fmt.Sprintf("user%02d@example.com", i)
		unique = append(unique, email)
		rows = append(rows, [2]string{fmt.Sprintf("User %d", i), email})
	}
	// The same noise the other tests use, so resume has to keep filtering.
	rows = append(rows,
		[2]string{"Dup", "USER03@EXAMPLE.COM"},
		[2]string{"Bad", "not-an-email"},
	)

	csvPath := writeCSV(t, rows)
	dbPath := filepath.Join(t.TempDir(), "crash.db")

	// Run 1: a separate process that SIGKILLs itself as it begins send number
	// killAfter+1. It runs with a single worker, so exactly killAfter sends
	// have completed and been checkpointed at the instant it dies.
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(),
		envCrashChild+"=1",
		envCrashCSV+"="+csvPath,
		envCrashDB+"="+dbPath,
		envCrashAfter+"="+strconv.Itoa(killAfter),
	)
	var childOutput strings.Builder
	cmd.Stdout = &childOutput
	cmd.Stderr = &childOutput

	err := cmd.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("child exited with %v, want a SIGKILL exit; output:\n%s", err, childOutput.String())
	}
	status, ok := exitErr.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("child exit status = %v, want signaled with SIGKILL; output:\n%s", exitErr, childOutput.String())
	}

	// The killed run committed exactly the sends it completed, and nothing more.
	crashed := openStoreAt(t, dbPath)
	sentAfterCrash, err := crashed.LoadSentSet()
	if err != nil {
		t.Fatalf("LoadSentSet after crash: %v", err)
	}
	if len(sentAfterCrash) != killAfter {
		t.Fatalf("checkpoint holds %d sent entries after crash, want %d", len(sentAfterCrash), killAfter)
	}

	// Run 2: a fresh pipeline over the same CSV and the same checkpoint DB.
	p := mock.NewMockProvider(0, 0, 7)
	m := metrics.New()
	if err := Run(context.Background(), testConfig(t, csvPath, crashed, p, m, 4, 3)); err != nil {
		t.Fatalf("resume Run: %v", err)
	}

	totalSends := killAfter + p.SendCount()
	if totalSends != uniqueCount {
		t.Errorf("total provider sends across both runs = %d (%d before crash + %d on resume), want %d — a mismatch means duplicate or dropped sends",
			totalSends, killAfter, p.SendCount(), uniqueCount)
	}

	_, _, _, _, duplicate := m.Counts()
	if duplicate != killAfter+1 {
		t.Errorf("resume duplicate count = %d, want %d (%d already sent + 1 in-CSV repeat)", duplicate, killAfter+1, killAfter)
	}

	for _, email := range unique {
		st, _, ok, err := crashed.Get(email)
		if err != nil {
			t.Fatalf("Get(%q): %v", email, err)
		}
		if !ok || (st != store.StatusSent && st != store.StatusFailed) {
			t.Errorf("Get(%q) = %q, found=%v; want a terminal status", email, st, ok)
		}
	}
}

func TestRunReportsUnreadableCSV(t *testing.T) {
	st := openStore(t)
	m := metrics.New()
	cfg := testConfig(t, filepath.Join(t.TempDir(), "missing.csv"), st, mock.NewMockProvider(0, 0, 1), m, 2, 1)

	err := Run(context.Background(), cfg)
	if err == nil {
		t.Fatal("Run returned nil, want the missing-file error")
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Run error = %v, want it to wrap os.ErrNotExist", err)
	}
}

// runCrashChild is the child-process entry point used by the crash-resume
// test. It sends with a single worker and kills itself, uncatchably, partway
// through.
func runCrashChild() {
	killAfter, err := strconv.Atoi(os.Getenv(envCrashAfter))
	if err != nil {
		fmt.Fprintln(os.Stderr, "crash child: bad kill-after:", err)
		os.Exit(2)
	}

	st, err := store.Open(os.Getenv(envCrashDB))
	if err != nil {
		fmt.Fprintln(os.Stderr, "crash child: open store:", err)
		os.Exit(2)
	}

	tmpl, err := campaign.Validate(bodyTemplate, model.Customer{Name: "Sample", Email: "sample@example.com"})
	if err != nil {
		fmt.Fprintln(os.Stderr, "crash child: validate template:", err)
		os.Exit(2)
	}

	cfg := Config{
		CSVPath:     os.Getenv(envCrashCSV),
		Campaign:    &campaign.Campaign{Title: "Crash Test", BodyTemplate: bodyTemplate},
		Template:    tmpl,
		Store:       st,
		Provider:    &suicideProvider{inner: mock.NewMockProvider(0, 0, 3), killAfter: int64(killAfter)},
		Limiter:     ratelimit.NewLimiter(10000),
		Workers:     1,
		MaxAttempts: 3,
		RetryBase:   time.Millisecond,
		RetryMax:    2 * time.Millisecond,
		Metrics:     metrics.New(),
		Logger:      logging.New(logging.Options{Writer: io.Discard}),
	}

	if err := Run(context.Background(), cfg); err != nil {
		fmt.Fprintln(os.Stderr, "crash child: run:", err)
		os.Exit(2)
	}
	// Reaching here means the CSV ran out before the kill point, which would
	// make the parent's assertions meaningless.
	fmt.Fprintln(os.Stderr, "crash child: finished without being killed")
	os.Exit(3)
}

// suicideProvider forwards the first killAfter sends and then SIGKILLs its own
// process instead of performing the next one, reproducing a hard crash at a
// deterministic point.
type suicideProvider struct {
	inner     provider.EmailProvider
	killAfter int64
	calls     atomic.Int64
}

func (p *suicideProvider) Send(ctx context.Context, to, subject, body string) error {
	if p.calls.Add(1) > p.killAfter {
		syscall.Kill(os.Getpid(), syscall.SIGKILL)
		// Unreachable in practice; parks this goroutine so the runtime cannot
		// report a deadlock in the microseconds before the signal lands.
		time.Sleep(time.Minute)
	}
	return p.inner.Send(ctx, to, subject, body)
}

// selectiveFailer always fails for a fixed set of recipients and records how
// many attempts each recipient received.
type selectiveFailer struct {
	failFor map[string]bool

	mu     sync.Mutex
	counts map[string]int
}

func (p *selectiveFailer) Send(ctx context.Context, to, subject, body string) error {
	p.mu.Lock()
	if p.counts == nil {
		p.counts = make(map[string]int)
	}
	p.counts[to]++
	p.mu.Unlock()

	if p.failFor[to] {
		return fmt.Errorf("simulated permanent failure for %s", to)
	}
	return nil
}

func (p *selectiveFailer) attempts(email string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.counts[email]
}

func testConfig(t *testing.T, csvPath string, st store.CheckpointStore, p provider.EmailProvider, m *metrics.Metrics, workers, maxAttempts int) Config {
	t.Helper()

	tmpl, err := campaign.Validate(bodyTemplate, model.Customer{Name: "Sample", Email: "sample@example.com"})
	if err != nil {
		t.Fatalf("campaign.Validate: %v", err)
	}

	return Config{
		CSVPath:     csvPath,
		Campaign:    &campaign.Campaign{Title: "Test Campaign", BodyTemplate: bodyTemplate},
		Template:    tmpl,
		Store:       st,
		Provider:    p,
		Limiter:     ratelimit.NewLimiter(10000),
		Workers:     workers,
		MaxAttempts: maxAttempts,
		RetryBase:   time.Millisecond,
		RetryMax:    2 * time.Millisecond,
		Metrics:     m,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func writeCSV(t *testing.T, rows [][2]string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "customers.csv")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create csv: %v", err)
	}
	defer f.Close()

	w := csv.NewWriter(f)
	for _, row := range rows {
		if err := w.Write([]string{row[0], row[1]}); err != nil {
			t.Fatalf("write csv row: %v", err)
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		t.Fatalf("flush csv: %v", err)
	}
	return path
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	return openStoreAt(t, filepath.Join(t.TempDir(), "state.db"))
}

func openStoreAt(t *testing.T, path string) *store.Store {
	t.Helper()

	st, err := store.Open(path)
	if err != nil {
		t.Fatalf("store.Open(%q): %v", path, err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// exportedFailures returns the data rows of the failed report, without the
// header.
func exportedFailures(t *testing.T, st *store.Store) [][]string {
	t.Helper()

	var buf strings.Builder
	if err := st.ExportFailed(&buf); err != nil {
		t.Fatalf("ExportFailed: %v", err)
	}

	rows, err := csv.NewReader(strings.NewReader(buf.String())).ReadAll()
	if err != nil {
		t.Fatalf("parse failed report: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("failed report is empty, want at least a header row")
	}
	return rows[1:]
}
