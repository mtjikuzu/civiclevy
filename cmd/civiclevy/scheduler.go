package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

type dailyRunner interface {
	RunScheduledDaily(ctx context.Context, requestID string) (registration.DueWorkResult, error)
}

// dailyJob is an additional job run alongside the registration daily pass.
type dailyJob interface {
	Name() string
	RunDaily(ctx context.Context, requestID string) error
}

// startDailyScheduler catches up missed work on startup when the pack enables
// it, then runs the daily jobs at the pack's configured UTC time.
func startDailyScheduler(ctx context.Context, runner dailyRunner, pack *countrypack.Pack,
	c clock.Clock, logger *slog.Logger, jobs ...dailyJob) {
	if runner == nil || pack == nil || c == nil {
		return
	}
	go func() {
		if pack.Scheduling.CatchUpOnStartup {
			result, err := runner.RunScheduledDaily(ctx, "startup-catch-up")
			logDailyRun(ctx, logger, "startup_catch_up", result, err)
			runDailyJobs(ctx, logger, "startup_catch_up", "startup-catch-up", jobs)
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
				runDailyJobs(ctx, logger, "daily_timer", requestID, jobs)
			}
		}
	}()
}

func runDailyJobs(ctx context.Context, logger *slog.Logger, trigger, requestID string, jobs []dailyJob) {
	for _, job := range jobs {
		if job == nil {
			continue
		}
		if err := job.RunDaily(ctx, requestID); err != nil {
			logger.ErrorContext(ctx, "daily job failed",
				slog.String("trigger", trigger),
				slog.String("job", job.Name()),
				slog.Any("error", err))
			continue
		}
		logger.InfoContext(ctx, "daily job completed",
			slog.String("trigger", trigger),
			slog.String("job", job.Name()))
	}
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

type hourlyJob interface {
	Name() string
	RunHourly(ctx context.Context, window time.Time) error
}

type hourlyJobFunc struct {
	name string
	run  func(context.Context, time.Time) error
}

func (j hourlyJobFunc) Name() string { return j.name }

func (j hourlyJobFunc) RunHourly(ctx context.Context, window time.Time) error {
	if j.run == nil {
		return nil
	}
	return j.run(ctx, window)
}

// paymentsDailyJobs binds the registered daily Payments jobs to the scheduler.
func paymentsDailyJobs(st *store.Store, pack *countrypack.Pack, c clock.Clock) []dailyJob {
	if st == nil || pack == nil || c == nil {
		return nil
	}
	return []dailyJob{
		payments.InstructionAnswerAlert{Store: st, Pack: pack, Clock: c},
		payments.PayoutAccountCooling{Store: st, Pack: pack, Clock: c},
		payments.RefundClock{Store: st, Pack: pack, Clock: c},
		payments.OrderExpiry{Store: st, Pack: pack, Clock: c},
		payments.PlanWatch{Store: st, Pack: pack, Clock: c},
		payments.ProviderSettlementWatch{Store: st, Pack: pack, Clock: c},
	}
}

// paymentsBackfillDailyJobs binds the jobs that query the ledger to the scheduler.
func paymentsBackfillDailyJobs(st, ledger *store.Store, pack *countrypack.Pack, c clock.Clock) []dailyJob {
	if st == nil || ledger == nil || pack == nil || c == nil {
		return nil
	}
	facts := wiring.NewLedgerFacts(ledger, pack)
	return []dailyJob{
		payments.LiabilityBackfill{Store: st, Pack: pack, Clock: c, Ledger: facts},
		payments.LedgerParity{Store: st, Pack: pack, Clock: c, Ledger: facts},
	}
}

// paymentsHourlyJobs binds the registered hourly Payments jobs to the scheduler.
func paymentsHourlyJobs(service *payments.JobService) []hourlyJob {
	if service == nil {
		return nil
	}
	kinds := payments.HourlyJobKinds()
	jobs := make([]hourlyJob, 0, len(kinds))
	for _, kind := range kinds {
		jobs = append(jobs, hourlyJobFunc{
			name: kind,
			run: func(ctx context.Context, window time.Time) error {
				return service.RunHourly(ctx, kind, window)
			},
		})
	}
	return jobs
}

// NextHourlyRun returns the next UTC hour boundary strictly after now.
func NextHourlyRun(now time.Time) time.Time {
	return now.UTC().Truncate(time.Hour).Add(time.Hour)
}

type waitFunc func(ctx context.Context, delay time.Duration) bool

func waitTimer(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func startHourlyScheduler(ctx context.Context, c clock.Clock, logger *slog.Logger, jobs ...hourlyJob) {
	if c == nil || len(jobs) == 0 {
		return
	}
	go runHourly(ctx, c, waitTimer, logger, jobs)
}

func runHourly(ctx context.Context, c clock.Clock, wait waitFunc, logger *slog.Logger,
	jobs []hourlyJob) {
	if c == nil || wait == nil {
		return
	}
	for {
		now := c.Now().UTC()
		next := NextHourlyRun(now)
		if !wait(ctx, next.Sub(now)) {
			return
		}
		runHourlyJobs(ctx, logger, next, jobs)
	}
}

func runHourlyJobs(ctx context.Context, logger *slog.Logger, window time.Time, jobs []hourlyJob) {
	for _, job := range jobs {
		if job == nil {
			continue
		}
		if err := job.RunHourly(ctx, window); err != nil {
			logger.ErrorContext(ctx, "hourly job failed",
				slog.String("job", job.Name()),
				slog.Time("window", window),
				slog.Any("error", err))
			continue
		}
		logger.InfoContext(ctx, "hourly job completed",
			slog.String("job", job.Name()),
			slog.Time("window", window))
	}
}
