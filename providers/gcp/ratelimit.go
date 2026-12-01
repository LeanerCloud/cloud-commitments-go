package gcp

import (
	"context"
	"fmt"
	"time"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/logging"
	"github.com/LeanerCloud/cloud-commitments-go/pkg/retry"
	"github.com/LeanerCloud/cloud-commitments-go/providers/gcp/services/computeengine"
)

// rateLimitBackoff bounds the retries of read-only GCP calls that were
// throttled: 4 attempts, 1s/2s/4s waits with jitter.
var rateLimitBackoff = retry.Config{
	MaxAttempts: 4,
	BaseDelay:   time.Second,
	MaxDelay:    8 * time.Second,
	Jitter:      true,
}

func (r *RecommendationsClientAdapter) backoffConfig() retry.Config {
	if r.backoff != nil {
		return *r.backoff
	}
	return rateLimitBackoff
}

// retryRateLimited runs a read-only call, retrying only throttle responses
// (computeengine.IsRateLimited) with bounded jittered backoff. Any other error
// is returned as-is on the first attempt; an exhausted budget returns an error
// wrapping the last throttle error, and ctx cancellation stops the wait.
func retryRateLimited[T any](ctx context.Context, cfg retry.Config, what string, call func(context.Context) (T, error)) (T, error) {
	var (
		out       T
		permanent error
	)
	cfg.OnAttempt = func(attempt int, prevErr error) {
		if prevErr != nil {
			logging.Debugf("GCP %s throttled, retrying (attempt %d of %d)", what, attempt, cfg.MaxAttempts)
		}
	}
	err := retry.Do(ctx, cfg, func(ctx context.Context, _ int) error {
		v, err := call(ctx)
		if err == nil {
			out = v
			return nil
		}
		if !computeengine.IsRateLimited(err) {
			permanent = err
			return fmt.Errorf("%w: %w", retry.ErrPermanent, err)
		}
		return err
	})
	if permanent != nil {
		var zero T
		return zero, permanent
	}
	if err != nil {
		var zero T
		return zero, err
	}
	return out, nil
}
