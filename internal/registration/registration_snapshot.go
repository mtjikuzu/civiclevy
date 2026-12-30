package registration

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	snapshotMissingEvidence = "missing_evidence"
	snapshotInactive        = "inactive"
)

// Snapshot is scoped to a single canonical registration. Missing
// evidence is never an assertion that a registration was inactive.
type Snapshot struct {
	RegistrationReference string    `json:"registration_reference"`
	Date                  string    `json:"date"`
	Cutoff                time.Time `json:"cutoff"`
	Eligibility           string    `json:"eligibility"`
	TaxpayerReference     string    `json:"taxpayer_reference,omitempty"`
	TIN                   string    `json:"tin,omitempty"`
	Office                string    `json:"office,omitempty"`
	Segment               string    `json:"segment,omitempty"`
	OwnerPrincipal        string    `json:"owner_principal,omitempty"`
	FiscalYearEnd         string    `json:"fiscal_year_end,omitempty"`
	PartyReference        string    `json:"party_reference,omitempty"`
	TrustedTraderTier     string    `json:"trusted_trader_tier,omitempty"`
	*DatedFacts
}

// RegistrationSnapshotV1 checks the consumer's current assignment even for
// backdated queries. A refusal and a successful read both leave an audit trail.
func (s *Service) RegistrationSnapshotV1(ctx context.Context, actor auth.Principal, requestID, ref, day, recorded string) (Snapshot, error) {
	return s.registrationSnapshot(ctx, actor, requestID, ref, day, recorded, true)
}

// RegistrationSnapshotForService reads the version 1 snapshot for a trusted
// in-process module consumer. The read is audited like any service snapshot;
// scope is the registry module itself rather than a staff office, so the
// consumer does not need to be assigned to the registration's office.
func (s *Service) RegistrationSnapshotForService(ctx context.Context, requestID, ref string) (Snapshot, error) {
	return s.serviceSnapshot(ctx, requestID, ref, "", "")
}

func (s *Service) serviceSnapshot(ctx context.Context, requestID, ref, day, recorded string) (Snapshot, error) {
	actor := auth.Principal{ID: domain.PrincipalID("principal-service"), Roles: []auth.Role{auth.RoleService}}
	snap, err := s.registrationSnapshot(ctx, actor, requestID, ref, day, recorded, false)
	if err != nil || snap.DatedFacts == nil {
		return snap, err
	}
	tier, err := trustedTraderTier(ctx, s.store, snap.TaxpayerReference)
	if err != nil {
		return Snapshot{}, err
	}
	snap.TrustedTraderTier = tier
	return snap, nil
}

// RegistrationSnapshotsForService pages the same audited V1 query as a
// single service read. Select registrations activated by the cutoff, including
// those subsequently suspended or closed. Pending requests have no membership.
func (s *Service) RegistrationSnapshotsForService(ctx context.Context, requestID string, cutoff time.Time, after string, limit int) ([]Snapshot, error) {
	day := countrypack.StatutoryDay(s.pack, cutoff)
	rows, err := s.store.Query(ctx, `SELECT r.reference FROM type_registration r
		WHERE r.reference > $1 AND r.effective_start <= $2::date AND EXISTS (
			SELECT 1 FROM history_record h WHERE h.target = r.reference
			  AND h.action = $3 AND h.recorded_at <= $4)
		ORDER BY r.reference LIMIT $5`, after, day, ActionTypeRegistrationActivated, cutoff, limit)
	if err != nil {
		return nil, err
	}
	refs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	recorded := cutoff.Format(time.RFC3339Nano)
	page := make([]Snapshot, len(refs))
	for i, ref := range refs {
		page[i], err = s.serviceSnapshot(ctx, requestID, ref, day, recorded)
		if err != nil {
			return nil, err
		}
	}
	return page, nil
}

func (s *Service) registrationSnapshot(ctx context.Context, actor auth.Principal, requestID, ref, day, recorded string, scoped bool) (Snapshot, error) {
	at, validation := s.resolveRegistryTime(day, recorded, nil)
	if actor.ID == "" || !actor.HasRole(auth.RoleService) || (scoped && !s.validStaffOffice(actor)) {
		validation = domain.ErrForbidden
	}
	event := auditReadInput{requestID: requestID, purpose: audit.PurposeReadHistory, targetKind: refusalTargetTypeRegistration, reason: "registration_snapshot_v1"}
	return auditedSnapshot(ctx, s, actor, event, validation, func(ctx context.Context, tx pgx.Tx, event *auditReadInput) (Snapshot, error, error) {
		taxpayer, office, segment, err := snapshotScope(ctx, tx, ref)
		if errors.Is(err, pgx.ErrNoRows) {
			return Snapshot{}, domain.ErrNotFound, nil
		}
		if err != nil {
			return Snapshot{}, nil, err
		}
		if scoped && !s.assignmentMatches(actor, office, segment) {
			return Snapshot{}, domain.ErrNotFound, nil
		}
		event.target, event.office = ref, office
		view, err := s.datedRegistrations(ctx, tx, taxpayer, at, ref)
		if err != nil {
			return Snapshot{}, nil, err
		}
		result, err := s.snapshotWithFacts(ctx, tx, view, taxpayer, ref, at)
		return result, nil, err
	})
}

func (s *Service) snapshotWithFacts(ctx context.Context, tx pgx.Tx, view registryView,
	taxpayer TaxpayerSummary, ref string, at registryTime) (Snapshot, error) {
	result := view.snapshot(ref, at)
	if result.DatedFacts == nil {
		return result, nil
	}
	assignment, err := snapshotAssignmentAt(ctx, tx, taxpayer.Party, at)
	if err != nil {
		return Snapshot{}, err
	}
	result.TaxpayerReference, result.TIN = taxpayer.Reference, taxpayer.TIN
	result.PartyReference = taxpayer.Party
	result.Office, result.Segment, result.OwnerPrincipal = assignment.office, assignment.segment, assignment.owner
	if s.incomeType(result.Type) {
		result.FiscalYearEnd = view.fiscalYearEnd
	}
	return result, nil
}

type snapshotAssignment struct {
	office, segment, owner string
}

func snapshotAssignmentAt(ctx context.Context, tx pgx.Tx, party string, at registryTime) (snapshotAssignment, error) {
	var out snapshotAssignment
	err := tx.QueryRow(ctx,
		`SELECT
		   COALESCE((SELECT h.next_state FROM history_record h
		     WHERE h.target = p.reference AND h.action = $2
		       AND h.recorded_at <= $4
		       AND (h.recorded_at AT TIME ZONE 'UTC')::date <= $3::date
		     ORDER BY h.recorded_at DESC, h.id DESC LIMIT 1), a.office),
		   COALESCE((SELECT NULLIF(tc.to_segment, '') FROM history_record h
		     JOIN transfer_case tc ON tc.reference = h.metadata->>'transfer'
		     WHERE h.target = p.reference AND h.action = $2
		       AND h.recorded_at <= $4
		       AND (h.recorded_at AT TIME ZONE 'UTC')::date <= $3::date
		       AND NULLIF(tc.to_segment, '') IS NOT NULL
		     ORDER BY h.recorded_at DESC, h.id DESC LIMIT 1),
		     (SELECT CASE WHEN d.service_group = 'hnwi' THEN d.service_group ELSE d.size END
		      FROM segmentation_decision d
		      WHERE d.party = p.reference AND d.size <> ''
		      ORDER BY d.profile_revision, d.id LIMIT 1), ''),
		   p.owner
		 FROM party p JOIN party_application a ON a.reference = p.application
		 WHERE p.reference = $1`, party, ActionOfficeAssigned, at.Date, at.Cutoff).
		Scan(&out.office, &out.segment, &out.owner)
	if err != nil {
		return snapshotAssignment{}, err
	}
	return out, nil
}

func (s *Service) incomeType(code string) bool {
	tax, ok := s.pack.TaxDefinition(code)
	return ok && (tax.Eligibility == countrypack.TaxTypeIncome || tax.Income != nil)
}

func (v registryView) snapshot(ref string, at registryTime) Snapshot {
	result := Snapshot{RegistrationReference: ref, Date: at.Date, Cutoff: at.Cutoff, Eligibility: snapshotMissingEvidence}
	for i, reg := range v.members {
		if reg.Reference == ref {
			facts := v.facts(i)
			result.Eligibility = v.eligibility(i)
			result.DatedFacts = &facts
			break
		}
	}
	return result
}

func (v registryView) facts(i int) DatedFacts {
	reg := v.members[i]
	return DatedFacts{
		ParentState: v.ParentState, ParentRevision: v.parentRevision, Type: reg.Type, Revision: reg.Revision, State: reg.State, RecordedAt: reg.UpdatedAt,
		EffectiveStart: reg.EffectiveStart, EffectiveEnd: reg.EffectiveEnd, FIN: reg.FIN, BranchReference: reg.BranchReference,
		Details: reg.Details, DetailsVersion: reg.DetailsVersion, DetailsStart: reg.DetailsStart, DetailsEnd: reg.DetailsEnd,
		Frequency: reg.Frequency, Provisional: reg.Provisional, Dormant: reg.Dormant, Exempt: reg.Exempt,
	}
}

func (v registryView) eligibility(i int) string {
	reg, permission := v.members[i], v.Permissions[i]
	switch {
	case v.parentRevision == 0 || reg.Revision == 0 || reg.DetailsVersion == 0 || !v.profileKnown:
		return snapshotMissingEvidence
	case reg.State != TypeRegistrationStateActive || v.ParentState != TaxpayerStatusActive:
		return snapshotInactive
	case !permission.Allowed || reg.Dormant || reg.Exempt:
		return "ineligible"
	default:
		return "eligible"
	}
}
