package accounting

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func postFirstCredit(t *testing.T, f assessmentFixture, returnRef, due string, minor int64, hold bool) string {
	t.Helper()
	payload := f.Handoff(returnRef, minor)
	payload["due_date"], payload["statutory_due_date"] = due, due
	payload["refund_verify_hold"] = hold
	f.post(t, payload)
	return creditReferenceForOrigin(t, f, returnRef+"/v1/post/1")
}

func creditReferenceForOrigin(t *testing.T, f assessmentFixture, originReference string) string {
	t.Helper()
	var reference string
	err := f.store.QueryRow(t.Context(),
		`SELECT credit_reference FROM credit WHERE origin_reference=$1`, originReference).Scan(&reference)
	if err != nil {
		t.Fatal(err)
	}
	return reference
}

func postEarmarkedCredit(t *testing.T, f assessmentFixture, accountID int64, reference string, minor int64) string {
	t.Helper()
	var creditID int64
	err := f.store.QueryRow(t.Context(), `INSERT INTO credit
		(account_id,origin,origin_reference,effective_on,earmark)
		VALUES ($1,'payment',$2,'2026-02-05','period:2026-01-01/2027-01-01') RETURNING id`,
		accountID, reference).Scan(&creditID)
	if err != nil {
		t.Fatal(err)
	}
	amount, err := domain.NewMoney(f.Pack.Currency, f.Pack.FractionalDigits, minor)
	if err != nil {
		t.Fatal(err)
	}
	poster := journalPoster{service: f.service, pack: f.Pack, clock: f.Clock}
	err = f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		entry := postingEntry{
			MovementInstruction: MovementInstruction{Kind: paymentKind, Source: paymentcontract.Source},
			BusinessReference:   reference,
			EffectiveOn:         "2026-02-05",
			Parts: []postingPart{{
				Amount: amount, BankAccount: "cash", TaxType: "vat",
				Credit: postingTarget{AccountID: accountID, CreditID: creditID},
			}},
		}
		_, err := poster.postJournal(ctx, tx, journalRequest{
			Actor: "worker", Correlation: reference, Entries: []postingEntry{entry},
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return creditReferenceForOrigin(t, f, reference)
}

func handoffEntry(f assessmentFixture, returnRef, reference, kind string, version int, minor int64, reverses string) acctest.Payload {
	entry := f.Handoff(returnRef, minor)["entries"].([]acctest.Payload)[0]
	entry["business_reference"], entry["version_no"], entry["kind"] = reference, version, kind
	if reverses != "" {
		entry["reverses"] = reverses
	}
	return entry
}

func restoreHandoff(f assessmentFixture, returnRef, handoffReference, cause string, entries []acctest.Payload) acctest.Payload {
	payload := f.Handoff(returnRef, -1)
	payload[handoffReferenceField] = handoffReference
	payload["cause"] = cause
	payload["refund_verify_hold"] = true
	payload["entries"] = entries
	return payload
}

func establishRestoredReturn(t *testing.T, f assessmentFixture, returnRef string) {
	t.Helper()
	first := f.Handoff(returnRef, -60_000_00)
	first["refund_verify_hold"] = true
	f.deliverHandoff(t, first)
	f.deliverHandoff(t, restoreHandoff(f, returnRef, "HO-amend", amendCause, []acctest.Payload{
		handoffEntry(f, returnRef, returnRef+"/v1/reverse/1", "reverse", 1, -60_000_00, returnRef+"/v1/post/1"),
		handoffEntry(f, returnRef, returnRef+"/v2/post/1", "post", 2, -40_000_00, ""),
	}))
	f.deliverHandoff(t, restoreHandoff(f, returnRef, "HO-cancel", cancelCause, []acctest.Payload{
		handoffEntry(f, returnRef, returnRef+"/v2/reverse/1", "reverse", 2, -40_000_00, returnRef+"/v2/post/1"),
		handoffEntry(f, returnRef, returnRef+"/v1/post/2", "post", 1, -60_000_00, ""),
	}))
}

func assertReservable(t *testing.T, got ReservableCredit, err error, reservable, free, held string, lots int) {
	t.Helper()
	if err != nil || got.Reservable != reservable || got.Free != free || got.Held != held || len(got.Credits) != lots {
		t.Fatalf("reservable credit = %+v, %v; want %s free %s held %s across %d lots",
			got, err, reservable, free, held, lots)
	}
}

func assertLot(t *testing.T, lots []ReservableCreditLot, reference, amount, returnRef string, held bool) {
	t.Helper()
	lot := lotByReference(t, lots, reference)
	if lot.Amount != amount || lot.Origin != "assessment" ||
		lot.ReturnReference != returnRef || lot.Version != 1 || lot.Held != held {
		t.Fatalf("reservable lot = %+v", lot)
	}
}

func lotByReference(t *testing.T, lots []ReservableCreditLot, reference string) ReservableCreditLot {
	t.Helper()
	for _, lot := range lots {
		if lot.CreditReference == reference {
			return lot
		}
	}
	t.Fatalf("credit lot %s missing from %+v", reference, lots)
	return ReservableCreditLot{}
}

func assertCreditAbsent(t *testing.T, lots []ReservableCreditLot, reference string) {
	t.Helper()
	for _, lot := range lots {
		if lot.CreditReference == reference {
			t.Fatalf("excluded credit %s appeared in reservable lots", reference)
		}
	}
}

func assertBalanceAvailable(t *testing.T, f assessmentFixture, amount string) {
	t.Helper()
	balance, err := (BalanceQuery{Store: f.store, Pack: f.Pack}).Balance(t.Context(),
		AccountKey{Registration: f.Registration, TaxType: "vat", Currency: f.Pack.Currency}, f.Clock.Now())
	if err != nil || balance.AvailableCredit != amount {
		t.Fatalf("balance answer available credit = %+v, %v; want %s", balance, err, amount)
	}
}

func assertJournalLock(t *testing.T, got JournalLockFacts, err error, taxpayer string, held bool, request string) {
	t.Helper()
	if err != nil || got.Taxpayer != taxpayer || got.Held != held || got.Request != request {
		t.Fatalf("journal lock = %+v, %v; want held %t request %q", got, err, held, request)
	}
}

func assertReturnCredit(t *testing.T, got ReturnCredit, err error, reference string, held bool) {
	t.Helper()
	if err != nil || got.CreditReference != reference || got.Held != held {
		t.Fatalf("return credit = %+v, %v; want %s held %t", got, err, reference, held)
	}
}

func assertNotFound(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("error = %v, want not found", err)
	}
}

func assertUnavailable(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("error = %v, want balance unavailable", err)
	}
}

func TestRefundReservationQueriesReportLedgerFacts(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	ctx := t.Context()
	query := ReservableCreditQuery{Store: f.store, Pack: f.Pack}

	postFirstCredit(t, f, "FREE-RET", "2026-01-20", -250_00, false)
	freeRef := creditReferenceForOrigin(t, f, "FREE-RET/v1/post/1")
	account, accountID := accountByRegistration(t, f, f.Registration)
	got, err := query.ReservableCredit(ctx, account)
	assertReservable(t, got, err, "250.00", "250.00", "0.00", 1)
	assertLot(t, got.Credits, freeRef, "250.00", "FREE-RET", false)

	heldRef := postFirstCredit(t, f, "HELD-RET", "2026-01-20", -100_00, true)
	got, err = query.ReservableCredit(ctx, account)
	assertReservable(t, got, err, "350.00", "250.00", "100.00", 2)
	assertLot(t, got.Credits, freeRef, "250.00", "FREE-RET", false)
	assertLot(t, got.Credits, heldRef, "100.00", "HELD-RET", true)

	earmarkedRef := postEarmarkedCredit(t, f, accountID, "EARMARK-80", 80_00)
	got, err = query.ReservableCredit(ctx, account)
	assertReservable(t, got, err, "350.00", "250.00", "100.00", 2)
	assertCreditAbsent(t, got.Credits, earmarkedRef)
	assertBalanceAvailable(t, f, "430.00")

	futureRef := postFirstCredit(t, f, "FUTURE-RET", "2026-03-20", -70_00, false)
	got, err = query.ReservableCredit(ctx, account)
	assertReservable(t, got, err, "420.00", "320.00", "100.00", 3)
	assertLot(t, got.Credits, futureRef, "70.00", "FUTURE-RET", false)
	assertBalanceAvailable(t, f, "430.00")

	lockQuery := JournalLockQuery{Store: f.store, Pack: f.Pack}
	lock, err := lockQuery.JournalLock(ctx, f.Taxpayer)
	assertJournalLock(t, lock, err, f.Taxpayer, false, "")
	pending := insertPendingLockRequest(t, f.store, "credit_reallocation", f.Taxpayer)
	lock, err = lockQuery.JournalLock(ctx, f.Taxpayer)
	assertJournalLock(t, lock, err, f.Taxpayer, true, pending.reference)

	const restoredReturn = "RESTORED-RET"
	establishRestoredReturn(t, f, restoredReturn)
	lookup := ReturnCreditQuery{Store: f.store, Pack: f.Pack}
	restored, err := lookup.ReturnCredit(ctx, restoredReturn, 1)
	assertReturnCredit(t, restored, err, creditReferenceForOrigin(t, f, restoredReturn+"/v1/post/2"), true)
	if restored.CreditReference == creditReferenceForOrigin(t, f, restoredReturn+"/v1/post/1") {
		t.Fatalf("restored lookup returned the reversed credit %s", restored.CreditReference)
	}
	free, err := lookup.ReturnCredit(ctx, "FREE-RET", 1)
	assertReturnCredit(t, free, err, freeRef, false)
	_, err = lookup.ReturnCredit(ctx, restoredReturn, 9)
	assertNotFound(t, err)

	_, err = query.ReservableCredit(ctx, "ACC-UNKNOWN")
	assertNotFound(t, err)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = query.ReservableCredit(cancelled, account)
	assertUnavailable(t, err)
	_, err = lockQuery.JournalLock(cancelled, f.Taxpayer)
	assertUnavailable(t, err)
	_, err = lookup.ReturnCredit(cancelled, "FREE-RET", 1)
	assertUnavailable(t, err)
}

func TestReservableCreditQueryRejectsUnavailableInput(t *testing.T) {
	t.Parallel()
	fixtures := acctest.New(t)
	ctx := t.Context()
	cases := []struct {
		name string
		call func() error
	}{
		{"reservable store", func() error {
			_, err := (ReservableCreditQuery{Pack: fixtures.Pack}).ReservableCredit(ctx, "ACC-1")
			return err
		}},
		{"reservable pack", func() error {
			_, err := (ReservableCreditQuery{Store: &Store{}}).ReservableCredit(ctx, "ACC-1")
			return err
		}},
		{"reservable account", func() error {
			_, err := (ReservableCreditQuery{Store: &Store{}, Pack: fixtures.Pack}).ReservableCredit(ctx, " ")
			return err
		}},
		{"lock store", func() error {
			_, err := (JournalLockQuery{Pack: fixtures.Pack}).JournalLock(ctx, "TP-1")
			return err
		}},
		{"lock pack", func() error {
			_, err := (JournalLockQuery{Store: &Store{}}).JournalLock(ctx, "TP-1")
			return err
		}},
		{"lock taxpayer", func() error {
			_, err := (JournalLockQuery{Store: &Store{}, Pack: fixtures.Pack}).JournalLock(ctx, "")
			return err
		}},
		{"return store", func() error {
			_, err := (ReturnCreditQuery{Pack: fixtures.Pack}).ReturnCredit(ctx, "RET-1", 1)
			return err
		}},
		{"return pack", func() error {
			_, err := (ReturnCreditQuery{Store: &Store{}}).ReturnCredit(ctx, "RET-1", 1)
			return err
		}},
		{"return reference", func() error {
			_, err := (ReturnCreditQuery{Store: &Store{}, Pack: fixtures.Pack}).ReturnCredit(ctx, "", 1)
			return err
		}},
		{"return version", func() error {
			_, err := (ReturnCreditQuery{Store: &Store{}, Pack: fixtures.Pack}).ReturnCredit(ctx, "RET-1", 0)
			return err
		}},
	}
	for _, test := range cases {
		if err := test.call(); !errors.Is(err, ErrBalanceUnavailable) {
			t.Fatalf("%s = %v, want balance unavailable", test.name, err)
		}
	}
}

func TestReservableCreditLotMappingReportsInvalidData(t *testing.T) {
	t.Parallel()
	fixtures := acctest.New(t)
	var result ReservableCredit
	credit := refundCredit{creditReference: "CR-1", available: 100, origin: "assessment", originReference: "bad"}
	if err := result.load(fixtures.Pack, []refundCredit{credit}); err == nil {
		t.Fatal("malformed assessment reference mapped")
	}
	badPack := *fixtures.Pack
	badPack.Currency = ""
	credit = refundCredit{creditReference: "CR-1", available: 100, origin: "payment"}
	if err := result.load(&badPack, []refundCredit{credit}); err == nil {
		t.Fatal("invalid pack scale mapped")
	}
}

func TestParseAssessmentPostReference(t *testing.T) {
	t.Parallel()
	reference, version, err := parseAssessmentPostReference("RET-000001/v2/post/3")
	if err != nil || reference != "RET-000001" || version != 2 {
		t.Fatalf("parsed reference = %q, %d, %v", reference, version, err)
	}
	for _, invalid := range []string{
		"RET-1/v1/reverse/1", "RET-1/v1/post/0", "RET-1/v01/post/1", "RET-1/v1/post/01",
		"RET-1/v1/post/1/extra", "/v1/post/1", "RET-1/v1/post/x", "RET-1/1/post/1",
	} {
		if _, _, err := parseAssessmentPostReference(invalid); err == nil {
			t.Fatalf("parseAssessmentPostReference(%q) succeeded", invalid)
		}
	}
}
