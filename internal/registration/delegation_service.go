package registration

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

const (
	delegatedView       = "read_profile"
	delegatedHistory    = "read_history"
	delegatedRequest    = "request_tax_type"
	delegatedWithdrawal = "withdraw_pending_request"
	delegatedAmendment  = "propose_profile_amendment"
)

// The receipt contains only the scope needed to reauthorize a replay and
// references to the resulting work. The caller cannot supply this scope.
type delegation struct {
	Mandate   string   `json:"mandate"`
	TIN       string   `json:"tin"`
	Action    string   `json:"action"`
	Types     []string `json:"tax_types,omitempty"`
	actor     auth.Principal
	requestID string
}

type delegatedReceipt struct {
	deliveries []string
	Scope      delegation `json:"delegation"`
	References []string   `json:"references"`
}

type delegatedCommand struct {
	delegation
	request    RequestTaxTypesRequest
	withdrawal ReasonRequest
	reference  string
	amendment  party.DelegatedAmendment
	replay     bool
}

type delegatedScope struct {
	party    partyRecord
	taxpayer TaxpayerSummary
	now      time.Time
}

func (s *Service) permitsDelegation(m RepresentativeMandate, in delegation, now time.Time) bool {
	kind, ok := s.pack.MandateKind(m.Kind)
	if !ok || !slices.Contains(kind.Actions, in.Action) || !slices.Contains(m.Actions, in.Action) {
		return false
	}
	if m.State != MandateStateAccepted || m.RepresentativeRoleState != RepresentativeStateVerified || m.AcceptedAt == nil || now.Before(*m.AcceptedAt) {
		return false
	}
	day := now.Format(time.DateOnly)
	if day < m.ValidFrom || day >= m.ValidUntil {
		return false
	}
	return s.permitsTypes(m, in.Types)
}

func (s *Service) permitsTypes(m RepresentativeMandate, types []string) bool {
	for _, code := range types {
		if !s.pack.HasTaxType(code) || len(m.TaxTypes) > 0 && !slices.Contains(m.TaxTypes, code) {
			return false
		}
	}
	return true
}

func (s *Service) delegatedAction(ctx context.Context, in delegatedCommand) (any, error) {
	if in.Action == delegatedRequest && !in.replay && in.request.Selections != nil {
		for _, choice := range *in.request.Selections {
			in.Types = append(in.Types, choice.Type)
		}
	}
	var out any
	var denied error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		err := pgx.BeginFunc(ctx, tx, func(inner pgx.Tx) error {
			var err error
			out, err = s.performDelegated(ctx, inner, in)
			return err
		})
		if err == nil {
			return nil
		}
		var ref refusal
		if errors.As(err, &ref) {
			err = ref.cause
		}
		if !isRefusal(err) {
			return err
		}
		denied = err
		if in.isRead() {
			return s.recordReadDenied(ctx, tx, in.actor, auditReadInput{office: refusalOffice(in.actor), requestID: in.requestID, purpose: audit.PurposeReadSearch, targetKind: refusalTargetMandate, reason: refusalReason(err)})
		}
		return s.recordActionFailed(ctx, tx, in.actor, actionFailedInput{office: refusalOffice(in.actor), requestID: in.requestID, purpose: mandatePurpose, target: refusalTargetMandate, reason: refusalReason(err)})
	})
	if err != nil {
		return nil, err
	}
	if receipt, ok := out.(delegatedReceipt); ok && denied == nil && len(receipt.deliveries) > 0 {
		return out, s.attemptCommittedRiskDeliveries(ctx, receipt.deliveries, in.actor.ID)
	}
	return out, denied
}

func (in delegatedCommand) isRead() bool {
	return in.replay || in.Action == delegatedView || in.Action == delegatedHistory
}

func (s *Service) performDelegated(ctx context.Context, tx pgx.Tx, in delegatedCommand) (any, error) {
	if in.actor.ID == "" || !in.actor.HasRole(auth.RoleApplicant) {
		return nil, domain.ErrForbidden
	}
	m, err := lockDelegation(ctx, tx, in.delegation)
	if err != nil {
		return nil, err
	}
	now := s.clock.Now().UTC()
	if !s.permitsDelegation(m, in.delegation, now) {
		return nil, domain.ErrForbidden
	}
	p, t, found, err := loadPartyByTIN(ctx, tx, in.TIN)
	if err != nil {
		return nil, err
	}
	if !found || t.Reference != m.Client {
		return nil, domain.ErrForbidden
	}
	ctx = audit.WithDelegation(ctx, m.Client, p.Reference, m.Reference)
	scope := delegatedScope{p, t, now}
	if in.isRead() {
		return s.delegatedRead(ctx, tx, in, scope)
	}
	switch in.Action {
	case delegatedRequest:
		return s.delegatedTypeRequest(ctx, tx, in, scope)
	case delegatedWithdrawal:
		return s.delegatedWithdraw(ctx, tx, in, scope, m)
	case delegatedAmendment:
		return s.delegatedProposal(ctx, tx, in, scope)
	}
	return nil, domain.ErrForbidden
}

func (s *Service) delegatedRead(ctx context.Context, tx pgx.Tx, in delegatedCommand, scope delegatedScope) (any, error) {
	reason := in.Action
	if in.replay {
		reason = "delegated_receipt_read"
	}
	if err := s.recordRead(ctx, tx, in.actor, auditReadInput{office: scope.party.Office, requestID: in.requestID, purpose: audit.PurposeReadSearch, targetKind: refusalTargetMandate, target: in.Mandate, reason: reason}); err != nil {
		return nil, err
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: in.Mandate, action: reason, actor: in.actor.ID, office: scope.party.Office, purpose: mandatePurpose, channel: channelSelfService, requestID: in.requestID, metadata: map[string]any{"tax_types": in.Types}}); err != nil {
		return nil, err
	}
	if in.replay {
		return nil, nil
	}
	regs, err := loadScopedRegistrations(ctx, tx, scope.taxpayer.Reference, in.Types[0])
	if err != nil {
		return nil, err
	}

	if in.Action == delegatedView {
		for i := range regs {
			if err := projectDetails(ctx, tx, &regs[i], scope.now.Format(time.DateOnly)); err != nil {
				return nil, err
			}
		}
		return regs, nil
	}
	history := []audit.HistoryEntry{}
	for _, reg := range regs {
		entries, err := audit.ReadHistory(ctx, tx, reg.Reference)
		if err != nil {
			return nil, err
		}
		history = append(history, entries...)
	}
	return history, nil
}

func (s *Service) delegatedTypeRequest(ctx context.Context, tx pgx.Tx, in delegatedCommand, scope delegatedScope) (delegatedReceipt, error) {
	if in.request.Compulsory != nil {
		return delegatedReceipt{}, domain.ErrForbidden
	}
	batch, err := s.requestAuthorizedTypes(ctx, tx, taxTypesRequestInput{actor: in.actor, requestID: in.requestID, req: in.request, now: scope.now, today: scope.now.Format(time.DateOnly)}, scope.party, scope.taxpayer, channelSelfService)
	if err != nil {
		return delegatedReceipt{}, err
	}
	receipt := delegatedReceipt{Scope: in.delegation}
	for _, reg := range batch.Registrations {
		receipt.References = append(receipt.References, reg.Reference)
	}
	return receipt, nil
}

func (s *Service) delegatedWithdraw(ctx context.Context, tx pgx.Tx, in delegatedCommand, scope delegatedScope, m RepresentativeMandate) (delegatedReceipt, error) {
	reg, found, err := loadTypeRegistrationForTaxpayer(ctx, tx, scope.taxpayer.Reference, in.reference, true)
	if err != nil {
		return delegatedReceipt{}, err
	}
	in.Types = []string{reg.Type}
	if !found || reg.Requester != string(in.actor.ID) || !s.permitsTypes(m, in.Types) {
		return delegatedReceipt{}, domain.ErrForbidden
	}
	data := typeActionContext{partyInfo: scope.party, taxpayer: scope.taxpayer, reg: reg}
	_, err = s.withdrawAuthorizedType(ctx, tx, typeTransitionInput{actor: in.actor, requestID: in.requestID, data: data, channel: channelSelfService, now: scope.now}, in.withdrawal)
	return delegatedReceipt{Scope: in.delegation, References: []string{reg.Reference}}, err
}

func (s *Service) delegatedProposal(ctx context.Context, tx pgx.Tx, in delegatedCommand, scope delegatedScope) (delegatedReceipt, error) {
	drafts := party.NewService(s.store, s.pack, s.audit, s.clock)
	drafts.SetOwnershipKey(s.protectedKey)
	draft, err := drafts.CreateDelegatedAmendmentTx(ctx, tx, in.actor, in.requestID, scope.party.Reference, in.amendment, scope.now)
	if err != nil {
		return delegatedReceipt{}, err
	}
	app, found, err := loadApplication(ctx, tx, draft.Reference, true)
	if err != nil {
		return delegatedReceipt{}, err
	}
	if !found {
		return delegatedReceipt{}, domain.ErrNotFound
	}
	req := SubmitRequest{Revision: &draft.Revision}
	if err := s.validateSubmitRequest(app, req, scope.now); err != nil {
		return delegatedReceipt{}, err
	}
	res, err := s.submitWithReservation(ctx, tx, in.actor, in.requestID, app, req, scope.now)
	return delegatedReceipt{Scope: in.delegation, References: []string{draft.Reference}, deliveries: res.riskDeliveries}, err
}
