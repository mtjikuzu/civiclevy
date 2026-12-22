package registration

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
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
	*DatedFacts
}

// RegistrationSnapshotV1 checks the consumer's current assignment even for
// backdated queries. A refusal and a successful read both leave an audit trail.
func (s *Service) RegistrationSnapshotV1(ctx context.Context, actor auth.Principal, requestID, ref, day, recorded string) (Snapshot, error) {
	at, validation := s.resolveRegistryTime(day, recorded, nil)
	if actor.ID == "" || !actor.HasRole(auth.RoleService) || !s.validStaffOffice(actor) {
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
		if !s.assignmentMatches(actor, office, segment) {
			return Snapshot{}, domain.ErrNotFound, nil
		}
		event.target, event.office = ref, office
		view, err := s.datedRegistrations(ctx, tx, taxpayer, at, ref)
		return view.snapshot(ref, at), nil, err
	})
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
