package accounting

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/auth"
)

func adjustmentSetup(t *testing.T) (requestFixture, postingFixture, string) {
	t.Helper()
	f, p := officerPostingSetup(t)
	return f, p, "/api/v1/taxpayer-accounts/" + p.account.Reference + "/adjustments"
}

func officerPostingSetup(t *testing.T, kinds ...string) (requestFixture, postingFixture) {
	t.Helper()
	p := newPostingFixture(t, kinds...)
	if _, err := p.store.Exec(t.Context(), "INSERT INTO registration_view VALUES ('reg-1','vat','tp-1','A','active','active',1)"); err != nil {
		t.Fatal(err)
	}
	s := NewRequests(p.store, p.pack, p.clock)
	handler, err := s.OfficerHandler()
	if err != nil {
		t.Fatal(err)
	}
	f := requestFixture{service: s, handler: handler, maker: checker("maker", officer)}
	return f, p
}

func adjustmentJSON(t *testing.T, payload acctest.Payload) string {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func adjustmentDraft(t *testing.T, f requestFixture, route string, payload acctest.Payload) Request {
	t.Helper()
	var draft Request
	got := f.call(t, f.maker, route, adjustmentJSON(t, payload), 200, "")
	if err := json.Unmarshal([]byte(got), &draft); err != nil || draft.State != draftState || draft.Kind != exampleKind || draft.Taxpayer != "tp-1" || draft.VoucherNumber != "" {
		t.Fatal(got)
	}
	return draft
}

func TestAdjustmentSubmissionRefusals(t *testing.T) {
	t.Parallel()
	f, p, route := adjustmentSetup(t)
	fx := acctest.New(t)
	p.openSecondAccount(t) // LIAB-43 belongs to the other account.
	// Even a chart refresh cannot open cash or suspense to an adjustment.
	if _, err := p.store.Exec(t.Context(), "UPDATE ledger_account SET manual_allowed=true WHERE code IN ('1030','2200')"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ field, value, reason, pointer string }{
		{"amount", "1.001", "invalid", "/lines/0/amount"},
		{"amount", "0", "invalid", "/lines/0/amount"},
		{"side", "neither", "invalid", "/lines/0/side"},
		{"amount", "10.01", "journal_unbalanced", "/lines"},
		{"ledger_account", "1030", "account_not_manual", "/lines/0/ledger_account"},
		{"ledger_account", "2200", "account_not_manual", "/lines/0/ledger_account"},
		{"evidence_sha256", "bad", "evidence_required", "/evidence_sha256"},
		{"reason_code", "unknown", "reason_code_unknown", "/reason_code"},
		{"liability_reference", "", "invalid", "/lines/0"},
		{"liability_reference", "LIAB-43", "invalid", "/lines/0"},
		{"credit_reference", "CRED-7", "invalid", "/lines/0"},
	} {
		payload := fx.OfficerRequest("LIAB-42", 1000)
		if _, ok := payload[tc.field]; ok {
			payload[tc.field] = tc.value
		} else {
			payload["lines"].([]acctest.Payload)[0][tc.field] = tc.value
		}
		draft := adjustmentDraft(t, f, route, payload)
		path := RequestsPath + draft.Reference
		got := f.call(t, f.maker, path+submitPath, revOne, 422, tc.reason)
		if !strings.Contains(got, `"pointer":"`+tc.pointer+`"`) {
			t.Fatal(got)
		}
	}
	f.call(t, auth.Principal{}, route, "{}", 401, "")
}

func TestAdjustmentApprovalPostsReviewedLinesAndEvidence(t *testing.T) {
	t.Parallel()
	f, p, route := adjustmentSetup(t)
	ctx := t.Context()
	if _, err := p.post(ctx, p.entry("original")); err != nil {
		t.Fatal(err)
	}
	payload := acctest.New(t).OfficerRequest("LIAB-42", 1000)
	lines := payload["lines"].([]acctest.Payload)
	lines[0]["amount"] = "6.50"
	payload["lines"] = []acctest.Payload{lines[1], lines[0], {"ledger_account": "5100", "side": "debit", "amount": "3.50"}}
	f.key = "first-draft"
	draft := adjustmentDraft(t, f, route, payload)
	if replay := adjustmentDraft(t, f, route, payload); replay.Reference != draft.Reference || draft.Amount != "10.00" {
		t.Fatal(replay)
	}
	f.key = ""
	path := RequestsPath + draft.Reference
	f.submitVoucher(t, path, revOne, firstVoucher)
	f.call(t, checker(firstSigner, supervisorRole), path+decisionPath, approveTwo, 200, "")
	f.assertRequest(t, f.maker, path, pendingReview, 3, "10.00")
	chief := checker(lastSigner, chiefRole)
	setManual(t, p, false)
	f.call(t, chief, path+decisionPath, approveThree, 422, "account_not_manual")
	f.assertCounts(t, 1, 1)
	setManual(t, p, true)
	f.call(t, chief, path+decisionPath, approveThree, 200, "")
	f.assertRequest(t, f.maker, path, completedState, 5, "10.00")
	f.assertCounts(t, 2, 2)
	checkAdjustmentJournal(t, p, draft.Reference, payload["evidence_sha256"].(string))
	if _, err := p.store.Exec(ctx, "UPDATE registration_view SET office='B'"); err != nil {
		t.Fatal(err)
	}
	hidden := p.inquire(t, receivableCode, februaryInquiry+"&voucher_number="+firstVoucher, 200)
	if len(hidden.Journals) != 1 || hidden.Journals[0].Reason != "" || hidden.Journals[0].Evidence != "" {
		t.Fatal("adjustment evidence visible after transfer")
	}
	handler := NewAccountHandler(p.store, p.pack, p.clock, nil, projectedOffice)
	getLedgerResource(t, handler, accountOfficer(), journalURL+hidden.Journals[0].Reference, 404, nil)
}

func setManual(t *testing.T, p postingFixture, allowed bool) {
	t.Helper()
	if _, err := p.store.Exec(t.Context(), "UPDATE ledger_account SET manual_allowed=$1 WHERE code='5100'", allowed); err != nil {
		t.Fatal(err)
	}
}

func checkAdjustmentJournal(t *testing.T, p postingFixture, ref, hash string) {
	t.Helper()
	ctx := t.Context()
	if err := jobWorker(t, p.store, p.clock.Now()).ExtendPeriodTotals(ctx, p.pack); err != nil {
		t.Fatal(err)
	}
	got := p.inquire(t, receivableCode, februaryInquiry+"&voucher_number="+firstVoucher, 200)
	if len(got.Journals) != 1 || got.Journals[0].Reference == "" || got.Journals[0].Voucher != firstVoucher ||
		got.Journals[0].Reason != "correction" || got.Journals[0].Evidence != hash {
		t.Fatalf("journal read = %+v", got.Journals)
	}
	var detail journalDetail
	handler := NewAccountHandler(p.store, p.pack, p.clock, nil, projectedOffice)
	getLedgerResource(t, handler, accountOfficer(), journalURL+got.Journals[0].Reference, 200, &detail)
	if detail.ledgerJournal != got.Journals[0] {
		t.Fatalf("journal header = %+v, want %+v", detail.ledgerJournal, got.Journals[0])
	}
	var ok bool
	err := p.store.QueryRow(ctx, `SELECT array_agg(l.ledger_account ORDER BY l.line_no)=ARRAY['1100','5100','4100']
		AND array_agg(l.amount_minor ORDER BY l.line_no)=ARRAY[650,350,1000]::bigint[]
		AND count(*) FILTER (WHERE l.liability_id=42 AND l.account_id=$2 AND l.component='TAXLB' AND l.side='debit')=1
		FROM ledger_entry e JOIN ledger_line l ON e.id=l.entry_id JOIN ledger_journal j ON j.id=e.journal_id
		WHERE e.kind='adjustment' AND e.business_reference=$1 AND j.actor=$3 AND j.journal_reference=$4`,
		ref, p.account.ID, lastSigner, got.Journals[0].Reference).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("approved lines = %v, %v", ok, err)
	}
}

func TestAdjustmentEditScopeAndCredit(t *testing.T) {
	t.Parallel()
	f, p, route := adjustmentSetup(t)
	ctx := t.Context()
	if _, err := p.post(ctx, p.payment()); err != nil {
		t.Fatal(err)
	}
	f.call(t, f.maker, route, `{"unknown":true}`, 400, "")
	f.call(t, f.maker, route, revOne, 422, "invalid")
	f.call(t, checker("reader", supervisorRole), route, "{}", 403, "role_missing")
	draft := adjustmentDraft(t, f, route, acctest.Payload{})
	path := RequestsPath + draft.Reference
	f.call(t, f.maker, path+submitPath, revOne, 422, "")
	payload := acctest.New(t).OfficerRequest("", 100)
	payload["lines"].([]acctest.Payload)[0]["credit_reference"] = "CR-7"
	payload["request_reference"], payload["revision"] = draft.Reference, 1
	edit := adjustmentJSON(t, payload)
	f.call(t, checker("another", officer), route, edit, 404, "")
	f.call(t, f.maker, route, edit, 200, "")
	f.call(t, f.maker, route, edit, 409, "revision_conflict")
	f.submitVoucher(t, path, revTwo, firstVoucher)
	f.call(t, checker(firstSigner, supervisorRole), path+decisionPath, approveThree, 200, "")
	var id int64
	if err := p.store.QueryRow(ctx, `SELECT credit_id FROM ledger_line JOIN ledger_entry ON entry_id=ledger_entry.id
		WHERE kind='adjustment' AND account_id=$1`, p.account.ID).Scan(&id); err != nil || id != 7 {
		t.Fatalf("credit = %d, %v", id, err)
	}
	f.key = "scoped-draft"
	f.call(t, f.maker, route, "{}", 200, "")
	if _, err := p.store.Exec(ctx, `UPDATE registration_view SET office='B';
		INSERT INTO registration_view VALUES ('reg-2','vat','tp-1','A','active','active',1)`); err != nil {
		t.Fatal(err)
	}
	f.call(t, f.maker, route, "{}", 404, "")
	f.call(t, f.maker, path, "", 404, "")
}
