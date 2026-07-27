package ratelimit

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestLimiter_EnforcesRateUnderConcurrency(t *testing.T) {
	const (
		ratePerSec = 200.0
		n          = 100
	)
	l := NewLimiter(ratePerSec)
	ctx := context.Background()

	var wg sync.WaitGroup
	start := time.Now()
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := l.Wait(ctx); err != nil {
				t.Errorf("Wait returned error: %v", err)
			}
		}()
	}
	wg.Wait()
	elapsed := time.Since(start)

	expected := time.Duration(float64(n) / ratePerSec * float64(time.Second))
	// Allow generous tolerance for CI scheduling jitter: between 50% and
	// 250% of the expected duration.
	minElapsed := expected / 2
	maxElapsed := expected * 5 / 2

	if elapsed < minElapsed {
		t.Errorf("elapsed %v too fast for rate %v/sec over %d calls (expected ~%v)", elapsed, ratePerSec, n, expected)
	}
	if elapsed > maxElapsed {
		t.Errorf("elapsed %v too slow for rate %v/sec over %d calls (expected ~%v)", elapsed, ratePerSec, n, expected)
	}
}

func TestLimiter_ContextCancellation(t *testing.T) {
	l := NewLimiter(0.001) // effectively one token available very rarely
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	// First call consumes the initial burst token immediately.
	if err := l.Wait(context.Background()); err != nil {
		t.Fatalf("initial Wait failed: %v", err)
	}

	// Second call should block long enough for the context to expire.
	err := l.Wait(ctx)
	if err == nil {
		t.Fatal("expected context deadline error, got nil")
	}
}
