package accounting

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func ledgerRefundInput(reference, account, amount string) *paymentcontract.RefundReservationRequested {
	return &paymentcontract.RefundReservationRequested{
		RefundAmount: paymentcontract.RefundAmount{
			Refund: paymentcontract.Refund{RefundReference: reference}, Amount: amount,
		},
		AccountReference: account,
	}
}

func mustNoError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestRefundLedgerAndWorkInFlightQueries(t *testing.T) {
	t.Parallel()
	f, p := planInstalmentFixture(t)
	ctx := t.Context()
	ledger := RefundLedgerQuery{Store: p.store, Pack: p.Pack}
	work := WorkInFlightQuery{Store: p.store, Pack: p.Pack}

	var replies refundReplies
	reservations := replies.receiver(f.service)
	postFirstCredit(t, p, "P0R-GRANT-A", "2026-01-20", -300_00, false)
	accountA, _ := accountByRegistration(t, p, p.Registration)
	reserveA := ledgerRefundInput("REF-P0R-A", accountA, "300.00")
	mustNoError(t, reservations.Reserve(ctx, "reserve-a", reserveA))
	got, err := ledger.RefundLedger(ctx, "REF-P0R-A")
	assertRefundLedgerActive(t, got, err, "REF-P0R-A", "300.00", p.Taxpayer, accountA)

	payload := p.Handoff("P0R-GRANT-B", -300_00)
	payload["registration_reference"] = "CLREG-P0R-B"
	payload["taxpayer_reference"] = "TP-P0R-B"
	p.post(t, payload)
	accountB, _ := accountByRegistration(t, p, "CLREG-P0R-B")
	reserveB := ledgerRefundInput("REF-P0R-B", accountB, "300.00")
	mustNoError(t, reservations.Reserve(ctx, "reserve-b", reserveB))
	got, err = ledger.RefundLedger(ctx, "REF-P0R-B")
	assertRefundLedgerActive(t, got, err, "REF-P0R-B", "300.00", "TP-P0R-B", accountB)
	_, err = reservations.Approve(ctx, p.service, "approve-b", &reserveB.RefundAmount)
	mustNoError(t, err)
	got, err = ledger.RefundLedger(ctx, "REF-P0R-B")
	assertRefundLedgerApproved(t, got, err, "REF-P0R-B", "300.00", "TP-P0R-B")

	assertWorkInFlight(t, work, paymentcontract.Source,
		WorkInFlightItem{Source: paymentcontract.Source, Kind: WorkKindPlan, Reference: planReference},
		WorkInFlightItem{Source: paymentcontract.Source, Kind: WorkKindRefund, Reference: "REF-P0R-A"},
		WorkInFlightItem{Source: paymentcontract.Source, Kind: WorkKindRefund, Reference: "REF-P0R-B"})
	assertWorkInFlight(t, work, "urn:civiclevy:other")
	assertLedgerQueryEdgeCases(t, p, ledger, work)
}

func assertRefundLedgerActive(t *testing.T, got RefundLedger, err error,
	reference, amount, taxpayer, account string,
) {
	t.Helper()
	if err != nil || got.RefundReference != reference || got.TaxpayerReference != taxpayer ||
		got.AccountReference != account || got.TaxType != "vat" || got.Currency != "example" ||
		got.RegistrationReference == "" || got.Reservation == nil ||
		got.Reservation.Amount != amount || got.Reservation.State != reservationActive ||
		len(got.Reservation.Credits) != 1 || got.Reservation.Credits[0].Amount != amount ||
		got.Reservation.Credits[0].ReturnReference == "" || got.Reservation.Credits[0].Version != 1 ||
		len(got.SetOffs) != 0 || got.Payable != nil || !got.JournalLock.Held ||
		got.JournalLock.Taxpayer != taxpayer || got.JournalLock.Request == "" {
		t.Fatalf("refund ledger %s = %+v, %v", reference, got, err)
	}
}

func TestRefundLedgerQueryNamesAssessmentCreditReturn(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.post(t, f.Handoff("RET-LEDGER", -50000))
	ctx := t.Context()
	account, accountID := accountByRegistration(t, f, f.Registration)
	_, err := f.store.Exec(ctx, `INSERT INTO request
		(kind,taxpayer_reference,office,payload,amount_minor,maker)
		VALUES ('refund',$1,'A','{"refund_reference":"REF-LEDGER-RETURN"}',50000,$2)`,
		f.Taxpayer, paymentcontract.Source)
	mustNoError(t, err)
	_, err = f.store.Exec(ctx, `INSERT INTO credit_reservation
		(credit_id,purpose,reference,amount_minor,reserved_at)
		SELECT c.id,'refund','REF-LEDGER-RETURN',b.granted_minor,$2
		FROM credit c JOIN credit_balance b ON b.credit_id=c.id
		WHERE c.origin='assessment' AND c.account_id=$1`, accountID, f.Clock.Now())
	mustNoError(t, err)
	got, err := (RefundLedgerQuery{Store: f.store, Pack: f.Pack}).
		RefundLedger(ctx, "REF-LEDGER-RETURN")
	if err != nil || got.Reservation == nil || len(got.Reservation.Credits) != 1 ||
		got.Reservation.Credits[0].Amount != "500.00" ||
		got.Reservation.Credits[0].ReturnReference != "RET-LEDGER" ||
		got.Reservation.Credits[0].Version != 1 || account == "" {
		t.Fatalf("assessment refund ledger = %+v, %v", got, err)
	}
}

func assertRefundLedgerApproved(t *testing.T, got RefundLedger, err error, reference, amount, taxpayer string) {
	t.Helper()
	if err != nil || got.RefundReference != reference || got.TaxpayerReference != taxpayer ||
		got.AccountReference == "" || got.TaxType != "vat" || got.Currency != "example" ||
		got.VoucherNumber == "" || got.Reservation == nil ||
		got.Reservation.Amount != amount || got.Reservation.State != reservationConsumed ||
		len(got.SetOffs) != 0 || got.Payable == nil || got.Payable.Amount != amount ||
		got.Payable.Interest != "0.00" || got.Payable.State != payableRaised ||
		!got.JournalLock.Held || got.JournalLock.Taxpayer != taxpayer || got.JournalLock.Request == "" {
		t.Fatalf("approved refund ledger %s = %+v, %v", reference, got, err)
	}
}

func TestRefundLedgerQueryReadsSetOffsAndInterest(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	p.post(t, p.Handoff(refundGrant, -20000_00))
	refundDebt(t, p, "DEBT", 7500_00)
	var replies refundReplies
	receiver := replies.receiver(f.service)
	in := reserveForSetOff(t, p, receiver)
	if _, err := receiver.Approve(t.Context(), p.service, approvalEvent, in); err != nil {
		t.Fatal(err)
	}
	ledger := RefundLedgerQuery{Store: p.store, Pack: p.Pack}
	got, err := ledger.RefundLedger(t.Context(), refundReference)
	if err != nil || len(got.SetOffs) != 1 || got.SetOffs[0].LiabilityReference == "" ||
		got.SetOffs[0].TaxType != "paye" || got.SetOffs[0].Amount != "7500.00" ||
		got.Payable == nil || got.Payable.Amount != "12500.00" || got.Payable.Interest != "0.00" {
		t.Fatalf("refund set-off ledger = %+v, %v", got, err)
	}
	mustNoError(t, p.store.QueryRow(t.Context(), `UPDATE refund_payable
		SET amount_minor=125500, interest_minor=500, delay_days=10, interest_from='2026-01-01'
		WHERE refund_reference=$1 RETURNING revision`, refundReference).Scan(new(int)))
	got, err = ledger.RefundLedger(t.Context(), refundReference)
	if err != nil || got.Payable == nil || got.Payable.Amount != "1255.00" || got.Payable.Interest != "5.00" {
		t.Fatalf("refund interest ledger = %+v, %v", got, err)
	}
}

func TestWorkInFlightListsOpenProblemPaymentsBySource(t *testing.T) {
	t.Parallel()
	r := newReceiptFixture(t, nil)
	if err := r.deliver(t, "cleared-problem", r.ClearedPayment("PAY-WORK-PROBLEM", 10000)); err != nil {
		t.Fatal(err)
	}
	receiver := ProblemReceiver{Store: r.st, Clock: r.Clock,
		PublishApplied: func(context.Context, pgx.Tx, time.Time, InstructionApplied) error {
			return nil
		}}
	report := &paymentcontract.PaymentProblemReported{
		PaymentReference: "PAY-WORK-PROBLEM",
		Problem:          paymentcontract.Problem{Class: "unclaimed", SourceParty: "authority"},
	}
	if err := receiver.Receive(t.Context(), "problem-event", report); err != nil {
		t.Fatal(err)
	}
	var problemRef string
	if err := r.st.QueryRow(t.Context(), `SELECT problem_reference FROM problem_payment`).Scan(&problemRef); err != nil {
		t.Fatal(err)
	}
	work := WorkInFlightQuery{Store: r.st, Pack: r.Pack}
	assertWorkInFlight(t, work, paymentcontract.Source,
		WorkInFlightItem{Source: paymentcontract.Source, Kind: WorkKindProblem, Reference: problemRef})
	assertWorkInFlight(t, work, "urn:civiclevy:other")
	if _, err := r.st.Exec(t.Context(), `UPDATE problem_payment SET state='closed', revision=2,
		decided_by='reviewer', reason='resolved', evidence='DOC-1'
		WHERE problem_reference=$1`, problemRef); err != nil {
		t.Fatal(err)
	}
	assertWorkInFlight(t, work, paymentcontract.Source)
}

func assertWorkInFlight(t *testing.T, q WorkInFlightQuery, source string, want ...WorkInFlightItem) {
	t.Helper()
	items, err := q.WorkInFlight(t.Context(), source)
	if err != nil || len(items) != len(want) {
		t.Fatalf("work in flight for %s = %+v, %v", source, items, err)
	}
	for i, item := range want {
		if items[i] != item {
			t.Fatalf("work in flight item %d = %+v, want %+v", i, items[i], item)
		}
	}
}

func assertLedgerQueryEdgeCases(t *testing.T, p assessmentFixture, ledger RefundLedgerQuery, work WorkInFlightQuery) {
	t.Helper()
	ctx := t.Context()
	_, err := ledger.RefundLedger(ctx, "REF-UNKNOWN")
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown refund ledger = %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = ledger.RefundLedger(cancelled, "REF-P0R-A")
	if !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("cancelled refund ledger = %v", err)
	}
	_, err = work.WorkInFlight(cancelled, paymentcontract.Source)
	if !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("cancelled work in flight = %v", err)
	}
	_, err = (ReservableAccountsQuery{Store: p.store, Pack: p.Pack}).ReservableAccounts(cancelled, "", 10)
	if !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("cancelled reservable accounts = %v", err)
	}
	bad := *p.Pack
	bad.Currency = ""
	_, err = (RefundLedgerQuery{Store: p.store, Pack: &bad}).RefundLedger(ctx, "REF-P0R-A")
	if err == nil {
		t.Fatal("invalid pack formatted refund ledger")
	}
	_, err = p.store.Exec(ctx, `INSERT INTO request (kind,taxpayer_reference,office,payload,amount_minor,maker)
		VALUES ('refund',$1,'office','{"refund_reference":"REF-EMPTY"}',1,$2)`,
		p.Taxpayer, paymentcontract.Source)
	mustNoError(t, err)
	empty, err := ledger.RefundLedger(ctx, "REF-EMPTY")
	if err != nil || empty.Reservation != nil || empty.Payable != nil || empty.JournalLock.Held {
		t.Fatalf("refund ledger without a reservation = %+v, %v", empty, err)
	}
	_, accountID := accountByRegistration(t, p, p.Registration)
	_, err = p.store.Exec(ctx, `INSERT INTO refund_payable (refund_reference,account_id,amount_minor)
		VALUES ('REF-EMPTY',$1,100)`, accountID)
	mustNoError(t, err)
	_, err = (RefundLedgerQuery{Store: p.store, Pack: &bad}).RefundLedger(ctx, "REF-EMPTY")
	if err == nil {
		t.Fatal("invalid pack formatted refund payable")
	}
}

func TestReservableAccountsQueryPagesAccountsWithCredit(t *testing.T) {
	t.Parallel()
	p := newAssessmentFixture(t)
	reserved := seedReservableAccounts(t, p, 120, 100_00)
	reserveWholeCredit(t, p, reserved)
	q := ReservableAccountsQuery{Store: p.store, Pack: p.Pack}
	items, sizes, cursors := walkReservablePages(t, q, 50)
	assertReservablePage(t, items, sizes, cursors, reserved)
	seedMalformedAssessmentCredit(t, p, reserved)
	if _, err := q.ReservableAccounts(t.Context(), "", 500); err == nil {
		t.Fatal("malformed assessment credit was not reported")
	}
}

func seedMalformedAssessmentCredit(t *testing.T, p assessmentFixture, account string) {
	t.Helper()
	_, err := p.store.Exec(t.Context(), `WITH account AS (
		SELECT id FROM taxpayer_account WHERE account_reference=$1
	), credit_row AS (
		INSERT INTO credit (account_id, origin, origin_reference, effective_on, period_start, period_end)
		SELECT id, 'assessment', 'BAD-REF', '2026-02-16', '2026-01-01', '2026-02-01' FROM account
		RETURNING id, account_id
	), seed_journal AS (
		INSERT INTO ledger_journal (journal_reference, recorded_at, posting_period, actor, pack_version)
		VALUES ('p0r-bad-credit-seed', $2, '2026-02', 'test', $3)
		RETURNING id
	), seed_entry AS (
		INSERT INTO ledger_entry (journal_id, source, kind, business_reference, content_sha256, effective_on, currency)
		SELECT id, 'urn:civiclevy:filing', 'assessment', 'P0R-BAD-ASSESSMENT', repeat('b',64), '2026-02-16', $4
		FROM seed_journal
		RETURNING id
	), seed_debit AS (
		INSERT INTO ledger_line (entry_id, line_no, ledger_account, side, amount_minor)
		SELECT id, 1, '4100', 'debit', 10000 FROM seed_entry
		RETURNING id
	)
	INSERT INTO ledger_line (entry_id, line_no, ledger_account, side, amount_minor, account_id, credit_id)
	SELECT seed_entry.id, 2, '2100', 'credit', 10000, credit_row.account_id, credit_row.id
	FROM seed_entry CROSS JOIN credit_row`,
		account, p.Clock.Now(), p.Pack.Edition, p.Pack.Currency)
	mustNoError(t, err)
}

func seedReservableAccounts(t *testing.T, p assessmentFixture, visible int, minor int64) string {
	t.Helper()
	_, err := p.store.Exec(t.Context(), `INSERT INTO accounting_period (period, fiscal_year)
		VALUES ('2026-02', 2026) ON CONFLICT DO NOTHING`)
	mustNoError(t, err)
	count := visible + 1
	total := int64(count) * minor
	_, err = p.store.Exec(t.Context(), `WITH accounts AS (
		INSERT INTO taxpayer_account (registration_reference, taxpayer_reference, tax_type, currency)
		SELECT 'CLREG-P0R-' || lpad(n::text,6,'0'), 'TP-P0R-' || lpad(n::text,6,'0'), 'vat', $1
		FROM generate_series(1, $2::int) n
		RETURNING id
	), credits AS (
		INSERT INTO credit (account_id, origin, origin_reference, effective_on)
		SELECT id, 'payment', 'P0R-CREDIT-' || id, '2026-02-16' FROM accounts
		RETURNING id, account_id
	), seed_journal AS (
		INSERT INTO ledger_journal (journal_reference, recorded_at, posting_period, actor, pack_version)
		VALUES ('p0r-reservable-seed', $3, '2026-02', 'test', $4)
		RETURNING id
	), seed_entry AS (
		INSERT INTO ledger_entry (journal_id, source, kind, business_reference, content_sha256, effective_on, currency)
		SELECT id, 'urn:civiclevy:payments', 'payment', 'P0R-RESERVABLE-SEED', repeat('a',64), '2026-02-16', $1
		FROM seed_journal
		RETURNING id
	), seed_debit AS (
		INSERT INTO ledger_line (entry_id, line_no, ledger_account, side, amount_minor)
		SELECT id, 1, '1010', 'debit', $5::bigint FROM seed_entry
		RETURNING id
	)
	INSERT INTO ledger_line (entry_id, line_no, ledger_account, side, amount_minor, account_id, credit_id)
	SELECT seed_entry.id, 1 + row_number() OVER (ORDER BY credits.id), '2100', 'credit', $6, credits.account_id, credits.id
	FROM seed_entry CROSS JOIN credits`,
		p.Pack.Currency, count, p.Clock.Now(), p.Pack.Edition, total, minor)
	mustNoError(t, err)
	var reserved string
	err = p.store.QueryRow(t.Context(), `SELECT account_reference FROM taxpayer_account
		WHERE registration_reference='CLREG-P0R-' || lpad($1,6,'0')`, strconv.Itoa(count)).Scan(&reserved)
	mustNoError(t, err)
	return reserved
}

func reserveWholeCredit(t *testing.T, p assessmentFixture, account string) {
	t.Helper()
	_, err := p.store.Exec(t.Context(), `INSERT INTO credit_reservation
		(credit_id,purpose,reference,amount_minor,reserved_at)
		SELECT c.id,'refund','P0R-FULLY-RESERVED',b.granted_minor,$1
		FROM credit c JOIN credit_balance b ON b.credit_id=c.id
		JOIN taxpayer_account a ON a.id=c.account_id
		WHERE a.account_reference=$2`, p.Clock.Now(), account)
	mustNoError(t, err)
}

func walkReservablePages(t *testing.T, q ReservableAccountsQuery, limit int) ([]ReservableAccount, []int, []string) {
	t.Helper()
	var items []ReservableAccount
	var sizes []int
	var cursors []string
	cursor := ""
	for {
		page, err := q.ReservableAccounts(t.Context(), cursor, limit)
		mustNoError(t, err)
		items = append(items, page.Accounts...)
		sizes = append(sizes, len(page.Accounts))
		cursors = append(cursors, page.NextCursor)
		if page.NextCursor == "" {
			return items, sizes, cursors
		}
		cursor = page.NextCursor
	}
}

func assertReservablePage(t *testing.T, items []ReservableAccount, sizes []int, cursors []string, reserved string) {
	t.Helper()
	if len(items) != 120 || !slices.Equal(sizes, []int{50, 50, 20}) ||
		len(cursors) != 3 || cursors[0] == "" || cursors[1] == "" || cursors[2] != "" ||
		cursors[0] == items[49].AccountReference || cursors[1] == items[99].AccountReference {
		t.Fatalf("page sizes %v cursors %v items %d", sizes, cursors, len(items))
	}
	seen := make(map[string]bool, len(items))
	for i, item := range items {
		if i > 0 && items[i-1].AccountReference >= item.AccountReference {
			t.Fatalf("accounts out of order: %s then %s", items[i-1].AccountReference, item.AccountReference)
		}
		if item.AccountReference == reserved || seen[item.AccountReference] {
			t.Fatalf("unexpected or repeated account %s", item.AccountReference)
		}
		seen[item.AccountReference] = true
		assertReservableItem(t, item)
	}
	if len(seen) != 120 {
		t.Fatalf("unique accounts = %d", len(seen))
	}
}

func assertReservableItem(t *testing.T, item ReservableAccount) {
	t.Helper()
	credit := item.ReservableCredit
	if item.TaxpayerReference == "" || item.AccountReference == "" ||
		credit.AccountReference != item.AccountReference || credit.Reservable != "100.00" ||
		credit.Free != "100.00" || credit.Held != "0.00" || len(credit.Credits) != 1 ||
		credit.Credits[0].Amount != "100.00" || credit.Credits[0].Held {
		t.Fatalf("reservable account = %+v", item)
	}
}

func TestLedgerQueriesRejectUnavailableInput(t *testing.T) {
	t.Parallel()
	fixtures := acctest.New(t)
	ctx := t.Context()
	cases := []struct {
		name string
		call func() error
	}{
		{"refund ledger store", func() error {
			_, err := (RefundLedgerQuery{Pack: fixtures.Pack}).RefundLedger(ctx, "REF-1")
			return err
		}},
		{"refund ledger pack", func() error {
			_, err := (RefundLedgerQuery{Store: &Store{}}).RefundLedger(ctx, "REF-1")
			return err
		}},
		{"refund ledger reference", func() error {
			_, err := (RefundLedgerQuery{Store: &Store{}, Pack: fixtures.Pack}).RefundLedger(ctx, " ")
			return err
		}},
		{"work in flight store", func() error {
			_, err := (WorkInFlightQuery{Pack: fixtures.Pack}).WorkInFlight(ctx, "urn:civiclevy:payments")
			return err
		}},
		{"work in flight pack", func() error {
			_, err := (WorkInFlightQuery{Store: &Store{}}).WorkInFlight(ctx, "urn:civiclevy:payments")
			return err
		}},
		{"work in flight source", func() error {
			_, err := (WorkInFlightQuery{Store: &Store{}, Pack: fixtures.Pack}).WorkInFlight(ctx, " ")
			return err
		}},
		{"reservable accounts store", func() error {
			_, err := (ReservableAccountsQuery{Pack: fixtures.Pack}).ReservableAccounts(ctx, "", 10)
			return err
		}},
		{"reservable accounts pack", func() error {
			_, err := (ReservableAccountsQuery{Store: &Store{}}).ReservableAccounts(ctx, "", 10)
			return err
		}},
		{"reservable accounts limit", func() error {
			_, err := (ReservableAccountsQuery{Store: &Store{}, Pack: fixtures.Pack}).ReservableAccounts(ctx, "", 0)
			return err
		}},
		{"reservable accounts cursor", func() error {
			_, err := (ReservableAccountsQuery{Store: &Store{}, Pack: fixtures.Pack}).ReservableAccounts(ctx, "not*base64", 10)
			return err
		}},
	}
	for _, test := range cases {
		if err := test.call(); !errors.Is(err, ErrBalanceUnavailable) {
			t.Fatalf("%s = %v, want balance unavailable", test.name, err)
		}
	}
}

func TestReservableCursorRoundTrip(t *testing.T) {
	t.Parallel()
	encoded := encodeReservableCursor("ACC-12")
	if encoded == "" || encoded == "ACC-12" {
		t.Fatalf("cursor %q is not opaque", encoded)
	}
	decoded, err := decodeReservableCursor(encoded)
	if err != nil || decoded != "ACC-12" {
		t.Fatalf("decode cursor = %q, %v", decoded, err)
	}
	decoded, err = decodeReservableCursor("")
	if err != nil || decoded != "" {
		t.Fatalf("decode empty cursor = %q, %v", decoded, err)
	}
	if _, err := decodeReservableCursor("not*base64"); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("decode invalid cursor = %v", err)
	}
}
