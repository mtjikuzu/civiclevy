package filing

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/jobs"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Claimed daily Filing jobs. Each job claims one statutory local day and
// pages its registrations in registration reference order.
const (
	// JobHorizon extends every ready registration's obligations to the pack
	// horizon.
	JobHorizon = "filing_horizon"
	// JobOpen persists scheduled obligations whose filing window has opened.
	JobOpen = "filing_open"
	// JobOverdue persists open obligations whose effective due date has passed.
	JobOverdue = "filing_overdue"
	// JobEscalation persists overdue obligations that reached the pack's
	// escalation day for their tax type and segment.
	JobEscalation = "filing_escalation"
	// JobNonFilerCases publishes case requests for newly escalated obligations
	// to Enforcement, or skips when the relief hold view is not fresh.
	JobNonFilerCases = "filing_non_filer_cases"
)

const (
	dailyScope      = "all"
	dailyPageSize   = 100
	dailyActor      = "filing_scheduler"
	emptyCursorBase = ""
)

// Daily runs Filing's claimed daily stages in pack order.
type Daily struct {
	store         *store.Store
	pack          *countrypack.Pack
	clock         clock.Clock
	knownTINs     KnownTINsPort
	receiptSigner ReceiptSigner
}

// DailyOption configures a Daily runner.
type DailyOption func(*Daily)

// WithDailyKnownTINs supplies the registry port the scheduled post-filing
// check uses to see which employee TINs exist.
func WithDailyKnownTINs(port KnownTINsPort) DailyOption {
	return func(d *Daily) { d.knownTINs = port }
}

// WithDailyReceiptSigner supplies the signer the bulk submission stage uses
// when an accepted item issues its receipt.
func WithDailyReceiptSigner(signer ReceiptSigner) DailyOption {
	return func(d *Daily) { d.receiptSigner = signer }
}

// NewDaily builds the Filing daily stages over a Filing store, the country
// pack and the shared service clock.
func NewDaily(st *store.Store, pack *countrypack.Pack, c clock.Clock,
	opts ...DailyOption,
) *Daily {
	if c == nil {
		c = clock.RealClock{}
	}
	d := &Daily{store: st, pack: pack, clock: c}
	for _, opt := range opts {
		opt(d)
	}
	return d
}

// RunScheduledDaily runs the horizon, open, overdue, reminder, escalation,
// non-filer case, due date recalculation, submission batch, assessment sweep,
// post-filing check and performance snapshot stages in pack order for the
// clock's statutory local day. A day already claimed or completed by another
// run does nothing, except that startup waits for an unfinished window.
func (d *Daily) RunScheduledDaily(ctx context.Context, requestID string) error {
	if requestID == "startup-catch-up" {
		ctx = jobs.WithCatchUp(ctx)
	}
	if err := d.RunHorizon(ctx); err != nil {
		return err
	}
	if err := d.RunOpen(ctx); err != nil {
		return err
	}
	if err := d.RunOverdue(ctx); err != nil {
		return err
	}
	if err := d.RunReminders(ctx); err != nil {
		return err
	}
	if err := d.RunEscalation(ctx); err != nil {
		return err
	}
	if err := d.RunNonFilerCases(ctx); err != nil {
		return err
	}
	if err := d.RunDueDateRecalc(ctx); err != nil {
		return err
	}
	if err := d.RunSubmissionBatches(ctx); err != nil {
		return err
	}
	assessment := NewAssessmentService(d.store, d.pack, d.clock)
	if err := assessment.Sweep(ctx); err != nil {
		return err
	}
	var postOpts []PostFilingOption
	if d.knownTINs != nil {
		postOpts = append(postOpts, WithKnownTINs(d.knownTINs))
	}
	if err := NewPostFilingService(d.store, d.pack, d.clock, postOpts...).Sweep(ctx); err != nil {
		return err
	}
	if err := NewReturnService(d.store, d.pack, d.clock).ProcessPendingScheduleUploads(ctx); err != nil {
		return err
	}
	return d.RunPerformanceSnapshot(ctx)
}

// RunHorizon claims and runs only the horizon stage for the clock's statutory
// local day.
func (d *Daily) RunHorizon(ctx context.Context) error {
	if err := d.validate(); err != nil {
		return err
	}
	return d.runStage(ctx, JobHorizon, d.runHorizon)
}

// RunOpen claims and runs only the open stage for the clock's statutory local
// day.
func (d *Daily) RunOpen(ctx context.Context) error {
	if err := d.validate(); err != nil {
		return err
	}
	return d.runStage(ctx, JobOpen, d.runOpen)
}

// RunOverdue claims and runs only the overdue stage for the clock's statutory
// local day.
func (d *Daily) RunOverdue(ctx context.Context) error {
	if err := d.validate(); err != nil {
		return err
	}
	return d.runStage(ctx, JobOverdue, d.runOverdue)
}

// RunEscalation claims and runs only the escalation stage for the clock's
// statutory local day.
func (d *Daily) RunEscalation(ctx context.Context) error {
	if err := d.validate(); err != nil {
		return err
	}
	return d.runStage(ctx, JobEscalation, d.runEscalation)
}

// RunNonFilerCases claims and runs only the non-filer case stage for the
// clock's statutory local day.
func (d *Daily) RunNonFilerCases(ctx context.Context) error {
	if err := d.validate(); err != nil {
		return err
	}
	return d.runStage(ctx, JobNonFilerCases, d.runNonFilerCases)
}

// RunSubmissionBatches claims and processes every pending bulk submission
// batch. Each batch claims its own per-batch job window.
func (d *Daily) RunSubmissionBatches(ctx context.Context) error {
	if err := d.validate(); err != nil {
		return err
	}
	var opts []ReturnServiceOption
	if d.receiptSigner != nil {
		opts = append(opts, WithReceiptSigner(d.receiptSigner))
	}
	return NewSubmissionBatchService(d.store, d.pack, d.clock, opts...).RunPending(ctx)
}

func (d *Daily) validate() error {
	if d == nil || d.store == nil {
		return fmt.Errorf("filing daily: store unavailable")
	}
	if d.pack == nil {
		return fmt.Errorf("filing daily: pack unavailable")
	}
	return nil
}

func (d *Daily) runStage(ctx context.Context, job string,
	work func(context.Context, *jobs.Lease, string, time.Time) error,
) error {
	now := d.clock.Now().UTC()
	day, err := d.pack.LocalDay(now)
	if err != nil {
		return fmt.Errorf("filing %s local day: %w", job, err)
	}
	window, _, err := d.pack.LocalDayBounds(day)
	if err != nil {
		return fmt.Errorf("filing %s window: %w", job, err)
	}
	key := jobs.Key{Job: job, Scope: dailyScope, Window: window}
	lease, err := jobs.Claim(ctx, d.store, d.clock, key, now)
	if err != nil {
		return fmt.Errorf("claim %s: %w", job, err)
	}
	if lease == nil {
		return nil
	}
	cutoff := lease.Cutoff()
	cutoffDay, err := d.pack.LocalDay(cutoff)
	if err != nil {
		return fmt.Errorf("filing %s cutoff day: %w", job, err)
	}
	return lease.Run(ctx, func(ctx context.Context) error {
		return work(ctx, lease, cutoffDay, cutoff)
	})
}

func (d *Daily) runHorizon(ctx context.Context, lease *jobs.Lease, day string, cutoff time.Time) error {
	progress, err := d.claimedProgress(ctx, lease)
	if err != nil {
		return err
	}
	cursor := emptyCursorBase
	skip := int(progress)
	for {
		refs, err := d.readyRegistrationsPage(ctx, cursor, skip)
		if err != nil {
			return err
		}
		if len(refs) == 0 {
			return nil
		}
		for _, ref := range refs {
			if err := d.horizonRegistration(ctx, lease, ref, day, cutoff); err != nil {
				return err
			}
		}
		cursor = refs[len(refs)-1]
		skip = 0
	}
}

func (d *Daily) claimedProgress(ctx context.Context, lease *jobs.Lease) (int64, error) {
	key := lease.Key()
	var progress int64
	if err := d.store.QueryRow(ctx,
		`SELECT progress FROM job_run
		 WHERE job = $1 AND scope = $2 AND due_window = $3`,
		key.Job, key.Scope, key.Window).Scan(&progress); err != nil {
		return 0, fmt.Errorf("read %s progress: %w", key.Job, err)
	}
	return progress, nil
}

func (d *Daily) readyRegistrationsPage(ctx context.Context, after string, skip int) ([]string, error) {
	rows, err := d.store.Query(ctx,
		`SELECT registration_reference FROM registration_view
		 WHERE view_state = $1 AND registration_reference > $2
		 ORDER BY registration_reference LIMIT $3 OFFSET $4`,
		ViewReady, after, dailyPageSize, skip)
	if err != nil {
		return nil, fmt.Errorf("page ready registration views: %w", err)
	}
	defer rows.Close()
	return scanReferences(rows)
}

func scanReferences(rows pgx.Rows) ([]string, error) {
	var refs []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, fmt.Errorf("scan registration reference: %w", err)
		}
		refs = append(refs, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate registration references: %w", err)
	}
	return refs, nil
}

func (d *Daily) horizonRegistration(ctx context.Context, lease *jobs.Lease,
	ref, day string, cutoff time.Time,
) error {
	return d.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, found, err := loadRegistrationViewForUpdate(ctx, tx, ref)
		if err != nil {
			return err
		}
		if !found || view.ViewState != ViewReady {
			return lease.Advance(ctx, tx)
		}
		err = ReconcileObligations(ctx, tx, ReconcileInput{
			View: view, Pack: d.pack, AsOf: day,
			Actor: dailyActor, Now: cutoff,
		})
		if err != nil && !isRegistrationNotEligible(err) {
			return err
		}
		return lease.Advance(ctx, tx)
	})
}

func (d *Daily) runOpen(ctx context.Context, lease *jobs.Lease, day string, cutoff time.Time) error {
	cursor := emptyCursorBase
	for {
		refs, err := d.openRegistrationsPage(ctx, cursor, day)
		if err != nil {
			return err
		}
		if len(refs) == 0 {
			return nil
		}
		for _, ref := range refs {
			if err := d.openRegistration(ctx, lease, ref, day, cutoff); err != nil {
				return err
			}
		}
		cursor = refs[len(refs)-1]
	}
}

func (d *Daily) openRegistrationsPage(ctx context.Context, after, day string) ([]string, error) {
	rows, err := d.store.Query(ctx,
		`SELECT DISTINCT registration_reference FROM obligation
		 WHERE state = $1 AND opens_on <= $2 AND registration_reference > $3
		 ORDER BY registration_reference LIMIT $4`,
		ObligationScheduled, day, after, dailyPageSize)
	if err != nil {
		return nil, fmt.Errorf("page obligations to open: %w", err)
	}
	defer rows.Close()
	return scanReferences(rows)
}

type scheduledObligation struct {
	reference string
	revision  int
}

func (d *Daily) openRegistration(ctx context.Context, lease *jobs.Lease,
	ref, day string, cutoff time.Time,
) error {
	return d.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		obligations, err := lockScheduledObligations(ctx, tx, ref, day)
		if err != nil {
			return err
		}
		for _, obligation := range obligations {
			if err := openObligation(ctx, tx, obligation, cutoff); err != nil {
				return err
			}
		}
		return lease.Advance(ctx, tx)
	})
}

func lockScheduledObligations(ctx context.Context, tx pgx.Tx, ref, day string) ([]scheduledObligation, error) {
	rows, err := tx.Query(ctx,
		`SELECT reference, revision FROM obligation
		 WHERE registration_reference = $1 AND state = $2 AND opens_on <= $3
		 ORDER BY period_start, reference FOR UPDATE`,
		ref, ObligationScheduled, day)
	if err != nil {
		return nil, fmt.Errorf("lock scheduled obligations for %s: %w", ref, err)
	}
	defer rows.Close()
	var obligations []scheduledObligation
	for rows.Next() {
		var obligation scheduledObligation
		if err := rows.Scan(&obligation.reference, &obligation.revision); err != nil {
			return nil, fmt.Errorf("scan scheduled obligation for %s: %w", ref, err)
		}
		obligations = append(obligations, obligation)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate scheduled obligations for %s: %w", ref, err)
	}
	return obligations, nil
}

func openObligation(ctx context.Context, tx pgx.Tx, obligation scheduledObligation, cutoff time.Time) error {
	tag, err := tx.Exec(ctx,
		`UPDATE obligation SET state = $2, revision = revision + 1
		 WHERE reference = $1 AND state = $3 AND revision = $4`,
		obligation.reference, ObligationOpen, ObligationScheduled, obligation.revision)
	if err != nil {
		return fmt.Errorf("open obligation %s: %w", obligation.reference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("open obligation %s: state changed concurrently", obligation.reference)
	}
	sequence, err := nextObligationHistorySequence(ctx, tx, obligation.reference)
	if err != nil {
		return err
	}
	return appendObligationHistoryRow(ctx, tx, obligationHistoryRow{
		reference: obligation.reference, sequence: sequence,
		fromState: ObligationScheduled, toState: ObligationOpen,
		cause: obligationCauseOpened, actor: dailyActor, now: cutoff,
	})
}

func (d *Daily) runOverdue(ctx context.Context, lease *jobs.Lease, day string, cutoff time.Time) error {
	cursor := emptyCursorBase
	for {
		refs, err := d.overdueRegistrationsPage(ctx, cursor, day)
		if err != nil {
			return err
		}
		if len(refs) == 0 {
			return nil
		}
		for _, ref := range refs {
			if err := d.overdueRegistration(ctx, lease, ref, day, cutoff); err != nil {
				return err
			}
		}
		cursor = refs[len(refs)-1]
	}
}

func (d *Daily) overdueRegistrationsPage(ctx context.Context, after, day string) ([]string, error) {
	rows, err := d.store.Query(ctx,
		`SELECT DISTINCT registration_reference FROM obligation
		 WHERE state = $1 AND effective_due_date < $2 AND filed_return = ''
		   AND registration_reference > $3
		 ORDER BY registration_reference LIMIT $4`,
		ObligationOpen, day, after, dailyPageSize)
	if err != nil {
		return nil, fmt.Errorf("page obligations to mark overdue: %w", err)
	}
	defer rows.Close()
	return scanReferences(rows)
}

type overdueObligation struct {
	reference             string
	registrationReference string
	effectiveDueDate      string
	revision              int
}

func (d *Daily) overdueRegistration(ctx context.Context, lease *jobs.Lease,
	ref, day string, cutoff time.Time,
) error {
	return d.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		obligations, err := lockOverdueObligations(ctx, tx, ref, day)
		if err != nil {
			return err
		}
		for _, obligation := range obligations {
			if err := markObligationOverdue(ctx, tx, obligation, day, cutoff); err != nil {
				return err
			}
		}
		return lease.Advance(ctx, tx)
	})
}

func lockOverdueObligations(ctx context.Context, tx pgx.Tx, ref, day string) ([]overdueObligation, error) {
	rows, err := tx.Query(ctx,
		`SELECT reference, registration_reference, effective_due_date, revision
		 FROM obligation
		 WHERE registration_reference = $1 AND state = $2
		   AND effective_due_date < $3 AND filed_return = ''
		 ORDER BY period_start, reference FOR UPDATE`,
		ref, ObligationOpen, day)
	if err != nil {
		return nil, fmt.Errorf("lock open obligations for %s: %w", ref, err)
	}
	defer rows.Close()
	var obligations []overdueObligation
	for rows.Next() {
		var obligation overdueObligation
		if err := rows.Scan(&obligation.reference, &obligation.registrationReference,
			&obligation.effectiveDueDate, &obligation.revision); err != nil {
			return nil, fmt.Errorf("scan overdue obligation for %s: %w", ref, err)
		}
		obligations = append(obligations, obligation)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate overdue obligations for %s: %w", ref, err)
	}
	return obligations, nil
}

func markObligationOverdue(ctx context.Context, tx pgx.Tx, obligation overdueObligation,
	day string, cutoff time.Time,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE obligation SET state = $2, revision = revision + 1
		 WHERE reference = $1 AND state = $3 AND revision = $4`,
		obligation.reference, ObligationOverdue, ObligationOpen, obligation.revision)
	if err != nil {
		return fmt.Errorf("mark obligation %s overdue: %w", obligation.reference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("mark obligation %s overdue: state changed concurrently", obligation.reference)
	}
	days, err := daysOverdue(day, obligation.effectiveDueDate)
	if err != nil {
		return err
	}
	sequence, err := nextObligationHistorySequence(ctx, tx, obligation.reference)
	if err != nil {
		return err
	}
	if err := appendObligationHistoryRow(ctx, tx, obligationHistoryRow{
		reference: obligation.reference, sequence: sequence,
		fromState: ObligationOpen, toState: ObligationOverdue,
		cause: obligationCauseOverdue, actor: dailyActor, now: cutoff,
	}); err != nil {
		return err
	}
	return publishObligationOverdue(ctx, tx, obligation, days, cutoff)
}

func (d *Daily) runEscalation(ctx context.Context, lease *jobs.Lease, day string, cutoff time.Time) error {
	cursor := emptyCursorBase
	for {
		refs, err := d.escalationRegistrationsPage(ctx, cursor)
		if err != nil {
			return err
		}
		if len(refs) == 0 {
			return nil
		}
		for _, ref := range refs {
			if err := d.escalationRegistration(ctx, lease, ref, day, cutoff); err != nil {
				return err
			}
		}
		cursor = refs[len(refs)-1]
	}
}

func (d *Daily) escalationRegistrationsPage(ctx context.Context, after string) ([]string, error) {
	rows, err := d.store.Query(ctx,
		`SELECT DISTINCT registration_reference FROM obligation
		 WHERE state = $1 AND filed_return = '' AND registration_reference > $2
		 ORDER BY registration_reference LIMIT $3`,
		ObligationOverdue, after, dailyPageSize)
	if err != nil {
		return nil, fmt.Errorf("page obligations to escalate: %w", err)
	}
	defer rows.Close()
	return scanReferences(rows)
}

type escalationObligation struct {
	reference             string
	registrationReference string
	returnType            string
	effectiveDueDate      string
	revision              int
}

func (d *Daily) escalationRegistration(ctx context.Context, lease *jobs.Lease,
	ref, day string, cutoff time.Time,
) error {
	return d.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, found, err := loadRegistrationViewForUpdate(ctx, tx, ref)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("escalate obligations for %s: registration view missing", ref)
		}
		obligations, err := lockEscalationObligations(ctx, tx, ref)
		if err != nil {
			return err
		}
		if len(obligations) == 0 {
			return lease.Advance(ctx, tx)
		}
		segment, err := RegistrationSegmentOn(ctx, tx, ref, day)
		if err != nil {
			return fmt.Errorf("resolve segment for escalation of %s: %w", ref, err)
		}
		if err := d.escalateObligations(ctx, tx, view, obligations, segment, day, cutoff); err != nil {
			return err
		}
		return lease.Advance(ctx, tx)
	})
}

func (d *Daily) escalateObligations(ctx context.Context, tx pgx.Tx,
	view RegistrationView, obligations []escalationObligation,
	segment, day string, cutoff time.Time,
) error {
	for _, obligation := range obligations {
		taxType := d.escalationTaxType(view, obligation)
		threshold := d.pack.EscalationDays(taxType, segment)
		if threshold <= 0 {
			return fmt.Errorf("escalation days for tax type %q segment %q are invalid",
				taxType, segment)
		}
		days, err := daysOverdue(day, obligation.effectiveDueDate)
		if err != nil {
			return err
		}
		if days <= threshold {
			continue
		}
		if err := markObligationEscalated(ctx, tx, obligation, day, days, cutoff); err != nil {
			return err
		}
	}
	return nil
}

func (d *Daily) escalationTaxType(view RegistrationView, obligation escalationObligation) string {
	if view.TaxType != "" {
		return view.TaxType
	}
	if returnType, ok := d.pack.ReturnType(obligation.returnType); ok {
		return returnType.TaxType
	}
	return ""
}

func lockEscalationObligations(ctx context.Context, tx pgx.Tx, ref string) ([]escalationObligation, error) {
	rows, err := tx.Query(ctx,
		`SELECT reference, registration_reference, return_type, effective_due_date, revision
		 FROM obligation
		 WHERE registration_reference = $1 AND state = $2 AND filed_return = ''
		 ORDER BY period_start, reference FOR UPDATE`,
		ref, ObligationOverdue)
	if err != nil {
		return nil, fmt.Errorf("lock overdue obligations for escalation of %s: %w", ref, err)
	}
	defer rows.Close()
	var obligations []escalationObligation
	for rows.Next() {
		var obligation escalationObligation
		if err := rows.Scan(&obligation.reference, &obligation.registrationReference,
			&obligation.returnType, &obligation.effectiveDueDate, &obligation.revision); err != nil {
			return nil, fmt.Errorf("scan overdue obligation for escalation of %s: %w", ref, err)
		}
		obligations = append(obligations, obligation)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate overdue obligations for escalation of %s: %w", ref, err)
	}
	return obligations, nil
}

func markObligationEscalated(ctx context.Context, tx pgx.Tx, obligation escalationObligation,
	day string, days int, cutoff time.Time,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE obligation SET state = $2, escalated_on = $3, revision = revision + 1
		 WHERE reference = $1 AND state = $4 AND revision = $5`,
		obligation.reference, ObligationEscalated, day, ObligationOverdue, obligation.revision)
	if err != nil {
		return fmt.Errorf("escalate obligation %s: %w", obligation.reference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("escalate obligation %s: state changed concurrently", obligation.reference)
	}
	sequence, err := nextObligationHistorySequence(ctx, tx, obligation.reference)
	if err != nil {
		return err
	}
	if err := appendObligationHistoryRow(ctx, tx, obligationHistoryRow{
		reference: obligation.reference, sequence: sequence,
		fromState: ObligationOverdue, toState: ObligationEscalated,
		cause: obligationCauseEscalated, actor: dailyActor, now: cutoff,
	}); err != nil {
		return err
	}
	return publishObligationEscalated(ctx, tx, obligation, days, cutoff)
}

func publishObligationEscalated(ctx context.Context, tx pgx.Tx,
	obligation escalationObligation, days int, now time.Time,
) error {
	revision, err := registrationSubjectRevision(ctx, tx, obligation.registrationReference)
	if err != nil {
		return err
	}
	sequence, err := nextObligationEventSequence(ctx, tx, obligation.registrationReference, revision)
	if err != nil {
		return err
	}
	payload := ObligationEscalatedPayload{
		Obligation:            obligation.reference,
		RegistrationReference: obligation.registrationReference,
		DueDate:               obligation.effectiveDueDate,
		DaysOverdue:           days,
	}
	event, err := NewEvent("obligation-escalated:"+obligation.reference+":"+obligation.effectiveDueDate,
		ActionObligationEscalated, obligation.registrationReference,
		revision, sequence, now.UTC(), payload)
	if err != nil {
		return fmt.Errorf("build obligation_escalated event for %s: %w", obligation.reference, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append obligation_escalated event for %s: %w", obligation.reference, err)
	}
	return nil
}

func daysOverdue(day, dueDate string) (int, error) {
	today, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return 0, fmt.Errorf("overdue statutory day %q: %w", day, err)
	}
	due, err := time.Parse(time.DateOnly, dueDate)
	if err != nil {
		return 0, fmt.Errorf("overdue due date %q: %w", dueDate, err)
	}
	return int(today.Sub(due) / (24 * time.Hour)), nil
}

func publishObligationOverdue(ctx context.Context, tx pgx.Tx,
	obligation overdueObligation, days int, now time.Time,
) error {
	var revision int
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE((SELECT NULLIF(revision, 0) FROM registration_view
		                  WHERE registration_reference = $1), 1)`,
		obligation.registrationReference).Scan(&revision); err != nil {
		return fmt.Errorf("read registration revision for %s: %w", obligation.registrationReference, err)
	}
	var sequence int
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(MAX(sequence), 0) + 1 FROM outbox
		 WHERE subject = $1 AND revision = $2`,
		obligation.registrationReference, revision).Scan(&sequence); err != nil {
		return fmt.Errorf("next obligation_overdue sequence for %s: %w", obligation.registrationReference, err)
	}
	payload := ObligationOverduePayload{
		Obligation:            obligation.reference,
		RegistrationReference: obligation.registrationReference,
		DueDate:               obligation.effectiveDueDate,
		DaysOverdue:           days,
	}
	event, err := NewEvent("obligation-overdue:"+obligation.reference+":"+obligation.effectiveDueDate,
		ActionObligationOverdue, obligation.registrationReference, revision, sequence, now.UTC(), payload)
	if err != nil {
		return fmt.Errorf("build obligation_overdue event for %s: %w", obligation.reference, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append obligation_overdue event for %s: %w", obligation.reference, err)
	}
	return nil
}
