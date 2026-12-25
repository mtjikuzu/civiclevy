package registration

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

// OfferMandate lets the client's owner offer a dated, action- and tax-type-scoped
// mandate to a verified representative agent. Nothing is in force yet.
func (s *Service) OfferMandate(ctx context.Context, actor auth.Principal, requestID, tin string,
	req OfferMandateRequest) (RepresentativeMandate, error) {
	now := s.clock.Now().UTC()
	var out RepresentativeMandate
	var outcomeErr error
	err := s.store.WithTx(auth.WithPrincipal(ctx, actor), func(ctx context.Context, tx pgx.Tx) error {
		m, err := s.offerMandateCore(ctx, tx, actor, requestID, tin, req, now)
		if err == nil {
			out = m
			return nil
		}
		return s.handleMandateWriteRefusal(ctx, tx, actor, requestID, err, &outcomeErr)
	})
	if err != nil {
		return RepresentativeMandate{}, err
	}
	if outcomeErr != nil {
		return RepresentativeMandate{}, outcomeErr
	}
	return s.hydrateMandate(out, now), nil
}

func (s *Service) offerMandateCore(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID, tin string,
	req OfferMandateRequest, now time.Time) (RepresentativeMandate, error) {
	if actor.ID == "" {
		return RepresentativeMandate{}, refuse(refusalTargetMandate, "", domain.ErrForbidden)
	}
	clientParty, client, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil {
		return RepresentativeMandate{}, err
	}
	if !found {
		return RepresentativeMandate{}, refuse(refusalTargetMandate, refusalOffice(actor), domain.ErrNotFound)
	}
	if !mandateActorOwns(string(actor.ID), clientParty.Owner) {
		return RepresentativeMandate{}, refuse(clientParty.Reference, clientParty.Office, domain.ErrForbidden)
	}
	return s.createMandateOffer(ctx, tx, mandateOfferCommand{actor: actor, requestID: requestID, clientParty: clientParty, client: client, req: req, now: now})
}

type mandateOfferCommand struct {
	actor       auth.Principal
	requestID   string
	clientParty partyRecord
	client      TaxpayerSummary
	req         OfferMandateRequest
	now         time.Time
}

func (s *Service) createMandateOffer(ctx context.Context, tx pgx.Tx, in mandateOfferCommand) (RepresentativeMandate, error) {
	actor, requestID, clientParty, client, req, now := in.actor, in.requestID, in.clientParty, in.client, in.req, in.now
	agent, err := s.validateMandateOfferParties(ctx, tx, clientParty, client, req)
	if err != nil {
		return RepresentativeMandate{}, err
	}
	actions, taxTypes, dates, err := s.validateMandateScope(clientParty, agent, req, now)
	if err != nil {
		return RepresentativeMandate{}, err
	}
	m, err := s.newMandate(ctx, tx, mandateOfferInput{stepUpProof: req.StepUpProof, clientParty: clientParty, clientRef: client.Reference, clientTIN: client.TIN, actor: actor, agent: agent, actions: actions, taxTypes: taxTypes, dates: dates, now: now})
	if err != nil {
		return RepresentativeMandate{}, err
	}
	if err := s.writeMandateHistory(ctx, tx, mandateHistoryInput{m: m, previous: MandateStateOffered, actor: actor, office: clientParty.Office, action: ActionMandateOffered, changed: []string{fieldState}, purpose: mandatePurpose, requestID: requestID}); err != nil {
		return RepresentativeMandate{}, err
	}
	return m, nil
}

func (s *Service) validateMandateOfferParties(ctx context.Context, tx pgx.Tx, clientParty partyRecord,
	client TaxpayerSummary, req OfferMandateRequest) (RepresentativeAgent, error) {
	if client.Status != TaxpayerStatusActive {
		return RepresentativeAgent{}, refuse(clientParty.Reference, clientParty.Office,
			domain.NewConflict(domain.ReasonTaxpayerNotActive, "/taxpayer", "client taxpayer is not active"))
	}
	if err := s.requireFullTaxpayer(ctx, tx, clientParty); err != nil {
		return RepresentativeAgent{}, err
	}
	agentRef := strings.TrimSpace(req.Representative)
	issues := issueList{}
	if agentRef == "" {
		issues.add(pointerMandateAgent, reasonMissing, "representative agent reference is required")
	}
	if len(issues) > 0 {
		return RepresentativeAgent{}, refuse(clientParty.Reference, clientParty.Office, validationError(issues))
	}
	agent, found, err := loadAgentByReference(ctx, tx, agentRef)
	if err != nil {
		return RepresentativeAgent{}, err
	}
	if !found {
		return RepresentativeAgent{}, refuse(clientParty.Reference, clientParty.Office, validationError(issueList{{
			Pointer: pointerMandateAgent, Reason: reasonUnknownAgent, Detail: "representative agent does not exist",
		}}))
	}
	if agent.State != RepresentativeStateVerified {
		return RepresentativeAgent{}, refuse(clientParty.Reference, clientParty.Office, validationError(issueList{{
			Pointer: pointerMandateAgent, Reason: reasonAgentUnverified, Detail: "representative agent is not verified",
		}}))
	}
	if agent.Taxpayer == client.Reference {
		return RepresentativeAgent{}, refuse(clientParty.Reference, clientParty.Office, validationError(issueList{{
			Pointer: pointerMandateAgent, Reason: reasonSameTaxpayer, Detail: "client and representative must be different taxpayers",
		}}))
	}
	if err := s.checkMandateOfferCapacity(ctx, tx, clientParty, client, agent); err != nil {
		return RepresentativeAgent{}, err
	}
	return agent, nil
}

// checkMandateOfferCapacity applies the kind eligibility flags and every cap an
// offer must respect: one open mandate per pair, the representative's client cap
// and the client's per-kind cap.
func (s *Service) checkMandateOfferCapacity(ctx context.Context, tx pgx.Tx, clientParty partyRecord,
	client TaxpayerSummary, agent RepresentativeAgent) error {
	repKind, err := s.requireActiveFullRepresentative(ctx, tx, clientParty, agent)
	if err != nil {
		return err
	}
	kind, kindConfigured := s.pack.MandateKind(agent.Kind)
	if kindConfigured {
		if err := checkRepresentativeKindEligibility(kind, clientParty.Kind, repKind); err != nil {
			return refuse(clientParty.Reference, clientParty.Office, err)
		}
	}
	if active, err := mandatePairActive(ctx, tx, client.Reference, agent.Taxpayer); err != nil {
		return err
	} else if active {
		return refuse(clientParty.Reference, clientParty.Office,
			domain.NewConflict(domain.ReasonMandateAlreadyExists, pointerMandate, "an offered or accepted mandate already exists for the pair"))
	}
	count, err := countOpenMandatesForRepresentative(ctx, tx, agent.Taxpayer)
	if err != nil {
		return err
	}
	if count >= s.pack.Mandates.MaxAcceptedPerRepresentative {
		return refuse(clientParty.Reference, clientParty.Office,
			domain.NewConflict(domain.ReasonMandateCapReached, pointerMandate, "representative is at the mandate client cap"))
	}
	if kindConfigured {
		if err := s.checkClientKindCap(ctx, tx, kind, client.Reference, ""); err != nil {
			return refuse(clientParty.Reference, clientParty.Office, err)
		}
	}
	return nil
}

func (s *Service) requireFullTaxpayer(ctx context.Context, tx pgx.Tx, partyInfo partyRecord) error {
	full, err := loadFullTaxpayer(ctx, tx, partyInfo.Application)
	if err != nil {
		return err
	}
	if !full {
		return refuse(partyInfo.Reference, partyInfo.Office, domain.NewConflict(domain.ReasonTaxpayerNotFull, "/taxpayer", "taxpayer is not a full taxpayer"))
	}
	return nil
}

func (s *Service) requireActiveFullRepresentative(ctx context.Context, tx pgx.Tx, clientParty partyRecord,
	agent RepresentativeAgent) (string, error) {
	repTaxpayer, found, err := loadTaxpayerByReference(ctx, tx, agent.Taxpayer)
	if err != nil {
		return "", err
	}
	if !found {
		return "", refuse(clientParty.Reference, clientParty.Office, validationError(issueList{{
			Pointer: pointerMandateAgent, Reason: reasonUnknownAgent, Detail: "representative taxpayer does not exist",
		}}))
	}
	if repTaxpayer.Status != TaxpayerStatusActive {
		return "", refuse(clientParty.Reference, clientParty.Office, validationError(issueList{{
			Pointer: pointerMandateAgent, Reason: reasonNotActive, Detail: "representative taxpayer is not active",
		}}))
	}
	repParty, found, err := loadPartyByReference(ctx, tx, repTaxpayer.Party, false)
	if err != nil {
		return "", err
	}
	if !found {
		return "", refuse(clientParty.Reference, clientParty.Office, domain.ErrNotFound)
	}
	full, err := loadFullTaxpayer(ctx, tx, repParty.Application)
	if err != nil {
		return "", err
	}
	if !full {
		return "", refuse(clientParty.Reference, clientParty.Office, validationError(issueList{{
			Pointer: pointerMandateAgent, Reason: reasonNotActive, Detail: "representative is not a full taxpayer",
		}}))
	}
	return repParty.Kind, nil
}

func (s *Service) validateMandateScope(clientParty partyRecord, agent RepresentativeAgent,
	req OfferMandateRequest, now time.Time) ([]string, []string, [2]string, error) {
	kind, ok := s.pack.MandateKind(agent.Kind)
	if !ok {
		return nil, nil, [2]string{}, refuse(clientParty.Reference, clientParty.Office,
			domain.NewConflict(domain.ReasonMandateKindNotConfigured, "/representative", "representative kind is not configured by the pack"))
	}
	actions := trimmedUnique(req.Actions)
	taxTypes := trimmedUnique(req.TaxTypes)
	issues := issueList{}
	if len(actions) == 0 {
		issues.add(pointerActions, reasonMissing, "at least one action is required")
	}
	for _, action := range actions {
		if !slices.Contains(s.pack.Mandates.Actions, action) || !slices.Contains(kind.Actions, action) {
			issues.add(pointerActions, reasonActionNotAllowed, "action is not configured for this representative kind")
		}
	}
	for _, taxType := range taxTypes {
		if !s.pack.HasTaxType(taxType) {
			issues.add(pointerTaxTypes, reasonUnknownCode, "tax type is not enabled by the country pack")
		}
	}
	dates := s.validateMandateDates(req.ValidFrom, req.ValidUntil, &issues)
	if len(issues) > 0 {
		return nil, nil, [2]string{}, refuse(clientParty.Reference, clientParty.Office, validationError(issues))
	}
	_ = now
	return actions, taxTypes, dates, nil
}

func (s *Service) validateMandateDates(from, until string, issues *issueList) [2]string {
	from = strings.TrimSpace(from)
	until = strings.TrimSpace(until)
	if !validDay(from) {
		issues.add(pointerValidFrom, reasonInvalidDate, detailInvalidDate)
	}
	if !validDay(until) {
		issues.add(pointerValidUntil, reasonInvalidDate, detailInvalidDate)
	}
	if len(*issues) > 0 {
		return [2]string{from, until}
	}
	fromDay, _ := parseDay(from)
	untilDay, _ := parseDay(until)
	if !untilDay.After(fromDay) {
		issues.add(pointerValidUntil, reasonInvalidFormat, "valid_until must be after valid_from")
		return [2]string{from, until}
	}
	maxDays := s.pack.Mandates.MaxValidDays
	if untilDay.After(fromDay.AddDate(0, 0, maxDays)) {
		issues.add(pointerValidUntil, reasonInvalidFormat, "valid_until exceeds the pack maximum after valid_from")
	}
	return [2]string{from, until}
}

type mandateOfferInput struct {
	stepUpProof string
	clientParty partyRecord
	clientRef   string
	clientTIN   string
	actor       auth.Principal
	agent       RepresentativeAgent
	actions     []string
	taxTypes    []string
	dates       [2]string
	now         time.Time
}

type mandateHistoryInput struct {
	m         RepresentativeMandate
	previous  string
	actor     auth.Principal
	office    string
	action    string
	changed   []string
	purpose   string
	requestID string
}

type mandateActionInput struct {
	actor     auth.Principal
	requestID string
	tin       string
	reference string
	action    string
	req       MandateActionRequest
	now       time.Time
}

type mandateActionDecisionInput struct {
	actor       auth.Principal
	clientParty partyRecord
	m           RepresentativeMandate
	action      string
	reason      *string
	now         time.Time
}

type mandateTransitionInput struct {
	actor       auth.Principal
	clientParty partyRecord
	m           RepresentativeMandate
	target      string
	reason      *string
	requestID   string
	now         time.Time
}

func (s *Service) newMandate(ctx context.Context, tx pgx.Tx, in mandateOfferInput) (RepresentativeMandate, error) {
	clientParty, clientRef, actor, agent := in.clientParty, in.clientRef, in.actor, in.agent
	m := RepresentativeMandate{
		Reference: mandateReference(), Client: clientRef, ClientTIN: in.clientTIN,
		Representative: agent.Taxpayer, RepresentativeTIN: agent.TIN,
		RepresentativeAgent: agent.Reference, RepresentativeRoleState: agent.State,
		Kind: agent.Kind, LicenceReference: agent.PracticeNumber,
		Actions: in.actions, TaxTypes: in.taxTypes, ValidFrom: in.dates[0], ValidUntil: in.dates[1],
		State: MandateStateOffered, GrantedBy: string(actor.ID), GrantedAt: in.now,
		PackVersion: s.pack.Edition, Revision: 1, CreatedAt: in.now,
	}
	var bankSignature string
	if slices.Contains(m.Actions, party.WalkInBankAction) {
		signature, err := s.stepUp.VerifyStepUp(ctx, actor.ID, strings.TrimSpace(in.stepUpProof))
		if err != nil || strings.TrimSpace(signature) == "" {
			return RepresentativeMandate{}, refuse(clientParty.Reference, clientParty.Office, domain.ErrForbidden)
		}
		bankSignature = strings.TrimSpace(signature)
	}
	if err := insertMandate(ctx, tx, m, bankSignature); err != nil {
		if isUniqueViolation(err) {
			return RepresentativeMandate{}, refuse(clientParty.Reference, clientParty.Office,
				domain.NewConflict(domain.ReasonMandateAlreadyExists, pointerMandate, "an offered or accepted mandate already exists for the pair"))
		}
		return RepresentativeMandate{}, err
	}
	return m, nil
}

// GetMandate returns one mandate when the actor owns either party.
func (s *Service) GetMandate(ctx context.Context, actor auth.Principal, requestID, tin, reference string) (RepresentativeMandate, error) {
	now := s.clock.Now().UTC()
	var out RepresentativeMandate
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		m, err := s.getMandateCore(ctx, tx, actor, requestID, tin, reference)
		if err != nil {
			var ref refusal
			if errors.As(err, &ref) {
				outcomeErr = ref.cause
				return nil
			}
			return err
		}
		out = m
		return nil
	})
	if err != nil {
		return RepresentativeMandate{}, err
	}
	if outcomeErr != nil {
		return RepresentativeMandate{}, outcomeErr
	}
	return s.hydrateMandate(out, now), nil
}

func (s *Service) getMandateCore(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID, tin, reference string) (RepresentativeMandate, error) {
	if actor.ID == "" {
		return RepresentativeMandate{}, refuse(refusalTargetMandate, "", domain.ErrForbidden)
	}
	clientParty, client, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil {
		return RepresentativeMandate{}, err
	}
	if !found {
		return RepresentativeMandate{}, refuse(refusalTargetMandate, refusalOffice(actor), domain.ErrNotFound)
	}
	m, found, err := loadMandateByReference(ctx, tx, reference, false)
	if err != nil {
		return RepresentativeMandate{}, err
	}
	if !found || m.Client != client.Reference {
		return RepresentativeMandate{}, refuse(clientParty.Reference, clientParty.Office, domain.ErrNotFound)
	}
	if err := s.authorizeMandateParty(ctx, tx, actor, clientParty, m); err != nil {
		return RepresentativeMandate{}, refuse(clientParty.Reference, clientParty.Office, err)
	}
	if err := s.recordRead(ctx, tx, actor, auditReadInput{office: clientParty.Office, requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetMandate, target: m.Reference, reason: mandateReadReason}); err != nil {
		return RepresentativeMandate{}, err
	}
	return m, nil
}

func (s *Service) authorizeMandateParty(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	clientParty partyRecord, m RepresentativeMandate) error {
	if mandateActorOwns(string(actor.ID), clientParty.Owner) {
		return nil
	}
	repTaxpayer, found, err := loadTaxpayerByReference(ctx, tx, m.Representative)
	if err != nil {
		return err
	}
	if !found {
		return domain.ErrNotFound
	}
	repParty, found, err := loadPartyByReference(ctx, tx, repTaxpayer.Party, false)
	if err != nil {
		return err
	}
	if !found {
		return domain.ErrNotFound
	}
	if mandateActorOwns(string(actor.ID), repParty.Owner) {
		return nil
	}
	return domain.ErrForbidden
}

// ListMandates lists the client's mandates for the client owner, or only the
// mandates naming the representative when the representative's owner asks.
func (s *Service) ListMandates(ctx context.Context, actor auth.Principal, requestID, tin string) ([]RepresentativeMandate, error) {
	now := s.clock.Now().UTC()
	var out []RepresentativeMandate
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		list, err := s.listMandatesCore(ctx, tx, actor, requestID, tin)
		if err != nil {
			var ref refusal
			if errors.As(err, &ref) {
				outcomeErr = ref.cause
				return nil
			}
			return err
		}
		out = list
		return nil
	})
	if err != nil {
		return nil, err
	}
	if outcomeErr != nil {
		return nil, outcomeErr
	}
	for i := range out {
		out[i] = s.hydrateMandate(out[i], now)
	}
	return out, nil
}

func (s *Service) listMandatesCore(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID, tin string) ([]RepresentativeMandate, error) {
	if actor.ID == "" {
		return nil, refuse(refusalTargetMandate, "", domain.ErrForbidden)
	}
	clientParty, client, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, refuse(refusalTargetMandate, refusalOffice(actor), domain.ErrNotFound)
	}
	list, err := loadMandatesForClient(ctx, tx, client.Reference)
	if err != nil {
		return nil, err
	}
	isClientOwner := mandateActorOwns(string(actor.ID), clientParty.Owner)
	if !isClientOwner {
		list, err = s.filterMandatesForRepresentativeOwner(ctx, tx, actor, list)
		if err != nil {
			return nil, refuse(clientParty.Reference, clientParty.Office, err)
		}
	}
	if err := s.recordRead(ctx, tx, actor, auditReadInput{office: clientParty.Office, requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetMandate, target: clientParty.Reference, reason: mandateReadReason}); err != nil {
		return nil, err
	}
	return list, nil
}

func (s *Service) filterMandatesForRepresentativeOwner(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	list []RepresentativeMandate) ([]RepresentativeMandate, error) {
	out := make([]RepresentativeMandate, 0)
	for i := range list {
		if err := s.authorizeMandateOwnerPair(ctx, tx, actor, list[i].Representative); err != nil {
			if errors.Is(err, domain.ErrForbidden) {
				continue
			}
			return nil, err
		}
		out = append(out, list[i])
	}
	if len(out) == 0 {
		return nil, domain.ErrForbidden
	}
	return out, nil
}

func (s *Service) authorizeMandateOwnerPair(ctx context.Context, tx pgx.Tx, actor auth.Principal, representative string) error {
	repTaxpayer, found, err := loadTaxpayerByReference(ctx, tx, representative)
	if err != nil {
		return err
	}
	if !found {
		return domain.ErrNotFound
	}
	repParty, found, err := loadPartyByReference(ctx, tx, repTaxpayer.Party, false)
	if err != nil {
		return err
	}
	if !found {
		return domain.ErrNotFound
	}
	if !mandateActorOwns(string(actor.ID), repParty.Owner) {
		return domain.ErrForbidden
	}
	return nil
}

func (s *Service) hydrateMandate(m RepresentativeMandate, now time.Time) RepresentativeMandate {
	day := localDay(s.pack, now)
	m.EffectiveState = MandateEffectiveStateForRole(m.State, m.ValidUntil, day, m.RepresentativeRoleState)
	if m.EffectiveState == MandateEffectiveStateIneffective {
		m.IneffectiveReason = mandateIneffectiveRoleSuspended
	} else {
		m.State = m.EffectiveState
	}
	if m.State == MandateStateAccepted && m.EffectiveState != MandateStateExpired {
		m.EffectiveStart = MandateEffectiveStart(m.ValidFrom, m.AcceptedAt, s.pack)
	}
	return m
}

// MandateAction applies accept, decline, withdraw, revoke or renounce.
func (s *Service) MandateAction(ctx context.Context, actor auth.Principal, requestID, tin, reference, action string,
	req MandateActionRequest) (RepresentativeMandate, error) {
	now := s.clock.Now().UTC()
	var out RepresentativeMandate
	var outcomeErr error
	err := s.store.WithTx(auth.WithPrincipal(ctx, actor), func(ctx context.Context, tx pgx.Tx) error {
		m, err := s.mandateActionCore(ctx, tx, mandateActionInput{actor: actor, requestID: requestID, tin: tin, reference: reference, action: action, req: req, now: now})
		if err == nil {
			out = m
			return nil
		}
		return s.handleMandateWriteRefusal(ctx, tx, actor, requestID, err, &outcomeErr)
	})
	if err != nil {
		return RepresentativeMandate{}, err
	}
	if outcomeErr != nil {
		return RepresentativeMandate{}, outcomeErr
	}
	return s.hydrateMandate(out, now), nil
}

func (s *Service) mandateActionCore(ctx context.Context, tx pgx.Tx, in mandateActionInput) (RepresentativeMandate, error) {
	actor, requestID, tin, reference, action, req := in.actor, in.requestID, in.tin, in.reference, in.action, in.req
	if actor.ID == "" {
		return RepresentativeMandate{}, refuse(refusalTargetMandate, "", domain.ErrForbidden)
	}
	clientParty, client, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil {
		return RepresentativeMandate{}, err
	}
	if !found {
		return RepresentativeMandate{}, refuse(refusalTargetMandate, refusalOffice(actor), domain.ErrNotFound)
	}
	m, found, err := loadMandateByReference(ctx, tx, reference, true)
	if err != nil {
		return RepresentativeMandate{}, err
	}
	if !found || m.Client != client.Reference {
		return RepresentativeMandate{}, refuse(clientParty.Reference, clientParty.Office, domain.ErrNotFound)
	}
	if req.Revision != nil && *req.Revision != m.Revision {
		return RepresentativeMandate{}, refuse(clientParty.Reference, clientParty.Office, ErrStaleRevision)
	}
	target, err := s.authorizeMandateAction(ctx, tx, mandateActionDecisionInput{actor: actor, clientParty: clientParty, m: m, action: action, reason: req.Reason, now: in.now})
	if err != nil {
		return RepresentativeMandate{}, refuse(clientParty.Reference, clientParty.Office, err)
	}
	updated, err := s.applyMandateTransition(ctx, tx, mandateTransitionInput{actor: actor, clientParty: clientParty, m: m, target: target, reason: req.Reason, requestID: requestID, now: in.now})
	if err == nil && s.brokerScope(m) {
		err = s.publishCustomsParty(ctx, tx, m.Client)
	}
	return updated, err
}

func (s *Service) authorizeMandateAction(ctx context.Context, tx pgx.Tx, in mandateActionDecisionInput) (string, error) {
	action, reason, m, clientParty, actor := in.action, in.reason, in.m, in.clientParty, in.actor
	if action == mandateActionRevoke || action == mandateActionRenounce {
		trimmed := ""
		if reason != nil {
			trimmed = strings.TrimSpace(*reason)
		}
		if trimmed == "" {
			return "", validationError(issueList{{Pointer: "/reason", Reason: reasonMissing, Detail: "a reason is required"}})
		}
	}
	target := mandateActionTargets[action]
	event, ok := MandateTransition(m.State, target)
	if !ok {
		return "", domain.NewConflict(domain.ReasonMandateStateRefused, pointerMandate, "mandate state does not allow this action")
	}
	if target == MandateStateAccepted && localDay(s.pack, in.now) >= m.ValidUntil {
		return "", domain.NewConflict(domain.ReasonMandateExpired, pointerMandate, "mandate has expired")
	}
	if err := s.authorizeMandateActionActor(ctx, tx, actor, clientParty, m, action); err != nil {
		return "", err
	}
	if target == MandateStateAccepted {
		if err := s.authorizeMandateAcceptance(ctx, tx, clientParty, m); err != nil {
			return "", err
		}
	}
	_ = event
	return target, nil
}

// authorizeMandateAcceptance applies the caps and the kind eligibility that must
// still hold when the representative accepts.
func (s *Service) authorizeMandateAcceptance(ctx context.Context, tx pgx.Tx, clientParty partyRecord,
	m RepresentativeMandate) error {
	count, err := countOpenMandatesForRepresentative(ctx, tx, m.Representative)
	if err != nil {
		return err
	}
	if count > s.pack.Mandates.MaxAcceptedPerRepresentative {
		return domain.NewConflict(domain.ReasonMandateCapReached, pointerMandate, "representative is at the mandate client cap")
	}
	return s.recheckMandateAcceptance(ctx, tx, clientParty.Kind, m)
}

var mandateActionTargets = map[string]string{
	mandateActionAccept: MandateStateAccepted, mandateActionDecline: MandateStateDeclined,
	mandateActionWithdraw: MandateStateWithdrawn, mandateActionRevoke: MandateStateRevoked,
	mandateActionRenounce: MandateStateRenounced,
}

func (s *Service) authorizeMandateActionActor(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	clientParty partyRecord, m RepresentativeMandate, action string) error {
	clientActions := action == mandateActionWithdraw || action == mandateActionRevoke
	if clientActions {
		if mandateActorOwns(string(actor.ID), clientParty.Owner) {
			return nil
		}
		return domain.ErrForbidden
	}
	if action == mandateActionAccept || action == mandateActionDecline || action == mandateActionRenounce {
		return s.authorizeMandateOwnerPair(ctx, tx, actor, m.Representative)
	}
	return domain.ErrForbidden
}

func (s *Service) applyMandateTransition(ctx context.Context, tx pgx.Tx, in mandateTransitionInput) (RepresentativeMandate, error) {
	actor, clientParty, m, target, reason, requestID, now := in.actor, in.clientParty, in.m, in.target, in.reason, in.requestID, in.now
	event, ok := MandateTransition(m.State, target)
	if !ok {
		return RepresentativeMandate{}, domain.NewConflict(domain.ReasonMandateStateRefused, pointerMandate, "mandate state does not allow this action")
	}
	previous := m.State
	updated := m
	updated.State = target
	updated.Revision = m.Revision + 1
	updated.EndedBy = string(actor.ID)
	updated.EndedAt = &now
	if target == MandateStateAccepted {
		updated.AcceptedBy = string(actor.ID)
		updated.AcceptedAt = &now
		updated.EndedBy = ""
		updated.EndedAt = nil
	}
	if target == MandateStateAccepted {
		updated.EndReason = ""
	} else {
		updated.EndReason = mandateEndReason(target, reason)
	}
	ok, err := updateMandateState(ctx, tx, updated, m.Revision, previous, now)
	if err != nil {
		return RepresentativeMandate{}, err
	}
	if !ok {
		return RepresentativeMandate{}, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "mandate state changed concurrently")
	}
	reasonText := updated.EndReason
	if target == MandateStateAccepted {
		reasonText = "mandate accepted"
	}
	facts, err := mandateFactsFor(ctx, tx, updated, target)
	if err != nil {
		return RepresentativeMandate{}, err
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: m.Reference, previousRevision: m.Revision, revision: m.Revision + 1, action: event.Action, actor: actor.ID, office: clientParty.Office, previous: previous, next: target, changed: event.ChangedFields, reason: reasonText, purpose: mandatePurpose, channel: channelForActor(actor), requestID: requestID, mandateEventFacts: facts}); err != nil {
		return RepresentativeMandate{}, err
	}
	return updated, nil
}

func mandateEndReason(target string, reason *string) string {
	switch target {
	case MandateStateExpired:
		return mandateExpiredReason
	case MandateStateEnded:
		return mandateEndedReason
	}
	if reason != nil && strings.TrimSpace(*reason) != "" {
		return strings.TrimSpace(*reason)
	}
	return target
}

func (s *Service) writeMandateHistory(ctx context.Context, tx pgx.Tx, in mandateHistoryInput) error {
	facts, err := mandateFactsFor(ctx, tx, in.m, in.m.State)
	if err != nil {
		return err
	}
	return s.writeHistory(ctx, tx, historyInput{target: in.m.Reference, revision: 1, action: in.action, actor: in.actor.ID, office: in.office, previous: in.previous, next: in.m.State, changed: in.changed, reason: "", purpose: in.purpose, channel: channelForActor(in.actor), requestID: in.requestID, mandateEventFacts: facts})
}

// mandateFactsFor builds the mandate scope a consumer needs to keep its own
// copy of the mandate view.
func mandateFactsFor(ctx context.Context, tx pgx.Tx, m RepresentativeMandate, state string) (mandateEventFacts, error) {
	principal, err := representativePrincipal(ctx, tx, m.Representative)
	if err != nil {
		return mandateEventFacts{}, err
	}
	return mandateEventFacts{
		actions:                 slices.Clone(m.Actions),
		clientReference:         m.Client,
		mandateReference:        m.Reference,
		representativePrincipal: principal,
		representativeReference: m.Representative,
		state:                   state,
		taxTypes:                slices.Clone(m.TaxTypes),
		validFrom:               m.ValidFrom,
		validUntil:              m.ValidUntil,
	}, nil
}

func representativePrincipal(ctx context.Context, tx pgx.Tx, representative string) (string, error) {
	taxpayer, found, err := loadTaxpayerByReference(ctx, tx, representative)
	if err != nil {
		return "", err
	}
	if !found {
		return "", domain.ErrNotFound
	}
	partyInfo, found, err := loadPartyByReference(ctx, tx, taxpayer.Party, false)
	if err != nil {
		return "", err
	}
	if !found {
		return "", domain.ErrNotFound
	}
	return partyInfo.Owner, nil
}

func (s *Service) handleMandateWriteRefusal(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, err error, outcomeErr *error) error {
	var ref refusal
	if !errors.As(err, &ref) {
		return err
	}
	if !ref.skipAudit {
		office := ref.office
		if office == "" {
			office = refusalOffice(actor)
		}
		if auditErr := s.recordActionFailed(ctx, tx, actor, actionFailedInput{office: office, requestID: requestID, purpose: mandatePurpose, target: ref.target, reason: refusalReason(ref.cause)}); auditErr != nil {
			return auditErr
		}
	}
	*outcomeErr = ref.cause
	return nil
}

// expireMandatesTx closes every offered or accepted mandate whose exclusive end
// has been reached. Persisted state changes once, so repeated runs record one
// expiry.
func (s *Service) expireMandatesTx(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID, day string,
	now time.Time, result *DueWorkResult) error {
	due, err := loadOpenMandatesDue(ctx, tx, day)
	if err != nil {
		return err
	}
	for i := range due {
		m := due[i]
		event, ok := MandateTransition(m.State, MandateStateExpired)
		if !ok {
			continue
		}
		previous := m.State
		m.State = MandateStateExpired
		m.EndedBy = string(actor.ID)
		m.EndedAt = &now
		m.EndReason = mandateExpiredReason
		updated, err := updateMandateState(ctx, tx, m, m.Revision, previous, now)
		if err != nil {
			return err
		}
		if !updated {
			continue
		}
		facts, err := mandateFactsFor(ctx, tx, m, MandateStateExpired)
		if err != nil {
			return err
		}
		if err := s.writeHistory(ctx, tx, historyInput{target: m.Reference, previousRevision: m.Revision, revision: m.Revision + 1, action: event.Action, actor: actor.ID, office: fallbackOffice, previous: previous, next: MandateStateExpired, changed: event.ChangedFields, reason: mandateExpiredReason, purpose: mandatePurpose, channel: channelService, requestID: requestID, mandateEventFacts: facts}); err != nil {
			return err
		}
		result.Order = append(result.Order, DailyWorkStep{
			Stage: stageExpireMandates, Kind: ActionMandateExpired, Target: m.Reference,
		})
	}
	return nil
}
