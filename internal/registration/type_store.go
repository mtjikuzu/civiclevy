package registration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func parseDay(value string) (time.Time, error) {
	day, err := time.Parse("2006-01-02", value)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse day %q: %w", value, err)
	}
	return day, nil
}

// lockRegistrationTaxpayer takes the parent lock before a registration lock.
// The caller loads the registration afterwards and handles missing rows.
func lockRegistrationTaxpayer(ctx context.Context, tx pgx.Tx, registration string) error {
	_, err := tx.Exec(ctx, `SELECT reference FROM taxpayer
		WHERE reference = (SELECT taxpayer FROM type_registration WHERE reference = $1)
		FOR UPDATE`, registration)
	if err != nil {
		return fmt.Errorf("lock taxpayer for type registration: %w", err)
	}
	return nil
}

func loadTypeRegistrationByReference(ctx context.Context, db store.DBTX, reference string, forUpdate bool) (TypeRegistration, bool, error) {
	query := typeRegistrationSelect + " WHERE r.reference = $1"
	if forUpdate {
		query += " FOR UPDATE OF r"
	}
	reg, err := scanTypeRegistration(db.QueryRow(ctx, query, reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return TypeRegistration{}, false, nil
	}
	if err != nil {
		return TypeRegistration{}, false, fmt.Errorf("load type registration: %w", err)
	}
	return reg, true, nil
}

func loadTypeRegistrationForTaxpayer(ctx context.Context, db store.DBTX, taxpayer, reference string, forUpdate bool) (TypeRegistration, bool, error) {
	query := typeRegistrationSelect + " WHERE r.reference = $1 AND r.taxpayer = $2"
	if forUpdate {
		query += " FOR UPDATE OF r"
	}
	reg, err := scanTypeRegistration(db.QueryRow(ctx, query, reference, taxpayer))
	if errors.Is(err, pgx.ErrNoRows) {
		return TypeRegistration{}, false, nil
	}
	if err != nil {
		return TypeRegistration{}, false, fmt.Errorf("load taxpayer type registration: %w", err)
	}
	return reg, true, nil
}

func approveTypeRegistration(ctx context.Context, db store.DBTX, reference string, revision int, effectiveStart string, now time.Time, fin string) (bool, error) {
	day, err := parseDay(effectiveStart)
	if err != nil {
		return false, err
	}
	tag, err := db.Exec(ctx,
		`UPDATE type_registration
		 SET state = 'approved', effective_start = $3, updated_at = $4, fin = NULLIF($5,'')
		 WHERE reference = $1 AND revision = $2 AND state = 'pending'`,
		reference, revision, day, now, fin,
	)
	if err != nil {
		return false, fmt.Errorf("approve type registration: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func transitionTypeRegistrationState(ctx context.Context, db store.DBTX, reference string, revision int, fromState, toState string, now time.Time) (bool, error) {
	if toState == TypeRegistrationStateSuspended {
		return false, ErrSuspensionClearanceRequired
	}
	tag, err := db.Exec(ctx,
		`UPDATE type_registration
		 SET state = $3, updated_at = $4
		 WHERE reference = $1 AND revision = $2 AND state = $5`,
		reference, revision, toState, now, fromState,
	)
	if err != nil {
		return false, fmt.Errorf("transition type registration state: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// transitionTypeRegistrationToSuspended performs the single repository write
// that can suspend a tax type. It succeeds only when the same transaction has
// already executed a clearance case for the registration with all three gates
// recorded as passed and an independent final checker.
func transitionTypeRegistrationToSuspended(ctx context.Context, db store.DBTX, reference string, revision int,
	fromState string, now time.Time) (bool, error) {
	tag, err := db.Exec(ctx,
		`UPDATE type_registration r
		 SET state = 'suspended', updated_at = $3
		 WHERE r.reference = $1 AND r.revision = $2 AND r.state = $4
		   AND EXISTS (
		       SELECT 1 FROM suspension_case c
		       WHERE c.registration = r.reference
		         AND c.state = 'executed'
		         AND c.final_checker <> ''
		         AND (SELECT count(*) FROM suspension_check k
		              WHERE k.case_ref = c.reference AND k.outcome = 'passed') = 3
		   )`,
		reference, revision, now, fromState,
	)
	if err != nil {
		return false, fmt.Errorf("transition type registration to suspended: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return false, ErrSuspensionClearanceRequired
	}
	return true, nil
}

type typeActivationRowInput struct {
	reference        string
	revision         int
	effectiveStart   string
	frequency        string
	firstPeriodStart string
	firstPeriodEnd   string
	now              time.Time
}

func activateTypeRegistrationRow(ctx context.Context, db store.DBTX, in typeActivationRowInput) (bool, error) {
	reference, revision, effectiveStart := in.reference, in.revision, in.effectiveStart
	frequency, firstPeriodStart, now := in.frequency, in.firstPeriodStart, in.now
	day, err := parseDay(effectiveStart)
	if err != nil {
		return false, err
	}
	var firstPeriod any
	if firstPeriodStart != "" {
		parsed, parseErr := parseDay(firstPeriodStart)
		if parseErr != nil {
			return false, parseErr
		}
		firstPeriod = parsed
	}
	tag, err := db.Exec(ctx,
		`UPDATE type_registration
		 SET state = 'active', effective_start = $3, frequency = NULLIF($4, ''),
		     first_period_start = $5, updated_at = $6, first_period_end = NULLIF($7, '')::date
		 WHERE reference = $1 AND revision = $2 AND state = 'approved'`,
		reference, revision, day, frequency, firstPeriod, now, in.firstPeriodEnd,
	)
	if err != nil {
		return false, fmt.Errorf("activate type registration: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func collectRows[T any](rows pgx.Rows, scan func(rowScanner) (T, error), scanMessage, iterateMessage string) ([]T, error) {
	out := make([]T, 0)
	for rows.Next() {
		item, scanErr := scan(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("%s: %w", scanMessage, scanErr)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", iterateMessage, err)
	}
	return out, nil
}

func loadDueApprovedRegistrations(ctx context.Context, db store.DBTX, day string) ([]TypeRegistration, error) {
	parsed, err := parseDay(day)
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx,
		typeRegistrationSelect+` WHERE r.state = 'approved' AND r.effective_start IS NOT NULL
		 AND r.effective_start <= $1
		 ORDER BY r.effective_start, r.requested_at, r.reference
		 FOR UPDATE OF r SKIP LOCKED`, parsed,
	)
	if err != nil {
		return nil, fmt.Errorf("load due approved type registrations: %w", err)
	}
	defer rows.Close()
	return collectRows(rows, scanTypeRegistration, "scan due type registration", "iterate due type registrations")
}

// A later closure must not remove a membership or reveal its end at an earlier cutoff.
func membershipsAt(ctx context.Context, db store.DBTX, taxpayer string, at registryTime, includeClosed string) ([]TypeRegistration, error) {
	rows, err := db.Query(ctx, typeRegistrationIdentity+`h.next_state, COALESCE(h.target_revision,0), h.recorded_at,
 CASE WHEN EXISTS (SELECT 1 FROM history_record WHERE target=r.reference AND action=$6 AND recorded_at <= $3)
 THEN to_char(r.effective_end,'YYYY-MM-DD') ELSE '' END,`+typeRegistrationFields+membershipTransitionJoin+`
 WHERE r.taxpayer=$1 AND r.effective_start <= $2::date ORDER BY r.requested_at,r.reference`,
		taxpayer, at.Date, at.Cutoff, membershipActions(), ActionTypeRegistrationActivated, ActionTypeRegistrationClosed, includeClosed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectRows(rows, scanTypeRegistration, "scan dated membership", "iterate dated memberships")
}

func loadDatedMemberships(ctx context.Context, db store.DBTX, taxpayer, day string) ([]TypeRegistration, error) {
	parsed, err := parseDay(day)
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx,
		typeRegistrationSelect+` WHERE r.taxpayer = $1
		 AND r.state IN ('active', 'suspended', 'closed')
		 AND r.effective_start IS NOT NULL
		 AND r.effective_start <= $2
		 AND (r.effective_end IS NULL OR r.effective_end > $2)
		 ORDER BY r.requested_at, r.reference`, taxpayer, parsed,
	)
	if err != nil {
		return nil, fmt.Errorf("load dated memberships: %w", err)
	}
	defer rows.Close()
	return collectRows(rows, scanTypeRegistration, "scan dated membership", "iterate dated memberships")
}

type typeRegistrationEndInput struct {
	reference    string
	revision     int
	fromState    string
	toState      string
	effectiveEnd string
	now          time.Time
}

func transitionTypeRegistrationWithEnd(ctx context.Context, db store.DBTX, in typeRegistrationEndInput) (bool, error) {
	reference, revision, fromState, toState := in.reference, in.revision, in.fromState, in.toState
	effectiveEnd, now := in.effectiveEnd, in.now
	end, err := parseDay(effectiveEnd)
	if err != nil {
		return false, err
	}
	tag, err := db.Exec(ctx,
		`UPDATE type_registration
		 SET state = $3, effective_end = $4, updated_at = $5
		 WHERE reference = $1 AND revision = $2 AND state = $6`,
		reference, revision, toState, end, now, fromState,
	)
	if err != nil {
		return false, fmt.Errorf("close type registration: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

const typeStatusRequestSelect = `SELECT reference, registration, target_revision,
	       previous_state, proposed_state, reason, supporting_reference,
	       COALESCE(to_char(event_date, 'YYYY-MM-DD'), ''), maker, decision_state,
	       decided_by, decided_at, decision_reason, outstanding_returns,
	       acknowledged_at, COALESCE(to_char(reminder_due_on, 'YYYY-MM-DD'), ''),
	       COALESCE(to_char(cancel_due_on, 'YYYY-MM-DD'), ''),
	       reminder_sent_at, cancellation_sent_at, monitor_state, monitor_closed_at,
	       created_at, updated_at, owner, reason_code,
	       COALESCE(to_char(end_date, 'YYYY-MM-DD'), ''), evidence_references
	FROM type_registration_status_request`

func scanTypeStatusRequest(scanner rowScanner, packs ...*countrypack.Pack) (TypeStatusRequest, error) {
	var pack *countrypack.Pack
	if len(packs) > 0 {
		pack = packs[0]
	}
	var r TypeStatusRequest
	var returnsJSON []byte
	if err := scanner.Scan(
		&r.Reference, &r.Registration, &r.TargetRevision, &r.PreviousState,
		&r.ProposedState, &r.Reason, &r.SupportingReference, &r.EventDate,
		&r.Maker, &r.DecisionState, &r.DecidedBy, &r.DecidedAt,
		&r.DecisionReason, &returnsJSON, &r.AcknowledgedAt, &r.ReminderDueDate,
		&r.CancelDueDate, &r.ReminderSentAt, &r.CancellationSentAt, &r.MonitorState,
		&r.MonitorClosedAt, &r.CreatedAt, &r.UpdatedAt, &r.Owner, &r.ReasonCode,
		&r.EndDate, &r.EvidenceReferences,
	); err != nil {
		return TypeStatusRequest{}, err
	}
	if len(r.EvidenceReferences) == 0 {
		r.EvidenceReferences = nil
	}
	if len(returnsJSON) > 0 {
		if err := json.Unmarshal(returnsJSON, &r.OutstandingReturns); err != nil {
			return TypeStatusRequest{}, fmt.Errorf("decode outstanding returns: %w", err)
		}
	}
	if r.OutstandingReturns == nil {
		r.OutstandingReturns = []OutstandingReturn{}
	}
	if r.ProposedState == TypeStatusProposalReactivate &&
		r.DecisionState == TypeStatusRequestApproved && r.DecidedAt != nil {
		r.EffectiveDate = localDay(pack, *r.DecidedAt)
	}
	return r, nil
}

func optionalDay(value string) (any, error) {
	if value == "" {
		return nil, nil
	}
	return parseDay(value)
}

func insertTypeStatusRequest(ctx context.Context, db store.DBTX, r TypeStatusRequest) error {
	eventDate, err := optionalDay(r.EventDate)
	if err != nil {
		return err
	}
	reminderDue, err := optionalDay(r.ReminderDueDate)
	if err != nil {
		return err
	}
	cancelDue, err := optionalDay(r.CancelDueDate)
	if err != nil {
		return err
	}
	endDate, err := optionalDay(r.EndDate)
	if err != nil {
		return err
	}
	evidence := r.EvidenceReferences
	if evidence == nil {
		evidence = []string{}
	}
	returns := r.OutstandingReturns
	if returns == nil {
		returns = []OutstandingReturn{}
	}
	returnsJSON, err := json.Marshal(returns)
	if err != nil {
		return fmt.Errorf("encode outstanding returns: %w", err)
	}
	monitorState := r.MonitorState
	if monitorState == "" {
		monitorState = MonitorStateNone
	}
	_, err = db.Exec(ctx,
		`INSERT INTO type_registration_status_request
		 (reference, registration, target_revision, previous_state, proposed_state,
		  reason, supporting_reference, event_date, maker, decision_state,
		  decided_by, decided_at, decision_reason, outstanding_returns,
		  acknowledged_at, reminder_due_on, cancel_due_on, reminder_sent_at,
		  cancellation_sent_at, monitor_state, monitor_closed_at, created_at, updated_at, owner,
		  reason_code, end_date, evidence_references)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14,
		         $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27)`,
		r.Reference, r.Registration, r.TargetRevision, r.PreviousState, r.ProposedState,
		r.Reason, r.SupportingReference, eventDate, r.Maker, r.DecisionState,
		r.DecidedBy, r.DecidedAt, r.DecisionReason, returnsJSON,
		r.AcknowledgedAt, reminderDue, cancelDue, r.ReminderSentAt,
		r.CancellationSentAt, monitorState, r.MonitorClosedAt, r.CreatedAt, r.UpdatedAt, r.Owner,
		r.ReasonCode, endDate, evidence,
	)
	if err != nil {
		return fmt.Errorf("insert type status request: %w", err)
	}
	return nil
}

func loadTypeStatusRequests(ctx context.Context, db store.DBTX, registration string, packs ...*countrypack.Pack) ([]TypeStatusRequest, error) {
	rows, err := db.Query(ctx,
		typeStatusRequestSelect+` WHERE registration = $1 ORDER BY created_at, reference`, registration,
	)
	if err != nil {
		return nil, fmt.Errorf("load type status requests: %w", err)
	}
	out := make([]TypeStatusRequest, 0)
	for rows.Next() {
		r, scanErr := scanTypeStatusRequest(rows, packs...)
		if scanErr != nil {
			rows.Close()
			return nil, fmt.Errorf("scan type status request: %w", scanErr)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("iterate type status requests: %w", err)
	}
	rows.Close()
	for i := range out {
		if hydrateErr := hydrateTypeStatusClosureFields(ctx, db, &out[i]); hydrateErr != nil {
			return nil, hydrateErr
		}
	}
	return out, nil
}

func loadTypeStatusRequest(ctx context.Context, db store.DBTX, reference string, forUpdate bool, packs ...*countrypack.Pack) (TypeStatusRequest, bool, error) {
	query := typeStatusRequestSelect + ` WHERE reference = $1`
	if forUpdate {
		query += forUpdateClause
	}
	r, err := scanTypeStatusRequest(db.QueryRow(ctx, query, reference), packs...)
	if errors.Is(err, pgx.ErrNoRows) {
		return TypeStatusRequest{}, false, nil
	}
	if err != nil {
		return TypeStatusRequest{}, false, fmt.Errorf("load type status request: %w", err)
	}
	if hydrateErr := hydrateTypeStatusClosureFields(ctx, db, &r); hydrateErr != nil {
		return TypeStatusRequest{}, false, hydrateErr
	}
	return r, true, nil
}

func loadTypeStatusRequestForRegistration(ctx context.Context, db store.DBTX, registration, reference string, forUpdate bool, packs ...*countrypack.Pack) (TypeStatusRequest, bool, error) {
	query := typeStatusRequestSelect + ` WHERE reference = $1 AND registration = $2`
	if forUpdate {
		query += forUpdateClause
	}
	r, err := scanTypeStatusRequest(db.QueryRow(ctx, query, reference, registration), packs...)
	if errors.Is(err, pgx.ErrNoRows) {
		return TypeStatusRequest{}, false, nil
	}
	if err != nil {
		return TypeStatusRequest{}, false, fmt.Errorf("load registration type status request: %w", err)
	}
	if hydrateErr := hydrateTypeStatusClosureFields(ctx, db, &r); hydrateErr != nil {
		return TypeStatusRequest{}, false, hydrateErr
	}
	return r, true, nil
}

func updateTypeStatusRequestDecision(ctx context.Context, db store.DBTX, reference, decisionState, decidedBy, reason string, now time.Time) (bool, error) {
	tag, err := db.Exec(ctx,
		`UPDATE type_registration_status_request
		 SET decision_state = $2, decided_by = $3, decided_at = $4,
		     decision_reason = $5, updated_at = $4
		 WHERE reference = $1 AND decision_state = 'pending'`,
		reference, decisionState, decidedBy, now, reason,
	)
	if err != nil {
		return false, fmt.Errorf("decide type status request: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func pendingTypeStatusRequest(ctx context.Context, db store.DBTX, registration string) (bool, error) {
	var exists bool
	if err := db.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM type_registration_status_request
		 WHERE registration = $1 AND decision_state = 'pending')`, registration,
	).Scan(&exists); err != nil {
		return false, fmt.Errorf("check pending type status request: %w", err)
	}
	return exists, nil
}

func insertTypeRegistrationDecision(ctx context.Context, db store.DBTX, d Decision) error {
	if _, err := db.Exec(ctx,
		`INSERT INTO type_registration_decision
		 (target, target_revision, action, actor, office, reason, recorded_at, pack_version)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		d.Target, d.Revision, d.Action, d.Actor, d.Office, d.Reason, d.RecordedAt, d.PackVersion,
	); err != nil {
		return fmt.Errorf("insert type registration decision: %w", err)
	}
	return nil
}

func scanDecision(scanner rowScanner) (Decision, error) {
	var d Decision
	if err := scanner.Scan(&d.Target, &d.Revision, &d.Action, &d.Actor, &d.Office, &d.Reason, &d.RecordedAt, &d.PackVersion); err != nil {
		return Decision{}, err
	}
	return d, nil
}

func loadTypeRegistrationDecisions(ctx context.Context, db store.DBTX, target string) ([]Decision, error) {
	rows, err := db.Query(ctx,
		`SELECT target, target_revision, action, actor, office, reason, recorded_at, pack_version
		 FROM type_registration_decision WHERE target = $1 ORDER BY id`, target,
	)
	if err != nil {
		return nil, fmt.Errorf("load type registration decisions: %w", err)
	}
	defer rows.Close()
	return collectRows(rows, scanDecision, "scan type registration decision", "iterate type registration decisions")
}

func insertActivationBlockIfNew(ctx context.Context, db store.DBTX, registration, day, reason string, now time.Time) (bool, error) {
	parsed, err := parseDay(day)
	if err != nil {
		return false, err
	}
	tag, err := db.Exec(ctx,
		`INSERT INTO type_registration_activation_block (registration, day, reason, recorded_at)
		 VALUES ($1, $2, $3, $4) ON CONFLICT (registration, day) DO NOTHING`,
		registration, parsed, reason, now,
	)
	if err != nil {
		return false, fmt.Errorf("record type activation block: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// PostgreSQL calendar subtraction clamps month ends to the last valid day.
func loadCustomsFacts(ctx context.Context, db store.DBTX, taxpayer, today string, taxes countrypack.Taxes) (customsFacts, error) {
	var f customsFacts
	err := db.QueryRow(ctx, `
 WITH recent AS (
   SELECT direction FROM synthetic_customs_declaration
   WHERE taxpayer=$1 AND status='accepted'
     AND declared_on BETWEEN ($2::date - make_interval(months => $3))::date AND $2::date
 ), registered AS (
   SELECT type FROM type_registration
   WHERE taxpayer=$1 AND state IN ('active','approved','pending')
 )
 SELECT EXISTS (SELECT FROM synthetic_customs_source WHERE available),
        EXISTS (SELECT FROM recent),
        EXISTS (SELECT FROM recent WHERE direction='import'),
        EXISTS (SELECT FROM registered WHERE type=$4),
        EXISTS (SELECT FROM registered WHERE type=$5)`,
		taxpayer, today, taxes.CustomsLookbackMonths, taxes.ImportType, countrypack.TaxTypeVAT).
		Scan(&f.available, &f.declarations, &f.imports, &f.registeredImport, &f.registeredVAT)
	return f, err
}

// A walk-in party can have contact details without a linked portal principal.
// Its party reference identifies the owner, never a delivery channel.
func typeNoticeDetails(ctx context.Context, db store.DBTX, reference string) (owner, taxType, start string, err error) {
	err = db.QueryRow(ctx, `SELECT COALESCE(NULLIF(p.owner,''), p.reference), r.type,
 to_char(COALESCE(r.effective_start,r.requested_start),'YYYY-MM-DD')
 FROM type_registration r JOIN taxpayer t ON t.reference=r.taxpayer
 JOIN party p ON p.reference=t.party WHERE r.reference=$1`, reference).Scan(&owner, &taxType, &start)
	return
}

func firstCadenceBlockDay(ctx context.Context, db store.DBTX, registration, day string) (string, error) {
	var start string
	err := db.QueryRow(ctx, `SELECT COALESCE(to_char(min(day),'YYYY-MM-DD'),$3)
 FROM type_registration_activation_block WHERE registration=$1 AND reason=$2`, registration, missingFilingCadence, day).Scan(&start)
	return start, err
}
