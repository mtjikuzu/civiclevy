package registration

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func (s *Service) customsPartyGrant(now time.Time) (countrypack.Grant, bool) {
	for _, g := range s.pack.Grants {
		if g.Recipient == EnquiryRecipientCustoms && g.Purpose == "trader publication" && enquiryGrantValidity(g, now) == "" && slices.Contains(g.Fields, enquiryFieldTraderID) {
			return g, true
		}
	}
	return countrypack.Grant{}, false
}

func (s *Service) publishCustomsParty(ctx context.Context, tx pgx.Tx, taxpayer string) error {
	now := s.clock.Now().UTC()
	grant, ok := s.customsPartyGrant(now)
	if !ok {
		return nil
	}
	tin, err := lockCustomsTrader(ctx, tx, taxpayer)
	if err != nil || tin == "" {
		return err
	}
	target, err := s.resolveTINTarget(ctx, tx, tin)
	if err != nil {
		return err
	}
	party, err := s.currentCustomsParty(ctx, tx, target, grant, now)
	if err != nil || party.TraderID == "" {
		return err
	}
	return receiveCustomsParty(ctx, tx, taxpayer, party, grant.Instrument, s.pack.Edition, now)
}

func (s *Service) currentCustomsParty(ctx context.Context, tx pgx.Tx, target enquiryTarget, grant countrypack.Grant, now time.Time) (CustomsParty, error) {
	status, err := customsMembershipStatus(ctx, tx, target.taxpayer.Reference, now, s.pack)
	if err != nil || status == "" {
		return CustomsParty{}, err
	}
	if target.taxpayer.Status != TaxpayerStatusActive {
		status = target.taxpayer.Status
	}
	out := projectCustomsParty(target, status, grant)
	if status != TaxpayerStatusActive {
		return out, nil
	}
	if slices.Contains(grant.Fields, fieldTier) {
		risk, err := loadTrustedTrader(ctx, tx, target.party.Reference)
		if err != nil {
			return CustomsParty{}, err
		}
		if risk != nil {
			out.AEOTier = risk.Tier
		}
	}
	if slices.Contains(grant.Fields, fieldBrokers) {
		out.Brokers, err = s.activeBrokers(ctx, tx, target.taxpayer.Reference, now)
	}
	return out, err
}

// CustomsPartyByTIN rechecks the current grant and assignment on every read.
func (s *Service) CustomsPartyByTIN(ctx context.Context, actor auth.Principal, requestID, tin string) (CustomsParty, error) {
	now := s.clock.Now().UTC()
	grant, ok := s.customsPartyGrant(now)
	var validation error
	if !ok || actor.ID == "" || !actor.HasRole(auth.RoleService) {
		validation = domain.ErrForbidden
	}
	event := auditReadInput{requestID: requestID, purpose: audit.PurposeReadRecipient, targetKind: refusalTargetTraderEnquiry, reason: "customs_party_read"}
	return auditedSnapshot(ctx, s, actor, event, validation, func(ctx context.Context, tx pgx.Tx, event *auditReadInput) (CustomsParty, error, error) {
		target, err := s.resolveTINTarget(ctx, tx, tin)
		if isRefusal(err) {
			return CustomsParty{}, err, nil
		}
		if err != nil {
			return CustomsParty{}, nil, err
		}
		if !s.assignmentMatches(actor, target.party.Office, target.party.segment) {
			return CustomsParty{}, domain.ErrNotFound, nil
		}
		event.target = target.party.Reference
		party, err := s.currentCustomsParty(ctx, tx, target, grant, now)
		if err == nil && party.TraderID == "" {
			return CustomsParty{}, domain.ErrNotFound, nil
		}
		return party, nil, err
	})
}

func (s *Service) publishCustomsTransition(ctx context.Context, tx pgx.Tx, in historyInput) error {
	switch in.action {
	case ActionMandateExpired, ActionMandateEnded:
		return s.publishEndedBroker(ctx, tx, in.target)
	case ActionRoleSuspended, ActionRoleReinstated:
		return s.publishBrokerClients(ctx, tx, in.target)
	case ActionTypeRegistrationActivated, ActionTypeRegistrationSuspended, ActionTypeRegistrationReactivated, ActionTypeRegistrationClosed:
		reg, found, err := loadTypeRegistrationByReference(ctx, tx, in.target, false)
		if err != nil || !found {
			return err
		}
		if reg.Type == countrypack.TaxTypeCustomsExcise {
			if err := s.publishCustomsParty(ctx, tx, reg.Taxpayer); err != nil {
				return err
			}
		}
		tax, _ := s.pack.TaxDefinition(reg.Type)
		if requiresTypeHold(tax.Eligibility, in.action) {
			return s.publishHold(ctx, tx, in, reg.Taxpayer)
		}
	case ActionTaxpayerSuspended, ActionTaxpayerReactivated, ActionTaxpayerDormant, ActionTaxpayerDeregistered, ActionTaxpayerDeceased:
		if err := s.publishCustomsParty(ctx, tx, in.target); err != nil {
			return err
		}
		return s.publishParentHold(ctx, tx, in)
	}
	return nil
}

func (s *Service) publishEndedBroker(ctx context.Context, tx pgx.Tx, reference string) error {
	m, found, err := loadMandateByReference(ctx, tx, reference, false)
	if err != nil || !found || !s.brokerScope(m) {
		return err
	}
	return s.publishCustomsParty(ctx, tx, m.Client)
}
