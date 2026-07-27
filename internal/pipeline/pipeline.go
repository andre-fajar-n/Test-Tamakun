// Package pipeline wires the streaming CSV reader, the validate/dedup filter,
// and the bounded worker pool into a single resumable campaign run.
//
// # Channel and goroutine lifecycle
//
// Ownership is explicit; no stage closes a channel it does not own.
//
//  1. csvstream.Stream owns customers and errs. It closes both when the file
//     is exhausted, on a fatal error, or when ctx is done. Its send selects on
//     ctx.Done, so it never blocks after consumers stop reading.
//  2. The filter goroutine owns filtered (buffered workers*2). It reads
//     customers until that channel closes, and closes filtered from a defer —
//     which therefore also runs on the early ctx.Done return path.
//  3. Each of Workers worker goroutines ranges over filtered and exits when it
//     closes (or immediately once ctx is done). A sync.WaitGroup tracks them.
//  4. A watcher goroutine drains errs and records the first stream error. It
//     signals completion by closing streamDone, so the error is read only after
//     a happens-before edge, never concurrently.
//
// Run returns after the workers, the filter, and the watcher have all exited,
// so no goroutine outlives the call.
//
// # Checkpoint writes
//
// store.SetSent/SetFailed are synchronous, fully-committed bbolt transactions
// and are called from the worker goroutine as the very next step after the
// send outcome is known. There is deliberately no batching, queue, or writer
// goroutine layered on top: any such buffer widens the crash window in which a
// delivered email is not yet recorded, which is exactly the duplicate-send bug
// this design exists to avoid.
package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"text/template"
	"time"

	"emailcampaign/internal/campaign"
	"emailcampaign/internal/csvstream"
	"emailcampaign/internal/metrics"
	"emailcampaign/internal/model"
	"emailcampaign/internal/provider"
	"emailcampaign/internal/ratelimit"
	"emailcampaign/internal/retry"
	"emailcampaign/internal/store"
	"emailcampaign/internal/validate"
)

// Config holds everything a run needs. The caller owns the lifetime of every
// referenced component: Run does not close the store, stop the reporter, or
// print the summary.
type Config struct {
	// CSVPath is the input file, streamed row by row.
	CSVPath string
	// Campaign supplies the email subject.
	Campaign *campaign.Campaign
	// Template is the body template already parsed by campaign.Validate, so
	// the per-recipient render never re-parses it.
	Template *template.Template

	Store    store.CheckpointStore
	Provider provider.EmailProvider
	Limiter  *ratelimit.Limiter

	// Workers is the size of the send pool; values below 1 are treated as 1.
	Workers int
	// MaxAttempts is the total number of send attempts per recipient,
	// including the first; values below 1 are treated as 1.
	MaxAttempts int
	// RetryBase and RetryMax bound the exponential backoff between attempts.
	RetryBase time.Duration
	RetryMax  time.Duration

	Metrics *metrics.Metrics
	Logger  *slog.Logger
}

// Run streams the CSV, filters and deduplicates it against the checkpoint
// store, and sends the campaign through the bounded worker pool. It returns
// only after every goroutine it started has exited, and reports a fatal stream
// error (such as an unreadable CSV) as its own error.
//
// Cancelling ctx stops the run: no new work is picked up, in-flight sends are
// abandoned, and recipients whose outcome is unknown are left absent from the
// store so a later run reattempts them.
func Run(ctx context.Context, cfg Config) error {
	if cfg.Workers < 1 {
		cfg.Workers = 1
	}
	if cfg.MaxAttempts < 1 {
		cfg.MaxAttempts = 1
	}

	alreadySent, err := cfg.Store.LoadSentSet()
	if err != nil {
		return fmt.Errorf("pipeline: load resume set: %w", err)
	}
	cfg.Logger.Info("resume set loaded", "already_sent", len(alreadySent))

	customers, errs := csvstream.Stream(ctx, cfg.CSVPath)

	var streamErr error
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		for e := range errs {
			if streamErr == nil {
				streamErr = e
			}
		}
	}()

	filtered := make(chan model.Customer, cfg.Workers*2)
	var filterWG sync.WaitGroup
	filterWG.Add(1)
	go func() {
		defer filterWG.Done()
		defer close(filtered)
		cfg.filter(ctx, customers, filtered, alreadySent)
	}()

	var workerWG sync.WaitGroup
	for i := 0; i < cfg.Workers; i++ {
		workerWG.Add(1)
		go func() {
			defer workerWG.Done()
			for c := range filtered {
				if ctx.Err() != nil {
					return
				}
				cfg.send(ctx, c)
			}
		}()
	}

	workerWG.Wait()
	filterWG.Wait()
	<-streamDone

	if streamErr != nil {
		return fmt.Errorf("pipeline: read %s: %w", cfg.CSVPath, streamErr)
	}
	return nil
}

// filter normalizes and validates each streamed record and drops the ones no
// worker should see: syntactically invalid addresses, addresses already marked
// sent in a previous run, and repeats within this run. Every record read is
// counted exactly once here, so total is the number of CSV rows seen and the
// workers never touch the total counter.
func (cfg Config) filter(ctx context.Context, in <-chan model.Customer, out chan<- model.Customer, alreadySent map[string]struct{}) {
	seen := make(map[string]struct{})

	for c := range in {
		cfg.Metrics.IncTotal()

		email := validate.Normalize(c.Email)
		if !validate.IsValid(email) {
			cfg.Metrics.IncInvalid()
			cfg.Logger.Debug("skipping invalid email", "email", c.Email)
			continue
		}

		if _, ok := alreadySent[email]; ok {
			cfg.Metrics.IncDuplicate()
			continue
		}
		if _, ok := seen[email]; ok {
			cfg.Metrics.IncDuplicate()
			continue
		}
		seen[email] = struct{}{}

		select {
		case out <- model.Customer{Name: c.Name, Email: email}:
		case <-ctx.Done():
			return
		}
	}
}

// send performs the full per-recipient sequence: rate-limit, render, send with
// retries, then record the outcome. It recovers from a panicking provider so a
// single bad recipient can neither kill the worker nor strand the WaitGroup.
func (cfg Config) send(ctx context.Context, c model.Customer) {
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		cfg.Logger.Error("recovered panic while sending", "email", c.Email, "panic", r)
		cfg.Metrics.IncFail()
		cfg.record(cfg.Store.SetFailed, c, store.StatusInfo{
			Name:      c.Name,
			LastError: fmt.Sprintf("panic during send: %v", r),
		})
	}()

	if err := cfg.Limiter.Wait(ctx); err != nil {
		return
	}

	body, err := campaign.Render(cfg.Template, c)
	if err != nil {
		cfg.Logger.Error("render failed", "email", c.Email, "error", err)
		cfg.Metrics.IncFail()
		cfg.record(cfg.Store.SetFailed, c, store.StatusInfo{
			Name:      c.Name,
			LastError: err.Error(),
		})
		return
	}

	attempts := 0
	err = retry.Do(ctx, cfg.MaxAttempts, cfg.RetryBase, cfg.RetryMax, func() error {
		attempts++
		return cfg.Provider.Send(ctx, c.Email, cfg.Campaign.Title, body)
	})

	if err == nil {
		cfg.Metrics.IncSuccess()
		cfg.record(cfg.Store.SetSent, c, store.StatusInfo{Name: c.Name, Attempts: attempts})
		return
	}

	// A run cut short mid-send leaves the recipient absent from the store
	// rather than marked failed: the outcome is genuinely unknown, and absent
	// is the state that lets a later run reattempt it.
	if ctx.Err() != nil {
		cfg.Logger.Warn("send abandoned before completion", "email", c.Email, "attempts", attempts)
		return
	}

	cfg.Metrics.IncFail()
	cfg.record(cfg.Store.SetFailed, c, store.StatusInfo{
		Name:      c.Name,
		Attempts:  attempts,
		LastError: err.Error(),
	})
}

// record applies a checkpoint write and logs a failure to persist it. A lost
// write is not fatal to the run, but it is the one condition that can cause a
// later run to resend, so it is reported loudly.
func (cfg Config) record(write func(string, store.StatusInfo) error, c model.Customer, info store.StatusInfo) {
	if err := write(c.Email, info); err != nil {
		cfg.Logger.Error("checkpoint write failed", "email", c.Email, "error", err)
	}
}
