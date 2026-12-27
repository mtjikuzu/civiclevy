package registration

import (
	"context"
	"crypto/rand"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

type successionCommand struct {
	actor                     auth.Principal
	requestID, tin, reference string
	request                   successionRequest
	approval                  successionApproval
}

func (s *Service) processSuccession(ctx context.Context, c successionCommand) (succession, error) {
	var out succession
	var outcome error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		// Roll back all effects, including any partial type closures, before auditing a refusal.
		err := pgx.BeginFunc(ctx, tx, func(inner pgx.Tx) error {
			var err error
			out, err = s.successionTx(ctx, inner, c)
			return err
		})
		if !isRefusal(err) {
			return err
		}
		return s.handleExecuteRefusal(ctx, tx, c.actor, c.requestID, successionPurpose, refuse(successionPurpose, refusalOffice(c.actor), err), &outcome)
	})
	if err != nil {
		return succession{}, err
	}
	return out, outcome
}

func (s *Service) successionTx(ctx context.Context, tx pgx.Tx, c successionCommand) (succession, error) {
	now := s.clock.Now().UTC()
	today := localDay(s.pack, now)
	old, err := s.loadParentActionContext(ctx, tx, c.tin)
	if err != nil {
		return succession{}, err
	}
	if today < s.pack.ValidFrom || today > s.pack.ValidUntil {
		return succession{}, domain.NewConflict(domain.ReasonPackEditionOutsideWindow, "/transaction_date", "pack edition is outside its validity")
	}
	p, found, err := loadPartyByReference(ctx, tx, old.partyInfo.Reference, true)
	if err != nil {
		return succession{}, err
	}
	if !found {
		return succession{}, domain.ErrNotFound
	}
	old.partyInfo = p
	r, err := s.prepareSuccession(ctx, tx, c, old, today)
	if err != nil {
		return succession{}, err
	}
	if err := validateSuccessionParties(ctx, tx, old, &r, c.reference == ""); err != nil {
		return succession{}, err
	}
	if c.reference == "" {
		err = s.recordSuccession(ctx, tx, c, old, r, now)
	} else {
		err = s.completeSuccession(ctx, tx, c, old, r, now)
		r.State = StateApproved
		r.Revision++
	}
	return r, err
}

func (s *Service) prepareSuccession(ctx context.Context, tx pgx.Tx, c successionCommand, old parentActionContext, today string) (succession, error) {
	if c.reference == "" {
		if err := s.authorizeTypeStatusMaker(c.actor, old.partyInfo); err != nil {
			return succession{}, err
		}
		if err := c.request.validate(s.pack, c.tin, today); err != nil {
			return succession{}, err
		}
		return succession{
			successionRequest: c.request, Reference: "succession-" + strings.ToLower(rand.Text()),
			PredecessorTIN: c.tin, PredecessorName: old.partyInfo.DisplayName,
			maker: c.actor.ID, Revision: 1, State: successionPending,
		}, nil
	}
	r, err := loadSuccession(ctx, tx, old.taxpayer.Reference, c.reference)
	if err != nil {
		return succession{}, err
	}
	if err := s.authorizeChecker(c.actor, Application{Office: old.partyInfo.Office, segment: old.partyInfo.segment}, []domain.PrincipalID{r.maker}); err != nil {
		return succession{}, err
	}
	issues := issueList{}
	revision := parseRevisionValue(c.approval.Revision, &issues)
	if len(issues) > 0 {
		return succession{}, validationError(issues)
	}
	if revision != r.Revision || r.Revision != 1 || r.PredecessorName != old.partyInfo.DisplayName {
		return succession{}, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "succession request no longer matches")
	}
	return r, nil
}

func validateSuccessionParties(ctx context.Context, tx pgx.Tx, old parentActionContext, r *succession, recording bool) error {
	buyer, taxpayer, found, err := loadPartyByTIN(ctx, tx, r.SuccessorTIN)
	if err != nil {
		return err
	}
	if !found || (r.successor != "" && r.successor != taxpayer.Reference) {
		return domain.ErrNotFound
	}
	profile, err := loadEnquiryProfile(ctx, tx, old.partyInfo)
	if err != nil {
		return err
	}
	if !r.allowsParties(old.partyInfo.Kind, stringValue(profile.Subtype), buyer.Kind) {
		return domain.NewConflict(domain.ReasonSuccessionStateRefused, "/succession", "succession kind is not allowed for these parties")
	}
	r.successor = taxpayer.Reference
	if err := lockSuccessionParties(ctx, tx, old.taxpayer.Reference, r.successor); err != nil {
		return err
	}
	fin, err := lockSuccessionAccount(ctx, tx, old.taxpayer.Reference, r.TypeReference)
	if err != nil {
		return err
	}
	// Approval revalidates eligibility but must never refresh recorded names or FIN.
	if recording {
		r.PredecessorTradingName = profile.TradingName
		r.PredecessorTradingNames = profile.TradingNames
		r.PredecessorFIN = fin
	}
	return nil
}

func (s *Service) recordSuccession(ctx context.Context, tx pgx.Tx, c successionCommand, old parentActionContext, r succession, now time.Time) error {
	if err := insertSuccession(ctx, tx, r, old.taxpayer.Reference, s.pack.Edition, now); err != nil {
		return err
	}
	if err := s.signalSuccessionDebt(ctx, tx, r, old.taxpayer, c.requestID, now); err != nil {
		return err
	}
	return s.writeHistory(ctx, tx, historyInput{
		target: r.Reference, revision: r.Revision, action: "succession_recorded",
		actor: c.actor.ID, office: old.partyInfo.Office, next: r.State,
		changed: []string{
			"predecessor", "successor", "kind", "transaction_date", "value", "type_reference",
			"predecessor_name", "predecessor_trading_name", "predecessor_trading_names", "predecessor_fin", "going_concern",
		},
		reason:  r.SupportingReference,
		purpose: successionPurpose, channel: channelStaff, requestID: c.requestID,
	})
}

func (s *Service) signalSuccessionDebt(ctx context.Context, tx pgx.Tx, r succession, old TaxpayerSummary, requestID string, now time.Time) error {
	regs, err := loadTypeRegistrationsByTaxpayer(ctx, tx, old.Reference)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, reg := range regs {
		if reg.State != TypeRegistrationStateActive && reg.State != TypeRegistrationStateSuspended {
			continue
		}
		if seen[reg.Type] {
			continue
		}
		seen[reg.Type] = true
		balance, err := s.readBalance(ctx, tx, s.balanceQuery(reg.Reference, reg.Type, now))
		if err != nil {
			return domain.NewConflict(domain.ReasonSuccessionStateRefused, "/succession", "predecessor balance unavailable")
		}
		if balance.Kind == BalanceKindDebit && balance.Unpaid {
			return outbox.AppendSuccessionDebt(ctx, tx, r.Reference, old.Reference, requestID, now)
		}
	}
	return nil
}

func (s *Service) completeSuccession(ctx context.Context, tx pgx.Tx, c successionCommand, old parentActionContext, r succession, now time.Time) error {
	event := Event{Action: actionTakenOver, PreviousState: TaxpayerStatusActive, NextState: TaxpayerStatusActive, ChangedFields: []string{"taken_over_by"}}
	if r.Kind == successionMerger {
		var ok bool
		event, ok = TaxpayerStatusTransition(old.taxpayer.Status, TaxpayerStatusMerged)
		if !ok {
			return domain.NewConflict(domain.ReasonTaxpayerStatusRefused, "/taxpayer", "taxpayer status does not allow merger")
		}
		if err := s.closeMergedBusiness(ctx, tx, c, old, now); err != nil {
			return err
		}
	}
	if err := approveSuccession(ctx, tx, r, old, c.actor.ID, event.NextState, now); err != nil {
		return err
	}
	h := historyInput{
		target: r.Reference, revision: r.Revision + 1, action: "succession_approved",
		actor: c.actor.ID, office: old.partyInfo.Office, previous: successionPending, next: StateApproved,
		changed: []string{fieldState}, reason: r.Reference,
		purpose: successionPurpose, channel: channelStaff, requestID: c.requestID,
	}
	if err := s.writeHistory(ctx, tx, h); err != nil {
		return err
	}
	h.target, h.revision, h.action = old.taxpayer.Reference, old.revision+1, event.Action
	h.previous, h.next, h.changed = event.PreviousState, event.NextState, event.ChangedFields
	if err := s.writeHistory(ctx, tx, h); err != nil {
		return err
	}
	h.target, h.revision, h.action = old.partyInfo.Reference, old.partyInfo.Revision, "identity_locked"
	h.previous, h.next, h.changed = "", "", party.TakeoverFields()
	return s.writeHistory(ctx, tx, h)
}

func (s *Service) closeMergedBusiness(ctx context.Context, tx pgx.Tx, c successionCommand, old parentActionContext, now time.Time) error {
	p := old.partyInfo
	if err := s.closeTypesForTerminal(ctx, tx, terminalTypesInput{
		taxpayerRef: old.taxpayer.Reference,
		actor:       c.actor.ID, office: p.Office,
		closeReason: c.reference, cancelReason: c.reference, now: now, today: localDay(s.pack, now), requestID: c.requestID, cancelPending: true,
	}); err != nil {
		return err
	}
	if err := s.cancelPendingApplicationsForTerminal(ctx, tx, terminalApplicationsInput{
		partyRef: p.Reference,
		actor:    c.actor.ID, office: p.Office,
		reason: c.reference, now: now, requestID: c.requestID,
	}); err != nil {
		return err
	}
	return s.archivePartyIdentityForTerminal(ctx, tx, p.Reference, c.actor.ID, p.Office, c.reference, c.requestID)
}
