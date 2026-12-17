package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

type dailyRunner interface {
	RunScheduledDaily(ctx context.Context, requestID string) (registration.DueWorkResult, error)
}

// startDailyScheduler catches up missed work on startup when the pack enables
// it, then runs the daily job at the pack's configured UTC time.
func startDailyScheduler(ctx context.Context, runner dailyRunner, pack *countrypack.Pack,
	c clock.Clock, logger *slog.Logger) {
	if runner == nil || pack == nil || c == nil {
		return
	}
	go func() {
		if pack.Scheduling.CatchUpOnStartup {
			result, err := runner.RunScheduledDaily(ctx, "startup-catch-up")
			logDailyRun(ctx, logger, "startup_catch_up", result, err)
		}
		for {
			now := c.Now().UTC()
			next, err := registration.NextDailyRun(now, pack.Scheduling.DailyRunAt)
			if err != nil {
				logger.ErrorContext(ctx, "daily scheduler configuration invalid", slog.Any("error", err))
				return
			}
			timer := time.NewTimer(next.Sub(now))
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
				requestID := "daily-run-" + next.Format("2006-01-02")
				result, runErr := runner.RunScheduledDaily(ctx, requestID)
				logDailyRun(ctx, logger, "daily_timer", result, runErr)
			}
		}
	}()
}

func logDailyRun(ctx context.Context, logger *slog.Logger, trigger string,
	result registration.DueWorkResult, err error) {
	if err != nil {
		logger.ErrorContext(ctx, "daily run failed",
			slog.String("trigger", trigger), slog.Any("error", err))
		return
	}
	logger.InfoContext(ctx, "daily run completed",
		slog.String("trigger", trigger),
		slog.String("date", result.Date),
		slog.Int("activated", result.ActivatedCount),
		slog.Int("dormant", result.DormantCount),
		slog.Bool("catch_up", result.CatchUp),
		slog.Bool("already_running", result.AlreadyRunning))
}
