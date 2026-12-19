package daemon

import (
	"context"
	"log/slog"
	"time"
)

func startTrackerIntakeStartupRetry(ctx context.Context, startGate <-chan struct{}, check func(context.Context) error, logger *slog.Logger) <-chan struct{} {
	if check == nil {
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if startGate != nil {
			select {
			case <-ctx.Done():
				return
			case <-startGate:
			}
		}
		delay := time.Second
		for ctx.Err() == nil {
			err := check(ctx)
			if err == nil || ctx.Err() != nil {
				return
			}
			logger.Warn("tracker intake startup check deferred", "error", err)
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			delay = min(2*delay, 30*time.Second)
		}
	}()
	return done
}

func trackerIntakeStartupCheck(sessions any) func(context.Context) error {
	if startup, ok := sessions.(interface{ PrepareTrackerIntake(context.Context) error }); ok {
		return startup.PrepareTrackerIntake
	}
	return nil
}
