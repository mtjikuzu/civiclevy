package registration

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

type deregistrationClearanceContext struct {
	taxpayer           TaxpayerSummary
	partyInfo          partyRecord
	types              []string
	registrationByType map[string]string
}

type deregistrationClearanceInput struct {
	actor     auth.Principal
	requestID string
	statusReq TaxpayerStatusRequest
	cctx      deregistrationClearanceContext
	now       time.Time
}

type deregistrationBalanceInput struct {
	clearance     deregistrationClearanceInput
	taxType       string
	balance       TaxTypeBalance
	toleranceText string
	tolerance     domain.Money
}

func (s *Service) checkParentPayoutAccount(ctx context.Context, tx pgx.Tx, data parentActionContext) error {
	regs, err := s.loadTypeRegistrationsForTerminal(ctx, tx, data.taxpayer.Reference)
	if err != nil {
		return err
	}
	for _, reg := range regs {
		if (reg.State == TypeRegistrationStateActive || reg.State == TypeRegistrationStateSuspended) && slices.Contains(s.pack.Taxes.RefundTypes, reg.Type) {
			return requireVerifiedPayoutAccount(ctx, tx, data.taxpayer.Reference, data.partyInfo)
		}
	}
	return nil
}

func requireVerifiedPayoutAccount(ctx context.Context, tx pgx.Tx, taxpayer string, info partyRecord) error {
	verified, err := hasVerifiedPayoutAccount(ctx, tx, taxpayer)
	if err != nil || verified {
		return err
	}
	var issues issueList
	issues.add(bankReferencePointer, DeregistrationReasonPayoutAccount, "A current bank account with verified ownership is required for refunds.")
	return refuse(info.Reference, info.Office, validationError(issues))
}

func (s *Service) loadDeregistrationClearanceContext(ctx context.Context, tx pgx.Tx,
	statusReq TaxpayerStatusRequest) (deregistrationClearanceContext, error) {
	taxpayer, found, err := loadTaxpayerByReference(ctx, tx, statusReq.Taxpayer)
	if err != nil {
		return deregistrationClearanceContext{}, err
	}
	if !found {
		return deregistrationClearanceContext{}, domain.NewError(domain.CodeNotFound, "taxpayer not found")
	}
	partyInfo, found, err := loadPartyByReference(ctx, tx, taxpayer.Party, false)
	if err != nil {
		return deregistrationClearanceContext{}, err
	}
	if !found {
		return deregistrationClearanceContext{}, domain.NewError(domain.CodeNotFound, "party not found")
	}
	ctxInfo := deregistrationClearanceContext{
		taxpayer: taxpayer, partyInfo: partyInfo,
		types: []string{}, registrationByType: make(map[string]string),
	}
	scoped, err := s.applyTypeClosureClearanceScope(ctx, tx, statusReq, &ctxInfo)
	if err != nil {
		return deregistrationClearanceContext{}, err
	}
	if scoped {
		return ctxInfo, nil
	}
	registrations, err := s.loadTypeRegistrationsForTerminal(ctx, tx, statusReq.Taxpayer)
	if err != nil {
		return deregistrationClearanceContext{}, err
	}
	seen := make(map[string]bool)
	for _, reg := range registrations {
		if reg.State != TypeRegistrationStateActive && reg.State != TypeRegistrationStateSuspended {
			continue
		}
		taxType := strings.TrimSpace(reg.Type)
		if taxType == "" || seen[taxType] {
			continue
		}
		seen[taxType] = true
		ctxInfo.types = append(ctxInfo.types, taxType)
		ctxInfo.registrationByType[taxType] = reg.Reference
	}
	sort.Strings(ctxInfo.types)
	return ctxInfo, nil
}

func (s *Service) applyTypeClosureClearanceScope(ctx context.Context, tx pgx.Tx,
	statusReq TaxpayerStatusRequest, ctxInfo *deregistrationClearanceContext) (bool, error) {
	scope, scoped, err := s.typeClosureScopeTx(ctx, tx, statusReq.Reference)
	if err != nil || !scoped {
		return scoped, err
	}
	if scope.Registration.Taxpayer != statusReq.Taxpayer {
		return true, domain.NewError(domain.CodeNotFound, "type closure scope does not match taxpayer")
	}
	reg, found, err := loadTypeRegistrationByReference(ctx, tx, scope.Registration.Reference, true)
	if err != nil {
		return true, err
	}
	if !found || reg.Taxpayer != statusReq.Taxpayer {
		return true, domain.NewError(domain.CodeNotFound, "type closure registration not found")
	}
	taxType := strings.TrimSpace(reg.Type)
	if taxType != "" && (reg.State == TypeRegistrationStateActive || reg.State == TypeRegistrationStateSuspended) {
		ctxInfo.types = append(ctxInfo.types, taxType)
		ctxInfo.registrationByType[taxType] = reg.Reference
	}
	return true, nil
}

func (s *Service) evaluateProposedDeregistrationClearanceTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID string, statusReq TaxpayerStatusRequest, now time.Time) error {
	if statusReq.ProposedState != TaxpayerStatusDeregistered {
		scoped, err := s.isTypeClosureCaseTx(ctx, tx, statusReq.Reference)
		if err != nil {
			return err
		}
		if !scoped {
			return nil
		}
	}
	_, err := s.evaluateDeregistrationClearanceTx(ctx, tx, actor, requestID, statusReq, now)
	return err
}

// evaluateDeregistrationClearanceTx is the single gate evaluation path shared
// by the initial clearance workflow and the daily recheck. Each gate is
// evaluated and routed independently, then the clearance state records whether
// any gate still blocks closure.
func (s *Service) evaluateDeregistrationClearanceTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, statusReq TaxpayerStatusRequest, now time.Time) (DeregistrationClearance, error) {
	ctx = api.WithRequestID(auth.WithPrincipal(ctx, actor), requestID)
	cctx, err := s.loadDeregistrationClearanceContext(ctx, tx, statusReq)
	if err != nil {
		return DeregistrationClearance{}, err
	}
	gates := make([]DeregistrationGate, 0, 3)

	openGate, err := s.evaluateDeregistrationOpenCasesTx(ctx, tx, statusReq, cctx, now)
	if err != nil {
		return DeregistrationClearance{}, err
	}
	gates = append(gates, openGate)

	returnsGate, err := s.evaluateDeregistrationReturnsTx(ctx, tx, deregistrationClearanceInput{actor: actor, requestID: requestID, statusReq: statusReq, cctx: cctx, now: now})
	if err != nil {
		return DeregistrationClearance{}, err
	}
	gates = append(gates, returnsGate)

	balanceGate, err := s.evaluateDeregistrationBalancesTx(ctx, tx, actor, requestID, statusReq, cctx, now)
	if err != nil {
		return DeregistrationClearance{}, err
	}
	gates = append(gates, balanceGate)

	return s.saveClearanceEvaluation(ctx, tx, actor, requestID, statusReq, gates, now)
}

func (s *Service) saveClearanceEvaluation(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string, statusReq TaxpayerStatusRequest, gates []DeregistrationGate, now time.Time) (DeregistrationClearance, error) {
	evaluatedAt := now.UTC()
	blocking := deregistrationBlockingReasons(gates)
	state := DeregistrationClearanceStateCleared
	if len(blocking) > 0 {
		state = DeregistrationClearanceStateBlocked
	}
	previous, previousFound, err := loadDeregistrationClearance(ctx, tx, statusReq.Reference)
	if err != nil {
		return DeregistrationClearance{}, err
	}
	clearedAt := deregistrationClearedAt(previous, previousFound, state, evaluatedAt)
	clearance := DeregistrationClearance{
		CaseReference:   statusReq.Reference,
		Taxpayer:        statusReq.Taxpayer,
		State:           state,
		ClosureBlocked:  len(blocking) > 0,
		BlockingReasons: blocking,
		Gates:           gates,
		LastEvaluatedAt: evaluatedAt,
		ClearedAt:       clearedAt,
		CreatedAt:       evaluatedAt,
		UpdatedAt:       evaluatedAt,
	}
	if !previousFound {
		previous.State, previous.CaseReference = clearancePending, statusReq.Reference
	}
	clearance.Revision = previous.Revision
	if previous.State != state {
		event, err := previous.transition(state)
		if err != nil {
			return DeregistrationClearance{}, err
		}
		if err := s.writeClearance(ctx, tx, actor, requestID, event); err != nil {
			return DeregistrationClearance{}, err
		}
	}
	saved, err := upsertDeregistrationClearance(ctx, tx, clearance)
	if err != nil {
		return DeregistrationClearance{}, err
	}
	for i := range gates {
		gates[i].EvaluatedAt = &evaluatedAt
		if err := upsertDeregistrationGate(ctx, tx, statusReq.Reference, gates[i], evaluatedAt); err != nil {
			return DeregistrationClearance{}, err
		}
	}
	saved.Gates = gates
	return saved, nil
}

type deregistrationOpenCase struct {
	Kind      string
	Reference string
	TaxType   string
}

func (s *Service) evaluateDeregistrationOpenCasesTx(ctx context.Context, tx pgx.Tx,
	statusReq TaxpayerStatusRequest, cctx deregistrationClearanceContext,
	now time.Time) (DeregistrationGate, error) {
	if s.openCases == nil {
		return DeregistrationGate{}, fmt.Errorf("open cases adapter unavailable")
	}
	items, err := s.collectDeregistrationOpenCases(ctx, statusReq, cctx)
	if err != nil {
		return DeregistrationGate{}, err
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Kind != items[j].Kind {
			return items[i].Kind < items[j].Kind
		}
		if items[i].Reference != items[j].Reference {
			return items[i].Reference < items[j].Reference
		}
		return items[i].TaxType < items[j].TaxType
	})
	return s.buildDeregistrationOpenCasesGate(ctx, tx, statusReq, items, now)
}

func (s *Service) collectDeregistrationOpenCases(ctx context.Context, statusReq TaxpayerStatusRequest,
	cctx deregistrationClearanceContext,
) ([]deregistrationOpenCase, error) {
	items := make([]deregistrationOpenCase, 0)
	seen := make(map[string]bool)
	for _, taxType := range cctx.types {
		cases, err := s.openCases.OpenCases(ctx, OpenCasesQuery{
			Taxpayer: statusReq.Taxpayer, TIN: cctx.taxpayer.TIN, TaxType: taxType,
		})
		if err != nil {
			return nil, err
		}
		items = appendOpenCases(items, cases, taxType, seen)
	}
	return items, nil
}

func appendOpenCases(items []deregistrationOpenCase, cases []OpenCase, taxType string,
	seen map[string]bool,
) []deregistrationOpenCase {
	for _, item := range cases {
		if item.State == TypeRegistrationStateClosed {
			continue
		}
		reference := strings.TrimSpace(item.Reference)
		if reference == "" {
			reference = fmt.Sprintf("%s-case-%d", taxType, len(items))
		}
		kind := normalizeDeregistrationOpenCaseKind(item.Kind, reference)
		key := kind + "\x00" + reference
		if seen[key] {
			continue
		}
		seen[key] = true
		items = append(items, deregistrationOpenCase{
			Kind: kind, Reference: reference, TaxType: taxType,
		})
	}
	return items
}

func (s *Service) buildDeregistrationOpenCasesGate(ctx context.Context, tx pgx.Tx,
	statusReq TaxpayerStatusRequest, items []deregistrationOpenCase, now time.Time,
) (DeregistrationGate, error) {
	references := make([]string, 0, len(items))
	details := make([]map[string]any, 0, len(items))
	for _, item := range items {
		destination := deregistrationOpenCaseDestination(item.Kind)
		retryKey := "deregistration_open_case:" + item.Kind + ":" + item.Reference
		if err := s.routeDeregistrationTaskTx(ctx, tx, statusReq, deregistrationTaskRoute{
			destination: destination, action: DeregistrationTaskActionOpenCase,
			retryKey: retryKey, taxType: item.TaxType,
			basisReference: item.Kind + ":" + item.Reference,
		}, now); err != nil {
			return DeregistrationGate{}, err
		}
		references = append(references, item.Kind+":"+item.Reference)
		details = append(details, map[string]any{
			fieldKind: item.Kind, "reference": item.Reference,
			"tax_type": item.TaxType, "destination": destination,
		})
	}
	outcome := SuspensionCheckPassed
	reason := DeregistrationReasonNoOpenCases
	if len(items) > 0 {
		outcome = SuspensionCheckFailed
		reason = DeregistrationReasonOpenCases
	}
	return DeregistrationGate{
		Kind: SuspensionCheckOpenCases, Outcome: outcome, Reason: reason,
		Detail: map[string]any{"references": references, "cases": details},
	}, nil
}

func (s *Service) evaluateDeregistrationReturnsTx(ctx context.Context, tx pgx.Tx, in deregistrationClearanceInput) (DeregistrationGate, error) {
	if s.unpostedReturns == nil {
		return DeregistrationGate{}, fmt.Errorf("unposted returns adapter unavailable")
	}
	gate := deregistrationReturnsGate{
		details: make([]map[string]any, 0),
		reasons: make(map[string]bool),
	}
	if err := s.collectDeregistrationReturns(ctx, tx, in, &gate); err != nil {
		return DeregistrationGate{}, err
	}
	return gate.result(), nil
}

type deregistrationReturnsGate struct {
	details     []map[string]any
	obligations []string
	reasons     map[string]bool
	escalated   bool
}

func (s *Service) collectDeregistrationReturns(ctx context.Context, tx pgx.Tx, in deregistrationClearanceInput,
	gate *deregistrationReturnsGate,
) error {
	for _, taxType := range in.cctx.types {
		items, err := s.unpostedReturns.UnpostedReturns(ctx, UnpostedReturnsQuery{
			Taxpayer: in.statusReq.Taxpayer, TIN: in.cctx.taxpayer.TIN, TaxType: taxType,
		})
		if err != nil {
			return err
		}
		for i, item := range items {
			if item.Processed {
				continue
			}
			outcome, recordErr := s.recordDeregistrationReturnTx(ctx, tx, in, taxType, item, i)
			if recordErr != nil {
				return recordErr
			}
			gate.add(taxType, outcome)
		}
	}
	return nil
}

func (g *deregistrationReturnsGate) add(taxType string, outcome deregistrationReturnOutcome) {
	g.reasons[outcome.Reason] = true
	g.obligations = append(g.obligations, outcome.Obligation)
	if outcome.Escalated {
		g.escalated = true
	}
	entry := map[string]any{
		"obligation": outcome.Obligation, "tax_type": taxType,
		enquiryMetaReason: outcome.Reason, "filed": outcome.Filed,
	}
	if outcome.OwnerNoticeEventID != "" {
		entry["owner_notice_event_id"] = outcome.OwnerNoticeEventID
	}
	g.details = append(g.details, entry)
}

func (g *deregistrationReturnsGate) result() DeregistrationGate {
	outcome := SuspensionCheckPassed
	gateReason := DeregistrationReasonNoOutstandingReturns
	if len(g.details) > 0 {
		outcome = SuspensionCheckFailed
		if g.escalated {
			outcome = SuspensionCheckEscalated
		}
		gateReason = joinSortedUnique(g.reasons)
	}
	sort.Strings(g.obligations)
	return DeregistrationGate{
		Kind: SuspensionCheckUnpostedReturns, Outcome: outcome, Reason: gateReason,
		Detail: map[string]any{"returns": g.details, "obligations": g.obligations},
	}
}

type deregistrationReturnOutcome struct {
	Obligation         string
	Reason             string
	OwnerNoticeEventID string
	Filed              bool
	Escalated          bool
}

func (s *Service) recordDeregistrationReturnTx(ctx context.Context, tx pgx.Tx,
	in deregistrationClearanceInput, taxType string, item UnpostedReturn, index int,
) (deregistrationReturnOutcome, error) {
	obligation := strings.TrimSpace(item.Obligation)
	if obligation == "" {
		obligation = fmt.Sprintf("%s-unposted-%d", taxType, index)
	}
	outcome := deregistrationReturnOutcome{
		Obligation: obligation,
		Reason:     DeregistrationReasonUnfiledReturn,
		Filed:      !item.UnpostedAt.IsZero(),
	}
	if outcome.Filed {
		outcome.Reason = DeregistrationReasonUnpostedReturn
	} else {
		ownerEventID, err := s.appendDeregistrationReturnOwnerNoticeTx(ctx, tx, in, taxType, obligation)
		if err != nil {
			return deregistrationReturnOutcome{}, err
		}
		outcome.OwnerNoticeEventID = ownerEventID
	}
	if err := s.routeDeregistrationTaskTx(ctx, tx, in.statusReq, deregistrationTaskRoute{
		destination:          DeregistrationTaskDestinationReturnOfficer,
		action:               DeregistrationTaskActionPostReturn,
		retryKey:             "deregistration_return:" + taxType + ":" + obligation,
		taxType:              taxType,
		registration:         in.cctx.registrationByType[taxType],
		returnReference:      obligation,
		ownerNoticeEventID:   outcome.OwnerNoticeEventID,
		correlationReference: outcome.OwnerNoticeEventID,
		basisReference:       obligation,
	}, in.now); err != nil {
		return deregistrationReturnOutcome{}, err
	}
	escalationDays, err := s.unpostedReturnEscalationDays()
	if err != nil {
		return deregistrationReturnOutcome{}, err
	}
	if outcome.Filed && ExceedsBusinessDays(item.UnpostedAt, in.now, escalationDays, s.holidays) {
		if err := s.appendDeregistrationReturnEscalationTx(ctx, tx, in, taxType, obligation); err != nil {
			return deregistrationReturnOutcome{}, err
		}
		outcome.Reason = DeregistrationReasonUnpostedReturnEscalated
		outcome.Escalated = true
	}
	return outcome, nil
}

func (s *Service) appendDeregistrationReturnOwnerNoticeTx(ctx context.Context, tx pgx.Tx,
	in deregistrationClearanceInput, taxType, obligation string) (string, error) {
	owner := strings.TrimSpace(in.cctx.partyInfo.Owner)
	if owner == "" {
		return "", fmt.Errorf("deregistration owner unavailable for case %s", in.statusReq.Reference)
	}
	event, err := outbox.AppendOwnerNotice(ctx, tx, outbox.OwnerNotice{
		Request:            in.statusReq.Reference,
		Registration:       in.cctx.registrationByType[taxType],
		Owner:              owner,
		TaxType:            taxType,
		Kind:               outbox.ActionDeregistrationReturnNotice,
		Reference:          obligation,
		OutstandingPeriods: []string{obligation},
		Reason:             DeregistrationReasonUnfiledReturn,
		Purpose:            "deregistration_clearance",
		Actor:              string(in.actor.ID),
		Office:             officeOr(in.cctx.partyInfo.Office, fallbackOffice),
		RequestID:          in.requestID,
		Time:               in.now,
	})
	if err != nil {
		return "", fmt.Errorf("append deregistration return owner notice: %w", err)
	}
	return event.ID, nil
}

func (s *Service) appendDeregistrationReturnEscalationTx(ctx context.Context, tx pgx.Tx,
	in deregistrationClearanceInput, taxType, obligation string) error {
	_, err := outbox.AppendSuspensionNotice(ctx, tx, outbox.SuspensionNotice{
		CaseReference: in.statusReq.Reference,
		Registration:  in.cctx.registrationByType[taxType],
		TaxType:       taxType,
		Recipient:     SuspensionRecipientProcessingManager,
		Kind:          outbox.ActionSuspensionReturnEscalated,
		Reference:     obligation,
		Reason:        "unposted_return_over_2_business_days",
		Actor:         string(in.actor.ID),
		Office:        officeOr(in.cctx.partyInfo.Office, fallbackOffice),
		RequestID:     in.requestID,
		Time:          in.now,
	})
	return err
}

func (s *Service) evaluateDeregistrationBalancesTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, statusReq TaxpayerStatusRequest, cctx deregistrationClearanceContext,
	now time.Time) (DeregistrationGate, error) {
	toleranceText, tolerance, err := s.clearanceTolerance()
	if err != nil {
		return DeregistrationGate{}, err
	}
	clearance := deregistrationClearanceInput{actor: actor, requestID: requestID, statusReq: statusReq, cctx: cctx, now: now}
	currency := s.packCurrency()
	entries := make([]map[string]any, 0, len(cctx.types))
	reasons := make(map[string]bool)
	outcome := SuspensionCheckPassed
	for _, taxType := range cctx.types {
		q := s.balanceQuery(cctx.registrationByType[taxType], taxType, now)
		balance, err := s.readBalance(ctx, q)
		if err != nil {
			detail, reason := q.failure(err)
			entries = append(entries, detail)
			reasons[reason] = true
			outcome = mergeDeregistrationGateOutcome(outcome, SuspensionCheckFailed)
			continue
		}
		entry, entryOutcome, entryReason, err := s.evaluateDeregistrationBalanceTx(ctx, tx, deregistrationBalanceInput{
			clearance: clearance, taxType: taxType, balance: balance, toleranceText: toleranceText, tolerance: tolerance,
		})
		if err != nil {
			return DeregistrationGate{}, err
		}
		entries = append(entries, entry)
		if entryReason != "" {
			reasons[entryReason] = true
		}
		outcome = mergeDeregistrationGateOutcome(outcome, entryOutcome)
	}
	gateReason := joinSortedUnique(reasons)
	if outcome == SuspensionCheckPassed && gateReason == "" {
		gateReason = DeregistrationReasonZeroBalance
	}
	detail := map[string]any{
		"balances": entries, "tolerance": toleranceText, "currency": currency,
	}
	propagateEntryRouteFields(detail, entries)
	return DeregistrationGate{
		Kind: SuspensionCheckBalances, Outcome: outcome, Reason: gateReason, Detail: detail,
	}, nil
}

func (s *Service) clearanceTolerance() (string, domain.Money, error) {
	toleranceText := s.deregistrationBalanceTolerance()
	tolerance, err := s.clearanceMoney(toleranceText)
	if err != nil {
		return "", domain.Money{}, fmt.Errorf("parse deregistration balance tolerance %q: %w", toleranceText, err)
	}
	return toleranceText, tolerance, nil
}

func propagateEntryRouteFields(detail map[string]any, entries []map[string]any) {
	for _, key := range []string{"route", "destination", "action"} {
		for _, entry := range entries {
			if value, ok := entry[key].(string); ok && value != "" {
				detail[key] = value
				break
			}
		}
	}
}

func (s *Service) evaluateDeregistrationBalanceTx(ctx context.Context, tx pgx.Tx, in deregistrationBalanceInput) (map[string]any, string, string, error) {
	if in.balance.Currency != "" && in.balance.Currency != s.packCurrency() {
		return nil, "", "", errors.New("balance currency differs from country pack")
	}
	enforcementDays, err := s.debitEnforcementDays()
	if err != nil {
		return nil, "", "", err
	}
	decision, err := DecideBalanceRoute(in.balance, in.clearance.now.Format(isoDateLayout), enforcementDays)
	if err != nil {
		return nil, "", "", err
	}
	switch in.balance.Kind {
	case "", BalanceKindNone:
		detail := BalanceSummary(in.balance)
		detail["tolerance"] = in.toleranceText
		detail["currency"] = s.packCurrency()
		return detail, SuspensionCheckPassed, DeregistrationReasonZeroBalance, nil
	case BalanceKindCredit:
		return s.evaluateDeregistrationCreditTx(ctx, tx, in.clearance.statusReq, in.taxType, in.balance, in.clearance.now)
	case BalanceKindDebit:
		return s.evaluateDeregistrationDebitTx(ctx, tx, in, decision)
	default:
		return nil, "", "", fmt.Errorf("unknown balance kind %q", in.balance.Kind)
	}
}

func (s *Service) evaluateDeregistrationCreditTx(ctx context.Context, tx pgx.Tx,
	statusReq TaxpayerStatusRequest, taxType string, balance TaxTypeBalance,
	now time.Time) (map[string]any, string, string, error) {
	detail := BalanceSummary(balance)
	if !isZeroDecimalText(balance.ReservedCredit) {
		const reason = "credit_reserved"
		detail["reason"] = reason
		return detail, SuspensionCheckFailed, reason, nil
	}
	verified, err := hasVerifiedPayoutAccount(ctx, tx, statusReq.Taxpayer)
	if err != nil {
		return nil, "", "", err
	}
	if !verified {
		detail["reason"] = DeregistrationReasonPayoutAccount
		return detail, SuspensionCheckFailed, DeregistrationReasonPayoutAccount, nil
	}
	detail["route"] = SuspensionRouteRefund
	detail["destination"] = DeregistrationTaskDestinationAccounting
	detail["action"] = DeregistrationTaskActionRefund
	detail["currency"] = s.packCurrency()
	amount := strings.TrimSpace(balance.Amount)
	if amount == "" {
		return nil, "", "", fmt.Errorf("credit balance for tax type %s requires an amount", taxType)
	}
	request, err := s.ensureDeregistrationRefund(ctx, tx, statusReq, taxType, amount, now)
	if err != nil {
		return nil, "", "", err
	}
	detail["refund_reference"] = request.Reference
	detail["refund_state"] = request.State
	if request.State == DeregistrationRefundStateConfirmed {
		recordConfirmedAt(detail, request.ConfirmedAt)
		return detail, SuspensionCheckPassed, DeregistrationReasonCreditRefundConfirmed, nil
	}
	if request.State == DeregistrationRefundStateRequested {
		confirmed, answered, err := s.confirmAcknowledgedRefund(ctx, tx, statusReq.Reference, taxType, request.Reference, now)
		if err != nil {
			return nil, "", "", err
		}
		if answered {
			return s.refundConfirmedOutcome(detail, confirmed)
		}
	}
	return s.routePendingDeregistrationCredit(ctx, tx, statusReq, taxType, request, detail, now)
}

func (s *Service) ensureDeregistrationRefund(ctx context.Context, tx pgx.Tx,
	statusReq TaxpayerStatusRequest, taxType, amount string, now time.Time,
) (DeregistrationRefundRequest, error) {
	request, found, err := loadDeregistrationRefundByType(ctx, tx, statusReq.Reference, taxType)
	if err != nil || found {
		return request, err
	}
	request = DeregistrationRefundRequest{
		Reference:     deregistrationRefundReference(statusReq.Reference, taxType),
		CaseReference: statusReq.Reference,
		Taxpayer:      statusReq.Taxpayer,
		TaxType:       taxType,
		Amount:        amount,
		Currency:      s.packCurrency(),
		State:         DeregistrationRefundStateRequested,
		CreatedAt:     now.UTC(),
		UpdatedAt:     now.UTC(),
	}
	request, _, err = insertDeregistrationRefund(ctx, tx, request)
	if err != nil {
		return DeregistrationRefundRequest{}, err
	}
	return request, nil
}

// confirmAcknowledgedRefund confirms a requested refund when its outbox event was
// acknowledged. answered reports whether confirmation applied.
func (s *Service) confirmAcknowledgedRefund(ctx context.Context, tx pgx.Tx, caseRef, taxType, refundRef string,
	now time.Time) (DeregistrationRefundRequest, bool, error) {
	acknowledged, err := s.refundClearanceAcknowledgedTx(ctx, tx, caseRef, taxType)
	if err != nil || !acknowledged {
		return DeregistrationRefundRequest{}, false, err
	}
	confirmed, err := confirmDeregistrationRefundScoped(ctx, tx, caseRef, refundRef, now)
	if err != nil {
		return DeregistrationRefundRequest{}, false, err
	}
	return confirmed, true, nil
}

func (s *Service) refundConfirmedOutcome(detail map[string]any, confirmed DeregistrationRefundRequest) (map[string]any, string, string, error) {
	detail["refund_state"] = confirmed.State
	recordConfirmedAt(detail, confirmed.ConfirmedAt)
	return detail, SuspensionCheckPassed, DeregistrationReasonCreditRefundConfirmed, nil
}

func recordConfirmedAt(detail map[string]any, confirmedAt *time.Time) {
	if confirmedAt != nil {
		detail["confirmed_at"] = confirmedAt.UTC().Format(time.RFC3339)
	}
}

func (s *Service) routePendingDeregistrationCredit(ctx context.Context, tx pgx.Tx,
	statusReq TaxpayerStatusRequest, taxType string, request DeregistrationRefundRequest,
	detail map[string]any, now time.Time,
) (map[string]any, string, string, error) {
	if err := s.routeDeregistrationTaskTx(ctx, tx, statusReq, deregistrationTaskRoute{
		destination:          DeregistrationTaskDestinationAccounting,
		action:               DeregistrationTaskActionRefund,
		retryKey:             RefundClearanceRetryKey(taxType),
		eventType:            outbox.RefundClearanceEventType,
		taxType:              taxType,
		refundReference:      request.Reference,
		correlationReference: request.Reference,
		basisReference:       statusReq.Reference + ":" + taxType,
	}, now); err != nil {
		return nil, "", "", err
	}
	if request.State == DeregistrationRefundStateRejected {
		return detail, SuspensionCheckFailed, DeregistrationReasonCreditRefundRejected, nil
	}
	return detail, SuspensionCheckFailed, DeregistrationReasonCreditRefundPending, nil
}

func (s *Service) evaluateDeregistrationDebitTx(ctx context.Context, tx pgx.Tx,
	in deregistrationBalanceInput, decision BalanceRouteDecision) (map[string]any, string, string, error) {
	clearance := in.clearance
	taxType, balance := in.taxType, in.balance
	detail := BalanceSummary(balance)
	detail["tolerance"] = in.toleranceText
	detail["currency"] = s.packCurrency()
	amount := strings.TrimSpace(balance.Amount)
	if amount == "" {
		return nil, "", "", fmt.Errorf("debit balance for tax type %s requires an amount", taxType)
	}
	debit, err := s.clearanceMoney(amount)
	if err != nil {
		return nil, "", "", fmt.Errorf("parse debit balance %q: %w", amount, err)
	}
	order, err := debit.Compare(in.tolerance)
	if err != nil {
		return nil, "", "", err
	}
	if order <= 0 {
		detail["within_tolerance"] = true
		detail["write_off"] = true
		return detail, SuspensionCheckPassed, DeregistrationReasonDebitWithinTolerance, nil
	}
	detail["route"] = SuspensionRouteCollection
	detail["destination"] = DeregistrationTaskDestinationCollection
	detail["action"] = DeregistrationTaskActionCollection
	if err := s.routeDeregistrationTaskTx(ctx, tx, clearance.statusReq, deregistrationTaskRoute{
		destination: DeregistrationTaskDestinationCollection,
		action:      DeregistrationTaskActionCollection,
		retryKey:    "deregistration_debit:" + taxType,
		taxType:     taxType, registration: clearance.cctx.registrationByType[taxType],
	}, clearance.now); err != nil {
		return nil, "", "", err
	}
	if err := s.appendDeregistrationDebitOwnerNoticesTx(ctx, tx, clearance, taxType); err != nil {
		return nil, "", "", err
	}
	outcome := SuspensionCheckFailed
	if decision.Escalated {
		if err := s.routeDeregistrationTaskTx(ctx, tx, clearance.statusReq, deregistrationTaskRoute{
			destination: DeregistrationTaskDestinationEnforcement,
			action:      DeregistrationTaskActionEnforcement,
			retryKey:    "deregistration_enforcement:" + taxType,
			taxType:     taxType, registration: clearance.cctx.registrationByType[taxType],
		}, clearance.now); err != nil {
			return nil, "", "", err
		}
		detail["enforcement"] = true
		detail["enforcement_route"] = SuspensionRouteEnforcement
		detail["enforcement_destination"] = DeregistrationTaskDestinationEnforcement
		outcome = SuspensionCheckEscalated
	}
	return detail, outcome, DeregistrationReasonDebitAboveTolerance, nil
}

func (s *Service) appendDeregistrationDebitOwnerNoticesTx(ctx context.Context, tx pgx.Tx,
	in deregistrationClearanceInput, taxType string) error {
	if strings.TrimSpace(in.cctx.partyInfo.Owner) == "" {
		return fmt.Errorf("deregistration owner unavailable for case %s", in.statusReq.Reference)
	}
	office := officeOr(in.cctx.partyInfo.Office, fallbackOffice)
	for _, kind := range []string{
		outbox.ActionDeregistrationStatement,
		outbox.ActionDeregistrationPaymentNotice,
	} {
		if _, err := outbox.AppendOwnerNotice(ctx, tx, outbox.OwnerNotice{
			Request:      in.statusReq.Reference,
			Registration: in.cctx.registrationByType[taxType],
			Owner:        in.cctx.partyInfo.Owner,
			TaxType:      taxType,
			Kind:         kind,
			Reason:       DeregistrationReasonDebitAboveTolerance,
			Purpose:      "deregistration_clearance",
			Actor:        string(in.actor.ID),
			Office:       office,
			RequestID:    in.requestID,
			Time:         in.now,
		}); err != nil {
			return fmt.Errorf("append deregistration owner notice %s: %w", kind, err)
		}
	}
	return nil
}

type deregistrationTaskRoute struct {
	destination          string
	action               string
	retryKey             string
	eventType            string
	taxType              string
	registration         string
	returnReference      string
	ownerNoticeEventID   string
	refundReference      string
	correlationReference string
	basisReference       string
}

func (s *Service) routeDeregistrationTaskTx(ctx context.Context, tx pgx.Tx,
	statusReq TaxpayerStatusRequest, route deregistrationTaskRoute, now time.Time) error {
	return recordSuspensionTask(ctx, tx, suspensionTaskRoute{
		ClearanceReference:   statusReq.Reference,
		CaseReference:        statusReq.Reference,
		RetryKey:             route.retryKey,
		Destination:          route.destination,
		Action:               route.action,
		EventType:            route.eventType,
		TaxType:              route.taxType,
		Registration:         route.registration,
		ReturnReference:      route.returnReference,
		OwnerNoticeEventID:   route.ownerNoticeEventID,
		RefundReference:      route.refundReference,
		CorrelationReference: route.correlationReference,
		BasisReference:       route.basisReference,
		Deadline:             now.Add(time.Duration(s.suspensionTaskSLADays()) * 24 * time.Hour),
		Now:                  now,
	})
}

func (s *Service) refundClearanceAcknowledgedTx(ctx context.Context, tx pgx.Tx,
	caseReference, taxType string) (bool, error) {
	eventID := outbox.TaskEventID(RefundClearanceIdempotencyKey(caseReference, taxType))
	var acknowledged bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (
		   SELECT 1 FROM event_delivery
		   WHERE destination = $1 AND event_id = $2 AND state = 'acknowledged'
		 )`, DeregistrationTaskDestinationAccounting, eventID,
	).Scan(&acknowledged); err != nil {
		return false, fmt.Errorf("load refund clearance acknowledgement: %w", err)
	}
	return acknowledged, nil
}

func deregistrationClearedAt(previous DeregistrationClearance, previousFound bool,
	state string, evaluatedAt time.Time) *time.Time {
	if state != DeregistrationClearanceStateCleared {
		return nil
	}
	if previousFound && previous.State == DeregistrationClearanceStateCleared &&
		!previous.ClosureBlocked && previous.ClearedAt != nil {
		preserved := previous.ClearedAt.UTC()
		return &preserved
	}
	cleared := evaluatedAt.UTC()
	return &cleared
}

func deregistrationClosureDate(clearance DeregistrationClearance, now time.Time) string {
	switch {
	case clearance.ClearedAt != nil:
		return clearance.ClearedAt.UTC().Format(isoDateLayout)
	case !clearance.LastEvaluatedAt.IsZero():
		return clearance.LastEvaluatedAt.UTC().Format(isoDateLayout)
	default:
		return now.UTC().Format(isoDateLayout)
	}
}

// enforceDeregistrationClearance re-evaluates the three gates in the commit
// path and returns the date the final gate passed when closure may proceed.
func (s *Service) enforceDeregistrationClearance(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID string, dec parentDecisionContext, now time.Time) (string, error) {
	today := now.UTC().Format(isoDateLayout)
	scoped, err := s.isTypeClosureCaseTx(ctx, tx, dec.statusReq.Reference)
	if err != nil {
		return "", err
	}
	stored, found, err := loadDeregistrationClearance(ctx, tx, dec.statusReq.Reference)
	if err != nil {
		return "", refuse(dec.data.partyInfo.Reference, dec.data.partyInfo.Office, err)
	}
	if !scoped {
		if reason := deregistrationStoredBlockReason(stored, found, today); reason != nil {
			return "", s.blockDeregistrationClosure(ctx, tx, actor, requestID, dec, reason)
		}
	}
	// A single-type recheck must route newly discovered blockers even
	// when finalisation is refused. For master deregistration a failed
	// approval must leave the previous daily snapshot and tasks intact.
	var clearance DeregistrationClearance
	err = pgx.BeginFunc(ctx, tx, func(inner pgx.Tx) error {
		var evalErr error
		clearance, evalErr = s.evaluateDeregistrationClearanceTx(ctx, inner, actor, requestID, dec.statusReq, now)
		if evalErr != nil {
			return evalErr
		}
		if !scoped && clearance.ClosureBlocked {
			return ErrDeregistrationClearanceBlocked
		}
		return nil
	})
	if errors.Is(err, ErrDeregistrationClearanceBlocked) || (err == nil && clearance.ClosureBlocked) {
		return "", s.blockDeregistrationClosure(ctx, tx, actor, requestID, dec, clearance.BlockingReasons)
	}
	if err != nil {
		return "", err
	}
	return deregistrationClosureDate(clearance, now), nil
}

// deregistrationStoredBlockReason returns the blocking reasons for a non-scoped
// case whose stored clearance does not yet permit closure, or nil when it does.
func deregistrationStoredBlockReason(stored DeregistrationClearance, found bool, today string) []string {
	if !found {
		return []string{DeregistrationReasonClearanceMissing}
	}
	if stored.ClosureBlocked || stored.State != DeregistrationClearanceStateCleared {
		blocking := stored.BlockingReasons
		if len(blocking) == 0 {
			blocking = []string{deregistrationReasonDefault}
		}
		return blocking
	}
	if stored.LastEvaluatedAt.UTC().Format(isoDateLayout) != today {
		return []string{DeregistrationReasonClearanceStale}
	}
	return nil
}

func (s *Service) recheckDeregistrationClearanceTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID string, now time.Time, result *DueWorkResult) error {
	cases, err := loadPendingDeregistrationCases(ctx, tx)
	if err != nil {
		return err
	}
	closureCases, err := loadPendingTypeClosureCases(ctx, tx)
	if err != nil {
		return err
	}
	cases = append(cases, closureCases...)
	for i := range cases {
		if _, err := s.evaluateDeregistrationClearanceTx(ctx, tx, actor, requestID,
			cases[i], now); err != nil {
			return err
		}
		result.Order = append(result.Order, DailyWorkStep{
			Stage:     stageRecheckDeregistrationClearance,
			Kind:      deregistrationClearanceRecheckKind,
			Target:    cases[i].Reference,
			Reference: cases[i].Taxpayer,
		})
	}
	return nil
}

func joinSortedUnique(values map[string]bool) string {
	items := make([]string, 0, len(values))
	for value := range values {
		if strings.TrimSpace(value) != "" {
			items = append(items, value)
		}
	}
	sort.Strings(items)
	return strings.Join(items, ",")
}

func mergeDeregistrationGateOutcome(current, next string) string {
	if current == SuspensionCheckFailed || next == SuspensionCheckFailed {
		return SuspensionCheckFailed
	}
	if current == SuspensionCheckEscalated || next == SuspensionCheckEscalated {
		return SuspensionCheckEscalated
	}
	return SuspensionCheckPassed
}

func (s *Service) deregistrationBalanceTolerance() string {
	if s.pack == nil {
		return "0"
	}
	return s.pack.DeregistrationBalanceTolerance()
}

func (s *Service) clearanceMoney(amount string) (domain.Money, error) {
	if s.pack == nil {
		return domain.Money{}, fmt.Errorf("country pack unavailable")
	}
	return s.pack.Money(amount)
}

func (s *Service) packCurrency() string {
	if s.pack == nil {
		return ""
	}
	return s.pack.Currency
}

func authorizeDeregistrationRefundConfirmer(actor auth.Principal) error {
	if actor.ID == "" {
		return domain.ErrForbidden
	}
	if actor.HasRole(auth.RoleService) || actor.HasRole(auth.RoleChecker) {
		return nil
	}
	return domain.ErrForbidden
}

// ConfirmDeregistrationRefund records Accounting confirmation that the
// requested refund for a credit balance was completed. Confirmation is
// idempotent and later daily rechecks pass the balance gate.
func (s *Service) ConfirmDeregistrationRefund(ctx context.Context, actor auth.Principal, requestID, reference string) (DeregistrationRefundRequest, error) {
	if s.store == nil {
		return DeregistrationRefundRequest{}, fmt.Errorf("confirm deregistration refund: store unavailable")
	}
	if err := authorizeDeregistrationRefundConfirmer(actor); err != nil {
		return DeregistrationRefundRequest{}, err
	}
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return DeregistrationRefundRequest{}, ErrDeregistrationRefundNotFound
	}
	now := s.clock.Now().UTC()
	ctx = api.WithRequestID(auth.WithPrincipal(ctx, actor), requestID)
	var out DeregistrationRefundRequest
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		confirmed, err := confirmDeregistrationRefund(ctx, tx, reference, now)
		if err != nil {
			return err
		}
		out = confirmed
		return nil
	})
	if err != nil {
		return DeregistrationRefundRequest{}, err
	}
	return out, nil
}

// AcknowledgeRefundClearance records Accounting settlement confirmation for
// exactly one refund/clearance subject addressed by its case reference and tax
// type. An acknowledgement for another case or tax type cannot confirm this
// subject. Repeating the acknowledgement is idempotent.
func (s *Service) AcknowledgeRefundClearance(ctx context.Context, actor auth.Principal, requestID, caseReference, taxType string) (DeregistrationRefundRequest, error) {
	if s.store == nil {
		return DeregistrationRefundRequest{}, fmt.Errorf("acknowledge refund clearance: store unavailable")
	}
	if err := authorizeDeregistrationRefundConfirmer(actor); err != nil {
		return DeregistrationRefundRequest{}, err
	}
	caseReference = strings.TrimSpace(caseReference)
	taxType = strings.TrimSpace(taxType)
	if caseReference == "" || taxType == "" {
		return DeregistrationRefundRequest{}, ErrDeregistrationRefundNotFound
	}
	now := s.clock.Now().UTC()
	ctx = api.WithRequestID(auth.WithPrincipal(ctx, actor), requestID)
	var out DeregistrationRefundRequest
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		existing, found, err := loadDeregistrationRefundByType(ctx, tx, caseReference, taxType)
		if err != nil {
			return err
		}
		if !found {
			return ErrDeregistrationRefundNotFound
		}
		confirmed, err := confirmDeregistrationRefundScoped(ctx, tx, caseReference,
			existing.Reference, now)
		if err != nil {
			return err
		}
		out = confirmed
		return nil
	})
	if err != nil {
		return DeregistrationRefundRequest{}, err
	}
	return out, nil
}

// AcknowledgeRefundClearanceEvent records settlement confirmation from the
// acknowledged registry.tpn.refund_clearance task event delivered to
// Accounting. The event payload scopes the acknowledgement to its exact case,
// tax type and refund reference, so an event for another subject cannot
// confirm this one.
func (s *Service) AcknowledgeRefundClearanceEvent(ctx context.Context, actor auth.Principal, requestID string,
	event outbox.Event) (DeregistrationRefundRequest, error) {
	if s.store == nil {
		return DeregistrationRefundRequest{}, fmt.Errorf("acknowledge refund clearance event: store unavailable")
	}
	if err := authorizeDeregistrationRefundConfirmer(actor); err != nil {
		return DeregistrationRefundRequest{}, err
	}
	if event.Type != outbox.RefundClearanceEventType {
		return DeregistrationRefundRequest{},
			domain.NewError(domain.CodeInvalid, "event is not a refund clearance task")
	}
	task, err := outbox.ReadTaskEvent(event)
	if err != nil {
		return DeregistrationRefundRequest{}, err
	}
	if task.Destination != DeregistrationTaskDestinationAccounting {
		return DeregistrationRefundRequest{},
			domain.NewError(domain.CodeInvalid, "refund clearance event is not addressed to accounting")
	}
	caseReference := strings.TrimSpace(task.Payload.CaseReference)
	taxType := strings.TrimSpace(task.Payload.TaxType)
	refundReference := strings.TrimSpace(task.Payload.RefundReference)
	if caseReference == "" || (taxType == "" && refundReference == "") {
		return DeregistrationRefundRequest{}, ErrDeregistrationRefundNotFound
	}
	now := s.clock.Now().UTC()
	ctx = api.WithRequestID(auth.WithPrincipal(ctx, actor), requestID)
	var out DeregistrationRefundRequest
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		confirmed, confirmErr := confirmRefundClearanceEventTx(ctx, tx, caseReference,
			taxType, refundReference, now)
		if confirmErr != nil {
			return confirmErr
		}
		out = confirmed
		return nil
	})
	if err != nil {
		return DeregistrationRefundRequest{}, err
	}
	return out, nil
}

func confirmRefundClearanceEventTx(ctx context.Context, tx pgx.Tx, caseReference, taxType,
	refundReference string, now time.Time) (DeregistrationRefundRequest, error) {
	existing, found, err := loadScopedCompensationRefund(ctx, tx, caseReference, taxType,
		refundReference)
	if err != nil {
		return DeregistrationRefundRequest{}, err
	}
	if !found {
		return DeregistrationRefundRequest{}, ErrDeregistrationRefundNotFound
	}
	return confirmDeregistrationRefundScoped(ctx, tx, caseReference, existing.Reference, now)
}

func loadScopedCompensationRefund(ctx context.Context, tx pgx.Tx, caseReference, taxType,
	refundReference string) (DeregistrationRefundRequest, bool, error) {
	if refundReference == "" {
		return loadDeregistrationRefundByType(ctx, tx, caseReference, taxType)
	}
	existing, found, err := loadDeregistrationRefundByReference(ctx, tx, refundReference, true)
	if err != nil || !found {
		return existing, found, err
	}
	if existing.CaseReference != caseReference ||
		(taxType != "" && existing.TaxType != taxType) {
		return DeregistrationRefundRequest{}, false, nil
	}
	return existing, true, nil
}

// GetDeregistrationClearance reads the recorded clearance state and gate
// results for one deregistration case.
func (s *Service) GetDeregistrationClearance(ctx context.Context,
	caseReference string) (DeregistrationClearance, error) {
	if s.store == nil {
		return DeregistrationClearance{}, fmt.Errorf("get deregistration clearance: store unavailable")
	}
	clearance, found, err := loadDeregistrationClearance(ctx, s.store, strings.TrimSpace(caseReference))
	if err != nil {
		return DeregistrationClearance{}, err
	}
	if !found {
		return DeregistrationClearance{}, ErrDeregistrationClearanceNotFound
	}
	gates, err := loadDeregistrationGates(ctx, s.store, clearance.CaseReference)
	if err != nil {
		return DeregistrationClearance{}, err
	}
	clearance.Gates = gates
	return clearance, nil
}
