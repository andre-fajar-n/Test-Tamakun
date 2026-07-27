// Package mock provides a simulated EmailProvider for testing and benchmarking.
package mock

import (
	"context"
	"errors"
	"math/rand"
	"sync"
	"sync/atomic"
	"time"
)

// MockProvider simulates an email provider with configurable latency and
// failure rate. It is safe for concurrent use by multiple goroutines: access
// to Rand (whose methods are not concurrency-safe on their own) is guarded
// internally.
type MockProvider struct {
	Latency     time.Duration
	FailureRate float64
	Rand        *rand.Rand

	mu        sync.Mutex
	sendCount int64
}

// NewMockProvider creates a MockProvider with its own seeded random source,
// producing reproducible results across benchmark runs for a given seed.
func NewMockProvider(latency time.Duration, failureRate float64, seed int64) *MockProvider {
	return &MockProvider{
		Latency:     latency,
		FailureRate: failureRate,
		Rand:        rand.New(rand.NewSource(seed)),
	}
}

// Send simulates sending an email: it waits for Latency (cancellable via
// ctx), increments the send counter, then fails with probability
// FailureRate.
func (m *MockProvider) Send(ctx context.Context, to, subject, body string) error {
	if m.Latency > 0 {
		timer := time.NewTimer(m.Latency)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	atomic.AddInt64(&m.sendCount, 1)

	if m.FailureRate > 0 {
		m.mu.Lock()
		roll := m.Rand.Float64()
		m.mu.Unlock()
		if roll < m.FailureRate {
			return errors.New("simulated provider failure")
		}
	}
	return nil
}

// SendCount returns the total number of Send calls made so far.
func (m *MockProvider) SendCount() int {
	return int(atomic.LoadInt64(&m.sendCount))
}
