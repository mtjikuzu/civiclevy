package accounting

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const problemReturnReason = "AC01"

type bankReturnFixture struct {
	receiptFixture
	receiver ProblemReceiver
	requests *Requests
	applied  *[]InstructionApplied
}

func newBankReturnFixture(t *testing.T, enabled bool) bankReturnFixture {
	t.Helper()
	f := bankReturnFixture{receiptFixture: newReceiptFixture(t,
		func(context.Context, pgx.Tx, string, time.Time, InstructionRefused) error {
			return errors.New("unexpected payment refusal")
		})}
	f.Pack.Accounting.BankReconciliation.BankReturnVerifies = enabled
	applied := new([]InstructionApplied)
	receiver, err := NewProblemReceiver(f.st, f.Pack, f.Clock,
		func(_ context.Context, _ pgx.Tx, _ time.Time, a InstructionApplied) error {
			*applied = append(*applied, a)
			return nil
		})
	f.applied = applied
	if err != nil {
		t.Fatal(err)
	}
	requests := NewRequests(f.st, f.Pack, f.Clock)
	if _, err := requests.OfficerHandler(); err != nil {
		t.Fatal(err)
	}
	f.receiver, f.requests = receiver, requests
	return f
}

func (f bankReturnFixture) post(t *testing.T, paymentRef string, minor int64, entryRef string) {
	t.Helper()
	p := f.ClearedPayment(paymentRef, minor)
	p["schema_version"] = 2
	if entryRef != "" {
		p["bank_entry_reference"] = entryRef
	}
	if err := f.deliver(t, "event-"+paymentRef, p); err != nil {
		t.Fatalf("post %s: %v", paymentRef, err)
	}
}

func insertReturnLine(t *testing.T, st *Store, bank, entryRef string, sequence int,
	amountMinor int64, reason string,
) int64 {
	t.Helper()
	var statementID, lineID int64
	err := st.QueryRow(t.Context(), `INSERT INTO bank_statement
		(bank_account, sequence_no, statement_on, file_sha256, opening_balance_minor, closing_balance_minor)
		VALUES ($1,$2,'2026-02-28',$3,0,0) RETURNING id`,
		bank, sequence, fmt.Sprintf("%064x", sequence)).Scan(&statementID)
	if err != nil {
		t.Fatal(err)
	}
	err = st.QueryRow(t.Context(), `INSERT INTO bank_statement_line
		(statement_id, bank_account, sequence_no, entry_reference, value_on, amount_minor, return_reason_code)
		VALUES ($1,$2,$3,$4,'2026-02-16',$5,$6) RETURNING id`,
		statementID, bank, sequence, entryRef, amountMinor, reason).Scan(&lineID)
	if err != nil {
		t.Fatal(err)
	}
	return lineID
}

func problemReportV2(paymentRef, lineRef string) *paymentcontract.PaymentProblemReported {
	report := &paymentcontract.PaymentProblemReported{
		PaymentReference: paymentRef, StatementLineReference: lineRef,
		Problem: paymentcontract.Problem{Class: "dishonoured", SourceParty: "taxpayer"},
	}
	*report.Marker() = domain.PayloadSchema{SchemaID: paymentcontract.SchemaPaymentProblemReported, SchemaVersion: 2}
	return report
}

func TestBankReturnVerifiesMatchingLineWithoutOfficer(t *testing.T) {
	t.Parallel()
	f := newBankReturnFixture(t, true)
	f.post(t, "PAY-RETURN", 150000, "")
	lineID := insertReturnLine(t, f.st, matchBank, "E-RETURN", 1, -150000, problemReturnReason)
	lineRef := strconv.FormatInt(lineID, 10)
	if err := f.receiver.Receive(t.Context(), "return-1", problemReportV2("PAY-RETURN", lineRef)); err != nil {
		t.Fatal(err)
	}
	checkAutoReversed(t, f, "PAY-RETURN", lineRef)
	if len(*f.applied) != 1 || (*f.applied)[0].Message != paymentcontract.ActionPaymentProblemReported {
		t.Fatalf("applied instructions = %+v", *f.applied)
	}
	if err := f.receiver.Receive(t.Context(), "return-retry", problemReportV2("PAY-RETURN", lineRef)); err != nil {
		t.Fatal(err)
	}
	checkProblemCount(t, f, 1)
}

func checkAutoReversed(t *testing.T, f bankReturnFixture, payment, lineRef string) {
	t.Helper()
	var problemRef, state, decidedBy, receiptState string
	var revision int
	err := f.st.QueryRow(t.Context(), `SELECT p.problem_reference,p.state,p.decided_by,p.revision,r.state
		FROM problem_payment p JOIN receipt r ON r.id=p.receipt_id
		WHERE r.payment_reference=$1`, payment).
		Scan(&problemRef, &state, &decidedBy, &revision, &receiptState)
	if err != nil || state != problemReversed || decidedBy != string(systemProblemVerifier) ||
		revision != 3 || receiptState != problemReversed {
		t.Fatalf("auto verified problem = %s/%s/%s/%d/%s, %v",
			problemRef, state, decidedBy, revision, receiptState, err)
	}
	var entries, reversed bool
	err = f.st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM ledger_entry WHERE kind='payment_reversal')=1,
		(SELECT count(*) FROM ledger_entry WHERE kind='dishonour_penalty')=1
		AND (SELECT count(*) FROM accounting.outbox
			WHERE event_type='io.civiclevy.accounting.payment_reversed')=1`).Scan(&entries, &reversed)
	if err != nil || !reversed {
		t.Fatalf("reversal entries = %v, %v", entries, err)
	}
	history, err := audit.ReadHistory(t.Context(), f.st, problemRef)
	if err != nil || len(history) != 3 || history[1].Actor != string(systemProblemVerifier) ||
		history[1].NextState != problemVerified || history[2].NextState != problemReversed ||
		history[2].Actor != string(systemProblemVerifier) {
		t.Fatalf("problem history = %+v, %v", history, err)
	}
	for _, entry := range history {
		if entry.BasisReference != lineRef || entry.Metadata[statementLineReferenceKey] != lineRef {
			t.Fatalf("history does not name evidence line %s: %+v", lineRef, entry)
		}
	}
}

func TestBankReturnSharedEntryReversesBothReceipts(t *testing.T) {
	t.Parallel()
	f := newBankReturnFixture(t, true)
	f.post(t, "PAY-SHARE-1", 70000, "E-SHARED")
	f.post(t, "PAY-SHARE-2", 30000, "E-SHARED")
	lineID := insertReturnLine(t, f.st, matchBank, "E-SHARED", 1, -100000, problemReturnReason)
	lineRef := strconv.FormatInt(lineID, 10)
	for i, payment := range []string{"PAY-SHARE-1", "PAY-SHARE-2"} {
		if err := f.receiver.Receive(t.Context(), fmt.Sprintf("shared-%d", i),
			problemReportV2(payment, lineRef)); err != nil {
			t.Fatal(err)
		}
	}
	for _, payment := range []string{"PAY-SHARE-1", "PAY-SHARE-2"} {
		var state, receiptState string
		err := f.st.QueryRow(t.Context(), `SELECT p.state,r.state FROM problem_payment p
			JOIN receipt r ON r.id=p.receipt_id WHERE r.payment_reference=$1`, payment).
			Scan(&state, &receiptState)
		if err != nil || state != problemReversed || receiptState != problemReversed {
			t.Fatalf("%s = %s/%s, %v", payment, state, receiptState, err)
		}
	}
	if got := countReversalEntries(t, f.st); got != 2 {
		t.Fatalf("reversals = %d, want 2", got)
	}
}

func TestBankReturnRequiresMatchingEvidence(t *testing.T) {
	t.Parallel()
	f := newBankReturnFixture(t, true)
	const reason = problemReturnReason
	for i, tc := range []struct {
		name       string
		receipt    int64
		lineAmount int64
		lineBank   string
		lineReason string
		lineRef    string
		class      string
		noLine     bool
	}{
		{name: "wrong amount", receipt: 100000, lineAmount: -90000, lineBank: matchBank, lineReason: reason},
		{name: "credit line", receipt: 100000, lineAmount: 100000, lineBank: matchBank, lineReason: reason},
		{name: "no return reason", receipt: 100000, lineAmount: -100000, lineBank: matchBank, lineReason: " "},
		{name: "other bank account", receipt: 100000, lineAmount: -100000, lineBank: refundBank, lineReason: reason},
		{name: "missing line", receipt: 100000, lineRef: "999999", noLine: true},
		{name: "invalid line reference", receipt: 100000, lineRef: "not-a-line", noLine: true},
		{name: "other class", receipt: 100000, lineAmount: -100000, lineBank: matchBank, lineReason: reason, class: "unclaimed"},
	} {
		payment := fmt.Sprintf("PAY-MISMATCH-%d", i)
		f.post(t, payment, tc.receipt, fmt.Sprintf("E-MISMATCH-%d", i))
		lineRef := tc.lineRef
		if !tc.noLine {
			id := insertReturnLine(t, f.st, tc.lineBank, fmt.Sprintf("E-MISMATCH-%d", i), i+1,
				tc.lineAmount, tc.lineReason)
			lineRef = strconv.FormatInt(id, 10)
		}
		report := problemReportV2(payment, lineRef)
		if tc.class != "" {
			report.Class = tc.class
		}
		if err := f.receiver.Receive(t.Context(), fmt.Sprintf("mismatch-%d", i), report); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var state, receiptState, decidedBy string
		var revision int
		err := f.st.QueryRow(t.Context(), `SELECT p.state,p.revision,coalesce(p.decided_by,''),r.state
			FROM problem_payment p JOIN receipt r ON r.id=p.receipt_id
			WHERE r.payment_reference=$1`, payment).Scan(&state, &revision, &decidedBy, &receiptState)
		if err != nil || state != problemReported || revision != 1 || decidedBy != "" || receiptState != "applied" {
			t.Fatalf("%s: problem = %s/%d/%s/%s, %v", tc.name, state, revision, decidedBy, receiptState, err)
		}
	}
	if got := countReversalEntries(t, f.st); got != 0 {
		t.Fatalf("mismatched evidence posted %d reversals", got)
	}
}

func TestBankReturnSwitchOffWaitsForOfficer(t *testing.T) {
	t.Parallel()
	f := newBankReturnFixture(t, false)
	f.post(t, "PAY-MANUAL", 100000, "E-MANUAL")
	lineID := insertReturnLine(t, f.st, matchBank, "E-MANUAL", 1, -100000, problemReturnReason)
	lineRef := strconv.FormatInt(lineID, 10)
	if err := f.receiver.Receive(t.Context(), "off-1", problemReportV2("PAY-MANUAL", lineRef)); err != nil {
		t.Fatal(err)
	}
	var problemRef, state, receiptState string
	err := f.st.QueryRow(t.Context(), `SELECT p.problem_reference,p.state,r.state
		FROM problem_payment p JOIN receipt r ON r.id=p.receipt_id
		WHERE r.payment_reference=$1`, "PAY-MANUAL").Scan(&problemRef, &state, &receiptState)
	if err != nil || state != problemReported || receiptState != "applied" ||
		countReversalEntries(t, f.st) != 0 {
		t.Fatalf("switch off problem = %s/%s/%s, %v", problemRef, state, receiptState, err)
	}
	broken := f.receiver
	broken.Movements, _ = NewService(func(string) bool { return true }, MovementHandler{
		Kind: paymentReversalKind, Handle: func(context.Context, MovementInstruction) error {
			return errors.New("reversal stopped")
		},
	})
	if err := f.st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		p, err := readProblem(ctx, tx, problemRef, "office")
		if err != nil {
			return err
		}
		_, err = broken.verifyAndReverse(ctx, tx, p, audit.Event{})
		return err
	}); err == nil {
		t.Fatal("failed reversal was accepted")
	}
	reviewer := auth.Principal{ID: "reviewer", Roles: []auth.Role{officer}, Office: "office", Offices: []auth.Office{"office"}}
	verified, err := f.requests.changeProblem(t.Context(), problemChange{
		actor: reviewer, correlation: "verify", reference: problemRef,
		decision: problemDecision{Revision: 1, Decision: "verify"},
	})
	if err != nil || verified.State != problemReversed || countReversalEntries(t, f.st) != 1 {
		t.Fatalf("officer verification = %+v, %v", verified, err)
	}
	if err := f.st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := f.receiver.verifyAndReverse(ctx, tx, problemPayment{}, audit.Event{})
		return err
	}); err == nil {
		t.Fatal("missing problem was verified")
	}
}

func checkProblemCount(t *testing.T, f bankReturnFixture, want int) {
	t.Helper()
	var count int
	if err := f.st.QueryRow(t.Context(), `SELECT count(*) FROM problem_payment`).Scan(&count); err != nil || count != want {
		t.Fatalf("problem count = %d, %v; want %d", count, err, want)
	}
}

func countReversalEntries(t *testing.T, st *Store) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM ledger_entry WHERE kind=$1`,
		paymentReversalKind).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestReturnLineVerifiesCriteria(t *testing.T) {
	t.Parallel()
	line := problemEvidenceLine{bankAccount: matchBank, amountMinor: -100000, returnReason: problemReturnReason}
	for _, tc := range []struct {
		name    string
		account string
		want    int64
		line    problemEvidenceLine
	}{
		{"matches", matchBank, 100000, line},
		{"wrong account", refundBank, 100000, line},
		{"credit", matchBank, 100000, problemEvidenceLine{matchBank, 100000, problemReturnReason}},
		{"blank reason", matchBank, 100000, problemEvidenceLine{matchBank, -100000, " "}},
		{"wrong amount", matchBank, 100000, problemEvidenceLine{matchBank, -90000, problemReturnReason}},
	} {
		if got := returnLineVerifies(tc.account, tc.want, tc.line); got != (tc.name == "matches") {
			t.Errorf("%s: got %t", tc.name, got)
		}
	}
}

func TestReturnReportEligibleAndLineReference(t *testing.T) {
	t.Parallel()
	enabled := &countrypack.Pack{}
	enabled.Accounting.BankReconciliation.BankReturnVerifies = true
	report := problemReportV2("PAY-1", "41")
	if !returnReportEligible(enabled, report) || returnReportEligible(nil, report) ||
		returnReportEligible(enabled, &paymentcontract.PaymentProblemReported{Problem: report.Problem, StatementLineReference: "41"}) ||
		returnReportEligible(enabled, problemReportV2("PAY-1", " ")) {
		t.Fatal("eligibility rules mismatch")
	}
	disabled := &countrypack.Pack{}
	if returnReportEligible(disabled, report) {
		t.Fatal("disabled switch was eligible")
	}
	for _, tc := range []struct {
		raw string
		id  int64
		ok  bool
	}{
		{"41", 41, true}, {" 7 ", 7, true}, {"0", 0, false}, {"-1", 0, false},
		{"x", 0, false}, {"", 0, false},
	} {
		if id, ok := parseStatementLineReference(tc.raw); id != tc.id || ok != tc.ok {
			t.Errorf("parse %q = %d/%t", tc.raw, id, ok)
		}
	}
}

func TestProblemReceiverConstructorAndMissingMovements(t *testing.T) {
	t.Parallel()
	if _, err := NewProblemReceiver(nil, nil, nil, nil); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unconfigured constructor = %v", err)
	}
	empty := &countrypack.Pack{}
	st := accountStore(t)
	c := clock.NewFixedClock(time.Date(2026, 2, 16, 12, 0, 0, 0, time.UTC))
	if _, err := NewProblemReceiver(st, empty, c, nil); err == nil {
		t.Fatal("empty pack built a problem receiver")
	}
	receiver := ProblemReceiver{}
	if _, err := receiver.verifyAndReverse(t.Context(), nil, problemPayment{}, audit.Event{}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("missing movements = %v", err)
	}
	var fallback int64
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		fallback, err = receiptEvidenceAmount(ctx, tx,
			problemReceipt{id: 999999, amountMinor: 1234, bankAccount: matchBank})
		return err
	})
	if err != nil || fallback != 1234 {
		t.Fatalf("missing cash line evidence = %d, %v", fallback, err)
	}
}
