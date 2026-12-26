package accounting

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	waiverAboveOpen  = "waiver_above_open"
	waiverAmountPath = "/amount"
	waiverRoute      = "/api/v1/liabilities/LIAB-42/waivers"
	penaltyShare     = `{"component":"LPPEN","share":"0.8"}`
	firstWaiver      = "26P2000001"
)

func waiverSetup(t *testing.T, component string, minor int64) (requestFixture, chargeFixture) {
	t.Helper()
	p := newChargeFixture(t)
	p.request.Component = component
	p.postCharge(t, minor)
	if _, err := p.store.Exec(t.Context(), "INSERT INTO registration_view VALUES ('reg-1','vat','tp-1','A','active','active',1)"); err != nil {
		t.Fatal(err)
	}
	s := NewRequests(p.store, p.pack, p.clock)
	h, err := s.OfficerHandler()
	if err != nil {
		t.Fatal(err)
	}
	return requestFixture{service: s, handler: h, maker: checker("maker", officer)}, p
}

func saveWaiver(t *testing.T, f requestFixture, body string) Request {
	t.Helper()
	var draft Request
	raw := f.call(t, f.maker, waiverRoute, body, 200, "")
	if err := json.Unmarshal([]byte(raw), &draft); err != nil || draft.State != draftState || draft.Kind != "waiver" || draft.Taxpayer != "tp-1" {
		t.Fatal(raw)
	}
	return draft
}

func TestWaiverKeepsPenaltyAndPostsOneRemission(t *testing.T) {
	t.Parallel()
	f, p := waiverSetup(t, "LPPEN", 500000)
	f.key = "waive-penalty"
	d := saveWaiver(t, f, penaltyShare)
	if replay := saveWaiver(t, f, penaltyShare); replay.Reference != d.Reference || d.Amount != "4000.00" {
		t.Fatal(replay)
	}
	f.key = ""
	path := RequestsPath + d.Reference
	f.submitVoucher(t, path, revOne, firstWaiver)
	f.assertCounts(t, 0, 1)
	f.key = "approve-waiver"
	for range 2 {
		f.call(t, checker(firstSigner, supervisorRole), path+decisionPath, approveTwo, 200, "")
	}
	f.assertCounts(t, 1, 2)
	f.assertRequest(t, f.maker, path, completedState, 4, "4000.00")
	ctx := t.Context()
	var ok bool
	err := p.store.QueryRow(ctx, `SELECT
		array_agg(e.kind ORDER BY l.id)=ARRAY['late_payment_penalty','waiver']
		AND array_agg(l.side ORDER BY l.id)=ARRAY['debit','credit']
		AND array_agg(l.amount_minor ORDER BY l.id)=ARRAY[500000,400000]::bigint[]
		AND (SELECT debit_minor-credit_minor FROM liability_balance WHERE liability_id=42 AND component='LPPEN')=100000
		AND (SELECT posted_minor FROM charge WHERE liability_id=42)=500000
		AND EXISTS (SELECT FROM ledger_entry w JOIN ledger_line x ON w.id=x.entry_id
			WHERE w.kind='waiver' AND w.business_reference=$1 AND x.side='debit'
			AND x.ledger_account='5100' AND x.account_id IS NULL AND x.amount_minor=400000)
		FROM ledger_line l JOIN ledger_entry e ON e.id=l.entry_id
		WHERE l.liability_id=42 AND l.component='LPPEN' AND l.ledger_account='1120'`, d.Reference).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("penalty and waiver statement lines = %v, %v", ok, err)
	}
	checkLiabilityProjection(t, p.store)
	if err := jobWorker(t, p.store, p.clock.Now()).ExtendPeriodTotals(ctx, p.pack); err != nil {
		t.Fatal(err)
	}
	got := p.inquire(t, "1120", februaryInquiry, 200)
	if len(got.Journals) != 2 || got.Journals[1].Voucher != firstWaiver || len(got.Subsidiary) != 1 || got.Subsidiary[0].Balance != "1000.00" {
		t.Fatalf("receivable = %+v", got)
	}
}

func TestWaiverSubmissionRefusals(t *testing.T) {
	t.Parallel()
	f, _ := waiverSetup(t, "LFPEN", 500000)
	for _, tc := range []struct{ body, reason, pointer string }{
		{`{"component":"TAXLB","amount":"1"}`, "component_not_waivable", "/component"},
		{`{"component":"LFPEN","amount":"5000.01"}`, waiverAboveOpen, waiverAmountPath},
		{`{"component":"INTRES","amount":"1"}`, waiverAboveOpen, waiverAmountPath},
		{`{"component":"LFPEN","share":"1.00001"}`, waiverAboveOpen, waiverAmountPath},
		{`{"component":"LFPEN","share":"0.1","amount":"1"}`, string(domain.CodeInvalid), waiverAmountPath},
		{`{"component":"LFPEN","share":"abc"}`, string(domain.CodeInvalid), "/share"},
		{`{"component":"LFPEN","amount":"0"}`, string(domain.CodeInvalid), waiverAmountPath},
	} {
		d := saveWaiver(t, f, tc.body)
		path := RequestsPath + d.Reference
		got := f.call(t, f.maker, path+submitPath, revOne, 422, tc.reason)
		if !strings.Contains(got, `"pointer":"`+tc.pointer+`"`) {
			t.Fatal(got)
		}
		f.call(t, f.maker, path+cancelPath, revOne, 200, "")
	}
	f.assertCounts(t, 0, 1)
}

func TestWaiverFinalVoteRechecksInterestAndRollsBack(t *testing.T) {
	t.Parallel()
	f, p := waiverSetup(t, "INTRES", 1000)
	d := saveWaiver(t, f, `{"component":"INTRES","amount":"8.00"}`)
	path := RequestsPath + d.Reference
	f.submitVoucher(t, path, revOne, firstWaiver)
	p.postCharge(t, 799)
	signer := checker(firstSigner, supervisorRole)
	f.call(t, signer, path+decisionPath, approveTwo, 422, waiverAboveOpen)
	f.assertCounts(t, 0, 2)
	f.assertRequest(t, f.maker, path, pendingReview, 2, "8.00")
	p.postCharge(t, 800)
	f.call(t, signer, path+decisionPath, approveTwo, 200, "")
	f.assertCounts(t, 1, 4)
	excess := saveWaiver(t, f, `{"component":"INTRES","amount":"0.01"}`)
	f.call(t, f.maker, RequestsPath+excess.Reference+submitPath, revOne, 422, waiverAboveOpen)
}

func TestWaiverEditRoundsAtPackScaleAndFollowsLiabilityOffice(t *testing.T) {
	t.Parallel()
	f, p := waiverSetup(t, "LPPEN", 5)
	f.call(t, f.maker, waiverRoute, `{"open_amount":"10.00"}`, 400, "")
	f.call(t, f.maker, waiverRoute, revOne, 422, string(domain.CodeInvalid))
	f.call(t, checker(firstSigner, supervisorRole), waiverRoute, "{}", 403, "role_missing")
	d := saveWaiver(t, f, "{}")
	path := RequestsPath + d.Reference
	edit := `{"request_reference":"` + d.Reference + `","revision":1,"component":"LPPEN","share":"0.5"}`
	f.call(t, checker("another", officer), waiverRoute, edit, 404, "")
	f.call(t, f.maker, "/api/v1/liabilities/LIAB-43/waivers", edit, 404, "")
	f.key = "edit-waiver"
	edited := saveWaiver(t, f, edit)
	if edited.Amount != "0.03" || edited.Revision != 2 {
		t.Fatal(edited)
	}
	f.key = ""
	f.call(t, f.maker, waiverRoute, edit, 409, "revision_conflict")
	p.postCharge(t, 10)
	f.submitVoucher(t, path, revTwo, firstWaiver)
	f.assertRequest(t, f.maker, path, pendingReview, 3, "0.03")
	if _, err := p.store.Exec(t.Context(), `UPDATE registration_view SET office='B';
		INSERT INTO registration_view VALUES ('reg-2','vat','tp-1','A','active','active',1)`); err != nil {
		t.Fatal(err)
	}
	f.call(t, f.maker, path, "", 404, "")
	f.queue(t, f.maker)
	f.key = "edit-waiver"
	f.call(t, f.maker, waiverRoute, edit, 404, "")
}

func TestWaiverShareRoundingAndEligibility(t *testing.T) {
	t.Parallel()
	p := acctest.New(t).Pack
	p.Rounding = domain.HalfEven
	w := waiver{Open: "0.05", waiverForm: waiverForm{Share: "0.5"}}
	for _, component := range []string{"LRPEN", "RPPIN", "INTRES"} {
		w.Component = component
		got, err := w.amount(p)
		if err != nil || got.MinorUnits() != 2 {
			t.Fatalf("%s half-even share = %v, %v", component, got, err)
		}
	}
	for _, open := range []string{"0.00", "0.01"} {
		w.Open = open
		if _, err := w.amount(p); err == nil {
			t.Fatalf("accepted zero result for %s", open)
		}
	}
}
