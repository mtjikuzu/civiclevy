package registration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const applicationSelect = `SELECT a.reference, a.kind, a.purpose, a.state,
		   a.owner, a.source, a.maker, ` + store.ApplicationAssignmentSQL + `, a.pack_version, a.revision,
		   a.escalated_by, a.partial_approver, a.lineage, a.holds, a.party_ref, a.taxpayer_ref, a.submitted_at,
		   a.completed_at, a.prior_party_revision, a.selections, v.profile, a.created_at, a.updated_at, a.pass_reason,
		   a.compulsory, a.compulsory_source, a.compulsory_evidence_reference,
		   COALESCE(to_char(a.statutory_start, 'YYYY-MM-DD'), ''),
		   a.compulsory_approved_by, a.compulsory_approved_at, a.claimant, COALESCE(to_char(a.capture_due_date, 'YYYY-MM-DD'), '')
	FROM party_application a LEFT JOIN party p ON p.reference=a.party_ref
	JOIN party_application_version v
	  ON v.application = a.reference AND v.revision = a.revision`

const forUpdateClause = " FOR UPDATE"

type rowScanner interface {
	Scan(dest ...any) error
}

func scanApplication(db store.DBTX, scanner rowScanner) (Application, error) {
	var a Application
	var profileJSON []byte
	var selectionsJSON []byte
	var compulsory bool
	var compulsorySource, compulsoryEvidence, statutoryStart string
	if err := scanner.Scan(
		&a.Reference, &a.Kind, &a.Purpose, &a.State, &a.Owner, &a.Source,
		&a.Maker, &a.Office, &a.segment, &a.PackVersion, &a.Revision, &a.escalatedBy, &a.partialApprover, &a.Lineage,
		&a.Holds, &a.Party, &a.TaxpayerRef, &a.SubmittedAt, &a.CompletedAt,
		&a.PriorPartyRevision, &selectionsJSON, &profileJSON, &a.CreatedAt, &a.UpdatedAt, &a.PassReason,
		&compulsory, &compulsorySource, &compulsoryEvidence, &statutoryStart,
		&a.compulsoryApprovedBy, &a.compulsoryApprovedAt, &a.Claimant, &a.CaptureDueDate,
	); err != nil {
		return Application{}, err
	}
	if a.Holds == nil {
		a.Holds = []string{}
	}
	if compulsory {
		a.Compulsory = &CompulsoryRegistration{
			Source: compulsorySource, EvidenceReference: compulsoryEvidence, StatutoryStart: statutoryStart,
		}
	}
	if err := party.DecodeProfile(db, profileJSON, &a.Profile); err != nil {
		return Application{}, fmt.Errorf("decode registration profile: %w", err)
	}
	if err := json.Unmarshal(selectionsJSON, &a.Selections); err != nil {
		return Application{}, fmt.Errorf("decode registration selections: %w", err)
	}
	if a.Selections == nil {
		a.Selections = []countrypack.TaxChoice{}
	}
	return a, nil
}

func loadApplication(ctx context.Context, db store.DBTX, reference string, forUpdate bool) (Application, bool, error) {
	query := applicationSelect + " WHERE a.reference = $1"
	if forUpdate {
		query += " FOR UPDATE OF a"
	}
	a, err := scanApplication(db, db.QueryRow(ctx, query, reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return Application{}, false, nil
	}
	if err != nil {
		return Application{}, false, fmt.Errorf("load registration application: %w", err)
	}
	if a.Lineage == "" {
		a.Lineage = a.Reference
	}
	if a.Purpose == PurposeProfileAmendment && a.Party != "" && a.PriorPartyRevision >= 1 {
		prior, found, err := loadPartyProfile(ctx, db, a.Party, a.PriorPartyRevision)
		if err != nil {
			return Application{}, false, err
		}
		if found {
			a.priorProfile = &prior
		}
	}
	return a, true, nil
}

func loadPartyProfile(ctx context.Context, db store.DBTX, partyRef string, revision int) (party.Profile, bool, error) {
	var encoded []byte
	var purpose string
	err := db.QueryRow(ctx,
		`SELECT v.profile,a.purpose FROM party_profile_version v
         JOIN party p ON p.reference = v.party JOIN party_application a ON a.reference = p.application
         WHERE v.party = $1 AND v.revision = $2`,
		partyRef, revision,
	).Scan(&encoded, &purpose)
	if errors.Is(err, pgx.ErrNoRows) {
		return party.Profile{}, false, nil
	}
	if err != nil {
		return party.Profile{}, false, fmt.Errorf("load party profile: %w", err)
	}
	var profile party.Profile
	if err := party.DecodeProfile(db, encoded, &profile); err != nil {
		return party.Profile{}, false, fmt.Errorf("decode party profile: %w", err)
	}
	profile.SimplifiedVATOnly = purpose == party.PurposeDigitalVAT
	return profile, true, nil
}

func listQueue(ctx context.Context, db store.DBTX, office string) ([]Application, error) {
	return listApplicationQueue(ctx, db, office, ` AND a.escalated_by = ''`)
}

func listControllerQueue(ctx context.Context, db store.DBTX, office, principal string) ([]Application, error) {
	return listApplicationQueue(ctx, db, office, ` AND a.state = 'held' AND a.owner <> $2 AND a.maker <> $2
        AND NOT EXISTS (SELECT FROM party_application_contributor p
                        WHERE p.application = a.reference AND p.principal = $2)
        AND EXISTS (SELECT FROM review_candidate c
                    WHERE c.application = a.reference AND c.revision = a.revision
                      AND c.resolution = 'open' AND c.match_band IN ('', 'blocking'))`, principal)
}

func listApplicationQueue(ctx context.Context, db store.DBTX, office, filter string, args ...any) ([]Application, error) {
	rows, err := db.Query(ctx,
		applicationSelect+` WHERE a.state IN ('submitted', 'held') AND COALESCE(p.office,a.office) = $1`+filter+`
		 ORDER BY a.updated_at, a.reference`, append([]any{office}, args...)...,
	)
	if err != nil {
		return nil, fmt.Errorf("list review queue: %w", err)
	}
	defer rows.Close()
	out := make([]Application, 0)
	for rows.Next() {
		a, scanErr := scanApplication(db, rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan review queue application: %w", scanErr)
		}
		if a.Lineage == "" {
			a.Lineage = a.Reference
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate review queue: %w", err)
	}
	return out, nil
}

func loadContributors(ctx context.Context, db store.DBTX, application string) ([]domain.PrincipalID, error) {
	rows, err := db.Query(ctx,
		`SELECT principal FROM party_application_contributor
		 WHERE application = $1 ORDER BY principal`, application,
	)
	if err != nil {
		return nil, fmt.Errorf("load application contributors: %w", err)
	}
	defer rows.Close()
	out := make([]domain.PrincipalID, 0)
	for rows.Next() {
		var principal string
		if err := rows.Scan(&principal); err != nil {
			return nil, fmt.Errorf("scan application contributor: %w", err)
		}
		out = append(out, domain.PrincipalID(principal))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate application contributors: %w", err)
	}
	return out, nil
}

func addContributor(ctx context.Context, db store.DBTX, application, principal string) error {
	_, err := db.Exec(ctx,
		`INSERT INTO party_application_contributor (application, principal)
		 VALUES ($1, $2) ON CONFLICT (application, principal) DO NOTHING`,
		application, principal,
	)
	if err != nil {
		return fmt.Errorf("add application contributor: %w", err)
	}
	return nil
}

func insertApplicationVersion(ctx context.Context, db store.DBTX, reference string, revision int, profile party.Profile, at time.Time) error {
	encoded, err := profile.DatabaseJSON(db)
	if err != nil {
		return fmt.Errorf("encode application profile: %w", err)
	}
	_, err = db.Exec(ctx,
		`INSERT INTO party_application_version (application, revision, profile, recorded_at)
		 VALUES ($1, $2, $3, $4)`,
		reference, revision, encoded, at,
	)
	if err != nil {
		return fmt.Errorf("insert application version: %w", err)
	}
	return nil
}

type submissionPinInput struct {
	office      string
	reference   string
	revision    int
	fromState   string
	toState     string
	packVersion string
	now         time.Time
	holds       []string
	passReason  string
}

type applicationStateInput struct {
	reference string
	revision  int
	fromState string
	toState   string
	holds     []string
	now       time.Time
}

type applicationRevisionInput struct {
	office           string
	reference        string
	expectedRevision int
	nextRevision     int
	selections       []countrypack.TaxChoice
	fromState        string
	now              time.Time
}

type applicationCompletionInput struct {
	reference   string
	revision    int
	fromState   string
	partyRef    string
	taxpayerRef string
	completedAt time.Time
}

type partyProfileRevisionInput struct {
	reference        string
	expectedRevision int
	nextRevision     int
	display          string
	onboarding       string
	now              time.Time
}

func pinSubmission(ctx context.Context, db store.DBTX, in submissionPinInput) (bool, error) {
	holds := in.holds
	if holds == nil {
		holds = []string{}
	}
	tag, err := db.Exec(ctx,
		`UPDATE party_application
		 SET state = $3, pack_version = $4, submitted_at = $5, holds = $6, updated_at = $5, pass_reason = $7, office = $9
		 WHERE reference = $1 AND revision = $2 AND state = $8`,
		in.reference, in.revision, in.toState, in.packVersion, in.now, holds, in.passReason, in.fromState, in.office,
	)
	if err != nil {
		return false, fmt.Errorf("pin submission state: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func pinEmergencySubmission(ctx context.Context, db store.DBTX, in submissionPinInput) (bool, error) {
	holds := in.holds
	if holds == nil {
		holds = []string{}
	}
	tag, err := db.Exec(ctx,
		`UPDATE party_application
		 SET pack_version = $3, submitted_at = $4, holds = $5, updated_at = $4, pass_reason = $6
		 WHERE reference = $1 AND revision = $2 AND state = 'draft'`,
		in.reference, in.revision, in.packVersion, in.now, holds, in.passReason,
	)
	if err != nil {
		return false, fmt.Errorf("pin emergency submission: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func updateApplicationState(ctx context.Context, db store.DBTX, in applicationStateInput) (bool, error) {
	holds := in.holds
	if holds == nil {
		holds = []string{}
	}
	tag, err := db.Exec(ctx,
		`UPDATE party_application
		 SET state = $3, holds = $4, updated_at = $5,
             claimant = CASE WHEN $3 IN ('submitted','held') THEN claimant ELSE '' END
		 WHERE reference = $1 AND revision = $2 AND state = $6`,
		in.reference, in.revision, in.toState, holds, in.now, in.fromState,
	)
	if err != nil {
		return false, fmt.Errorf("update application state: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func reviseApplication(ctx context.Context, db store.DBTX, in applicationRevisionInput) (bool, error) {
	encoded, err := json.Marshal(in.selections)
	if err != nil {
		return false, fmt.Errorf("encode application selections: %w", err)
	}
	if in.selections == nil {
		encoded = []byte("[]")
	}
	tag, err := db.Exec(ctx,
		`UPDATE party_application
		 SET revision = $3, escalated_by = '', partial_approver = '', state = 'draft', holds = '{}', selections = $4, updated_at = $5, office = $7
		 WHERE reference = $1 AND revision = $2 AND state = $6`,
		in.reference, in.expectedRevision, in.nextRevision, encoded, in.now, in.fromState, in.office,
	)
	if err != nil {
		return false, fmt.Errorf("revise application: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func loadApplicationSelections(ctx context.Context, db store.DBTX, reference string) ([]countrypack.TaxChoice, error) {
	var encoded []byte
	err := db.QueryRow(ctx,
		`SELECT selections FROM party_application WHERE reference = $1`, reference,
	).Scan(&encoded)
	if errors.Is(err, pgx.ErrNoRows) {
		return []countrypack.TaxChoice{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load application selections: %w", err)
	}
	var selections []countrypack.TaxChoice
	if err := json.Unmarshal(encoded, &selections); err != nil {
		return nil, fmt.Errorf("decode application selections: %w", err)
	}
	if selections == nil {
		return []countrypack.TaxChoice{}, nil
	}
	return selections, nil
}

func completeApplication(ctx context.Context, db store.DBTX, in applicationCompletionInput) (bool, error) {
	tag, err := db.Exec(ctx,
		`UPDATE party_application
		 SET state = 'completed', claimant = '', holds = '{}', party_ref = $4, taxpayer_ref = $5,
		     completed_at = $6, updated_at = $6
		 WHERE reference = $1 AND revision = $2 AND state = $3`,
		in.reference, in.revision, in.fromState, in.partyRef, in.taxpayerRef, in.completedAt,
	)
	if err != nil {
		return false, fmt.Errorf("complete application: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func insertDecision(ctx context.Context, db store.DBTX, d Decision) error {
	_, err := db.Exec(ctx,
		`INSERT INTO registration_decision
		 (target, target_revision, action, actor, office, reason, recorded_at, pack_version)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		d.Target, d.Revision, d.Action, d.Actor, d.Office, d.Reason, d.RecordedAt, d.PackVersion,
	)
	if err != nil {
		return fmt.Errorf("insert registration decision: %w", err)
	}
	return nil
}

func loadDecisions(ctx context.Context, db store.DBTX, target string) ([]Decision, error) {
	rows, err := db.Query(ctx,
		`SELECT target, target_revision, action, actor, office, reason, recorded_at, pack_version
		 FROM registration_decision WHERE target = $1 ORDER BY id`, target,
	)
	if err != nil {
		return nil, fmt.Errorf("load registration decisions: %w", err)
	}
	defer rows.Close()
	out := make([]Decision, 0)
	for rows.Next() {
		var d Decision
		if err := rows.Scan(&d.Target, &d.Revision, &d.Action, &d.Actor, &d.Office, &d.Reason, &d.RecordedAt, &d.PackVersion); err != nil {
			return nil, fmt.Errorf("scan registration decision: %w", err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate registration decisions: %w", err)
	}
	return out, nil
}

func hasExactHold(ctx context.Context, db store.DBTX, app Application) (bool, error) {
	var held bool
	err := db.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM review_candidate WHERE application = $1 AND revision = $2
		  AND criterion = 'exact_identity' AND resolution IN ('open', 'confirmed')
	)`, app.Reference, app.Revision).Scan(&held)
	if err != nil {
		return false, fmt.Errorf("check exact identity hold: %w", err)
	}
	return held, nil
}

func candidateCountsTx(ctx context.Context, db store.DBTX, application string, revision int) (open, confirmed int, err error) {
	if err = db.QueryRow(ctx,
		`SELECT COALESCE(SUM(CASE WHEN resolution = 'open' THEN 1 ELSE 0 END), 0),
		        COALESCE(SUM(CASE WHEN resolution = 'confirmed' THEN 1 ELSE 0 END), 0)
		 FROM review_candidate
		 WHERE application = $1 AND revision = $2
		   AND match_band IN ('', 'blocking')`,
		application, revision,
	).Scan(&open, &confirmed); err != nil {
		return 0, 0, fmt.Errorf("count review candidates: %w", err)
	}
	return open, confirmed, nil
}

type partyRecord struct {
	segment     string
	Reference   string
	Application string
	Kind        string
	Owner       string
	Office      string
	PackVersion string
	Revision    int
	DisplayName string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func insertParty(ctx context.Context, db store.DBTX, p partyRecord) error {
	_, err := db.Exec(ctx,
		`INSERT INTO party
		 (reference, application, kind, owner, office, pack_version, revision,
		  display_name, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		p.Reference, p.Application, p.Kind, p.Owner, p.Office, p.PackVersion,
		p.Revision, p.DisplayName, p.CreatedAt, p.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("insert party: %w", err)
	}
	return nil
}

func insertPartyProfile(ctx context.Context, db store.DBTX, partyRef string, revision int, profile party.Profile, at time.Time) error {
	encoded, err := profile.DatabaseJSON(db)
	if err != nil {
		return fmt.Errorf("encode party profile: %w", err)
	}
	_, err = db.Exec(ctx,
		`INSERT INTO party_profile_version (party, revision, profile, recorded_at)
		 VALUES ($1, $2, $3, $4)`,
		partyRef, revision, encoded, at,
	)
	if err != nil {
		return fmt.Errorf("insert party profile: %w", err)
	}
	return nil
}

func loadPartyByOwner(ctx context.Context, db store.DBTX, owner string) (partyRecord, bool, error) {
	var p partyRecord
	err := db.QueryRow(ctx,
		`SELECT reference, application, kind, owner, office, `+store.AssignmentSegmentSQL+`, pack_version,
		        revision, display_name, created_at, updated_at
		 FROM party p WHERE owner = $1 ORDER BY created_at DESC, reference DESC LIMIT 1`, owner,
	).Scan(&p.Reference, &p.Application, &p.Kind, &p.Owner, &p.Office, &p.segment,
		&p.PackVersion, &p.Revision, &p.DisplayName, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return partyRecord{}, false, nil
	}
	if err != nil {
		return partyRecord{}, false, fmt.Errorf("load party by owner: %w", err)
	}
	return p, true, nil
}

func loadPartyByTIN(ctx context.Context, db store.DBTX, tin string) (partyRecord, TaxpayerSummary, bool, error) {
	return queryPartyByTIN(ctx, db, tin, false)
}

func queryPartyByTIN(ctx context.Context, db store.DBTX, tin string, lock bool) (partyRecord, TaxpayerSummary, bool, error) {
	var p partyRecord
	var t TaxpayerSummary
	query :=
		`SELECT p.reference, p.application, p.kind, p.owner, p.office, ` + store.AssignmentSegmentSQL + `,
		        p.pack_version, p.revision, p.display_name, p.created_at, p.updated_at,
		        t.reference, t.party, t.tin, to_char(t.registered_on, 'YYYY-MM-DD'), t.status
		 FROM taxpayer t JOIN party p ON p.reference = t.party WHERE t.tin = $1`

	if lock {
		query += forUpdateClause
	}
	err := db.QueryRow(ctx, query, tin).Scan(&p.Reference, &p.Application, &p.Kind, &p.Owner, &p.Office, &p.segment,
		&p.PackVersion, &p.Revision, &p.DisplayName, &p.CreatedAt, &p.UpdatedAt,
		&t.Reference, &t.Party, &t.TIN, &t.RegisteredOn, &t.Status)
	if errors.Is(err, pgx.ErrNoRows) {
		return partyRecord{}, TaxpayerSummary{}, false, nil
	}
	if err != nil {
		return partyRecord{}, TaxpayerSummary{}, false, fmt.Errorf("load party by tin: %w", err)
	}
	return p, t, true, nil
}

func loadTaxpayerByParty(ctx context.Context, db store.DBTX, partyRef string) (TaxpayerSummary, bool, error) {
	var t TaxpayerSummary
	err := db.QueryRow(ctx,
		`SELECT reference, party, tin, to_char(registered_on, 'YYYY-MM-DD'), status
		 FROM taxpayer WHERE party = $1`, partyRef,
	).Scan(&t.Reference, &t.Party, &t.TIN, &t.RegisteredOn, &t.Status)
	if errors.Is(err, pgx.ErrNoRows) {
		return TaxpayerSummary{}, false, nil
	}
	if err != nil {
		return TaxpayerSummary{}, false, fmt.Errorf("load taxpayer by party: %w", err)
	}
	return t, true, nil
}

func loadTaxpayerByReference(ctx context.Context, db store.DBTX, reference string) (TaxpayerSummary, bool, error) {
	var t TaxpayerSummary
	err := db.QueryRow(ctx,
		`SELECT reference, party, tin, to_char(registered_on, 'YYYY-MM-DD'), status
		 FROM taxpayer WHERE reference = $1`, reference,
	).Scan(&t.Reference, &t.Party, &t.TIN, &t.RegisteredOn, &t.Status)
	if errors.Is(err, pgx.ErrNoRows) {
		return TaxpayerSummary{}, false, nil
	}
	if err != nil {
		return TaxpayerSummary{}, false, fmt.Errorf("load taxpayer by reference: %w", err)
	}
	return t, true, nil
}

func loadPartyByReference(ctx context.Context, db store.DBTX, reference string, forUpdate bool) (partyRecord, bool, error) {
	query := `SELECT reference, application, kind, owner, office, ` + store.AssignmentSegmentSQL + `, pack_version,
	                 revision, display_name, created_at, updated_at
	          FROM party p WHERE reference = $1`
	if forUpdate {
		query += forUpdateClause
	}
	var p partyRecord
	err := db.QueryRow(ctx, query, reference).Scan(&p.Reference, &p.Application, &p.Kind,
		&p.Owner, &p.Office, &p.segment, &p.PackVersion, &p.Revision, &p.DisplayName, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return partyRecord{}, false, nil
	}
	if err != nil {
		return partyRecord{}, false, fmt.Errorf("load party by reference: %w", err)
	}
	return p, true, nil
}

func updatePartyProfileRevision(ctx context.Context, db store.DBTX, in partyProfileRevisionInput) (bool, error) {
	tag, err := db.Exec(ctx,
		`UPDATE party
		 SET revision = $3, display_name = $4, updated_at = $5,
             application = coalesce(nullif($6, ''), application)
		 WHERE reference = $1 AND revision = $2`,
		in.reference, in.expectedRevision, in.nextRevision, in.display, in.now, in.onboarding,
	)
	if err != nil {
		return false, fmt.Errorf("update party profile revision: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

const typeRegistrationSelect = typeRegistrationIdentity + `r.state, r.revision, r.updated_at,
 COALESCE(to_char(r.effective_end, 'YYYY-MM-DD'), ''),` + typeRegistrationFields

const typeRegistrationIdentity = `SELECT r.reference, r.taxpayer, r.type, `

const typeRegistrationFields = `to_char(r.requested_start, 'YYYY-MM-DD'), r.requester, r.requested_at,
	       r.voluntary,r.provisional,r.mandatory,r.request_batch, r.pack_version, r.source_application,
	       COALESCE(to_char(r.effective_start, 'YYYY-MM-DD'), ''),
	       COALESCE(r.frequency, ''),
	       COALESCE(to_char(r.first_period_start, 'YYYY-MM-DD'), ''),
	       COALESCE(to_char(r.first_period_end, 'YYYY-MM-DD'), ''),
	       r.created_at,
	       COALESCE(to_char(r.archived_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), ''),
	       COALESCE(to_char(r.terminal_event_date, 'YYYY-MM-DD'), ''),
	       r.retention_years,
	       COALESCE(to_char(r.retention_until, 'YYYY-MM-DD'), ''),
	       r.compulsory, r.compulsory_source, r.compulsory_evidence_reference,
	       COALESCE(to_char(r.statutory_start, 'YYYY-MM-DD'), ''),
	       r.approved_by, r.approved_at, r.branch_reference, COALESCE(r.fin,''), r.dormant, r.exempt, r.review_chain,
           (SELECT details FROM type_registration_details WHERE registration=r.reference AND version=1)
	FROM type_registration r`

func scanTypeRegistration(scanner rowScanner) (TypeRegistration, error) {
	var r TypeRegistration
	if err := scanner.Scan(
		&r.Reference, &r.Taxpayer, &r.Type, &r.State, &r.Revision, &r.UpdatedAt, &r.EffectiveEnd, &r.RequestedStart,
		&r.Requester, &r.RequestedAt, &r.Voluntary, &r.Provisional, &r.mandatory, &r.requestBatch, &r.PackVersion,
		&r.SourceApplication, &r.EffectiveStart,
		&r.Frequency, &r.FirstPeriodStart, &r.FirstPeriodEnd, &r.CreatedAt,
		&r.ArchivedAt, &r.TerminalEventDate, &r.RetentionYears, &r.RetentionUntil,
		&r.compulsory, &r.compulsorySource, &r.compulsoryEvidence, &r.statutoryStart,
		&r.approvedBy, &r.approvedAt, &r.BranchReference, &r.FIN, &r.Dormant, &r.Exempt, &r.reviewChain, &r.Details,
	); err != nil {
		return TypeRegistration{}, err
	}
	r.Archived = r.ArchivedAt != ""
	r.ReadOnly = r.Archived
	if r.compulsory {
		r.Compulsory = &CompulsoryRegistration{
			Source: r.compulsorySource, EvidenceReference: r.compulsoryEvidence, StatutoryStart: r.statutoryStart,
		}
	}
	return r, nil
}

func insertTypeRegistration(ctx context.Context, db store.DBTX, r TypeRegistration) error {
	requested, err := time.Parse("2006-01-02", r.RequestedStart)
	if err != nil {
		return fmt.Errorf("parse requested start: %w", err)
	}
	compulsory := false
	compulsorySource, compulsoryEvidence := "", ""
	var statutoryStart any
	if r.Compulsory != nil {
		compulsory = true
		compulsorySource = r.Compulsory.Source
		compulsoryEvidence = r.Compulsory.EvidenceReference
		start, parseErr := time.Parse("2006-01-02", r.Compulsory.StatutoryStart)
		if parseErr != nil {
			return fmt.Errorf("parse compulsory statutory start: %w", parseErr)
		}
		statutoryStart = start
	}
	_, err = db.Exec(ctx,
		`INSERT INTO type_registration
		 (reference, taxpayer, type, state, requested_start, requester, requested_at,
		  voluntary, pack_version, source_application, revision, created_at, updated_at,
		  compulsory, compulsory_source, compulsory_evidence_reference, statutory_start, provisional, request_batch, branch_reference, dormant, exempt, mandatory, review_chain)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24)`,
		r.Reference, r.Taxpayer, r.Type, r.State, requested, r.Requester, r.RequestedAt,
		r.Voluntary, r.PackVersion, r.SourceApplication, r.Revision, r.CreatedAt, r.UpdatedAt,
		compulsory, compulsorySource, compulsoryEvidence, statutoryStart, r.Provisional, r.requestBatch, r.BranchReference, r.Dormant, r.Exempt, r.mandatory, r.reviewChain,
	)
	if err != nil {
		return fmt.Errorf("insert type registration: %w", err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO type_registration_details (registration,details) VALUES ($1,$2)`, r.Reference, r.Details); err != nil {
		return fmt.Errorf("insert type details: %w", err)
	}
	return nil
}

func loadTypeRegistrationsByTaxpayer(ctx context.Context, db store.DBTX, taxpayer string) ([]TypeRegistration, error) {
	return loadScopedRegistrations(ctx, db, taxpayer, "")
}

func loadScopedRegistrations(ctx context.Context, db store.DBTX, taxpayer, code string) ([]TypeRegistration, error) {
	rows, err := db.Query(ctx, typeRegistrationSelect+` WHERE r.taxpayer=$1 AND ($2::text='' OR r.type=$2) ORDER BY r.requested_at,r.reference`, taxpayer, code)
	if err != nil {
		return nil, fmt.Errorf("list type registrations: %w", err)
	}
	defer rows.Close()
	out := make([]TypeRegistration, 0)
	for rows.Next() {
		r, scanErr := scanTypeRegistration(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan type registration: %w", scanErr)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate type registrations: %w", err)
	}
	return out, nil
}

func reservedTypesForTaxpayer(ctx context.Context, db store.DBTX, taxpayer string, choices []countrypack.TaxChoice) (bool, error) {
	types, branches := make([]string, len(choices)), make([]string, len(choices))
	for i, choice := range choices {
		types[i], branches[i] = choice.Type, choice.BranchReference
	}
	var reserved bool
	err := db.QueryRow(ctx, `SELECT EXISTS (
 SELECT FROM type_registration r
 JOIN unnest($2::text[], $3::text[]) AS requested(type, branch_reference) USING (type, branch_reference)
 WHERE r.taxpayer=$1 AND r.state IN ('pending','approved','active','suspended'))`, taxpayer, types, branches).Scan(&reserved)
	return reserved, err
}

func lockTaxpayer(ctx context.Context, db store.DBTX, reference string) (bool, error) {
	var locked string
	err := db.QueryRow(ctx, `SELECT reference FROM taxpayer WHERE reference = $1 FOR UPDATE`, reference).Scan(&locked)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("lock taxpayer: %w", err)
	}
	return true, nil
}

func addTypeRegistrationContributor(ctx context.Context, db store.DBTX, registration, principal string) error {
	_, err := db.Exec(ctx,
		`INSERT INTO type_registration_contributor (registration, principal)
		 VALUES ($1, $2) ON CONFLICT (registration, principal) DO NOTHING`,
		registration, principal,
	)
	if err != nil {
		return fmt.Errorf("add type registration contributor: %w", err)
	}
	return nil
}

func loadTypeRegistrationContributors(ctx context.Context, db store.DBTX, registration string) ([]domain.PrincipalID, error) {
	rows, err := db.Query(ctx,
		`SELECT principal FROM type_registration_contributor
		 WHERE registration = $1 ORDER BY principal`, registration,
	)
	if err != nil {
		return nil, fmt.Errorf("load type registration contributors: %w", err)
	}
	defer rows.Close()
	out := make([]domain.PrincipalID, 0)
	for rows.Next() {
		var principal string
		if err := rows.Scan(&principal); err != nil {
			return nil, fmt.Errorf("scan type registration contributor: %w", err)
		}
		out = append(out, domain.PrincipalID(principal))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate type registration contributors: %w", err)
	}
	return out, nil
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

const openMaintenanceRequestIndex = "party_application_one_open_amendment"

// isOpenMaintenanceRequestViolation matches only the partial unique index that
// reserves a taxpayer's single open amendment request.
func isOpenMaintenanceRequestViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" &&
		pgErr.ConstraintName == openMaintenanceRequestIndex
}

func loadOpenMaintenanceRequest(ctx context.Context, db store.DBTX, partyRef string) (string, error) {
	reference, found, err := findOpenMaintenanceRequest(ctx, db, partyRef)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("load open maintenance request: open request missing")
	}
	return reference, nil
}

func findOpenMaintenanceRequest(ctx context.Context, db store.DBTX, partyRef string) (string, bool, error) {
	var reference string
	err := db.QueryRow(ctx,
		`SELECT reference FROM party_application
		 WHERE purpose = 'profile_amendment' AND party_ref = $1
		   AND state IN ('submitted', 'held')
		 ORDER BY submitted_at, reference LIMIT 1`, partyRef,
	).Scan(&reference)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("find open maintenance request: %w", err)
	}
	return reference, true, nil
}

// Claim changes do not create a new version of the submitted profile.
func updateClaim(ctx context.Context, db store.DBTX, app Application, next string) error {
	tag, err := db.Exec(ctx, `UPDATE party_application SET claimant = $1
 WHERE reference = $2 AND revision = $3 AND state = $4 AND claimant = $5`,
		next, app.Reference, app.Revision, app.State, app.Claimant)
	if err != nil {
		return fmt.Errorf("update review claim: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "review claim changed concurrently"))
	}
	return nil
}

// Empty batch identifiers on legacy rows must never link unrelated requests.
func availableTaxTypes(ctx context.Context, db store.DBTX, taxpayer, batch string) ([]string, error) {
	rows, err := db.Query(ctx, `SELECT type FROM type_registration WHERE taxpayer=$1
 AND (state='active' OR ($2<>'' AND request_batch=$2 AND state IN ('pending','approved')))`, taxpayer, batch)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

type duplicateLink struct {
	candidate, taxpayer, controller string
}

// Resolve the target from the signed match, never from a client-supplied TIN.
func loadDuplicateLink(ctx context.Context, tx pgx.Tx, app Application, candidate string) (duplicateLink, error) {
	var link duplicateLink
	err := tx.QueryRow(ctx, `SELECT c.candidate_reference,t.reference,c.reviewer
 FROM review_candidate c
 JOIN identity_record i ON i.reference=c.candidate_reference
 JOIN taxpayer t ON t.party=i.party
 WHERE c.application=$1 AND c.revision=$2 AND c.candidate_reference=$3
 AND c.resolution='confirmed' AND i.state='active' AND i.kind=$4
 FOR SHARE OF c,i,t`, app.Reference, app.Revision, candidate, app.Kind).Scan(&link.candidate, &link.taxpayer, &link.controller)
	return link, err
}

func insertDuplicateLink(ctx context.Context, tx pgx.Tx, app Application, link duplicateLink, actor domain.PrincipalID, reason string, now time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO duplicate_application_link
 (application,revision,candidate_reference,taxpayer,controller,approved_by,reason,approved_at)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, app.Reference, app.Revision, link.candidate, link.taxpayer, link.controller, actor, reason, now)
	return err
}

func listSeniorQueue(ctx context.Context, db store.DBTX, office string) ([]Application, error) {
	return listApplicationQueue(ctx, db, office, ` AND a.escalated_by <> ''`)
}

func saveSeniorReview(ctx context.Context, db store.DBTX, app Application) error {
	tag, err := db.Exec(ctx, `UPDATE party_application SET state='held', holds=$3, claimant='', escalated_by=$4,
 partial_approver=$5, updated_at=$6 WHERE reference=$1 AND revision=$2 AND state IN ('submitted','held')`,
		app.Reference, app.Revision, app.Holds, app.escalatedBy, app.partialApprover, app.UpdatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrStaleRevision
	}
	return nil
}
