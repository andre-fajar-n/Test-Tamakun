// Package ratelimit provides a shared rate limiter for bounding outbound
// send throughput across worker goroutines.
package ratelimit

import (
	"context"

	"golang.org/x/time/rate"
)

// Limiter wraps golang.org/x/time/rate.Limiter to enforce a shared send rate
// across all workers.
type Limiter struct {
	limiter *rate.Limiter
}

// NewLimiter creates a Limiter allowing ratePerSec events per second, with a
// burst of 1.
func NewLimiter(ratePerSec float64) *Limiter {
	return &Limiter{limiter: rate.NewLimiter(rate.Limit(ratePerSec), 1)}
}

// Wait blocks until a rate limiter token is available or ctx is done.
func (l *Limiter) Wait(ctx context.Context) error {
	return l.limiter.Wait(ctx)
}
