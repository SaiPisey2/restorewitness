package checks

import (
	"context"
	"time"

	"github.com/SaiPisey2/restorewitness/internal/config"
)

// RunWithRetry reruns a check until it passes, the deadline passes, or ctx ends; returns the last result and attempt count.
func RunWithRetry(ctx context.Context, env Env, c config.Check, deadline time.Time, interval time.Duration) (Result, int) {
	attempts := 0
	for {
		attempts++
		r := Run(ctx, env, c)
		if r.Status == StatusPass || ctx.Err() != nil || !time.Now().Add(interval).Before(deadline) {
			return r, attempts
		}
		select {
		case <-ctx.Done():
			return r, attempts
		case <-time.After(interval):
		}
	}
}
