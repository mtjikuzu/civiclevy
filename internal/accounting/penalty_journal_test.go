package accounting

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
)

const (
	liabilityPenalties = "/api/v1/liabilities/LIAB-42/penalties"
	penaltyVoucher     = "26P1000001"
	penaltyEvidence    = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

func penaltyBody() acctest.Payload {
	return acctest.Payload{"penalty_kind": "late_registration", "amount": "500.00", "basis": "0.00", "evidence_sha256": penaltyEvidence}
}

func savePenalty(t *testing.T, f requestFixture, route string, body acctest.Payload) Request {
	t.Helper()
	got := f.call(t, f.maker, route, adjustmentJSON(t, body), 200, "")
	var draft Request
	if err := json.Unmarshal([]byte(got), &draft); err != nil || draft.Kind != "penalty" || draft.State != draftState || draft.Taxpayer != "tp-1" || draft.VoucherNumber != "" {
		t.Fatal(got)
	}
	return draft
}

func TestPenaltySubmissionChecksPackCapBasisAndEvidence(t *testing.T) {
	t.Parallel()
	f, p, _ := adjustmentSetup(t)
	for _, tc := range []struct{ field, value, reason string }{
		{"amount", "500.01", "amount_above_cap"},
		{"amount", "0", "invalid"},
		{"amount", "5.001", "invalid"},
		{"basis", "-1", "invalid"},
		{"evidence_sha256", "", "evidence_required"},
		{"penalty_kind", "unknown", "penalty_kind_unknown"},
	} {
		body := penaltyBody()
		body[tc.field] = tc.value
		d := savePenalty(t, f, liabilityPenalties, body)
		got := f.call(t, f.maker, RequestsPath+d.Reference+submitPath, revOne, 422, tc.reason)
		if !strings.Contains(got, `"pointer":"/`+tc.field+`"`) {
			t.Fatal(got)
		}
	}
	f.assertCounts(t, 0, 0)
	p.openSecondAccount(t)
	f.call(t, f.maker, "/api/v1/liabilities/LIAB-43/penalties", "{}", 404, "")
	f.call(t, f.maker, liabilityPenalties, revOne, 422, "invalid")
	f.call(t, f.maker, liabilityPenalties, `{"account_reference":"ACC-2"}`, 400, "")
}

func TestPenaltyUnderpaymentUsesReviewedBasisAndLiability(t *testing.T) {
	t.Parallel()
	f, p, _ := adjustmentSetup(t)
	body := penaltyBody()
	body["penalty_kind"] = "underpayment"
	body["basis"] = "499.99"
	d := savePenalty(t, f, liabilityPenalties, body)
	path := RequestsPath + d.Reference
	f.call(t, f.maker, path+submitPath, revOne, 422, "amount_above_cap")
	body["basis"], body["revision"], body["request_reference"] = "750.00", 1, d.Reference
	f.call(t, f.maker, "/api/v1/liabilities/"+p.account.Reference+"/penalties", adjustmentJSON(t, body), 404, "")
	savePenalty(t, f, liabilityPenalties, body)
	f.submitVoucher(t, path, revTwo, penaltyVoucher)
	f.call(t, checker(firstSigner, supervisorRole), path+decisionPath, approveThree, 200, "")
	f.assertCounts(t, 1, 1)
	var ok bool
	err := p.store.QueryRow(t.Context(), `SELECT c.liability_id=42 AND c.basis_minor=75000 AND NOT c.capped
        AND c.posted_minor=50000 AND c.due_minor=50000 AND j.evidence_sha256=$1
        AND j.reason_code='underpayment' AND j.voucher_number=$2 AND e.kind='penalty'
        FROM charge c JOIN ledger_entry e ON e.id=c.entry_id JOIN ledger_journal j ON j.id=e.journal_id`, penaltyEvidence, penaltyVoucher).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("imposition = %v, %v", ok, err)
	}
}

func TestAccountPenaltyRechecksCapAndPostsOnce(t *testing.T) {
	t.Parallel()
	f, p, _ := adjustmentSetup(t)
	route := "/api/v1/liabilities/" + p.account.Reference + "/penalties"
	body := penaltyBody()
	f.key = "penalty-draft"
	d := savePenalty(t, f, route, body)
	if replay := savePenalty(t, f, route, body); replay.Reference != d.Reference {
		t.Fatal(replay)
	}
	f.key = ""
	path := RequestsPath + d.Reference
	f.submitVoucher(t, path, revOne, penaltyVoucher)
	var capPolicy *string
	for i, policy := range p.pack.Accounting.Penalties {
		if policy.Kind == body["penalty_kind"] {
			capPolicy = &p.pack.Accounting.Penalties[i].CapAmount
		}
	}
	if capPolicy == nil {
		t.Fatal("missing late registration cap")
	}
	original := *capPolicy
	*capPolicy = "499.99"
	signer := checker(firstSigner, supervisorRole)
	f.call(t, signer, path+decisionPath, approveTwo, 422, "amount_above_cap")
	f.assertCounts(t, 0, 0)
	*capPolicy = original
	f.key = "approve-penalty"
	for range 2 {
		f.call(t, signer, path+decisionPath, approveTwo, 200, "")
	}
	f.assertCounts(t, 1, 1)
	if _, err := p.store.Exec(t.Context(), `UPDATE registration_view SET office='B';
        INSERT INTO registration_view VALUES ('reg-2','vat','tp-1','A','active','active',1)`); err != nil {
		t.Fatal(err)
	}
	f.key = "penalty-draft"
	f.call(t, f.maker, route, adjustmentJSON(t, body), 404, "")
	f.call(t, f.maker, path, "", 404, "")
}
