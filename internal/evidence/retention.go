package evidence

import (
	"context"
	"errors"
	"time"
)

// RunRetention performs one bounded cleanup immediately, then once per
// interval. A configured policy is required; this function never chooses a
// retention duration on behalf of the owner.
func RunRetention(ctx context.Context, registry *Registry, maxAge, interval time.Duration, batch int, reportError func(error)) error {
	if registry == nil {
		return errors.New("evidence registry is required")
	}
	if reportError == nil {
		return errors.New("evidence retention error reporter is required")
	}
	if maxAge <= 0 || maxAge > 10*365*24*time.Hour {
		return errors.New("evidence retention age must be between 1ns and 10 years")
	}
	if interval <= 0 {
		return errors.New("evidence retention interval must be positive")
	}
	if batch < 1 || batch > 5000 {
		return errors.New("evidence retention batch must be between 1 and 5000")
	}
	prune := func() {
		_, err := registry.PruneBeforeContext(ctx, time.Now().UTC().Add(-maxAge), batch)
		if err != nil && reportError != nil && !errors.Is(err, context.Canceled) {
			reportError(err)
		}
	}
	prune()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			prune()
		}
	}
}
