package filing

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/jobs"
)

// ActionFilingReminder is the Filing event published when a filing reminder is
// sent to the obligation owner. The shared notice receiver renders it.
const ActionFilingReminder = "filing_reminder"

// JobReminders is the claimed daily Filing stage that sends each due reminder
// offset once per obligation.
const JobReminders = "filing_reminders"

// ReminderPayload is the typed payload of a filing_reminder notice event.
// Recipient contact details are resolved by the shared notice receiver from
// the taxpayer's profile and never travel on the event.
type ReminderPayload struct {
	NoticeNumber          string `json:"notice_number"`
	TaxpayerReference     string `json:"taxpayer_reference"`
	RegistrationReference string `json:"registration_reference"`
	Obligation            string `json:"obligation"`
	ReturnType            string `json:"return_type"`
	PeriodStart           string `json:"period_start"`
	PeriodEnd             string `json:"period_end"`
	DueDate               string `json:"due_date"`
	OffsetDays            int    `json:"offset_days"`
	Step                  string `json:"step"`
}

// Schema names the version 1 filing_reminder payload.
func (ReminderPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne("FilingReminder")
}

// ReminderStep names a reminder offset in the journey vocabulary: before_7
// for seven days before the due date, after_1 for one day after, and due for
// the due date itself.
func ReminderStep(offsetDays int) string {
	switch {
	case offsetDays < 0:
		return fmt.Sprintf("before_%d", -offsetDays)
	case offsetDays > 0:
		return fmt.Sprintf("after_%d", offsetDays)
	default:
		return "due"
	}
}

type reminderObligation struct {
	reference             string
	registrationReference string
	returnType            string
	periodStart           string
	periodEnd             string
	effectiveDueDate      string
}

type reminderCandidate struct {
	offsetDays  int
	reminderDay string
}

// RunReminders claims and runs only the reminder stage for the clock's
// statutory local day.
func (d *Daily) RunReminders(ctx context.Context) error {
	if err := d.validate(); err != nil {
		return err
	}
	return d.runStage(ctx, JobReminders, d.runReminders)
}

func (d *Daily) runReminders(ctx context.Context, lease *jobs.Lease,
	day string, cutoff time.Time,
) error {
	offsets := append([]int(nil), d.pack.Filing.Reminders.Offsets...)
	if len(offsets) == 0 {
		return nil
	}
	sort.Ints(offsets)
	threshold, err := addReminderDays(day, -offsets[0])
	if err != nil {
		return err
	}
	progress, err := d.claimedProgress(ctx, lease)
	if err != nil {
		return err
	}
	cursor := emptyCursorBase
	skip := int(progress)
	for {
		refs, err := d.reminderRegistrationsPage(ctx, cursor, threshold, skip)
		if err != nil {
			return err
		}
		if len(refs) == 0 {
			return nil
		}
		for _, ref := range refs {
			if err := d.reminderRegistration(ctx, lease, ref, offsets, day, cutoff); err != nil {
				return err
			}
		}
		cursor = refs[len(refs)-1]
		skip = 0
	}
}

// reminderRegistrationsPage selects registrations that may have a due offset.
// The threshold is the latest effective due date whose earliest reminder day
// can have arrived.
func (d *Daily) reminderRegistrationsPage(ctx context.Context, after, threshold string,
	skip int,
) ([]string, error) {
	rows, err := d.store.Query(ctx,
		`SELECT DISTINCT registration_reference FROM obligation
		 WHERE state NOT IN ($1, $2, $3) AND effective_due_date <= $4
		   AND registration_reference > $5
		 ORDER BY registration_reference LIMIT $6 OFFSET $7`,
		obligationStateFiled, obligationStateCancelled, obligationStateWaived,
		threshold, after, dailyPageSize, skip)
	if err != nil {
		return nil, fmt.Errorf("page obligations for reminders: %w", err)
	}
	defer rows.Close()
	return scanReferences(rows)
}

func (d *Daily) reminderRegistration(ctx context.Context, lease *jobs.Lease,
	ref string, offsets []int, day string, cutoff time.Time,
) error {
	return d.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var taxpayerReference string
		if err := tx.QueryRow(ctx,
			`SELECT taxpayer_reference FROM registration_view WHERE registration_reference = $1`,
			ref).Scan(&taxpayerReference); err != nil {
			return fmt.Errorf("read registration taxpayer for reminder of %s: %w", ref, err)
		}
		obligations, err := lockReminderObligations(ctx, tx, ref)
		if err != nil {
			return err
		}
		for _, obligation := range obligations {
			if err := d.sendDueReminder(ctx, tx, obligation, taxpayerReference,
				offsets, day, cutoff); err != nil {
				return err
			}
		}
		return lease.Advance(ctx, tx)
	})
}

func lockReminderObligations(ctx context.Context, tx pgx.Tx, ref string) ([]reminderObligation, error) {
	rows, err := tx.Query(ctx,
		`SELECT reference, registration_reference, return_type, period_start,
		        period_end, effective_due_date
		 FROM obligation
		 WHERE registration_reference = $1 AND state NOT IN ($2, $3, $4)
		 ORDER BY period_start, reference FOR UPDATE`,
		ref, obligationStateFiled, obligationStateCancelled, obligationStateWaived)
	if err != nil {
		return nil, fmt.Errorf("lock obligations for reminders of %s: %w", ref, err)
	}
	defer rows.Close()
	var obligations []reminderObligation
	for rows.Next() {
		var o reminderObligation
		if err := rows.Scan(&o.reference, &o.registrationReference, &o.returnType,
			&o.periodStart, &o.periodEnd, &o.effectiveDueDate); err != nil {
			return nil, fmt.Errorf("scan obligation for reminder of %s: %w", ref, err)
		}
		obligations = append(obligations, o)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate obligations for reminders of %s: %w", ref, err)
	}
	return obligations, nil
}

func (d *Daily) sendDueReminder(ctx context.Context, tx pgx.Tx,
	obligation reminderObligation, taxpayerReference string,
	offsets []int, day string, cutoff time.Time,
) error {
	due, err := dueReminderCandidates(ctx, tx, obligation, offsets, day)
	if err != nil || len(due) == 0 {
		return err
	}
	sortReminderCandidates(due)
	latest := due[len(due)-1]
	for _, skipped := range due[:len(due)-1] {
		if err := recordSkippedReminder(ctx, tx, obligation.reference, skipped.offsetDays); err != nil {
			return err
		}
	}
	sent, err := recordSentReminder(ctx, tx, obligation.reference, latest.offsetDays, day)
	if err != nil || !sent {
		return err
	}
	return publishFilingReminder(ctx, tx, obligation, taxpayerReference,
		latest.offsetDays, cutoff)
}

func dueReminderCandidates(ctx context.Context, tx pgx.Tx,
	obligation reminderObligation, offsets []int, day string,
) ([]reminderCandidate, error) {
	recorded, err := recordedReminderOffsets(ctx, tx, obligation.reference)
	if err != nil {
		return nil, err
	}
	var due []reminderCandidate
	for _, offset := range offsets {
		if recorded[offset] {
			continue
		}
		reminderDay, err := addReminderDays(obligation.effectiveDueDate, offset)
		if err != nil {
			return nil, err
		}
		if reminderDay <= day {
			due = append(due, reminderCandidate{offsetDays: offset, reminderDay: reminderDay})
		}
	}
	return due, nil
}

func sortReminderCandidates(due []reminderCandidate) {
	sort.Slice(due, func(i, j int) bool {
		if due[i].reminderDay != due[j].reminderDay {
			return due[i].reminderDay < due[j].reminderDay
		}
		return due[i].offsetDays < due[j].offsetDays
	})
}

func recordedReminderOffsets(ctx context.Context, tx pgx.Tx, obligation string) (map[int]bool, error) {
	rows, err := tx.Query(ctx,
		`SELECT offset_days FROM obligation_reminder WHERE obligation = $1`,
		obligation)
	if err != nil {
		return nil, fmt.Errorf("read recorded reminders for %s: %w", obligation, err)
	}
	defer rows.Close()
	recorded := map[int]bool{}
	for rows.Next() {
		var offset int
		if err := rows.Scan(&offset); err != nil {
			return nil, fmt.Errorf("scan recorded reminder for %s: %w", obligation, err)
		}
		recorded[offset] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate recorded reminders for %s: %w", obligation, err)
	}
	return recorded, nil
}

func recordSkippedReminder(ctx context.Context, tx pgx.Tx, obligation string, offset int) error {
	if _, err := tx.Exec(ctx,
		`INSERT INTO obligation_reminder (obligation, offset_days, sent_on)
		 VALUES ($1, $2, NULL)
		 ON CONFLICT (obligation, offset_days) DO NOTHING`,
		obligation, offset); err != nil {
		return fmt.Errorf("record skipped reminder %d for %s: %w", offset, obligation, err)
	}
	return nil
}

func recordSentReminder(ctx context.Context, tx pgx.Tx, obligation string, offset int, day string) (bool, error) {
	tag, err := tx.Exec(ctx,
		`INSERT INTO obligation_reminder (obligation, offset_days, sent_on)
		 VALUES ($1, $2, $3)
		 ON CONFLICT (obligation, offset_days) DO NOTHING`,
		obligation, offset, day)
	if err != nil {
		return false, fmt.Errorf("record sent reminder %d for %s: %w", offset, obligation, err)
	}
	return tag.RowsAffected() == 1, nil
}

func publishFilingReminder(ctx context.Context, tx pgx.Tx,
	obligation reminderObligation, taxpayerReference string,
	offset int, cutoff time.Time,
) error {
	revision, err := registrationSubjectRevision(ctx, tx, obligation.registrationReference)
	if err != nil {
		return err
	}
	sequence, err := nextObligationEventSequence(ctx, tx,
		obligation.registrationReference, revision)
	if err != nil {
		return err
	}
	noticeNumber, err := nextFilingNoticeNumber(ctx, tx)
	if err != nil {
		return err
	}
	step := ReminderStep(offset)
	payload := ReminderPayload{
		NoticeNumber:          noticeNumber,
		TaxpayerReference:     taxpayerReference,
		RegistrationReference: obligation.registrationReference,
		Obligation:            obligation.reference,
		ReturnType:            obligation.returnType,
		PeriodStart:           obligation.periodStart,
		PeriodEnd:             obligation.periodEnd,
		DueDate:               obligation.effectiveDueDate,
		OffsetDays:            offset,
		Step:                  step,
	}
	event, err := NewEvent(
		"filing-reminder:"+obligation.reference+":"+step,
		ActionFilingReminder, obligation.registrationReference,
		revision, sequence, cutoff.UTC(), payload)
	if err != nil {
		return fmt.Errorf("build filing_reminder event for %s: %w", obligation.reference, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append filing_reminder event for %s: %w", obligation.reference, err)
	}
	return nil
}

func addReminderDays(day string, days int) (string, error) {
	parsed, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return "", fmt.Errorf("reminder day %q: %w", day, err)
	}
	return parsed.AddDate(0, 0, days).Format(time.DateOnly), nil
}
