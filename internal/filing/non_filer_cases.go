package filing

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/jobs"
)

// ReliefCheckSkipReasonNotFresh records that the daily non-filer case stage
// skipped an obligation because Filing's relief hold view was not fresh.
const ReliefCheckSkipReasonNotFresh = "relief_hold_view_not_fresh"

const nonFilerScopeRegistrationPrefix = "registration:"
const nonFilerScopePeriodPrefix = "period:"

type nonFilerCaseObligation struct {
	reference        string
	periodStart      string
	periodEnd        string
	effectiveDueDate string
	returnType       string
}

type nonFilerRun struct {
	day         string
	cutoff      time.Time
	granularity string
}

type nonFilerCaseDraft struct {
	view        RegistrationView
	taxType     string
	scopeKey    string
	obligations []nonFilerCaseObligation
	blocked     bool
}

func (d *Daily) runNonFilerCases(ctx context.Context, lease *jobs.Lease,
	day string, cutoff time.Time,
) error {
	granularity := d.pack.Filing.NonFilers.CaseGranularity
	if granularity != countrypack.CaseGranularityOnePerPeriod &&
		granularity != countrypack.CaseGranularityConsolidatedPerRegistration {
		return fmt.Errorf("non-filer case granularity %q is invalid", granularity)
	}
	run := nonFilerRun{day: day, cutoff: cutoff, granularity: granularity}
	cursor := emptyCursorBase
	for {
		refs, err := d.nonFilerCaseRegistrationsPage(ctx, cursor, granularity)
		if err != nil {
			return err
		}
		if len(refs) == 0 {
			return nil
		}
		for _, ref := range refs {
			if err := d.nonFilerCaseRegistration(ctx, lease, ref, run); err != nil {
				return err
			}
		}
		cursor = refs[len(refs)-1]
	}
}

func (d *Daily) nonFilerCaseRegistrationsPage(ctx context.Context, after, granularity string,
) ([]string, error) {
	query := `SELECT DISTINCT o.registration_reference FROM obligation o
		WHERE o.state = $1 AND o.filed_return = ''
		  AND NOT EXISTS (SELECT 1 FROM non_filer_case_request_obligation c
		                  WHERE c.obligation = o.reference)
		  AND o.registration_reference > $2`
	args := []any{ObligationEscalated, after}
	if granularity == countrypack.CaseGranularityConsolidatedPerRegistration {
		query += `
		  AND NOT EXISTS (SELECT 1 FROM non_filer_case_request r
		                  WHERE r.registration_reference = o.registration_reference
		                    AND r.scope_key = $3 || o.registration_reference)`
		args = append(args, nonFilerScopeRegistrationPrefix)
	}
	query += ` ORDER BY o.registration_reference LIMIT $` + fmt.Sprint(len(args)+1)
	args = append(args, dailyPageSize)
	rows, err := d.store.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("page registrations for non-filer cases: %w", err)
	}
	defer rows.Close()
	return scanReferences(rows)
}

func (d *Daily) nonFilerCaseRegistration(ctx context.Context, lease *jobs.Lease,
	ref string, run nonFilerRun,
) error {
	return d.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, found, err := loadRegistrationViewForUpdate(ctx, tx, ref)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("request non-filer case for %s: registration view missing", ref)
		}
		obligations, err := lockNonFilerCaseObligations(ctx, tx, ref)
		if err != nil {
			return err
		}
		if len(obligations) == 0 {
			return lease.Advance(ctx, tx)
		}
		if err := d.requestOrSkipNonFilerCases(ctx, tx, lease, view, obligations, run); err != nil {
			return err
		}
		return lease.Advance(ctx, tx)
	})
}

func (d *Daily) requestOrSkipNonFilerCases(ctx context.Context, tx pgx.Tx, lease *jobs.Lease,
	view RegistrationView, obligations []nonFilerCaseObligation, run nonFilerRun,
) error {
	fresh, err := NewReliefHolds(tx, d.pack).Fresh(ctx, EnforcementSource, run.cutoff)
	if err != nil {
		return fmt.Errorf("check relief view freshness for %s: %w", view.RegistrationReference, err)
	}
	if !fresh {
		return recordReliefCheckSkips(ctx, tx, lease.Key().Window, obligations)
	}
	return d.publishNonFilerCases(ctx, tx, view, obligations, run)
}

func lockNonFilerCaseObligations(ctx context.Context, tx pgx.Tx,
	ref string,
) ([]nonFilerCaseObligation, error) {
	rows, err := tx.Query(ctx,
		`SELECT o.reference, o.period_start, o.period_end, o.effective_due_date, o.return_type
		 FROM obligation o
		 WHERE o.registration_reference = $1 AND o.state = $2 AND o.filed_return = ''
		   AND NOT EXISTS (SELECT 1 FROM non_filer_case_request_obligation c
		                   WHERE c.obligation = o.reference)
		 ORDER BY o.period_start, o.reference FOR UPDATE`,
		ref, ObligationEscalated)
	if err != nil {
		return nil, fmt.Errorf("lock escalated obligations for non-filer case %s: %w", ref, err)
	}
	defer rows.Close()
	var obligations []nonFilerCaseObligation
	for rows.Next() {
		var obligation nonFilerCaseObligation
		if err := rows.Scan(&obligation.reference, &obligation.periodStart,
			&obligation.periodEnd, &obligation.effectiveDueDate, &obligation.returnType); err != nil {
			return nil, fmt.Errorf("scan escalated obligation for non-filer case %s: %w", ref, err)
		}
		obligations = append(obligations, obligation)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate escalated obligations for non-filer case %s: %w", ref, err)
	}
	return obligations, nil
}

func recordReliefCheckSkips(ctx context.Context, tx pgx.Tx, runWindow time.Time,
	obligations []nonFilerCaseObligation,
) error {
	for _, obligation := range obligations {
		if _, err := tx.Exec(ctx,
			`INSERT INTO relief_check_skip (run_window, obligation, reason)
			 VALUES ($1, $2, $3)
			 ON CONFLICT (run_window, obligation) DO NOTHING`,
			runWindow.UTC(), obligation.reference, ReliefCheckSkipReasonNotFresh); err != nil {
			return fmt.Errorf("record relief check skip for %s: %w", obligation.reference, err)
		}
	}
	return nil
}

func (d *Daily) publishNonFilerCases(ctx context.Context, tx pgx.Tx,
	view RegistrationView, obligations []nonFilerCaseObligation, run nonFilerRun,
) error {
	taxType := d.nonFilerCaseTaxType(view, obligations)
	blocked, err := activeReliefHold(ctx, tx, view.RegistrationReference,
		view.TaxpayerReference, taxType, run.cutoff)
	if err != nil {
		return err
	}
	if run.granularity == countrypack.CaseGranularityConsolidatedPerRegistration {
		draft := nonFilerCaseDraft{
			view:        view,
			taxType:     taxType,
			scopeKey:    nonFilerScopeRegistrationPrefix + view.RegistrationReference,
			obligations: obligations,
			blocked:     blocked,
		}
		return d.createNonFilerCase(ctx, tx, draft, run)
	}
	for _, obligation := range obligations {
		draft := nonFilerCaseDraft{
			view:        view,
			taxType:     taxType,
			scopeKey:    nonFilerScopePeriodPrefix + obligation.reference,
			obligations: []nonFilerCaseObligation{obligation},
			blocked:     blocked,
		}
		if err := d.createNonFilerCase(ctx, tx, draft, run); err != nil {
			return err
		}
	}
	return nil
}

func (d *Daily) nonFilerCaseTaxType(view RegistrationView,
	obligations []nonFilerCaseObligation,
) string {
	if view.TaxType != "" {
		return view.TaxType
	}
	for _, obligation := range obligations {
		if returnType, ok := d.pack.ReturnType(obligation.returnType); ok {
			return returnType.TaxType
		}
	}
	return ""
}

func activeReliefHold(ctx context.Context, tx pgx.Tx, registrationReference,
	taxpayerReference, taxType string, at time.Time,
) (bool, error) {
	var active bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (
		   SELECT 1 FROM relief_hold_view
		   WHERE (registration_reference = $1
		          OR (taxpayer_reference = $2 AND tax_type = $3))
		     AND placed_at IS NOT NULL AND placed_at <= $4
		     AND (lifted_at IS NULL OR lifted_at > $4))`,
		registrationReference, taxpayerReference, taxType, at.UTC()).Scan(&active); err != nil {
		return false, fmt.Errorf("read active relief holds for %s: %w", registrationReference, err)
	}
	return active, nil
}

func (d *Daily) createNonFilerCase(ctx context.Context, tx pgx.Tx,
	draft nonFilerCaseDraft, run nonFilerRun,
) error {
	requestReference := nonFilerCaseRequestReference(
		draft.view.RegistrationReference, draft.scopeKey)
	payload, err := d.buildNonFilerCasePayload(draft.view, draft.taxType, requestReference,
		draft.obligations, draft.blocked, run.day)
	if err != nil {
		return err
	}
	created, err := insertNonFilerCaseRequest(ctx, tx, requestReference, draft, run.day)
	if err != nil || !created {
		return err
	}
	for _, obligation := range draft.obligations {
		if _, err := tx.Exec(ctx,
			`INSERT INTO non_filer_case_request_obligation (request, obligation)
			 VALUES ($1, $2)`, requestReference, obligation.reference); err != nil {
			return fmt.Errorf("link non-filer case request %s to obligation %s: %w",
				requestReference, obligation.reference, err)
		}
	}
	return publishNonFilerCaseRequested(ctx, tx, draft.view.RegistrationReference,
		requestReference, payload, run.cutoff)
}

func (d *Daily) buildNonFilerCasePayload(view RegistrationView, taxType, requestReference string,
	obligations []nonFilerCaseObligation, blocked bool, day string,
) (NonFilerCaseRequested, error) {
	covered := make([]NonFilerCaseObligation, 0, len(obligations))
	for _, obligation := range obligations {
		days, err := daysOverdue(day, obligation.effectiveDueDate)
		if err != nil {
			return NonFilerCaseRequested{}, err
		}
		covered = append(covered, NonFilerCaseObligation{
			Reference:   obligation.reference,
			PeriodStart: obligation.periodStart,
			PeriodEnd:   obligation.periodEnd,
			DueDate:     obligation.effectiveDueDate,
			DaysOverdue: days,
		})
	}
	return BuildNonFilerCaseRequested(NonFilerCaseRequestInput{
		RequestReference:         requestReference,
		TaxpayerReference:        view.TaxpayerReference,
		RegistrationReference:    view.RegistrationReference,
		TaxType:                  taxType,
		Obligations:              covered,
		CollectionActionsBlocked: blocked,
		RequestedOn:              day,
	})
}

func insertNonFilerCaseRequest(ctx context.Context, tx pgx.Tx, reference string,
	draft nonFilerCaseDraft, day string,
) (bool, error) {
	tag, err := tx.Exec(ctx,
		`INSERT INTO non_filer_case_request
		 (reference, registration_reference, taxpayer_reference, tax_type, scope_key,
		  collection_actions_blocked, requested_on)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)
		 ON CONFLICT (registration_reference, scope_key) DO NOTHING`,
		reference, draft.view.RegistrationReference, draft.view.TaxpayerReference,
		draft.taxType, draft.scopeKey, draft.blocked, day)
	if err != nil {
		return false, fmt.Errorf("insert non-filer case request for %s: %w",
			draft.view.RegistrationReference, err)
	}
	return tag.RowsAffected() == 1, nil
}

func publishNonFilerCaseRequested(ctx context.Context, tx pgx.Tx, registrationReference,
	requestReference string, payload NonFilerCaseRequested, now time.Time,
) error {
	revision, err := registrationSubjectRevision(ctx, tx, registrationReference)
	if err != nil {
		return err
	}
	sequence, err := nextObligationEventSequence(ctx, tx, registrationReference, revision)
	if err != nil {
		return err
	}
	event, err := NewEvent("non-filer-case-requested:"+requestReference,
		ActionNonFilerCaseRequested, registrationReference, revision, sequence, now, payload)
	if err != nil {
		return fmt.Errorf("build non_filer_case_requested event for %s: %w",
			requestReference, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append non_filer_case_requested event for %s: %w",
			requestReference, err)
	}
	return nil
}

func nonFilerCaseRequestReference(registrationReference, scopeKey string) string {
	sum := sha256.Sum256([]byte(registrationReference + "\x00" + scopeKey))
	return "NFR-" + hex.EncodeToString(sum[:16])
}
