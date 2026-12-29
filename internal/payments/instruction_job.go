package payments

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// InstructionAnswerAlert raises one alert for each sent instruction that has
// waited longer than the pack's answer minutes for a ledger answer.
type InstructionAnswerAlert struct {
	Store *Store
	Pack  *countrypack.Pack
	Clock clock.Clock
}

// Name identifies the job in the daily scheduler and Payments job history.
func (InstructionAnswerAlert) Name() string { return JobInstructionAnswerAlert }

// RunDaily scans unanswered instructions at the current instant.
func (j InstructionAnswerAlert) RunDaily(ctx context.Context, _ string) error {
	if j.Store == nil || j.Pack == nil || j.Clock == nil {
		return domain.ErrUnavailable
	}
	worker, err := NewJobWorker(ctx, j.Store, j.Clock)
	if err != nil {
		return err
	}
	run, err := worker.Start(ctx, j.Name(), j.Clock.Now().UTC())
	if err != nil {
		return err
	}
	return worker.Run(ctx, j.Name(), run.ID, j.raiseAlert)
}

func (j InstructionAnswerAlert) raiseAlert(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
	afterID, err := instructionCheckpoint(run.Checkpoint)
	if err != nil {
		return "", err
	}
	cutoff := run.Cutoff.Add(-j.Pack.InstructionAnswerTimeout())
	record, found, err := lockOverdueInstruction(ctx, tx, cutoff, afterID)
	if err != nil || !found {
		return "", err
	}
	now := j.Clock.Now().UTC()
	updated, err := markInstructionAlerted(ctx, tx, record, now, run.ID)
	if err != nil {
		return "", err
	}
	correlation := "payments-job-" + strconv.FormatInt(run.ID, 10)
	if err := writeInstructionHistory(ctx, tx, now, instructionHistory{
		Record: updated, Before: &record, Action: instructionAlertAction,
		PreviousState: record.State, NextState: record.State,
		ChangedFields: []string{"alerted_at"}, Correlation: correlation,
		JobRun: strconv.FormatInt(run.ID, 10),
		Actor:  domain.PrincipalID(Source), Channel: audit.ChannelService,
	}); err != nil {
		return "", err
	}
	return strconv.FormatInt(updated.ID, 10), nil
}

func instructionCheckpoint(checkpoint string) (int64, error) {
	if checkpoint == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(checkpoint, 10, 64)
	if err != nil || id < 0 {
		return 0, fmt.Errorf("payments instruction alert checkpoint %q is invalid", checkpoint)
	}
	return id, nil
}
