package main

import (
	"context"

	"github.com/mtjikuzu/civiclevy/internal/clearance"
)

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
