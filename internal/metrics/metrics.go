// Package metrics tracks run-wide counters and reports throughput for the
// email campaign sender.
package metrics

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// Metrics holds atomic counters for a single run. All Inc* methods are
// safe for concurrent use by multiple worker goroutines.
type Metrics struct {
	startTime time.Time

	total     atomic.Int64
	success   atomic.Int64
	fail      atomic.Int64
	invalid   atomic.Int64
	duplicate atomic.Int64
}

// New creates a Metrics with its start time set to now, for elapsed/
// throughput calculations.
func New() *Metrics {
	return &Metrics{startTime: time.Now()}
}

func (m *Metrics) IncTotal()     { m.total.Add(1) }
func (m *Metrics) IncSuccess()   { m.success.Add(1) }
func (m *Metrics) IncFail()      { m.fail.Add(1) }
func (m *Metrics) IncInvalid()   { m.invalid.Add(1) }
func (m *Metrics) IncDuplicate() { m.duplicate.Add(1) }

// Counts returns the current value of every counter.
func (m *Metrics) Counts() (total, success, fail, invalid, duplicate int64) {
	return m.total.Load(), m.success.Load(), m.fail.Load(), m.invalid.Load(), m.duplicate.Load()
}

// Elapsed returns the time elapsed since the Metrics was created.
func (m *Metrics) Elapsed() time.Duration {
	return time.Since(m.startTime)
}

// Throughput returns processed-total-per-second, based on elapsed time
// since the Metrics was created.
func (m *Metrics) Throughput() float64 {
	elapsed := m.Elapsed().Seconds()
	if elapsed <= 0 {
		return 0
	}
	return float64(m.total.Load()) / elapsed
}

// Summary returns a human-readable final report suitable for printing at
// the end of a run.
func (m *Metrics) Summary() string {
	total, success, fail, invalid, duplicate := m.Counts()
	return fmt.Sprintf(
		"total=%d success=%d fail=%d invalid=%d duplicate=%d elapsed=%s throughput=%.2f/s",
		total, success, fail, invalid, duplicate,
		m.Elapsed().Round(time.Millisecond), m.Throughput(),
	)
}

// Reporter periodically logs progress/throughput for a Metrics while a run
// is in flight.
type Reporter struct {
	metrics  *Metrics
	logger   *slog.Logger
	interval time.Duration

	stop chan struct{}
	wg   sync.WaitGroup
}

// NewReporter creates a Reporter that logs metrics progress at interval
// using logger, once Start is called.
func NewReporter(metrics *Metrics, logger *slog.Logger, interval time.Duration) *Reporter {
	return &Reporter{
		metrics:  metrics,
		logger:   logger,
		interval: interval,
		stop:     make(chan struct{}),
	}
}

// Start launches the reporter's background goroutine, which logs a
// progress line every interval until ctx is canceled or Stop is called.
func (r *Reporter) Start(ctx context.Context) *Reporter {
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		ticker := time.NewTicker(r.interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				total, success, fail, invalid, duplicate := r.metrics.Counts()
				r.logger.Info("progress",
					"total", total,
					"success", success,
					"fail", fail,
					"invalid", invalid,
					"duplicate", duplicate,
					"throughput_per_sec", r.metrics.Throughput(),
				)
			case <-ctx.Done():
				return
			case <-r.stop:
				return
			}
		}
	}()
	return r
}

// Stop signals the reporter's background goroutine to exit and blocks
// until it has done so. It must not be called more than once.
func (r *Reporter) Stop() {
	close(r.stop)
	r.wg.Wait()
}
