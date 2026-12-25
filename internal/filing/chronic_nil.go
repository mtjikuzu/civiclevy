package filing

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// ActionChronicNilDetected is the Filing event published when a run of nil
// standing versions for one registration reaches the form's pack threshold.
const ActionChronicNilDetected = "chronic_nil_detected"

const (
	chronicNilEventPrefix = "chronic-nil-detected"
)

// ChronicNilDetectedPeriod is one period in a chronic_nil_detected run.
type ChronicNilDetectedPeriod struct {
	PeriodStart string `json:"period_start"`
	PeriodEnd   string `json:"period_end"`
}

// ChronicNilDetectedPayload is the typed payload of a chronic_nil_detected
// event. Filing publishes the fact for Risk and takes no other action.
type ChronicNilDetectedPayload struct {
	RegistrationReference string                     `json:"registration_reference"`
	Count                 int                        `json:"count"`
	Periods               []ChronicNilDetectedPeriod `json:"periods"`
}

// Schema names the version 1 chronic_nil_detected payload.
func (ChronicNilDetectedPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne("ChronicNilDetected")
}

type chronicNilStandingPeriod struct {
	periodStart string
	periodEnd   string
	nil         bool
}

// publishChronicNilDetected counts the consecutive nil standing versions ending
// at record's period. When the run reaches the form's pack threshold it
// publishes one event for the run, deduplicated by the run's first period.
func (a *AssessmentService) publishChronicNilDetected(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord, now time.Time,
) error {
	if !record.nil || record.standingVersion != 0 {
		return nil
	}
	return a.publishChronicNilRun(ctx, tx, record, now)
}

func (a *AssessmentService) publishChronicNilRun(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord, now time.Time,
) error {
	rt, ok := a.pack.ReturnType(record.returnType)
	if !ok || rt.Nil.ChronicThreshold <= 0 {
		return nil
	}
	rows, err := loadChronicNilStandingPeriods(ctx, tx, record)
	if err != nil {
		return err
	}
	run := trailingNilPeriods(rows)
	if len(run) < rt.Nil.ChronicThreshold {
		return nil
	}
	return appendChronicNilEvent(ctx, tx, record, run, now)
}

func loadChronicNilStandingPeriods(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord,
) ([]chronicNilStandingPeriod, error) {
	rows, err := tx.Query(ctx,
		`SELECT o.period_start, o.period_end, COALESCE(v.nil, false)
		 FROM obligation o
		 LEFT JOIN tax_return tr ON tr.obligation = o.reference
		 LEFT JOIN return_version v
		   ON v."return" = tr.reference AND v.version_no = tr.standing_version
		 WHERE o.registration_reference = $1
		   AND o.return_type = $2
		   AND o.state NOT IN ('cancelled', 'waived')
		   AND o.period_start <= $3
		 ORDER BY o.period_start DESC`,
		record.registrationReference, record.returnType, record.periodStart)
	if err != nil {
		return nil, fmt.Errorf("load chronic nil standing periods for %s: %w",
			record.registrationReference, err)
	}
	defer rows.Close()
	out := make([]chronicNilStandingPeriod, 0)
	for rows.Next() {
		var row chronicNilStandingPeriod
		if err := rows.Scan(&row.periodStart, &row.periodEnd, &row.nil); err != nil {
			return nil, fmt.Errorf("scan chronic nil standing period for %s: %w",
				record.registrationReference, err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate chronic nil standing periods for %s: %w",
			record.registrationReference, err)
	}
	return out, nil
}

func trailingNilPeriods(rows []chronicNilStandingPeriod) []ChronicNilDetectedPeriod {
	run := make([]ChronicNilDetectedPeriod, 0, len(rows))
	for _, row := range rows {
		if !row.nil {
			break
		}
		run = append(run, ChronicNilDetectedPeriod{
			PeriodStart: row.periodStart, PeriodEnd: row.periodEnd,
		})
	}
	for left, right := 0, len(run)-1; left < right; left, right = left+1, right-1 {
		run[left], run[right] = run[right], run[left]
	}
	return run
}

func appendChronicNilEvent(ctx context.Context, tx pgx.Tx, record assessmentVersionRecord,
	run []ChronicNilDetectedPeriod, now time.Time,
) error {
	eventID := fmt.Sprintf("%s:%s:%s:%s", chronicNilEventPrefix,
		record.registrationReference, record.returnType, run[0].PeriodStart)
	exists, err := outboxEventExists(ctx, tx, eventID)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	sequence, err := nextObligationEventSequence(ctx, tx,
		record.registrationReference, record.subjectRevision)
	if err != nil {
		return err
	}
	payload := ChronicNilDetectedPayload{
		RegistrationReference: record.registrationReference,
		Count:                 len(run),
		Periods:               run,
	}
	event, err := NewEvent(eventID, ActionChronicNilDetected,
		record.registrationReference, record.subjectRevision, sequence, now, payload)
	if err != nil {
		return fmt.Errorf("build chronic_nil_detected event for %s: %w",
			record.registrationReference, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append chronic_nil_detected event for %s: %w",
			record.registrationReference, err)
	}
	return nil
}

func outboxEventExists(ctx context.Context, tx pgx.Tx, eventID string) (bool, error) {
	var exists bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM filing.outbox WHERE event_id = $1)`,
		eventID).Scan(&exists); err != nil {
		return false, fmt.Errorf("check Filing outbox event %s: %w", eventID, err)
	}
	return exists, nil
}
