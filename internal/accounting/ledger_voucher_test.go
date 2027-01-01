package accounting

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/auth"
)

const (
	firstReceiptVoucher   = "26RV000001"
	notLeafReason         = "account_not_leaf"
	voucherMismatchReason = "voucher_type_mismatch"
	voucherPath           = "/api/v1/ledger-vouchers"
	receiptDraft          = `{"type":"receipt","lines":[
    {"ledger_account":"4100","side":"credit","amount":"3.00"},
    {"ledger_account":"1010","side":"debit","amount":"4.00"},
    {"ledger_account":"5100","side":"credit","amount":"2.00"},
    {"ledger_account":"1030","side":"debit","amount":"1.00"}]}`
)

func voucherSetup(t *testing.T) requestFixture {
	t.Helper()
	fx := acctest.New(t)
	st := accountStore(t)
	if err := st.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := LoadChart(t.Context(), st, fx.Pack.Accounting.Chart); err != nil {
		t.Fatal(err)
	}
	s := NewRequests(st, fx.Pack, fx.Clock)
	handler, err := s.OfficerHandler()
	if err != nil {
		t.Fatal(err)
	}
	return requestFixture{service: s, handler: handler, maker: checker("maker", officer), other: checker("other", officer)}
}

func voucherDraft(t *testing.T, f requestFixture, body string) Request {
	t.Helper()
	var d Request
	result := f.call(t, f.maker, voucherPath, body, 200, "")
	if err := json.Unmarshal([]byte(result), &d); err != nil || d.Kind != "ledger_voucher" || d.Reference == "" || d.VoucherNumber != "" {
		t.Fatalf("draft = %s, %v", result, err)
	}
	return d
}

func TestPrivateVoucherQueueAvoidsJIT(t *testing.T) {
	t.Parallel()
	f := voucherSetup(t)
	voucherDraft(t, f, receiptDraft)
	// A nested account lookup used to trigger JIT compilation even when
	// the only draft was private. Check the plan without a wall-clock limit.
	var plans []struct {
		Plan struct {
			Cost float64 `json:"Total Cost"`
		}
	}
	err := f.service.store.QueryRow(t.Context(), "EXPLAIN (FORMAT JSON) "+requestWorkSQL,
		f.other.ID, f.other.Office, 0).Scan(&plans)
	if err != nil || len(plans) != 1 {
		t.Fatalf("explain private voucher queue: %v, %v", plans, err)
	}
	const defaultJITCost = 100_000
	if cost := plans[0].Plan.Cost; cost <= 0 || cost >= defaultJITCost {
		t.Fatalf("private voucher queue cost %.2f, want below PostgreSQL JIT threshold %d", cost, defaultJITCost)
	}
}

func TestLedgerVoucherPrivateDraftAndDebitFirstCompletion(t *testing.T) {
	t.Parallel()
	f := voucherSetup(t)
	f.key = "receipt-draft"
	d := voucherDraft(t, f, receiptDraft)
	if again := voucherDraft(t, f, receiptDraft); again.Reference != d.Reference {
		t.Fatal("draft duplicated on replay")
	}
	moved := f.maker
	moved.Office = "B"
	moved.Offices = []auth.Office{"B"}
	f.call(t, moved, voucherPath, receiptDraft, 403, "")
	f.key = ""
	path := RequestsPath + d.Reference
	f.queue(t, f.other)
	f.queue(t, f.maker, d.Reference)
	f.call(t, f.other, path, "", 404, "")
	f.submitVoucher(t, path, revOne, firstReceiptVoucher)
	f.call(t, checker(firstSigner, supervisorRole), path+decisionPath, approveTwo, 200, "")
	var got struct {
		State   string        `json:"state"`
		Amount  string        `json:"amount"`
		Payload ledgerVoucher `json:"payload"`
	}
	body := f.call(t, f.maker, path, "", 200, "")
	if err := json.Unmarshal([]byte(body), &got); err != nil || got.State != "completed" || got.Amount != "5.00" {
		t.Fatalf("completed = %s, %v", body, err)
	}
	var codes []string
	for _, l := range got.Payload.Lines {
		codes = append(codes, l.LedgerAccount)
	}
	if !slices.Equal(codes, []string{"1010", "1030", "4100", "5100"}) {
		t.Fatalf("detail codes = %v", codes)
	}
	var lines []string
	err := f.service.store.QueryRow(t.Context(), `SELECT array_agg(l.side || ':' || l.ledger_account || ':' || l.amount_minor || ':' || l.bank_account ORDER BY l.line_no)
        FROM ledger_journal j JOIN ledger_entry e ON e.journal_id=j.id
        JOIN ledger_line l ON l.entry_id=e.id JOIN account_chain a ON a.journal_id=j.id
        WHERE e.source='urn:civiclevy:accounting' AND e.kind='ledger_voucher' AND e.business_reference=$1
        AND j.voucher_number='26RV000001' AND a.account_id=0 AND l.account_id IS NULL`, d.Reference).Scan(&lines)
	if err != nil || !slices.Equal(lines, []string{"debit:1010:400:collections", "debit:1030:100:cash", "credit:4100:300:", "credit:5100:200:"}) {
		t.Fatalf("journal = %v, %v", lines, err)
	}
}

func twoLines(kind, debit, credit, amount string) string {
	return fmt.Sprintf(`{"type":%q,"lines":[{"ledger_account":%q,"side":"debit","amount":"1.00"},{"ledger_account":%q,"side":"credit","amount":%q}]}`, kind, debit, credit, amount)
}

func TestLedgerVoucherSubmissionGuards(t *testing.T) {
	t.Parallel()
	f := voucherSetup(t)
	const ledgerField = "/lines/0/ledger_account"
	for _, tc := range []struct{ body, reason, pointer string }{
		{twoLines(transferVoucher, "1100", "4100", "1.00"), "account_is_taxpayer_level", ledgerField},
		{twoLines(transferVoucher, "2200", "4100", "1.00"), "account_not_manual", ledgerField},
		{twoLines(transferVoucher, "1000", "4100", "1.00"), notLeafReason, ledgerField},
		{twoLines(transferVoucher, "5100", "missing", "1.00"), notLeafReason, "/lines/1/ledger_account"},
		{twoLines(transferVoucher, "5100", "4100", "1.01"), "journal_unbalanced", "/lines"},
		{twoLines(receiptVoucher, "5100", "4100", "1.00"), voucherMismatchReason, "/type"},
		{twoLines(paymentVoucher, "1010", "4100", "1.00"), voucherMismatchReason, "/type"},
		{twoLines(transferVoucher, "1010", "4100", "1.00"), voucherMismatchReason, "/type"},
		{twoLines(transferVoucher, "1010", "1010", "1.00"), voucherMismatchReason, "/type"},
	} {
		d := voucherDraft(t, f, tc.body)
		path := RequestsPath + d.Reference
		result := f.call(t, f.maker, path+submitPath, revOne, 422, tc.reason)
		if !strings.Contains(result, `"`+tc.pointer+`"`) {
			t.Fatalf("want %s, got %s", tc.pointer, result)
		}
		f.assertRequest(t, f.maker, path, draftState, 1, "1.00")
	}
}

func TestLedgerVoucherTypesPostInDistinctSeries(t *testing.T) {
	t.Parallel()
	f := voucherSetup(t)
	for _, tc := range []struct{ body, number string }{
		{twoLines(transferVoucher, "5100", "4100", "1.00"), "26TV000001"},
		{twoLines(transferVoucher, "1010", "1030", "1.00"), "26TV000002"},
		{twoLines(paymentVoucher, "5100", "1020", "1.00"), "26PV000001"},
	} {
		d := voucherDraft(t, f, tc.body)
		path := RequestsPath + d.Reference
		f.submitVoucher(t, path, revOne, tc.number)
		f.call(t, checker(firstSigner, supervisorRole), path+decisionPath, approveTwo, 200, "")
		f.assertRequest(t, f.maker, path, completedState, 4, "1.00")
	}
	f.assertCounts(t, 3, 3)
}

func TestLedgerVoucherReturnedDraftKeepsItsSeries(t *testing.T) {
	t.Parallel()
	f := voucherSetup(t)
	d := voucherDraft(t, f, receiptDraft)
	path := RequestsPath + d.Reference
	f.submitVoucher(t, path, revOne, firstReceiptVoucher)
	f.call(t, checker(firstSigner, supervisorRole), path+decisionPath, `{"revision":2,"decision":"send_back","reason":"check split"}`, 200, "")
	edit := fmt.Sprintf(`{"request_reference":%q,"revision":3,%s`, d.Reference, twoLines(paymentVoucher, "5100", "1020", "1.00")[1:])
	f.call(t, f.maker, voucherPath, edit, 200, "")
	f.call(t, f.maker, path+submitPath, `{"revision":4}`, 422, voucherMismatchReason)
}

func TestLedgerVoucherRevisionAndPostingGuard(t *testing.T) {
	t.Parallel()
	f := voucherSetup(t)
	d := voucherDraft(t, f, twoLines(paymentVoucher, "5100", "1020", "1.01"))
	edit := fmt.Sprintf(`{"request_reference":%q,"revision":1,%s`, d.Reference, receiptDraft[1:])
	f.call(t, f.other, voucherPath, edit, 404, "")
	f.call(t, f.maker, voucherPath, edit, 200, "")
	f.call(t, f.maker, voucherPath, edit, 409, "revision_conflict")
	path := RequestsPath + d.Reference
	f.submitVoucher(t, path, revTwo, firstReceiptVoucher)
	if _, err := f.service.store.Exec(t.Context(), `UPDATE ledger_account SET active=false WHERE code='4100'`); err != nil {
		t.Fatal(err)
	}
	f.call(t, checker(firstSigner, supervisorRole), path+decisionPath, approveThree, 422, notLeafReason)
	f.assertCounts(t, 0, 0)
	f.assertRequest(t, f.maker, path, pendingReview, 3, "5.00")
}

func TestLedgerVoucherRefusesInvalidDraftFields(t *testing.T) {
	t.Parallel()
	f := voucherSetup(t)
	f.call(t, f.maker, voucherPath, `{"taxpayer_reference":"tp"}`, 400, "")
	f.call(t, f.maker, voucherPath, twoLines("other", "5100", "4100", "1.00"), 422, voucherMismatchReason)
	f.call(t, f.maker, voucherPath, `{"type":"transfer"}`, 422, "journal_unbalanced")
	for _, body := range []string{
		`{"revision":1}`, `{"request_reference":"AR-1"}`,
		twoLines(transferVoucher, "5100", "4100", "0"),
		twoLines(transferVoucher, "5100", "4100", "1.001"),
		strings.Replace(receiptDraft, "debit", "other", 1),
		strings.Replace(receiptDraft, "4.00", "92233720368547758.07", 1),
	} {
		f.call(t, f.maker, voucherPath, body, 422, "invalid")
	}
	f.queue(t, f.maker)
}

func TestLedgerVoucherSeriesRequiredAtStartup(t *testing.T) {
	t.Parallel()
	f := acctest.New(t)
	types := f.Pack.Accounting.Vouchers.Types
	types["ledger_payment"] = types["ledger_receipt"]
	if _, err := NewRequests(nil, f.Pack, f.Clock).OfficerHandler(); err == nil {
		t.Fatal("duplicate voucher letters accepted")
	}
	types["ledger_payment"] = "PV"
	delete(f.Pack.Accounting.Approvals, ledgerVoucherKind)
	if _, err := NewRequests(nil, f.Pack, f.Clock).OfficerHandler(); err == nil {
		t.Fatal("missing approval schedule accepted")
	}
}
