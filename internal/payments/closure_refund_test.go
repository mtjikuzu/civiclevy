package payments

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	closureTestCase     = "CASE-1"
	closureTestReg      = "REG-1"
	closureTestRef      = "CASE-1-refund-vat"
	closureTestTaxType  = "vat"
	closureTestZero     = "0.00"
	closureTestTaxpayer = payoutTestTaxpayer
	closureTestAccount  = refundTestAccount
	closureTestPayoutID = "PAYOUT-REG-1"
)

type closureTestRegistry struct {
	*payoutTestRegistry
	registration    RegistrationFacts
	registrationErr error
	requests        []ClosureRefundRequest
	requestsErr     error
}

func (r *closureTestRegistry) Registration(context.Context, string) (RegistrationFacts, error) {
	if r.registrationErr != nil {
		return RegistrationFacts{}, r.registrationErr
	}
	return r.registration, nil
}

func (r *closureTestRegistry) OpenClosureRefundRequests(context.Context) ([]ClosureRefundRequest, error) {
	if r.requestsErr != nil {
		return nil, r.requestsErr
	}
	return r.requests, nil
}

type recordingConfirmer struct {
	mu          sync.Mutex
	settlements []ClosureRefundSettlement
	err         error
}

func (r *recordingConfirmer) ConfirmRefundSettlement(_ context.Context,
	settlement ClosureRefundSettlement,
) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	r.settlements = append(r.settlements, settlement)
	return nil
}

func (r *recordingConfirmer) snapshot() []ClosureRefundSettlement {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]ClosureRefundSettlement(nil), r.settlements...)
}

type closureFixture struct {
	store    *Store
	pack     *countrypack.Pack
	clock    clock.Clock
	registry *closureTestRegistry
	ledger   *refundTestLedger
	payout   PayoutAccount
}

func newClosureFixture(t *testing.T, withPayout bool) *closureFixture {
	t.Helper()
	st, pack, c := payoutTestRuntime(t)
	registry := &closureTestRegistry{
		payoutTestRegistry: payoutRegistry(),
		registration: RegistrationFacts{
			RegistrationReference: closureTestReg, TaxpayerReference: payoutTestTaxpayer, TaxType: closureTestTaxType,
		},
	}
	var payout PayoutAccount
	if withPayout {
		svc := NewPayoutAccountService(PayoutAccountDeps{
			Store: st, Pack: pack, Clock: c, Registry: registry,
			StepUp: payoutTestStepUp{valid: payoutTestCode},
		})
		payout = createPayoutTestAccount(t, svc)
		verifyRefundDestination(t, svc, payout.Reference)
	}
	ledger := refundLedger(pack.Currency)
	ledger.balance.Accounts = []RefundableAccount{{
		AccountReference: refundTestAccount, RegistrationReference: closureTestReg, TaxType: closureTestTaxType,
	}}
	return &closureFixture{store: st, pack: pack, clock: c, registry: registry,
		ledger: ledger, payout: payout}
}

func (f *closureFixture) consumer() *ClosureRefundConsumer {
	return &ClosureRefundConsumer{
		Store: f.store, Pack: f.pack, Clock: f.clock,
		Ledger: f.ledger, Registry: f.registry,
	}
}

func (f *closureFixture) readback() ClosureRefundReadback {
	return ClosureRefundReadback{
		Store: f.store, Pack: f.pack, Clock: f.clock,
		Ledger: f.ledger, Registry: f.registry,
	}
}

func closureRequest() closureRefundRequest {
	return closureRefundRequest{
		CaseReference: closureTestCase, Registration: closureTestReg,
		RefundReference: closureTestRef, TaxType: closureTestTaxType,
	}
}

func closureTask(request closureRefundRequest) ClosureRefundTask {
	return ClosureRefundTask(request)
}

func (f *closureFixture) claimCount(t *testing.T) int {
	t.Helper()
	var count int
	if err := f.store.QueryRow(t.Context(),
		`SELECT count(*) FROM payments.refund_claim`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// Given a deregistration with a credit balance, when the registry sends its
// task, then one claim exists with the case reference, the registry's refund
// reference and the registration.
func TestClosureRefundTaskOpensOneClaimWithRegistryReferences(t *testing.T) {
	t.Parallel()
	f := newClosureFixture(t, true)
	if err := f.consumer().Consume(t.Context(), closureTask(closureRequest())); err != nil {
		t.Fatal(err)
	}
	type claimRow struct {
		intake, caseRef, refundRef, regRef, taxpayer, account, payout, state string
		amount                                                               int64
	}
	var got claimRow
	err := f.store.QueryRow(t.Context(), `SELECT intake,case_reference,refund_reference,
		registration_reference,taxpayer,account_reference,payout_account_reference,amount_minor,state
		FROM payments.refund_claim`).Scan(&got.intake, &got.caseRef, &got.refundRef,
		&got.regRef, &got.taxpayer, &got.account, &got.payout, &got.amount, &got.state)
	if err != nil {
		t.Fatal(err)
	}
	want := claimRow{RefundIntakeDeregistration, closureTestCase, closureTestRef,
		closureTestReg, payoutTestTaxpayer, refundTestAccount, f.payout.Reference,
		refundSubmitted, 110_00}
	if got != want {
		t.Fatalf("closure claim = %+v, want %+v", got, want)
	}
	var requests int
	if err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM payments.instruction
		WHERE source=$1 AND message=$2`, Source, reservationRequested).Scan(&requests); err != nil ||
		requests != 1 {
		t.Fatalf("reservation requests = %d, %v", requests, err)
	}
}

func (f *closureFixture) claims() refundClaims {
	return refundClaims{db: f.store, pack: f.pack, clock: f.clock,
		registry: f.registry, ledger: f.ledger, writer: audit.NewWriter(f.clock)}
}

func TestClosureRefundDuplicateTaskOpensNoSecondClaim(t *testing.T) {
	t.Parallel()
	f := newClosureFixture(t, true)
	for range 2 {
		if err := f.consumer().Consume(t.Context(), closureTask(closureRequest())); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.consumer().Consume(t.Context(), closureTask(closureRequest())); err != nil {
		t.Fatal(err)
	}
	if got := f.claimCount(t); got != 1 {
		t.Fatalf("claims after duplicate delivery = %d, want 1", got)
	}
}

func TestClosureRefundZeroCreditRaisesOneAlertAndOpensNoClaim(t *testing.T) {
	t.Parallel()
	f := newClosureFixture(t, true)
	f.ledger.credit = ReservableCredit{
		AccountReference: refundTestAccount, Currency: f.pack.Currency,
		Reservable: closureTestZero, Free: closureTestZero, Held: closureTestZero,
	}
	f.ledger.balance.RefundableNetCredit = closureTestZero
	for range 2 {
		if err := f.consumer().Consume(t.Context(), closureTask(closureRequest())); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.claimCount(t); got != 0 {
		t.Fatalf("claims for zero credit = %d, want 0", got)
	}
	var alerts int
	var target string
	err := f.store.QueryRow(t.Context(), `SELECT count(*), COALESCE(min(target),'')
		FROM core.history_record WHERE target_kind=$1 AND action=$2`,
		closureRefundAlertKind, closureRefundAlertAction).Scan(&alerts, &target)
	if err != nil || alerts != 1 || target != closureTestRef {
		t.Fatalf("zero credit alerts = %d target=%q err=%v", alerts, target, err)
	}
	entry := readHistoryEntry(t, f.store, closureTestRef)
	if entry.Metadata[closureRefundCaseKey] != closureTestCase ||
		entry.Metadata[closureRefundReferenceKey] != closureTestRef {
		t.Fatalf("zero credit alert metadata = %+v", entry.Metadata)
	}
}

func TestClosureRefundMissingPayoutAccountAsksOnce(t *testing.T) {
	t.Parallel()
	f := newClosureFixture(t, false)
	for range 2 {
		if err := f.consumer().Consume(t.Context(), closureTask(closureRequest())); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.claimCount(t); got != 0 {
		t.Fatalf("claims without payout account = %d, want 0", got)
	}
	var notices int
	err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM payments.outbox
		WHERE event_id=$1`, PayoutAccountRequiredAction+":"+refundTestAccount).Scan(&notices)
	if err != nil || notices != 1 {
		t.Fatalf("payout account notices = %d, %v", notices, err)
	}
}

func TestClosureRefundConsumerRejectsInvalidTasksAndDependencies(t *testing.T) {
	t.Parallel()
	if err := (&ClosureRefundConsumer{}).Consume(t.Context(), ClosureRefundTask{}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("consumer without dependencies = %v", err)
	}
	f := newClosureFixture(t, true)
	task := ClosureRefundTask{CaseReference: closureTestCase, Registration: closureTestReg,
		RefundReference: closureTestRef, TaxType: closureTestTaxType}
	task.RefundReference = ""
	if err := f.consumer().Consume(t.Context(), task); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("missing refund reference = %v", err)
	}
}

func TestClosureRefundReadbackOpensClaimOnceAndBlocksLaterTask(t *testing.T) {
	t.Parallel()
	f := newClosureFixture(t, true)
	f.registry.requests = []ClosureRefundRequest{{
		CaseReference: closureTestCase, Registration: closureTestReg,
		RefundReference: closureTestRef, TaxType: closureTestTaxType, Amount: "110.00",
	}}
	job := f.readback()
	if job.Name() != JobClosureRefundReadback {
		t.Fatalf("readback job name = %q", job.Name())
	}
	if err := job.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := job.RunDaily(t.Context(), "daily"); err != nil {
		t.Fatal(err)
	}
	if got := f.claimCount(t); got != 1 {
		t.Fatalf("claims after readback = %d, want 1", got)
	}
	var runs int
	if err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM payments.job_run
		WHERE kind=$1 AND state=$2`, JobClosureRefundReadback, jobStateFinished).Scan(&runs); err != nil ||
		runs != 1 {
		t.Fatalf("finished readback runs = %d, %v", runs, err)
	}
	if err := f.consumer().Consume(t.Context(), closureTask(closureRequest())); err != nil {
		t.Fatal(err)
	}
	if got := f.claimCount(t); got != 1 {
		t.Fatalf("claims after late task = %d, want 1", got)
	}
}

func TestClosureRefundReadbackResumesAfterFailureAndChecksDependencies(t *testing.T) {
	t.Parallel()
	if err := (ClosureRefundReadback{}).Run(t.Context()); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("readback without dependencies = %v", err)
	}
	f := newClosureFixture(t, true)
	f.registry.requestsErr = errors.New("registry unavailable")
	job := f.readback()
	if err := job.Run(t.Context()); err == nil {
		t.Fatal("readback accepted registry failure")
	}
	f.registry.requestsErr = nil
	f.registry.requests = []ClosureRefundRequest{{
		CaseReference: closureTestCase, Registration: closureTestReg,
		RefundReference: closureTestRef, TaxType: closureTestTaxType,
	}}
	if err := job.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := f.claimCount(t); got != 1 {
		t.Fatalf("claims after resumed readback = %d, want 1", got)
	}
	var runs int
	if err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM payments.job_run
		WHERE kind=$1`, JobClosureRefundReadback).Scan(&runs); err != nil || runs != 1 {
		t.Fatalf("readback runs after resume = %d, %v", runs, err)
	}
}

func TestClosureRefundReadbackAdvancesPastOpenedRequest(t *testing.T) {
	t.Parallel()
	f := newClosureFixture(t, true)
	f.registry.requests = []ClosureRefundRequest{
		{CaseReference: closureTestCase, Registration: closureTestReg,
			RefundReference: closureTestRef, TaxType: closureTestTaxType},
		{CaseReference: "CASE-2", Registration: closureTestReg,
			RefundReference: "CASE-2-refund-vat", TaxType: closureTestTaxType},
	}
	job := f.readback()
	if err := job.Run(t.Context()); err == nil {
		t.Fatal("invalid second request accepted")
	}
	if got := f.claimCount(t); got != 1 {
		t.Fatalf("claims after first readback request = %d, want 1", got)
	}
	f.registry.requests = f.registry.requests[:1]
	if err := job.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	var runs, finished int
	if err := f.store.QueryRow(t.Context(), `SELECT count(*),
		count(*) FILTER (WHERE state=$2) FROM payments.job_run WHERE kind=$1`,
		JobClosureRefundReadback, jobStateFinished).Scan(&runs, &finished); err != nil {
		t.Fatal(err)
	}
	if runs != 1 || finished != 1 {
		t.Fatalf("readback runs = %d finished = %d, want 1/1", runs, finished)
	}
}

func TestClosureRefundReadbackZeroCreditAlertAndValidation(t *testing.T) {
	t.Parallel()
	f := newClosureFixture(t, true)
	f.ledger.credit.Reservable, f.ledger.credit.Free = closureTestZero, closureTestZero
	f.registry.requests = []ClosureRefundRequest{{
		CaseReference: closureTestCase, Registration: closureTestReg,
		RefundReference: closureTestRef, TaxType: closureTestTaxType,
	}}
	if err := f.readback().Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := f.claimCount(t); got != 0 {
		t.Fatalf("zero credit readback claims = %d, want 0", got)
	}
	var alerts int
	if err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM core.history_record
		WHERE target_kind=$1 AND action=$2`, closureRefundAlertKind,
		closureRefundAlertAction).Scan(&alerts); err != nil || alerts != 1 {
		t.Fatalf("readback zero alerts = %d, %v", alerts, err)
	}
	if err := closureRequestWithMissingFields().validate(); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("missing request fields = %v", err)
	}
}

func closureRequestWithMissingFields() closureRefundRequest {
	return closureRefundRequest{CaseReference: "", Registration: closureTestReg, RefundReference: "REF", TaxType: closureTestTaxType}
}

func TestClosureRefundBalanceReportsZeroAndErrors(t *testing.T) {
	t.Parallel()
	f := newClosureFixture(t, true)
	now := f.clock.Now().UTC().Truncate(time.Microsecond)
	request := closureRequest()
	for _, tc := range []struct {
		name   string
		change func(*refundTestLedger)
		zero   bool
		want   error
	}{
		{"missing account", func(l *refundTestLedger) { l.balance.Accounts = nil }, true, nil},
		{"missing taxpayer", func(l *refundTestLedger) { l.balanceErr = domain.ErrNotFound }, true, nil},
		{"ledger unavailable", func(l *refundTestLedger) { l.balanceErr = errors.New("down") }, false, domain.ErrUnavailable},
		{"wrong taxpayer", func(l *refundTestLedger) { l.balance.Taxpayer = "other" }, false, domain.ErrUnavailable},
		{"wrong currency", func(l *refundTestLedger) { l.balance.Currency = "other" }, false, domain.ErrUnavailable},
		{"stale cutoff", func(l *refundTestLedger) { l.omitCutoff = true }, false, domain.ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := refundLedger(f.pack.Currency)
			l.balance.Accounts = []RefundableAccount{{
				AccountReference: refundTestAccount, RegistrationReference: closureTestReg, TaxType: closureTestTaxType,
			}}
			tc.change(l)
			s := refundClaims{pack: f.pack, clock: f.clock, ledger: l, registry: f.registry,
				writer: audit.NewWriter(f.clock)}
			got, zero, err := s.closureBalance(t.Context(), payoutTestTaxpayer, request, now)
			if !errors.Is(err, tc.want) || zero != tc.zero {
				t.Fatalf("closureBalance = %+v zero=%t err=%v want zero=%t err=%v",
					got, zero, err, tc.zero, tc.want)
			}
		})
	}
	registry := &closureTestRegistry{payoutTestRegistry: payoutRegistry(),
		registrationErr: errors.New("down")}
	s := refundClaims{pack: f.pack, clock: f.clock, ledger: refundLedger(f.pack.Currency),
		registry: registry, writer: audit.NewWriter(f.clock)}
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return s.openClosure(ctx, tx, request, "")
	})
	if err == nil {
		t.Fatal("registration failure accepted")
	}
}

func TestClosureRefundCreditFailureAndOpenErrors(t *testing.T) {
	t.Parallel()
	f := newClosureFixture(t, true)
	open := func(request closureRefundRequest) error {
		return f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			return f.claims().openClosure(ctx, tx, request, "")
		})
	}
	if err := open(closureRequestWithMissingFields()); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("invalid open request = %v", err)
	}
	f.ledger.creditErr = errors.New("credit unavailable")
	if err := open(closureRequest()); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("credit failure = %v", err)
	}
	f.ledger.creditErr = nil
	f.registry.registration.TaxType = "paye"
	if err := open(closureRequest()); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("tax type mismatch = %v", err)
	}
	f.registry.registration.TaxType = closureTestTaxType
	f.registry.registration.TaxpayerReference = ""
	if err := open(closureRequest()); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("missing taxpayer = %v", err)
	}
	f.registry.registration.TaxpayerReference = payoutTestTaxpayer
	f.ledger.credit.AccountReference = "other"
	if err := open(closureRequest()); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("wrong credit account = %v", err)
	}
	f.ledger.credit.AccountReference = refundTestAccount
	f.ledger.credit.Held = "1.00"
	if err := open(closureRequest()); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("inconsistent credit lots = %v", err)
	}
}

func TestClosureRefundPaidClaimConfirmsSettlement(t *testing.T) {
	t.Parallel()
	f := newClosureFixture(t, true)
	if err := f.consumer().Consume(t.Context(), closureTask(closureRequest())); err != nil {
		t.Fatal(err)
	}
	var claimRef string
	if err := f.store.QueryRow(t.Context(), `SELECT reference FROM payments.refund_claim`).
		Scan(&claimRef); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Exec(t.Context(), `UPDATE payments.refund_claim
		SET state=$2, net_residual_minor=amount_minor, voucher_number='V-1' WHERE reference=$1`,
		claimRef, RefundClaimStateQueued); err != nil {
		t.Fatal(err)
	}
	confirmer := &recordingConfirmer{}
	consumer := NewRefundSettlementConsumer(f.store, f.clock, confirmer)
	settled := closureSettledEvent(claimRef)
	if err := consumer.Consume(t.Context(), settled); err != nil {
		t.Fatal(err)
	}
	if got := claimState(t, f.store, claimRef); got != RefundClaimStatePaid {
		t.Fatalf("claim state = %q, want paid", got)
	}
	want := ClosureRefundSettlement{
		CaseReference: closureTestCase, RegistrationReference: closureTestReg,
		RefundReference: closureTestRef,
	}
	got := confirmer.snapshot()
	if len(got) != 1 || got[0] != want {
		t.Fatalf("confirmations = %+v, want %+v", got, want)
	}
	registryDown := errors.New("registry down")
	confirmer.err = registryDown
	if err := consumer.Consume(t.Context(), settled); !errors.Is(err, registryDown) {
		t.Fatalf("confirmation failure = %v", err)
	}
	confirmer.err = nil
	if err := consumer.Consume(t.Context(), settled); err != nil {
		t.Fatal(err)
	}
}

func TestClosureRefundSettledBySetOffConfirmsSettlement(t *testing.T) {
	t.Parallel()
	f := newClosureFixture(t, true)
	if err := f.consumer().Consume(t.Context(), closureTask(closureRequest())); err != nil {
		t.Fatal(err)
	}
	var claimRef string
	if err := f.store.QueryRow(t.Context(), `SELECT reference FROM payments.refund_claim`).
		Scan(&claimRef); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Exec(t.Context(), `UPDATE payments.refund_claim
		SET state=$2 WHERE reference=$1`, claimRef, refundApproved); err != nil {
		t.Fatal(err)
	}
	confirmer := &recordingConfirmer{}
	claims := f.claims()
	claims.confirmer = confirmer
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		before, err := lockRefundClaim(ctx, tx, claimRef)
		if err != nil {
			return err
		}
		after := before
		after.State = RefundClaimStateSettledBySetOff
		after.Revision++
		after.VoucherNumber = "V-1"
		zero := int64(0)
		after.residualMinor = &zero
		return claims.saveClaimTransition(ctx, tx, before, after, audit.HistoryRecord{
			Actor: accountingActor, Channel: audit.ChannelService,
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := claimState(t, f.store, claimRef); got != RefundClaimStateSettledBySetOff {
		t.Fatalf("claim state = %q, want settled_by_set_off", got)
	}
	confirmations := confirmer.snapshot()
	if len(confirmations) != 1 || confirmations[0].RefundReference != closureTestRef {
		t.Fatalf("set-off confirmations = %+v", confirmations)
	}
}

func TestConfirmClosureRefundOnlyConfirmsSettledClosureClaims(t *testing.T) {
	t.Parallel()
	base := RefundClaim{
		Intake: RefundIntakeDeregistration, State: RefundClaimStatePaid,
		CaseReference: closureTestCase, RegistrationReference: closureTestReg, RefundReference: "REF-1",
	}
	for _, tc := range []struct {
		name   string
		change func(*RefundClaim)
		calls  int
		want   error
	}{
		{"paid", func(*RefundClaim) {}, 1, nil},
		{"settled by set off", func(c *RefundClaim) { c.State = RefundClaimStateSettledBySetOff }, 1, nil},
		{"other state", func(c *RefundClaim) { c.State = RefundClaimStateQueued }, 0, nil},
		{"other intake", func(c *RefundClaim) { c.Intake = RefundIntakeClaim }, 0, nil},
		{"missing references", func(c *RefundClaim) { c.CaseReference = "" }, 0, domain.ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := &recordingConfirmer{}
			claim := base
			tc.change(&claim)
			err := confirmClosureRefund(t.Context(), c, claim)
			if !errors.Is(err, tc.want) || len(c.snapshot()) != tc.calls {
				t.Fatalf("confirmClosureRefund calls=%d err=%v want calls=%d err=%v",
					len(c.snapshot()), err, tc.calls, tc.want)
			}
		})
	}
	if err := confirmClosureRefund(t.Context(), nil, base); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil confirmer = %v", err)
	}
	handlers := RefundAnswerHandlersWithEnrichment(nil, clock.NewFixedClock(time.Date(
		2026, 12, 15, 12, 0, 0, 0, time.UTC)), nil, nil, nil, nil, &recordingConfirmer{})
	if handlers[instructionRefundApproved] == nil {
		t.Fatal("refund answer handlers unavailable")
	}
}

func closureSettledEvent(claimRef string) delivery.Event {
	data := []byte(`{"schema_id":"RefundSettled","schema_version":1,"refund_reference":"` +
		claimRef + `","journal_reference":"JRN-1"}`)
	return delivery.Event{
		Source: accountingcontract.Source, Type: accountingcontract.EventType(RefundSettledAction),
		Action: RefundSettledAction, Subject: claimRef, ID: "event-settled-" + claimRef, Data: data,
	}
}

func claimState(t *testing.T, st *Store, ref string) string {
	t.Helper()
	var state string
	if err := st.QueryRow(t.Context(), `SELECT state FROM payments.refund_claim WHERE reference=$1`,
		ref).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}
