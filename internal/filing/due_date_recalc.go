package filing

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing/calendar"
	"github.com/mtjikuzu/civiclevy/internal/jobs"
)

const (
	// JobDueDateRecalc is the claimed job that moves future due dates when a
	// new pack edition changes the shared statutory calendar.
	JobDueDateRecalc = "filing_due_date_recalc"
	// ActionObligationDueDateChanged is the Filing event published when an
	// obligation's effective due date moves.
	ActionObligationDueDateChanged = "obligation_due_date_changed"
	// ObligationDueDateCauseCalendar identifies a calendar-driven due date move.
	ObligationDueDateCauseCalendar = "calendar"
	// ObligationDueDateCauseFinalPeriod identifies a final-period due date set
	// when deregistration clips the period.
	ObligationDueDateCauseFinalPeriod = "final_period"

	recalcStateFiled     = "filed"
	recalcStateCancelled = "cancelled"
	recalcStateWaived    = "waived"
	recalcStateOverdue   = "overdue"
	recalcStateEscalated = "escalated"
	recalcStateScheduled = "scheduled"
	recalcCauseCalendar  = "calendar"
)

// dueDateRecalcWindow is the fixed job window paired with the pack checksum
// scope so one completed job row exists per edition checksum.
var dueDateRecalcWindow = time.Unix(0, 0).UTC()

// ObligationDueDateChangedPayload is the typed payload of an
// obligation_due_date_changed Filing event.
type ObligationDueDateChangedPayload struct {
	Obligation      string `json:"obligation"`
	PreviousDueDate string `json:"previous_due_date"`
	NewDueDate      string `json:"new_due_date"`
	Cause           string `json:"cause"`
}

// Schema names the version 1 obligation_due_date_changed payload.
func (ObligationDueDateChangedPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne("ObligationDueDateChanged")
}

// RunDueDateRecalc claims the job keyed by the current pack checksum and
// recomputes the effective due date of every unfiled obligation due today or
// later. A completed or running window for the same checksum does nothing.
func (d *Daily) RunDueDateRecalc(ctx context.Context) error {
	if err := d.validate(); err != nil {
		return err
	}
	now := d.clock.Now().UTC()
	key := jobs.Key{Job: JobDueDateRecalc, Scope: d.pack.Checksum(), Window: dueDateRecalcWindow}
	lease, err := jobs.Claim(ctx, d.store, d.clock, key, now)
	if err != nil {
		return fmt.Errorf("claim %s: %w", JobDueDateRecalc, err)
	}
	if lease == nil {
		return nil
	}
	return lease.Run(ctx, func(ctx context.Context) error {
		cutoff := lease.Cutoff()
		day, err := d.pack.LocalDay(cutoff)
		if err != nil {
			return fmt.Errorf("filing %s cutoff day: %w", JobDueDateRecalc, err)
		}
		return d.recalculateDueDates(ctx, lease, day, cutoff)
	})
}

func (d *Daily) recalculateDueDates(ctx context.Context, lease *jobs.Lease, day string, cutoff time.Time) error {
	progress, err := d.claimedProgress(ctx, lease)
	if err != nil {
		return err
	}
	cursor := emptyCursorBase
	skip := int(progress)
	for {
		refs, err := d.dueDateRecalcPage(ctx, cursor, day, skip)
		if err != nil {
			return err
		}
		if len(refs) == 0 {
			return nil
		}
		for _, ref := range refs {
			if err := d.recalculateObligation(ctx, lease, ref, day, cutoff); err != nil {
				return err
			}
		}
		cursor = refs[len(refs)-1]
		skip = 0
	}
}

func (d *Daily) dueDateRecalcPage(ctx context.Context, after, day string, skip int) ([]string, error) {
	rows, err := d.store.Query(ctx,
		`SELECT reference FROM obligation
		 WHERE state NOT IN ($1, $2, $3)
		   AND (CASE WHEN extended_due_date <> '' THEN extended_due_date ELSE effective_due_date END) >= $4
		   AND reference > $5
		 ORDER BY reference LIMIT $6 OFFSET $7`,
		recalcStateFiled, recalcStateCancelled, recalcStateWaived, day,
		after, dailyPageSize, skip)
	if err != nil {
		return nil, fmt.Errorf("page obligations for due date recalculation: %w", err)
	}
	defer rows.Close()
	return scanReferences(rows)
}

type recalculableObligation struct {
	reference             string
	registrationReference string
	opensOn               string
	statutoryDueDate      string
	effectiveDueDate      string
	extendedDueDate       string
	state                 string
	revision              int
}

func (d *Daily) recalculateObligation(ctx context.Context, lease *jobs.Lease,
	ref, day string, cutoff time.Time,
) error {
	return d.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		obligation, found, err := lockRecalculableObligation(ctx, tx, ref)
		if err != nil {
			return err
		}
		if !found {
			return lease.Advance(ctx, tx)
		}
		if err := d.recalculateLockedObligation(ctx, tx, obligation, day, cutoff); err != nil {
			return err
		}
		return lease.Advance(ctx, tx)
	})
}

func lockRecalculableObligation(ctx context.Context, tx pgx.Tx, ref string) (recalculableObligation, bool, error) {
	var obligation recalculableObligation
	err := tx.QueryRow(ctx,
		`SELECT reference, registration_reference, opens_on, statutory_due_date,
		        effective_due_date, extended_due_date, state, revision
		 FROM obligation WHERE reference = $1 FOR UPDATE`, ref).
		Scan(&obligation.reference, &obligation.registrationReference,
			&obligation.opensOn, &obligation.statutoryDueDate,
			&obligation.effectiveDueDate, &obligation.extendedDueDate,
			&obligation.state, &obligation.revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return recalculableObligation{}, false, nil
	}
	if err != nil {
		return recalculableObligation{}, false,
			fmt.Errorf("lock obligation %s for due date recalculation: %w", ref, err)
	}
	return obligation, true, nil
}

func (d *Daily) recalculateLockedObligation(ctx context.Context, tx pgx.Tx,
	obligation recalculableObligation, day string, cutoff time.Time,
) error {
	if recalcExcludedState(obligation.state) {
		return nil
	}
	oldLogical := logicalDueDate(obligation.effectiveDueDate, obligation.extendedDueDate)
	if oldLogical < day {
		return nil
	}
	newEffective, newExtended, err := calendar.RecalculateDueDate(
		obligation.statutoryDueDate, obligation.effectiveDueDate,
		obligation.extendedDueDate, d.pack.Calendar)
	if err != nil {
		return fmt.Errorf("recalculate obligation %s: %w", obligation.reference, err)
	}
	newLogical := logicalDueDate(newEffective, newExtended)
	if newLogical < day {
		return nil
	}
	if newEffective == obligation.effectiveDueDate && newExtended == obligation.extendedDueDate {
		return nil
	}
	newState := recalcedState(obligation.state, obligation.opensOn, day)
	newRevision := obligation.revision + 1
	if err := updateRecalculatedObligation(ctx, tx, obligation, newEffective, newExtended, newState, newRevision); err != nil {
		return err
	}
	if err := appendDueDateChangeHistory(ctx, tx, obligation, newState, cutoff); err != nil {
		return err
	}
	if newLogical != oldLogical {
		return publishDueDateChanged(ctx, tx, obligation, oldLogical, newLogical, newRevision, cutoff)
	}
	return nil
}

func recalcExcludedState(state string) bool {
	return state == recalcStateFiled || state == recalcStateCancelled || state == recalcStateWaived
}

func logicalDueDate(effective, extended string) string {
	if extended != "" {
		return extended
	}
	return effective
}

func recalcedState(state, opensOn, day string) string {
	if state != recalcStateOverdue && state != recalcStateEscalated {
		return state
	}
	if day < opensOn {
		return recalcStateScheduled
	}
	return ObligationOpen
}

func updateRecalculatedObligation(ctx context.Context, tx pgx.Tx, obligation recalculableObligation,
	effective, extended, state string, revision int,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE obligation
		 SET effective_due_date = $2, extended_due_date = $3, state = $4, revision = $5
		 WHERE reference = $1 AND revision = $6`,
		obligation.reference, effective, extended, state, revision, obligation.revision)
	if err != nil {
		return fmt.Errorf("update due date for obligation %s: %w", obligation.reference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("update due date for obligation %s: state changed concurrently", obligation.reference)
	}
	return nil
}

func appendDueDateChangeHistory(ctx context.Context, tx pgx.Tx,
	obligation recalculableObligation, newState string, cutoff time.Time,
) error {
	sequence, err := nextObligationHistorySequence(ctx, tx, obligation.reference)
	if err != nil {
		return err
	}
	return appendObligationHistoryRow(ctx, tx, obligationHistoryRow{
		reference: obligation.reference, sequence: sequence,
		fromState: obligation.state, toState: newState,
		cause: recalcCauseCalendar, actor: dailyActor, now: cutoff,
	})
}

func publishDueDateChanged(ctx context.Context, tx pgx.Tx, obligation recalculableObligation,
	previous, next string, revision int, cutoff time.Time,
) error {
	subjectRevision, err := registrationSubjectRevision(ctx, tx, obligation.registrationReference)
	if err != nil {
		return err
	}
	var sequence int
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(MAX(sequence), 0) + 1 FROM outbox
		 WHERE subject = $1 AND revision = $2`,
		obligation.registrationReference, subjectRevision).Scan(&sequence); err != nil {
		return fmt.Errorf("next obligation_due_date_changed sequence for %s: %w",
			obligation.registrationReference, err)
	}
	payload := ObligationDueDateChangedPayload{
		Obligation:      obligation.reference,
		PreviousDueDate: previous,
		NewDueDate:      next,
		Cause:           ObligationDueDateCauseCalendar,
	}
	event, err := NewEvent(
		fmt.Sprintf("obligation-due-date-changed:%s:%d", obligation.reference, revision),
		ActionObligationDueDateChanged, obligation.registrationReference,
		subjectRevision, sequence, cutoff, payload)
	if err != nil {
		return fmt.Errorf("build obligation_due_date_changed event for %s: %w", obligation.reference, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append obligation_due_date_changed event for %s: %w", obligation.reference, err)
	}
	return nil
}

func registrationSubjectRevision(ctx context.Context, tx pgx.Tx, ref string) (int, error) {
	var revision int
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE((SELECT NULLIF(revision, 0) FROM registration_view
		  WHERE registration_reference = $1), 1)`, ref).Scan(&revision); err != nil {
		return 0, fmt.Errorf("read registration revision for %s: %w", ref, err)
	}
	return revision, nil
}
