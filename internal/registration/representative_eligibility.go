package registration

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	reasonClientNotOrganisation       = "client_not_organisation"
	reasonRepresentativeNotIndividual = "representative_not_individual"
	reasonRoleNotVerified             = "representative role is not verified"
	reasonKindNotConfigured           = "representative kind is not configured by the pack"
	reasonClientKindCap               = "client is at the mandate cap for this representative kind"
)

// checkRepresentativeKindEligibility applies the pack's representative kind
// flags. An organisation-only kind may act only for an organisation client, and
// an individual-representative kind must be held by an individual taxpayer.
// Both mandate offer and acceptance call it, so a mandate is never in force
// for a pairing the pack does not allow.
func checkRepresentativeKindEligibility(kind countrypack.MandateKind, clientKind, representativeKind string) error {
	issues := issueList{}
	if kind.OrganisationOnly && clientKind != duplicate.KindOrganisation {
		issues.add(pointerMandateAgent, reasonClientNotOrganisation,
			"this representative kind may act only for an organisation client")
	}
	if kind.RepresentativeIndividual && representativeKind != duplicate.KindIndividual {
		issues.add(pointerMandateAgent, reasonRepresentativeNotIndividual,
			"this representative kind must be held by an individual taxpayer")
	}
	if len(issues) > 0 {
		return validationError(issues)
	}
	return nil
}

// checkClientKindCap refuses when the client already holds the pack maximum of
// accepted mandates for the kind. The advisory lock serialises concurrent
// offers and acceptances for one client and kind, so two representatives cannot
// both pass the check and exceed the cap. excluding names the mandate being
// accepted so it does not count against itself.
func (s *Service) checkClientKindCap(ctx context.Context, tx pgx.Tx, kind countrypack.MandateKind,
	client, excluding string) error {
	if err := lockMandateClientKind(ctx, tx, client, kind.Code); err != nil {
		return err
	}
	day := s.clock.Now().UTC().Format("2006-01-02")
	count, err := countAcceptedMandatesForClientKind(ctx, tx, client, kind.Code, day, excluding)
	if err != nil {
		return err
	}
	if count >= kind.MaxAcceptedPerClient {
		return domain.NewConflict(domain.ReasonClientKindCap, pointerMandateAgent, reasonClientKindCap)
	}
	return nil
}

// recheckMandateAcceptance repeats the eligibility checks at acceptance: the
// role must still be verified, the kind must still be configured, the kind
// flags must still hold and the client must still be below the per-kind cap.
func (s *Service) recheckMandateAcceptance(ctx context.Context, tx pgx.Tx, clientKind string,
	m RepresentativeMandate) error {
	profile, found, err := loadRepresentativeRoleProfile(ctx, tx, m.RepresentativeAgent)
	if err != nil {
		return err
	}
	if !found || profile.State != RepresentativeStateVerified {
		return domain.NewConflict(domain.ReasonRoleNotVerified, pointerMandateAgent, "representative role is not verified")
	}
	kind, ok := s.pack.MandateKind(m.Kind)
	if !ok {
		return domain.NewConflict(domain.ReasonKindNotConfigured, pointerMandateAgent, "representative kind is not configured by the pack")
	}
	if err := checkRepresentativeKindEligibility(kind, clientKind, profile.PartyKind); err != nil {
		return err
	}
	return s.checkClientKindCap(ctx, tx, kind, m.Client, m.Reference)
}

// representativeRoleProfile is the role state and the party kind of the
// taxpayer that holds the role.
type representativeRoleProfile struct {
	State     string
	PartyKind string
}

func loadRepresentativeRoleProfile(ctx context.Context, db store.DBTX, agent string) (representativeRoleProfile, bool, error) {
	var p representativeRoleProfile
	err := db.QueryRow(ctx,
		`SELECT a.state, p.kind
		 FROM representative_agent a
		 JOIN taxpayer t ON t.reference = a.taxpayer
		 JOIN party p ON p.reference = t.party
		 WHERE a.reference = $1`, agent,
	).Scan(&p.State, &p.PartyKind)
	if errors.Is(err, pgx.ErrNoRows) {
		return representativeRoleProfile{}, false, nil
	}
	if err != nil {
		return representativeRoleProfile{}, false, fmt.Errorf("load representative role profile: %w", err)
	}
	return p, true, nil
}

// lockMandateClientKind takes a transaction-scoped advisory lock for one client
// and representative kind. It never blocks row locks held by other flows.
func lockMandateClientKind(ctx context.Context, db store.DBTX, client, kind string) error {
	if _, err := db.Exec(ctx,
		`SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "mandate-kind|"+client+"|"+kind,
	); err != nil {
		return fmt.Errorf("lock mandate client kind: %w", err)
	}
	return nil
}

// countAcceptedMandatesForClientKind counts the client's accepted mandates of
// one kind that have not reached their exclusive end day, ignoring one mandate.
func countAcceptedMandatesForClientKind(ctx context.Context, db store.DBTX, client, kind, day, excluding string) (int, error) {
	var n int
	err := db.QueryRow(ctx,
		`SELECT count(*) FROM representative_mandate
		 WHERE client = $1 AND kind = $2 AND state = 'accepted'
		   AND valid_until > $3::date AND reference <> $4`,
		client, kind, day, excluding,
	).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count accepted client mandates by kind: %w", err)
	}
	return n, nil
}
