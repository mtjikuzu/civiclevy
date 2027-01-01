package payments

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type refundClaims struct {
	db         *Store
	pack       *countrypack.Pack
	clock      clock.Clock
	registry   RegistryFacts
	ledger     LedgerFacts
	filing     FilingFacts
	writer     *audit.Writer
	enrichment Enrichment
	confirmer  RefundSettlementConfirmer
}

func (s refundClaims) officer(actor auth.Principal) bool {
	return slices.ContainsFunc(s.pack.Permissions[PermissionMakeRefundDecision], func(role string) bool {
		return actor.HasRole(auth.Role(role))
	})
}

func (s refundClaims) checker(actor auth.Principal) bool {
	return s.officer(actor) || slices.ContainsFunc(s.pack.Permissions[PermissionApproveRefund], func(role string) bool {
		return actor.HasRole(auth.Role(role))
	})
}

func (s refundClaims) authorize(ctx context.Context, actor auth.Principal, c RefundClaim, at time.Time) error {
	if s.checker(actor) {
		return nil
	}
	scope, err := s.registry.AccountScope(ctx, c.TaxpayerReference, actor.ID)
	if err != nil {
		return err
	}
	return c.checkScope(scope, actor.ID, countrypack.StatutoryDay(s.pack, at))
}

// Only the ledger can associate the requested account with the payout owner.
// Never take a taxpayer or tax type from the caller.
func (s refundClaims) balance(ctx context.Context, c *RefundClaim, at time.Time) error {
	b, err := s.ledger.RefundableBalance(ctx, c.TaxpayerReference, at)
	if err != nil {
		return refundLedgerError(err)
	}
	if b.Taxpayer != c.TaxpayerReference || b.Currency != c.Currency || !b.Cutoff.Equal(at) {
		return domain.ErrUnavailable
	}
	i := slices.IndexFunc(b.Accounts, func(a RefundableAccount) bool { return a.AccountReference == c.AccountReference })
	if i < 0 {
		return domain.ErrNotFound
	}
	a := b.Accounts[i]
	if a.TaxType == "" || (c.TaxType != "" && c.TaxType != a.TaxType) {
		return domain.ErrUnavailable
	}
	c.TaxType, c.RefundableNetCredit = a.TaxType, b.RefundableNetCredit
	return nil
}

func refundLedgerError(err error) error {
	if errors.Is(err, domain.ErrNotFound) {
		return domain.ErrNotFound
	}
	return domain.ErrUnavailable
}

func (s refundClaims) credit(ctx context.Context, c *RefundClaim) (ReservableCredit, error) {
	credit, err := s.ledger.ReservableCredit(ctx, c.AccountReference)
	if err != nil {
		return ReservableCredit{}, refundLedgerError(err)
	}
	if credit.AccountReference != c.AccountReference || credit.Currency != c.Currency {
		return ReservableCredit{}, domain.ErrUnavailable
	}
	return credit, nil
}

func (s refundClaims) destination(ctx context.Context, tx pgx.Tx, actor auth.Principal, c *RefundClaim) error {
	payout, err := lockPayoutAccount(ctx, tx, c.PayoutAccountReference)
	if errors.Is(err, domain.ErrNotFound) {
		return refundPayoutEligible("")
	}
	if err != nil {
		return err
	}
	c.TaxpayerReference = payout.Taxpayer
	c.CreatedAt = s.clock.Now().UTC().Truncate(time.Microsecond)
	if err := s.balance(ctx, c, c.CreatedAt); err != nil {
		return err
	}
	if err := s.authorize(ctx, actor, *c, c.CreatedAt); err != nil {
		return err
	}
	return refundPayoutEligible(payout.State)
}

func (s refundClaims) applyPendingHolds(ctx context.Context, tx pgx.Tx, credit *ReservableCredit) error {
	pending, err := unconfirmedCredits(ctx, tx, credit.Credits)
	if err != nil {
		return err
	}
	return credit.includeUnconfirmed(s.pack, pending)
}

func (s refundClaims) open(ctx context.Context, actor auth.Principal, c RefundClaim) (RefundClaim, error) {
	err := s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.destination(ctx, tx, actor, &c); err != nil {
			return err
		}
		if err := ensureRefundClaimAvailable(ctx, tx, c.TaxpayerReference); err != nil {
			return err
		}
		credit, err := s.credit(ctx, &c)
		if err != nil {
			return err
		}
		if err := s.applyPendingHolds(ctx, tx, &credit); err != nil {
			return err
		}
		minor, err := c.evaluate(s.pack, credit)
		if err != nil {
			return err
		}
		c.Revision = 1
		return s.save(ctx, tx, actor, &c, minor, "")
	})
	if err != nil {
		return c, err
	}
	return refundClockView(s.pack, c, c.Pauses, c.CreatedAt)
}

func (s refundClaims) save(ctx context.Context, tx pgx.Tx, actor auth.Principal, c *RefundClaim, minor int64, jobRun string) error {
	intake, channel, correlation := c.Intake, channelForPaymentActor(actor), ""
	if intake == "" {
		intake = RefundIntakeClaim
		if jobRun != "" {
			intake = RefundIntakeAssessment
		}
	}
	if intake == RefundIntakeAssessment || intake == RefundIntakeDeregistration {
		channel = audit.ChannelService
	}
	if jobRun != "" {
		correlation = "payments-job-" + jobRun
	} else if intake == RefundIntakeDeregistration {
		correlation = "payments-closure:" + c.CaseReference + ":" + c.TaxType
	}
	c.Intake = intake
	created, err := insertRefundClaim(ctx, tx, c, minor, s.pack, actor.ID, intake)
	if err != nil {
		return err
	}
	if !created {
		if intake == RefundIntakeDeregistration || jobRun != "" {
			return nil
		}
		return domain.NewConflict(domain.ReasonClaimAlreadyOpen, "/account", refundAlreadyOpenDetail)
	}
	if err := s.startRefundReservation(ctx, tx, c, jobRun); err != nil {
		return err
	}
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: c.Reference, TargetKind: refundClaimKind, TargetRevision: c.Revision,
			TaxpayerReference: c.TaxpayerReference, Action: refundClaimOpened, NextState: c.State,
			BasisReference: s.pack.Edition, Channel: channel, Actor: actor.ID, CorrelationReference: correlation,
			ChangedFields: []string{fieldState, accountReferenceField, paymentOrderFieldAmount, "payout_account_reference"},
		}, After: c, JobRun: jobRun,
	})
}

func (s refundClaims) read(ctx context.Context, actor auth.Principal, ref string) (RefundClaim, error) {
	var c RefundClaim
	err := s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		c, err = loadRefundClaim(ctx, tx, ref)
		if err != nil {
			return err
		}
		now := s.clock.Now().UTC().Truncate(time.Microsecond)
		if err := s.authorize(ctx, actor, c, now); err != nil {
			return err
		}
		if err := s.refresh(ctx, &c, now); err != nil {
			return err
		}
		c, err = loadRefundClockView(ctx, tx, s.pack, c, now)
		if err != nil {
			return err
		}
		if err := s.fillClaimDetails(ctx, tx, &c); err != nil {
			return err
		}
		event := refundEvent(ctx, actor)
		event.Target, event.Reason = ref, "refund_claim_read"
		return s.writer.RecordRead(ctx, tx, event)
	})
	return c, err
}

func (s refundClaims) refresh(ctx context.Context, c *RefundClaim, at time.Time) error {
	if err := s.balance(ctx, c, at); err != nil {
		return err
	}
	credit, err := s.credit(ctx, c)
	if err != nil {
		return err
	}
	_, err = c.limits(s.pack, credit)
	return err
}

func (s refundClaims) fillClaimDetails(ctx context.Context, tx pgx.Tx, c *RefundClaim) error {
	if c.VoucherNumber != "" {
		lines, err := loadRefundSetOffs(ctx, tx, *c)
		c.SetOffs = lines
		return err
	}
	if c.State != refundPendingApproval {
		return nil
	}
	progress, err := s.approvalProgressFor(ctx, tx, c.Reference)
	if err != nil {
		return err
	}
	applyRefundApprovalProgress(c, progress)
	return nil
}

func refundEvent(ctx context.Context, actor auth.Principal) audit.Event {
	return audit.Event{Actor: actor.ID, Office: string(actor.Office), Channel: channelForPaymentActor(actor),
		Correlation: api.RequestID(ctx), TargetKind: refundClaimKind, Target: refundClaimKind, Purpose: audit.PurposeReadDetail}
}

func (s refundClaims) listByTaxpayer(ctx context.Context, actor auth.Principal, taxpayer string) ([]RefundClaimSummary, error) {
	taxpayer = strings.TrimSpace(taxpayer)
	if taxpayer == "" {
		return nil, domain.ErrNotFound
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	rows, err := listRefundClaimsByTaxpayer(ctx, s.db, taxpayer)
	if err != nil {
		return nil, err
	}
	visible, err := s.visibleRefundClaims(ctx, actor, taxpayer, rows, now)
	if err != nil {
		return nil, err
	}
	out := make([]RefundClaimSummary, 0, len(visible))
	for _, row := range visible {
		ledger, err := s.claimLedger(ctx, row)
		if err != nil {
			return nil, err
		}
		view, err := buildRefundClaimSummary(refundClaimSummaryInput{Claim: row, Ledger: ledger, Pack: s.pack, Now: now})
		if err != nil {
			return nil, err
		}
		out = append(out, view)
	}
	if err := s.recordClaimListRead(ctx, actor, taxpayer); err != nil {
		return nil, err
	}
	return out, nil
}

func (s refundClaims) visibleRefundClaims(ctx context.Context, actor auth.Principal,
	taxpayer string, rows []storedRefundClaim, now time.Time,
) ([]storedRefundClaim, error) {
	if s.officer(actor) {
		return s.officerRefundClaims(ctx, actor, taxpayer, rows, now)
	}
	scope, err := s.registry.AccountScope(ctx, taxpayer, actor.ID)
	if err != nil {
		return nil, err
	}
	if scope.Owner == actor.ID {
		return rows, nil
	}
	if scope.Owner == "" {
		return nil, domain.ErrNotFound
	}
	return refundAgentClaims(rows, scope.Mandates, actor, taxpayer, s.pack, now)
}

func (s refundClaims) officerRefundClaims(ctx context.Context, actor auth.Principal,
	taxpayer string, rows []storedRefundClaim, now time.Time,
) ([]storedRefundClaim, error) {
	if actor.Office == "" || !actor.OfficeScoped(actor.Office) {
		return nil, domain.NewForbidden(domain.ReasonOfficeScope, "/office", "an assigned office is required")
	}
	balance, err := s.ledger.RefundableBalance(ctx, taxpayer, now)
	if err != nil {
		return nil, refundLedgerError(err)
	}
	if balance.Taxpayer != taxpayer || !balance.Cutoff.Equal(now) {
		return nil, domain.ErrUnavailable
	}
	lookup, ok := s.registry.(OfficeAssignments)
	if !ok {
		return nil, domain.ErrUnavailable
	}
	subjects, err := refundOfficeSubjects(balance, rows)
	if err != nil {
		return nil, err
	}
	allowed, err := lookup.AssignedSubjectsForService(ctx, string(actor.Office), subjects)
	if err != nil {
		return nil, err
	}
	if len(allowed) != 1 || allowed[0] != taxpayer {
		return nil, domain.ErrNotFound
	}
	return rows, nil
}

// The account links the claim to a registration. Its projected office can be
// stale after a transfer. Only Registry can authorize this taxpayer-wide list.
func refundOfficeSubjects(balance RefundableBalance, rows []storedRefundClaim) ([]domain.OfficeSubject, error) {
	accounts := make(map[string]RefundableAccount, len(balance.Accounts))
	for _, account := range balance.Accounts {
		if _, duplicate := accounts[account.AccountReference]; duplicate {
			return nil, domain.ErrNotFound
		}
		accounts[account.AccountReference] = account
	}
	subjects := make([]domain.OfficeSubject, 0, len(rows))
	for _, row := range rows {
		account := accounts[row.AccountReference]
		if account.RegistrationReference == "" || account.TaxType != row.TaxType || row.Taxpayer != balance.Taxpayer ||
			(row.RegistrationReference != "" && row.RegistrationReference != account.RegistrationReference) {
			return nil, domain.ErrNotFound
		}
		subjects = append(subjects, domain.OfficeSubject{
			Reference: balance.Taxpayer, Registration: account.RegistrationReference,
			Taxpayer: row.Taxpayer, TaxType: row.TaxType,
		})
	}
	return subjects, nil
}

func refundAgentClaims(rows []storedRefundClaim, mandates []AccountMandate,
	actor auth.Principal, taxpayer string, pack *countrypack.Pack, now time.Time,
) ([]storedRefundClaim, error) {
	day := countrypack.StatutoryDay(pack, now)
	matched := false
	var usable []AccountMandate
	for _, mandate := range mandates {
		if mandate.Client != taxpayer || mandate.RepresentativePrincipal != actor.ID {
			continue
		}
		matched = true
		if coversRefundAction(mandate, day) {
			usable = append(usable, mandate)
		}
	}
	if !matched {
		return nil, domain.ErrNotFound
	}
	if len(usable) == 0 {
		return nil, domain.NewForbidden(domain.ReasonMandateActionMissing, "/mandate", refundMandateDetail)
	}
	out := make([]storedRefundClaim, 0, len(rows))
	for _, row := range rows {
		if slices.ContainsFunc(usable, func(m AccountMandate) bool { return coversRefund(m, row.TaxType, day) }) {
			out = append(out, row)
		}
	}
	return out, nil
}

func (s refundClaims) claimLedger(ctx context.Context, row storedRefundClaim) (RefundLedger, error) {
	ledger, err := s.ledger.RefundLedger(ctx, row.Reference)
	if errors.Is(err, domain.ErrNotFound) && row.RefundReference != "" && row.RefundReference != row.Reference {
		ledger, err = s.ledger.RefundLedger(ctx, row.RefundReference)
	}
	if errors.Is(err, domain.ErrNotFound) {
		return RefundLedger{RefundReference: row.Reference}, nil
	}
	if err != nil {
		return RefundLedger{}, refundLedgerError(err)
	}
	return ledger, nil
}

func (s refundClaims) recordClaimListRead(ctx context.Context, actor auth.Principal, taxpayer string) error {
	event := refundEvent(ctx, actor)
	event.Target = taxpayer
	event.Reason = refundClaimListReadReason
	event.Purpose = audit.PurposeReadSearch
	return s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.writer.RecordRead(ctx, tx, event)
	})
}

func refusalReason(cause error) (string, error) {
	if validation, ok := errors.AsType[*payoutValidationError](cause); ok {
		return validation.Issues[0].Reason, nil
	}
	if refused, ok := errors.AsType[*domain.Error](cause); ok {
		return string(refused.Reason()), nil
	}
	return "", cause
}

func (s refundClaims) refuse(ctx context.Context, actor auth.Principal, read bool, cause error) error {
	return s.refuseEvent(ctx, refundEvent(ctx, actor), read, cause)
}

func (s refundClaims) refuseEvent(ctx context.Context, event audit.Event, read bool, cause error) error {
	reason, err := refusalReason(cause)
	if err != nil {
		return err
	}
	event.Reason = reason
	err = s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if read {
			return s.writer.RecordReadDenied(ctx, tx, event)
		}
		event.Purpose = refundClaimOpened
		if event.TargetKind == verificationKind {
			event.Purpose = PermissionMakeRefundDecision
		}
		return s.writer.RecordActionFailed(ctx, tx, event)
	})
	if err != nil {
		return err
	}
	return cause
}

// A replay can disclose balances even when a mandate has since expired.
// Check access before entering the cache as well as inside a new write.
func (s refundClaims) checkReplayScope(ctx context.Context, actor auth.Principal, c RefundClaim) error {
	if s.officer(actor) {
		return nil
	}
	payout, ok, err := loadPayoutAccount(ctx, s.db, c.PayoutAccountReference)
	if err != nil {
		return err
	}
	if !ok {
		return refundPayoutEligible("")
	}
	c.TaxpayerReference = payout.Taxpayer
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	if err := s.balance(ctx, &c, now); err != nil {
		return err
	}
	return s.authorize(ctx, actor, c, now)
}
