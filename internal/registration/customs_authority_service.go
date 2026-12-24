package registration

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	fieldTier    = "aeo_tier"
	fieldBrokers = "broker_mandates"
)

// TrustedTraderRisk is evaluated independently of the immutable entry score.
type TrustedTraderRisk struct {
	Tier        string    `json:"tier"`
	Weight      int       `json:"weight"`
	Version     int64     `json:"version"`
	PackVersion string    `json:"pack_version"`
	AssessedAt  time.Time `json:"assessed_at"`
}

// CustomsBroker carries only the Customs scope. Revocation identifies an
// existing mandate by reference and expected revision.
type CustomsBroker struct {
	Reference  string `json:"reference,omitempty"`
	Revision   int    `json:"revision,omitempty"`
	Agent      string `json:"agent,omitempty"`
	ValidFrom  string `json:"valid_from,omitempty"`
	ValidUntil string `json:"valid_until,omitempty"`
	Revoked    bool   `json:"revoked,omitempty"`
}

func (s *Service) exchangeTraderAuthority(ctx context.Context, tx pgx.Tx, in customsInput, target enquiryTarget, state string, out customsResult) (customsResult, error) {
	p := in.change.Party
	if p.AEOTier != "" {
		weight, ok := s.pack.Risk.Scoring.TrustedTrader[p.AEOTier]
		if !ok {
			return customsResult{}, invalidCustomsField(fieldTier)
		}
		in.trustedWeight = &weight
	}
	for _, b := range p.Brokers {
		if err := s.changeBroker(ctx, tx, in, target, state, b); err != nil {
			return customsResult{}, err
		}
	}
	changed := in.trustedWeight != nil || len(p.Brokers) > 0
	if changed && out.Outcome != customsPending {
		out.Outcome = "applied"
	}
	ref := target.taxpayer.Reference
	if err := recordCustomsChange(ctx, tx, in, ref, out, s.pack.Edition); err != nil {
		return customsResult{}, err
	}
	if changed {
		return out, s.publishCustomsParty(ctx, tx, ref)
	}
	return out, nil
}

func (s *Service) changeBroker(ctx context.Context, tx pgx.Tx, in customsInput, target enquiryTarget, state string, b CustomsBroker) error {
	transition := mandateTransitionInput{actor: in.actor, clientParty: target.party, requestID: in.requestID, now: in.now}
	if b.Revoked {
		m, err := s.brokerForRevocation(ctx, tx, target.taxpayer.Reference, b)
		if err != nil {
			return err
		}
		transition.m = m
		transition.target = MandateStateRevoked
	} else {
		if state != TypeRegistrationStateActive {
			return domain.NewConflict(domain.ReasonCustomsPartyStateRefused, "/type_registration", "customs registration is not active")
		}
		m, err := s.offerBroker(ctx, tx, in, target, b)
		if err != nil {
			return err
		}
		transition.m = m
		transition.target = MandateStateAccepted
	}
	_, err := s.applyMandateTransition(ctx, tx, transition)
	return err
}

func (s *Service) offerBroker(ctx context.Context, tx pgx.Tx, in customsInput, target enquiryTarget, b CustomsBroker) (RepresentativeMandate, error) {
	if b.Reference != "" || b.Revision != 0 || b.ValidUntil <= in.now.Format(time.DateOnly) {
		return RepresentativeMandate{}, invalidCustomsField(fieldBrokers)
	}
	agent, found, err := loadAgentForUpdate(ctx, tx, b.Agent)
	if err != nil {
		return RepresentativeMandate{}, err
	}
	if !found || agent.Kind != s.pack.Mandates.BrokerKind {
		return RepresentativeMandate{}, invalidCustomsField(fieldBrokers)
	}
	kind, _ := s.pack.MandateKind(agent.Kind)
	if _, err = s.normalizePracticeNumber(kind, agent.PracticeNumber); err != nil {
		return RepresentativeMandate{}, invalidCustomsField(fieldBrokers)
	}
	req := OfferMandateRequest{Representative: b.Agent, Actions: []string{delegatedRequest}, TaxTypes: []string{countrypack.TaxTypeCustomsExcise}, ValidFrom: b.ValidFrom, ValidUntil: b.ValidUntil}
	return s.createMandateOffer(ctx, tx, mandateOfferCommand{actor: in.actor, requestID: in.requestID, clientParty: target.party, client: *target.taxpayer, req: req, now: in.now})
}

func (s *Service) brokerScope(m RepresentativeMandate) bool {
	return m.Kind == s.pack.Mandates.BrokerKind && slices.Equal(m.TaxTypes, []string{countrypack.TaxTypeCustomsExcise}) && slices.Equal(m.Actions, []string{delegatedRequest})
}

func (s *Service) activeBrokers(ctx context.Context, tx pgx.Tx, client string, now time.Time) ([]CustomsBroker, error) {
	mandates, err := loadBrokerMandates(ctx, tx, client, s.pack.Mandates.BrokerKind)
	if err != nil {
		return nil, err
	}
	var brokers []CustomsBroker
	for _, m := range mandates {
		if !s.brokerScope(m) || !s.permitsDelegation(m, delegation{Action: delegatedRequest, Types: m.TaxTypes}, now) {
			continue
		}
		brokers = append(brokers, CustomsBroker{Reference: m.Reference, Revision: m.Revision, Agent: m.RepresentativeAgent, ValidFrom: m.ValidFrom, ValidUntil: m.ValidUntil})
	}
	return brokers, nil
}

func (s *Service) brokerForRevocation(ctx context.Context, tx pgx.Tx, client string, b CustomsBroker) (RepresentativeMandate, error) {
	if b.Agent != "" || b.ValidFrom != "" || b.ValidUntil != "" || b.Reference == "" || b.Revision <= 0 {
		return RepresentativeMandate{}, invalidCustomsField(fieldBrokers)
	}
	m, found, err := loadMandateByReference(ctx, tx, b.Reference, true)
	if err != nil {
		return RepresentativeMandate{}, err
	}
	if !found || m.Client != client || !s.brokerScope(m) {
		return RepresentativeMandate{}, domain.ErrNotFound
	}
	if m.Revision != b.Revision || m.State != MandateStateAccepted {
		return RepresentativeMandate{}, domain.NewConflict(domain.ReasonMandateStateRefused, pointerMandate, "broker mandate changed or is not accepted")
	}
	return m, nil
}

func (s *Service) publishBrokerClients(ctx context.Context, tx pgx.Tx, agent string) error {
	mandates, err := loadOpenMandatesForAgent(ctx, tx, agent)
	if err != nil {
		return err
	}
	for _, m := range mandates {
		if m.State != MandateStateAccepted || !s.brokerScope(m) {
			continue
		}
		if err := s.publishCustomsParty(ctx, tx, m.Client); err != nil {
			return err
		}
	}
	return nil
}
