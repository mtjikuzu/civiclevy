package registration

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

type customsInput struct {
	trustedWeight  *int
	actor          auth.Principal
	requestID, tin string
	change         customsChange
	grant          countrypack.Grant
	now            time.Time
}

func (s *Service) reconcileCustoms(ctx context.Context, in customsInput) (customsResult, error) {
	var out customsResult
	var denied error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		err := pgx.BeginFunc(ctx, tx, func(inner pgx.Tx) error {
			var err error
			out, err = s.reconcileCustomsTx(ctx, inner, in)
			return err
		})
		if err == nil {
			return nil
		}
		if isRefusal(err) {
			err = refuse(refusalTargetTraderEnquiry, refusalOffice(in.actor), unwrapRefusal(err))
		}
		return s.handleExecuteRefusal(ctx, tx, in.actor, in.requestID, "customs_party_change", err, &denied)
	})
	if err != nil {
		return customsResult{}, err
	}
	return out, denied
}

func (s *Service) reconcileCustomsTx(ctx context.Context, tx pgx.Tx, in customsInput) (customsResult, error) {
	in.now = s.clock.Now().UTC()
	var ok bool
	in.grant, ok = s.customsPartyGrant(in.now)
	if !ok || in.actor.ID == "" || !in.actor.HasRole(auth.RoleService) {
		return customsResult{}, domain.ErrForbidden
	}
	if in.change.Version <= 0 {
		return customsResult{}, validationError(issueList{{Pointer: "/version", Reason: reasonInvalidValue, Detail: "positive source version required"}})
	}
	if err := in.change.Party.authorizeFields(in.grant); err != nil {
		return customsResult{}, err
	}
	target, reg, err := s.customsChangeTarget(ctx, tx, in)
	if err != nil {
		return customsResult{}, err
	}
	taxpayer := target.taxpayer.Reference
	prior, err := priorCustomsChange(ctx, tx, taxpayer, in.change)
	if err != nil || prior.Outcome != "" {
		return prior, err
	}
	out, err := s.stageCustomsChange(ctx, tx, in, target, reg)
	if err != nil {
		return customsResult{}, err
	}
	return s.exchangeTraderAuthority(ctx, tx, in, target, reg.State, out)
}

func (s *Service) customsChangeTarget(ctx context.Context, tx pgx.Tx, in customsInput) (enquiryTarget, TypeRegistration, error) {
	p, t, found, err := queryPartyByTIN(ctx, tx, in.tin, true)
	if err != nil {
		return enquiryTarget{}, TypeRegistration{}, err
	}
	if !found || t.Status != TaxpayerStatusActive || in.change.Party.TraderID != t.TIN || !s.assignmentMatches(in.actor, p.Office, p.segment) {
		return enquiryTarget{}, TypeRegistration{}, domain.ErrNotFound
	}
	target, err := s.resolveTINTarget(ctx, tx, in.tin)
	if err != nil {
		return enquiryTarget{}, TypeRegistration{}, err
	}
	if differs(in.change.Party.CustomsID, target.customsCode) {
		return enquiryTarget{}, TypeRegistration{}, domain.ErrNotFound
	}
	regs, err := loadDatedMemberships(ctx, tx, t.Reference, in.now.Format(time.DateOnly))
	if err != nil {
		return enquiryTarget{}, TypeRegistration{}, err
	}
	for _, reg := range regs {
		if reg.Type == countrypack.TaxTypeCustomsExcise && reg.State != TypeRegistrationStateClosed {
			return target, reg, nil
		}
	}
	return enquiryTarget{}, TypeRegistration{}, domain.ErrNotFound
}

func (s *Service) stageCustomsChange(ctx context.Context, tx pgx.Tx, in customsInput, target enquiryTarget, reg TypeRegistration) (customsResult, error) {
	p := in.change.Party
	current := projectCustomsParty(target, reg.State, in.grant)
	changed, err := p.changesProfile(current)
	if err != nil {
		return customsResult{}, err
	}
	out := customsResult{Outcome: "unchanged"}
	if changed {
		if reg.State != TypeRegistrationStateActive {
			return customsResult{}, domain.NewConflict(domain.ReasonCustomsPartyStateRefused, "/type_registration", "customs registration is not active")
		}
		profile, err := p.amend(target.profile, current)
		if err != nil {
			return customsResult{}, err
		}
		drafts := party.NewService(s.store, s.pack, s.audit, s.clock)
		drafts.SetOwnershipKey(s.protectedKey)
		amendment := party.CustomsAmendment{Party: target.party.Reference, Revision: target.party.Revision, Profile: profile}
		out.Application, err = drafts.CreateCustomsAmendmentTx(ctx, tx, in.actor, in.requestID, amendment, in.now)
		if err != nil {
			return customsResult{}, err
		}
		out.Outcome = customsPending
	}
	if differs(p.Status, reg.State) {
		out.StatusRequest, err = s.stageCustomsStatus(ctx, tx, in, reg)
		out.Outcome = customsPending
	}
	return out, err
}

func (s *Service) stageCustomsStatus(ctx context.Context, tx pgx.Tx, in customsInput, reg TypeRegistration) (string, error) {
	proposed, err := customsProposal(in.change.Party.Status)
	if err != nil {
		return "", err
	}
	day := in.now.Format(time.DateOnly)
	req := TypeStatusProposalRequest{Revision: &reg.Revision, ProposedState: &proposed, Reason: new("Customs trader status update"), SupportingReference: &in.requestID, EventDate: &day}
	result, err := s.proposeTypeStatusCore(ctx, tx, typeStatusProposalInput{actor: in.actor, requestID: in.requestID, tin: in.tin, reference: reg.Reference, req: req, now: in.now, today: day, customs: true})
	return result.Reference, err
}
