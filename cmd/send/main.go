// Command send runs a bulk email campaign against a CSV of recipients.
//
// Re-running the same command against the same --state-db resumes: recipients
// already recorded as sent are skipped, so a crashed or interrupted run can be
// restarted without resending.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"emailcampaign/internal/campaign"
	"emailcampaign/internal/logging"
	"emailcampaign/internal/metrics"
	"emailcampaign/internal/model"
	"emailcampaign/internal/pipeline"
	"emailcampaign/internal/provider/mock"
	"emailcampaign/internal/ratelimit"
	"emailcampaign/internal/store"
)

// Backoff bounds for the per-recipient retry sequence. They are not exposed as
// flags because --max-retries is the knob that actually changes behaviour.
const (
	retryBase = 100 * time.Millisecond
	retryMax  = 5 * time.Second

	reportInterval = 5 * time.Second
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		csvPath      = flag.String("csv", "", "path to the recipient CSV (name,email) (required)")
		campaignPath = flag.String("campaign", "", "path to the campaign YAML config (required)")
		stateDB      = flag.String("state-db", "state.db", "path to the bbolt checkpoint database used for resume")
		workers      = flag.Int("workers", 50, "number of concurrent send workers")
		ratePerSec   = flag.Float64("rate-per-sec", 100, "shared send rate limit, in emails per second")
		maxRetries   = flag.Int("max-retries", 5, "total send attempts per recipient, including the first")
		seed         = flag.Int64("seed", 42, "RNG seed for the mock provider, for reproducible runs")
		failedReport = flag.String("failed-report", "failed.csv", "path to write the CSV report of exhausted failures")
		latency      = flag.Duration("latency", 10*time.Millisecond, "simulated per-send latency of the mock provider")
		failureRate  = flag.Float64("failure-rate", 0.05, "simulated failure probability of the mock provider (0-1)")
	)
	flag.Parse()

	if *csvPath == "" || *campaignPath == "" {
		flag.Usage()
		return errors.New("--csv and --campaign are required")
	}

	// Logs go to stderr so stdout carries only the final summary line and can
	// be piped without JSON noise.
	logger := logging.New(logging.Options{Level: slog.LevelInfo, Writer: os.Stderr})

	// A caught SIGINT/SIGTERM cancels the root context, which stops the CSV
	// stream and lets the pipeline unwind instead of dying mid-write. SIGKILL
	// cannot be caught; that case is covered by the checkpoint store's
	// synchronous per-email writes, not by this handler.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Load and validate the campaign before touching the store or the
	// provider, so a broken template fails the run before any email is sent.
	camp, err := campaign.Load(*campaignPath)
	if err != nil {
		return err
	}
	tmpl, err := campaign.Validate(camp.BodyTemplate, model.Customer{Name: "Sample", Email: "sample@example.com"})
	if err != nil {
		return fmt.Errorf("campaign template is invalid: %w", err)
	}

	st, err := store.Open(*stateDB)
	if err != nil {
		return err
	}
	defer st.Close()

	m := metrics.New()
	reporter := metrics.NewReporter(m, logger, reportInterval).Start(ctx)

	logger.Info("starting campaign",
		"csv", *csvPath,
		"campaign", *campaignPath,
		"state_db", *stateDB,
		"workers", *workers,
		"rate_per_sec", *ratePerSec,
		"max_retries", *maxRetries,
	)

	runErr := pipeline.Run(ctx, pipeline.Config{
		CSVPath:     *csvPath,
		Campaign:    camp,
		Template:    tmpl,
		Store:       st,
		Provider:    mock.NewMockProvider(*latency, *failureRate, *seed),
		Limiter:     ratelimit.NewLimiter(*ratePerSec),
		Workers:     *workers,
		MaxAttempts: *maxRetries,
		RetryBase:   retryBase,
		RetryMax:    retryMax,
		Metrics:     m,
		Logger:      logger,
	})

	reporter.Stop()

	summary := m.Summary()
	logger.Info("campaign finished", "summary", summary)
	fmt.Println(summary)

	if err := writeFailedReport(*failedReport, st); err != nil {
		return errors.Join(runErr, err)
	}
	logger.Info("failed report written", "path", *failedReport)

	return runErr
}

func writeFailedReport(path string, st *store.Store) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create failed report %q: %w", path, err)
	}
	defer f.Close()

	if err := st.ExportFailed(f); err != nil {
		return err
	}
	return nil
}
