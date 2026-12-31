package payments

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	closureRefundAlertKind        = "closure_refund_alert"
	closureRefundAlertAction      = "closure_refund_alert_raised"
	closureRefundAlertReason      = "closure_refund_zero_credit"
	closureRefundReadbackPrefix   = "payments-closure-readback:"
	closureRefundAlertCorrelation = "payments-closure-alert:"
	closureRefundCaseKey          = "case_reference"
	closureRefundReferenceKey     = "refund_reference"

	// ClosureRefundTaskAction is the clearance task action for a closure refund.
	ClosureRefundTaskAction = "refund"
)

// ClosureRefundTask is one registry refund clearance task addressed to
// Accounting for a deregistration credit.
type ClosureRefundTask struct {
	CaseReference   string
	Registration    string
	RefundReference string
	TaxType         string
}

// ClosureRefundSettlement identifies the registry closure refund a paid claim
// settles.
type ClosureRefundSettlement struct {
	CaseReference         string `json:"case_reference"`
	RegistrationReference string `json:"registration_reference"`
	RefundReference       string `json:"refund_reference"`
}

// RefundSettlementConfirmer confirms a settled closure refund to the registry.
type RefundSettlementConfirmer interface {
	ConfirmRefundSettlement(ctx context.Context, settlement ClosureRefundSettlement) error
}

type closureRefundRequest struct {
	CaseReference   string
	Registration    string
	RefundReference string
	TaxType         string
}

func (r closureRefundRequest) validate() error {
	if strings.TrimSpace(r.CaseReference) == "" ||
		strings.TrimSpace(r.Registration) == "" ||
		strings.TrimSpace(r.RefundReference) == "" ||
		strings.TrimSpace(r.TaxType) == "" {
		return fmt.Errorf("%w: closure refund request is incomplete", domain.ErrMalformedPayload)
	}
	return nil
}

func (r closureRefundRequest) key() string {
	return r.CaseReference + "\x1f" + r.TaxType + "\x1f" + r.RefundReference
}

// ClosureRefundConsumer opens a Payments claim for a registry refund
// clearance task delivered on the registry's delivery path.
type ClosureRefundConsumer struct {
	Store    *Store
	Pack     *countrypack.Pack
	Clock    clock.Clock
	Ledger   LedgerFacts
	Registry RegistryFacts
}

func (c *ClosureRefundConsumer) ready() error {
	if c == nil || c.Store == nil || c.Pack == nil || c.Clock == nil || c.Ledger == nil || c.Registry == nil {
		return domain.ErrUnavailable
	}
	return nil
}

func (c *ClosureRefundConsumer) claims() refundClaims {
	return refundClaims{
		db: c.Store, pack: c.Pack, clock: c.Clock, registry: c.Registry,
		ledger: c.Ledger, writer: audit.NewWriter(c.Clock),
	}
}

// Consume handles one registry refund clearance task. A duplicate task for
// the same case and tax type opens no second claim.
func (c *ClosureRefundConsumer) Consume(ctx context.Context, task ClosureRefundTask) error {
	if err := c.ready(); err != nil {
		return err
	}
	request := closureRefundRequest(task)
	if err := request.validate(); err != nil {
		return err
	}
	claims := c.claims()
	return c.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return claims.openClosure(ctx, tx, request, "")
	})
}

// ClosureRefundReadback is the one-off job that opens claims for registry
// closure refund requests whose task was already acknowledged before the
// refund clearance split.
type ClosureRefundReadback struct {
	Store    *Store
	Pack     *countrypack.Pack
	Clock    clock.Clock
	Ledger   LedgerFacts
	Registry RegistryFacts
}

// Name identifies the one-off backfill job in the Payments job history.
func (ClosureRefundReadback) Name() string { return JobClosureRefundReadback }

// RunDaily lets the scheduler drive the one-off job until its run finishes.
func (j ClosureRefundReadback) RunDaily(ctx context.Context, _ string) error {
	return j.Run(ctx)
}

func (j ClosureRefundReadback) ready() error {
	if j.Store == nil || j.Pack == nil || j.Clock == nil || j.Ledger == nil || j.Registry == nil {
		return domain.ErrUnavailable
	}
	return nil
}

// Run resumes an unfinished readback run or starts the first one. Once one
// run has finished, there is nothing left to read back.
func (j ClosureRefundReadback) Run(ctx context.Context) error {
	if err := j.ready(); err != nil {
		return err
	}
	worker, err := NewJobWorker(ctx, j.Store, j.Clock)
	if err != nil {
		return err
	}
	run, done, err := j.runToContinue(ctx, worker)
	if err != nil || done {
		return err
	}
	return worker.Run(ctx, JobClosureRefundReadback, run.ID, j.item())
}

func (j ClosureRefundReadback) runToContinue(ctx context.Context, worker *JobWorker) (JobRun, bool, error) {
	latest, err := scanJobRun(worker.db.QueryRow(ctx, `SELECT `+jobRunColumns+`
		FROM `+jobRunTable+` WHERE kind = $1 ORDER BY id DESC LIMIT 1`, JobClosureRefundReadback))
	if errors.Is(err, domain.ErrNotFound) {
		run, startErr := worker.Start(ctx, JobClosureRefundReadback, j.Clock.Now().UTC())
		return run, false, startErr
	}
	if err != nil {
		return JobRun{}, false, err
	}
	return latest, latest.State == jobStateFinished, nil
}

func (j ClosureRefundReadback) item() JobItem {
	claims := refundClaims{
		db: j.Store, pack: j.Pack, clock: j.Clock, registry: j.Registry,
		ledger: j.Ledger, writer: audit.NewWriter(j.Clock),
	}
	return func(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
		requests, err := j.Registry.OpenClosureRefundRequests(ctx)
		if err != nil {
			return "", err
		}
		ordered := slices.Clone(requests)
		slices.SortFunc(ordered, func(a, b ClosureRefundRequest) int {
			return strings.Compare(closureRequestKey(a), closureRequestKey(b))
		})
		for _, request := range ordered {
			key := closureRequestKey(request)
			if key <= run.Checkpoint {
				continue
			}
			refund := closureRefundRequest{
				CaseReference: request.CaseReference, Registration: request.Registration,
				RefundReference: request.RefundReference, TaxType: request.TaxType,
			}
			if err := claims.openClosure(ctx, tx, refund, strconv.FormatInt(run.ID, 10)); err != nil {
				return "", err
			}
			return key, nil
		}
		return "", nil
	}
}

func closureRequestKey(request ClosureRefundRequest) string {
	return closureRefundRequest{
		CaseReference: request.CaseReference, Registration: request.Registration,
		RefundReference: request.RefundReference, TaxType: request.TaxType,
	}.key()
}

func (s refundClaims) openClosure(ctx context.Context, tx pgx.Tx, request closureRefundRequest, jobRun string) error {
	if err := request.validate(); err != nil {
		return err
	}
	claim, minor, err := s.prepareClosureClaim(ctx, tx, request, jobRun)
	if err != nil || claim == nil {
		return err
	}
	actor := auth.Principal{ID: Source, Roles: []auth.Role{auth.RoleService}}
	return s.save(ctx, tx, actor, claim, minor, jobRun)
}

func (s refundClaims) prepareClosureClaim(ctx context.Context, tx pgx.Tx,
	request closureRefundRequest, jobRun string,
) (*RefundClaim, int64, error) {
	existing, err := closureRefundClaimExists(ctx, tx, request)
	if err != nil || existing {
		return nil, 0, err
	}
	facts, err := s.closureFacts(ctx, request)
	if err != nil {
		return nil, 0, err
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	balance, zero, err := s.closureBalance(ctx, facts.TaxpayerReference, request, now)
	if err != nil {
		return nil, 0, err
	}
	if zero {
		return nil, 0, s.alertClosureZeroCredit(ctx, tx, request, facts.TaxpayerReference, jobRun)
	}
	claim := RefundClaim{
		TaxpayerReference: facts.TaxpayerReference, AccountReference: balance.account.AccountReference,
		TaxType: request.TaxType, Currency: s.pack.Currency,
		RefundableNetCredit: balance.balance.RefundableNetCredit,
		Intake:              RefundIntakeDeregistration,
		CaseReference:       request.CaseReference, RegistrationReference: request.Registration,
		RefundReference: request.RefundReference,
		CreatedAt:       now, Revision: 1,
	}
	minor, err := s.closureClaimAmount(ctx, tx, &claim, request, jobRun)
	if err != nil || minor == 0 {
		return nil, 0, err
	}
	if err := s.assignClosurePayoutAccount(ctx, tx, &claim); err != nil || claim.PayoutAccountReference == "" {
		return nil, 0, err
	}
	return &claim, minor, nil
}

func (s refundClaims) closureFacts(ctx context.Context, request closureRefundRequest) (RegistrationFacts, error) {
	facts, err := s.registry.Registration(ctx, request.Registration)
	if err != nil {
		return RegistrationFacts{}, err
	}
	if strings.TrimSpace(facts.TaxpayerReference) == "" {
		return RegistrationFacts{}, domain.ErrUnavailable
	}
	if facts.TaxType != "" && facts.TaxType != request.TaxType {
		return RegistrationFacts{}, fmt.Errorf("%w: closure refund tax type differs from registration",
			domain.ErrMalformedPayload)
	}
	return facts, nil
}

func (s refundClaims) closureClaimAmount(ctx context.Context, tx pgx.Tx, claim *RefundClaim,
	request closureRefundRequest, jobRun string,
) (int64, error) {
	credit, err := s.closureCredit(ctx, tx, claim)
	if errors.Is(err, domain.ErrNotFound) {
		return 0, s.alertClosureZeroCredit(ctx, tx, request, claim.TaxpayerReference, jobRun)
	}
	if err != nil {
		return 0, err
	}
	limits, err := claim.limits(s.pack, credit)
	if err != nil {
		return 0, err
	}
	minor := min(limits.reservable, limits.net)
	if minor <= 0 {
		return 0, s.alertClosureZeroCredit(ctx, tx, request, claim.TaxpayerReference, jobRun)
	}
	amount, err := domain.NewMoney(s.pack.Currency, s.pack.FractionalDigits, minor)
	if err != nil {
		return 0, domain.ErrUnavailable
	}
	claim.Amount = amount.String()
	return minor, claim.submitOrWait(credit, minor, limits.free)
}

func (s refundClaims) assignClosurePayoutAccount(ctx context.Context, tx pgx.Tx, claim *RefundClaim) error {
	if err := selectClosurePayoutAccount(ctx, tx, claim); err != nil {
		return err
	}
	if claim.PayoutAccountReference != "" {
		return nil
	}
	return requestPayoutAccount(ctx, tx, *claim)
}

type closureBalance struct {
	balance RefundableBalance
	account RefundableAccount
}

func (s refundClaims) closureBalance(ctx context.Context, taxpayer string, request closureRefundRequest,
	now time.Time,
) (closureBalance, bool, error) {
	balance, err := s.ledger.RefundableBalance(ctx, taxpayer, now)
	if errors.Is(err, domain.ErrNotFound) {
		return closureBalance{}, true, nil
	}
	if err != nil {
		return closureBalance{}, false, refundLedgerError(err)
	}
	if balance.Taxpayer != taxpayer || balance.Currency != s.pack.Currency || !balance.Cutoff.Equal(now) {
		return closureBalance{}, false, domain.ErrUnavailable
	}
	for _, account := range balance.Accounts {
		if account.RegistrationReference == request.Registration && account.TaxType == request.TaxType {
			return closureBalance{balance: balance, account: account}, false, nil
		}
	}
	return closureBalance{}, true, nil
}

func (s refundClaims) closureCredit(ctx context.Context, tx pgx.Tx, claim *RefundClaim) (ReservableCredit, error) {
	credit, err := s.ledger.ReservableCredit(ctx, claim.AccountReference)
	if err != nil {
		return ReservableCredit{}, refundLedgerError(err)
	}
	if credit.AccountReference != claim.AccountReference || credit.Currency != claim.Currency {
		return ReservableCredit{}, domain.ErrUnavailable
	}
	if err := s.applyPendingHolds(ctx, tx, &credit); err != nil {
		return ReservableCredit{}, err
	}
	return credit, nil
}

func selectClosurePayoutAccount(ctx context.Context, tx pgx.Tx, claim *RefundClaim) error {
	err := tx.QueryRow(ctx, eligiblePayoutAccounts+`
		ORDER BY a.created_at DESC, a.reference LIMIT 1 FOR UPDATE OF a`,
		claim.TaxpayerReference, PayoutAccountStateVerified, PayoutAccountStateCoolingOff).
		Scan(&claim.PayoutAccountReference)
	if errors.Is(err, pgx.ErrNoRows) {
		claim.PayoutAccountReference = ""
		return nil
	}
	return err
}

func closureRefundClaimExists(ctx context.Context, tx pgx.Tx, request closureRefundRequest) (bool, error) {
	var exists bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM payments.refund_claim
		WHERE intake=$1 AND case_reference=$2 AND tax_type=$3)`,
		RefundIntakeDeregistration, request.CaseReference, request.TaxType).Scan(&exists)
	return exists, err
}

func (s refundClaims) alertClosureZeroCredit(ctx context.Context, tx pgx.Tx,
	request closureRefundRequest, taxpayer, jobRun string,
) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM core.history_record
		WHERE target_kind=$1 AND target=$2 AND action=$3)`,
		closureRefundAlertKind, request.RefundReference, closureRefundAlertAction).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	alert := map[string]any{
		closureRefundCaseKey: request.CaseReference, closureRefundReferenceKey: request.RefundReference,
		"registration_reference": request.Registration, CircuitBreakerScopeTaxType: request.TaxType,
	}
	correlation := closureRefundAlertCorrelation + request.CaseReference
	if jobRun != "" {
		correlation = closureRefundReadbackPrefix + jobRun
	}
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: request.RefundReference, TargetKind: closureRefundAlertKind, Action: closureRefundAlertAction,
			Actor: domain.PrincipalID(Source), Channel: audit.ChannelService,
			Outcome: audit.OutcomeSuccess, Reason: closureRefundAlertReason, Purpose: closureRefundAlertKind,
			BasisReference: s.pack.Edition, RegistrationReference: request.Registration,
			TaxpayerReference: taxpayer, TaxType: request.TaxType,
			ChangedFields: []string{closureRefundReferenceKey}, CorrelationReference: correlation,
			Metadata: alert,
		},
		After: alert, JobRun: jobRun,
	})
}

func confirmClosureRefund(ctx context.Context, confirmer RefundSettlementConfirmer, claim RefundClaim) error {
	if claim.Intake != RefundIntakeDeregistration {
		return nil
	}
	if claim.State != RefundClaimStatePaid && claim.State != RefundClaimStateSettledBySetOff {
		return nil
	}
	if claim.CaseReference == "" || claim.RegistrationReference == "" || claim.RefundReference == "" {
		return domain.ErrUnavailable
	}
	if confirmer == nil {
		return domain.ErrUnavailable
	}
	return confirmer.ConfirmRefundSettlement(ctx, ClosureRefundSettlement{
		CaseReference: claim.CaseReference, RegistrationReference: claim.RegistrationReference,
		RefundReference: claim.RefundReference,
	})
}
