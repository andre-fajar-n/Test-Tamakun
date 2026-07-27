// Package retry provides exponential-backoff retry with jitter.
package retry

import (
	"context"
	"math/rand"
	"time"
)

// Do calls fn, retrying on error with exponential backoff (base, base*2,
// base*4, ... capped at max) plus 0-50% jitter, up to maxAttempts total
// attempts. It returns nil on the first success, or the last error if all
// attempts are exhausted. It aborts early, returning ctx.Err(), if ctx is
// done while waiting between attempts.
func Do(ctx context.Context, maxAttempts int, base, max time.Duration, fn func() error) error {
	var lastErr error
	delay := base

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		lastErr = fn()
		if lastErr == nil {
			return nil
		}

		if attempt == maxAttempts {
			break
		}

		wait := delay + time.Duration(rand.Float64()*0.5*float64(delay))

		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}

		delay *= 2
		if delay > max {
			delay = max
		}
	}

	return lastErr
}
