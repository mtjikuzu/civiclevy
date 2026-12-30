package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	expiryStandingLiability = "LIAB-STANDING"
	expiryPartPaidReference = "ORDER-PART-PAID"
	expiryPlanReference     = "ORDER-PLAN-JOB"
	expiryAdvanceReference  = "ORDER-ADVANCE-JOB"
	expiryAccountReference  = "ORDER-ACCOUNT-JOB"
	expiryFreshReference    = "ORDER-FRESH-JOB"
	expiryAccountID         = "ACC-EXPIRY-ACCOUNT"
	expiryPastDay           = "2026-12-20"
	expiryJobFirstRun       = "order-expiry-1"
	expiryJobSecondRun      = "order-expiry-2"
)

type expiryFixture struct {
	store    *Store
	pack     *countrypack.Pack
	composed PaymentOrder
}

func newExpiryFixture(t *testing.T) expiryFixture {
	t.Helper()
	st := openHistoryStore(t)
	receiver, pack, c := orderReceiver(t, st)
	orderSeedFact(t, receiver, orderSeedFactInput{
		Ref: liabilityTestRef, Account: liabilityTestAccount, Registration: liabilityTestReg,
		TaxType: orderTestVAT, Due: "2026-04-24", Settlement: "open", Amount: "700.00",
	})
	orderSeedFact(t, receiver, orderSeedFactInput{
		Ref: expiryStandingLiability, Account: liabilityTestAccount, Registration: liabilityTestReg,
		TaxType: orderTestVAT, Due: "2026-04-24", Settlement: "open", Amount: "50.00",
	})
	handler := NewPaymentOrderHandler(st, pack, c, orderTestRegistry(paymentOrderTestActor, nil))
	rec := orderPostRequest(t, handler,
		`{"kind":"composed","lines":[{"liability_reference":"LIAB-1","amount":"100.00"}]}`,
		staffOrderActor(), "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("composed expiry order = %d %s", rec.Code, rec.Body)
	}
	var composed PaymentOrder
	if err := json.Unmarshal(rec.Body.Bytes(), &composed); err != nil {
		t.Fatalf("decode composed expiry order %s: %v", rec.Body, err)
	}
	if composed.ValidFrom != orderTestDay || composed.ValidUntil != "2026-12-29" {
		t.Fatalf("composed validity = %q / %q", composed.ValidFrom, composed.ValidUntil)
	}
	created := c.Now().UTC()
	seedExpiryOrder(t, st, storedPaymentOrder{
		Reference: expiryPartPaidReference, Kind: PaymentOrderKindComposed,
		State: PaymentOrderStatePartPaid, AccountReference: liabilityTestAccount,
		RegistrationReference: liabilityTestReg, TaxType: orderTestVAT, Currency: pack.Currency,
		AmountMinor: 1000, DueDate: orderTestDay,
		ValidFrom: orderTestDay, ValidUntil: expiryPastDay, CreatedAt: created, UpdatedAt: created,
	})
	seedExpiryOrder(t, st, storedPaymentOrder{
		Reference: expiryPlanReference, Kind: PaymentOrderKindPlan,
		State: PaymentOrderStateIssued, AccountReference: "ACC-PLAN-JOB",
		RegistrationReference: liabilityTestReg, TaxType: orderTestVAT, Currency: pack.Currency,
		AmountMinor: 0, DueDate: orderTestDay, PlanReference: "PLAN-JOB",
		ValidFrom: orderTestDay, ValidUntil: expiryPastDay, CreatedAt: created, UpdatedAt: created,
	})
	seedExpiryOrder(t, st, storedPaymentOrder{
		Reference: expiryAdvanceReference, Kind: PaymentOrderKindAdvance,
		State: PaymentOrderStateIssued, AccountReference: "ACC-ADV-JOB",
		RegistrationReference: liabilityTestReg, TaxType: orderTestVAT, Currency: pack.Currency,
		AmountMinor: 0, DueDate: "2026-03-31", PeriodStart: "2026-01-01", PeriodEnd: "2026-03-31",
		ValidFrom: orderTestDay, ValidUntil: expiryPastDay, CreatedAt: created, UpdatedAt: created,
	})
	seedExpiryOrder(t, st, storedPaymentOrder{
		Reference: expiryAccountReference, Kind: PaymentOrderKindAccount,
		State: PaymentOrderStateIssued, AccountReference: expiryAccountID,
		RegistrationReference: liabilityTestReg, TaxType: orderTestVAT, Currency: pack.Currency,
		AmountMinor: 0, DueDate: orderTestDay, ValidFrom: orderTestDay,
		CreatedAt: created, UpdatedAt: created,
	})
	seedExpiryOrder(t, st, storedPaymentOrder{
		Reference: expiryFreshReference, Kind: PaymentOrderKindComposed,
		State: PaymentOrderStateIssued, AccountReference: liabilityTestAccount,
		RegistrationReference: liabilityTestReg, TaxType: orderTestVAT, Currency: pack.Currency,
		AmountMinor: 1000, DueDate: orderTestDay,
		ValidFrom: orderTestDay, ValidUntil: "2027-01-01", CreatedAt: created, UpdatedAt: created,
	})
	return expiryFixture{store: st, pack: pack, composed: composed}
}

func seedExpiryOrder(t *testing.T, st *Store, row storedPaymentOrder) {
	t.Helper()
	_, err := st.Exec(t.Context(), `INSERT INTO payments.payment_order
		(reference, kind, state, account_reference, registration_reference, tax_type,
		 currency, amount_minor, open_by_component, due_date, plan_reference,
		 period_start, period_end, valid_from, valid_until, created_at, updated_at)
		VALUES ($1, $2, $3, NULLIF($4, ''), NULLIF($5, ''), NULLIF($6, ''), $7, $8,
		 '{}'::jsonb, $9::date, NULLIF($10, ''), NULLIF($11, '')::date, NULLIF($12, '')::date,
		 NULLIF($13, '')::date, NULLIF($14, '')::date, $15, $16)`,
		row.Reference, row.Kind, row.State, row.AccountReference, row.RegistrationReference,
		row.TaxType, row.Currency, row.AmountMinor, row.DueDate, row.PlanReference,
		row.PeriodStart, row.PeriodEnd, row.ValidFrom, row.ValidUntil, row.CreatedAt, row.UpdatedAt)
	if err != nil {
		t.Fatalf("seed expiry order %s: %v", row.Reference, err)
	}
}

func expiryOrderRow(t *testing.T, st *Store, reference string) (string, int, time.Time) {
	t.Helper()
	var state string
	var revision int
	var updated time.Time
	err := st.QueryRow(t.Context(), `SELECT state, revision, updated_at
		FROM payments.payment_order WHERE reference = $1`, reference).
		Scan(&state, &revision, &updated)
	if err != nil {
		t.Fatalf("read expiry order %s: %v", reference, err)
	}
	return state, revision, updated
}

func assertExpiredHistory(t *testing.T, st *Store, reference, previous string) {
	t.Helper()
	var rows int
	var action, previousState, nextState string
	var targetRevision int
	err := st.QueryRow(t.Context(), `SELECT count(*), coalesce(max(action), ''),
		coalesce(max(previous_state), ''), coalesce(max(next_state), ''),
		coalesce(max(target_revision), 0)
		FROM history_record WHERE target = $1 AND action = $2`,
		reference, PaymentOrderExpiredAction).
		Scan(&rows, &action, &previousState, &nextState, &targetRevision)
	if err != nil || rows != 1 || action != PaymentOrderExpiredAction ||
		previousState != previous || nextState != PaymentOrderStateExpired || targetRevision != 2 {
		t.Fatalf("expired history for %s = %d/%s/%s/%s/%d err=%v",
			reference, rows, action, previousState, nextState, targetRevision, err)
	}
}

func TestOrderExpiryExpiresDatedOrdersOnce(t *testing.T) {
	t.Parallel()
	f := newExpiryFixture(t)
	standing := orderByLiability(t, f.store, expiryStandingLiability)
	jobClock := clock.NewFixedClock(time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC))
	job := OrderExpiry{Store: f.store, Pack: f.pack, Clock: jobClock}
	if err := job.RunDaily(t.Context(), expiryJobFirstRun); err != nil {
		t.Fatalf("first expiry run = %v", err)
	}
	assertOrderExpired(t, f.store, f.composed.Reference, PaymentOrderStateIssued, jobClock)
	assertOrderExpired(t, f.store, expiryPartPaidReference, PaymentOrderStatePartPaid, jobClock)
	assertOrderExpired(t, f.store, expiryPlanReference, PaymentOrderStateIssued, jobClock)
	assertOrderExpired(t, f.store, expiryAdvanceReference, PaymentOrderStateIssued, jobClock)
	assertOrderUntouched(t, f.store, standing.Reference)
	assertOrderUntouched(t, f.store, expiryAccountReference)
	assertOrderUntouched(t, f.store, expiryFreshReference)
	if err := job.RunDaily(t.Context(), expiryJobSecondRun); err != nil {
		t.Fatalf("second expiry run = %v", err)
	}
	assertOrderExpired(t, f.store, f.composed.Reference, PaymentOrderStateIssued, jobClock)
	assertOrderExpired(t, f.store, expiryPartPaidReference, PaymentOrderStatePartPaid, jobClock)
	var expiredRows int
	if err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'payment_order' AND action = $1`, PaymentOrderExpiredAction).
		Scan(&expiredRows); err != nil || expiredRows != 4 {
		t.Fatalf("expiry history rows after two runs = %d, err = %v", expiredRows, err)
	}
}

func assertOrderExpired(t *testing.T, st *Store, reference, previous string, at clock.Clock) {
	t.Helper()
	state, revision, updated := expiryOrderRow(t, st, reference)
	if state != PaymentOrderStateExpired || revision != 2 || !updated.Equal(at.Now().UTC()) {
		t.Fatalf("expired order %s = %s rev %d updated %s", reference, state, revision, updated)
	}
	assertExpiredHistory(t, st, reference, previous)
}

func assertOrderUntouched(t *testing.T, st *Store, reference string) {
	t.Helper()
	state, revision, _ := expiryOrderRow(t, st, reference)
	if state != PaymentOrderStateIssued || revision != 1 {
		t.Fatalf("untouched order %s = %s rev %d", reference, state, revision)
	}
}

func TestOrderExpiryGuards(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(at)
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	st := openHistoryStore(t)
	for _, job := range []OrderExpiry{{}, {Store: st}, {Pack: pack}, {Store: st, Pack: pack}} {
		if err := job.RunDaily(ctx, "order-expiry-missing"); !errors.Is(err, domain.ErrUnavailable) {
			t.Fatalf("incomplete expiry job = %v", err)
		}
	}
	job := OrderExpiry{Store: st, Pack: pack, Clock: c}
	worker, err := NewJobWorker(ctx, st, c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := worker.Start(ctx, JobOrderExpiry, at); err != nil {
		t.Fatal(err)
	}
	requireJobRunning(t, job.RunDaily(ctx, "order-expiry-active"))
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := job.RunDaily(cancelled, "order-expiry-cancelled"); err == nil {
		t.Fatal("cancelled expiry run succeeded")
	}
}

func TestOrderExpiryBadPackStopsRun(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	pack, err := testpack.Default(clock.NewFixedClock(at))
	if err != nil {
		t.Fatal(err)
	}
	seedExpiryOrder(t, st, storedPaymentOrder{
		Reference: expiryPlanReference, Kind: PaymentOrderKindPlan,
		State: PaymentOrderStateIssued, AccountReference: "ACC-BAD-PACK",
		RegistrationReference: liabilityTestReg, TaxType: orderTestVAT, Currency: pack.Currency,
		AmountMinor: 0, DueDate: orderTestDay, PlanReference: "PLAN-BAD-PACK",
		ValidFrom: orderTestDay, ValidUntil: expiryPastDay, CreatedAt: at, UpdatedAt: at,
	})
	badPack := *pack
	badPack.FractionalDigits = -1
	job := OrderExpiry{Store: st, Pack: &badPack, Clock: clock.NewFixedClock(at)}
	if err := job.RunDaily(t.Context(), "order-expiry-bad-pack"); err == nil {
		t.Fatal("expiry with bad pack succeeded")
	}
	state, revision, _ := expiryOrderRow(t, st, expiryPlanReference)
	if state != PaymentOrderStateIssued || revision != 1 {
		t.Fatalf("bad pack still moved order = %s rev %d", state, revision)
	}
}
