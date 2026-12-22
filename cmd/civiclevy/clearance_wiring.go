package main

import (
	"context"
	"log/slog"

	"github.com/mtjikuzu/civiclevy/internal/clearance"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// buildClearance configures the task-notice service used by the HTTP surface
// and the daily escalation job.
func buildClearance(st *store.Store, pack *countrypack.Pack, c clock.Clock,
	logger *slog.Logger) *clearance.Service {
	return clearance.NewService(st, pack, c, clearance.WithLogger(logger))
}

// clearanceDailyJob adapts the clearance escalation pass to the scheduler.
type clearanceDailyJob struct {
	svc *clearance.Service
}

func (j clearanceDailyJob) Name() string { return "task_notice_escalation" }

func (j clearanceDailyJob) RunDaily(ctx context.Context, requestID string) error {
	if j.svc == nil {
		return nil
	}
	_, err := j.svc.RunScheduledDaily(ctx, requestID)
	return err
}
