package accounting

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	verifyProblem    = `{"decision":"verify","revision":1}`
	fraudReport      = `{"class":"fraudulent","source_party":"taxpayer"}`
	verificationPath = "/verification"
)

func problemResult(t *testing.T, raw, state string) problemPayment {
	t.Helper()
	var p problemPayment
	if err := json.Unmarshal([]byte(raw), &p); err != nil || p.Reference == "" || p.State != state {
		t.Fatalf("want %s, got %s (%v)", state, raw, err)
	}
	return p
}

func TestProblemPayment(t *testing.T) {
	t.Parallel()
	r := newReceiptFixture(t, nil)
	if err := r.deliver(t, "cleared", r.ClearedPayment("PAY-40", 10000)); err != nil {
		t.Fatal(err)
	}
	s := NewRequests(r.st, r.Pack, r.Clock)
	h, err := s.OfficerHandler()
	if err != nil {
		t.Fatal(err)
	}
	maker := auth.Principal{ID: "reporter", Roles: []auth.Role{officer}, Office: "office", Offices: []auth.Office{"office"}}
	other := maker
	other.ID = "reviewer"
	f := requestFixture{service: s, handler: h, maker: maker, other: other}
	var receipt string
	if err := r.st.QueryRow(t.Context(), `SELECT receipt_reference FROM receipt`).Scan(&receipt); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/receipts/" + receipt + "/problem-reports"
	// Exercise the whole lifecycle against one receipt, ending with the reversal guard.
	checkProblemAttribution(t, f, path)
	checkFraudReport(t, f, path)
	checkProblemClosure(t, f, path)
	checkProblemEvidence(t, r)
	checkReversedReceipt(t, f, path)
}

func checkProblemAttribution(t *testing.T, f requestFixture, path string) {
	t.Helper()
	maker := f.maker
	raw := f.call(t, maker, path, `{"class":"dishonoured"}`, 422, "source_party_required")
	if !strings.Contains(raw, "/source_party") {
		t.Fatal(raw)
	}
	raw = f.call(t, maker, path, `{"class":"bad","source_party":"authority"}`, 422, "class_unknown")
	if !strings.Contains(raw, "/class") {
		t.Fatal(raw)
	}
	f.call(t, maker, path, `{"extra":1}`, 400, "")
	f.call(t, checker("elsewhere", officer), path, fraudReport, 404, "")
	f.call(t, checker("outsider", auth.RoleApplicant), path, fraudReport, 403, "")
}

func checkProblemClosure(t *testing.T, f requestFixture, path string) {
	t.Helper()
	maker, other := f.maker, f.other
	report := problemResult(t, f.call(t, maker, path, `{"class":"unclaimed","source_party":"authority"}`, 200, ""), problemReported)
	verify := ProblemPaymentsPath + report.Reference + verificationPath
	f.call(t, other, verify, `{"decision":"close","revision":1,"reason":" "}`, 422, "reason_required")
	f.call(t, other, verify, `{"decision":"accept","revision":1}`, 422, "invalid")
	f.call(t, other, verify, `{"decision":"close"}`, 422, "invalid")
	p := problemResult(t, f.call(t, other, verify, `{"decision":"close","revision":1,"reason":" resolved "}`, 200, ""), problemClosed)
	if p.Reason != "resolved" || p.AuditReferral || p.DecidedBy != other.ID {
		t.Fatal(p)
	}
}

func checkFraudReport(t *testing.T, f requestFixture, path string) {
	t.Helper()
	f.key = "fraud"
	raw := f.call(t, f.maker, path, fraudReport, 200, "")
	p := problemResult(t, raw, problemReported)
	if got := f.call(t, f.maker, path, fraudReport, 200, ""); got != raw {
		t.Fatalf("replay = %s", got)
	}
	f.call(t, checker(f.maker.ID, officer), path, fraudReport, 403, "")
	f.call(t, checker(f.maker.ID, auth.RoleApplicant), path, fraudReport, 403, "")
	f.key = ""
	detail := ProblemPaymentsPath + p.Reference
	verify := detail + verificationPath
	f.call(t, f.maker, verify, verifyProblem, 403, "reporter_is_verifier")
	f.call(t, f.maker, verify, `{"decision":"close","revision":1,"reason":"error"}`, 403, "reporter_is_verifier")
	f.call(t, f.other, verify, `{"decision":"verify","revision":2}`, 409, "revision_conflict")
	f.call(t, checker("elsewhere", officer), verify, verifyProblem, 404, "")
	reviewer := f.other
	reviewer.Roles = []auth.Role{supervisorRole}
	f.key = "check"
	for range 2 {
		verified := problemResult(t, f.call(t, reviewer, verify, verifyProblem, 200, ""), problemVerified)
		if !verified.AuditReferral || verified.Revision != 2 {
			t.Fatal(verified)
		}
	}
	f.key = ""
	f.call(t, reviewer, verify, `{"decision":"verify","revision":2}`, 409, "invalid_state")
	saved := problemResult(t, f.call(t, f.maker, detail, "", 200, ""), problemVerified)
	if !saved.AuditReferral || saved.DecidedBy != reviewer.ID || saved.ReportedBy != f.maker.ID {
		t.Fatal(saved)
	}
	f.call(t, checker("elsewhere", officer), detail, "", 404, "")
	history, err := audit.ReadHistory(t.Context(), f.service.store, p.Reference)
	if err != nil || len(history) != 2 || history[0].NextState != problemReported || history[1].NextState != problemVerified {
		t.Fatalf("problem history = %+v, %v", history, err)
	}
}

func checkProblemEvidence(t *testing.T, r receiptFixture) {
	t.Helper()
	receiver := ProblemReceiver{Store: r.st, Clock: r.Clock}
	msg := &paymentcontract.PaymentProblemReported{PaymentReference: "missing", Problem: paymentcontract.Problem{Class: "written_back", SourceParty: "authority"}}
	if err := receiver.Receive(t.Context(), "", msg); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatal(err)
	}
	if err := receiver.Receive(t.Context(), "early", msg); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal(err)
	}
	msg.PaymentReference = "PAY-40"
	for _, id := range []string{"first", "retry"} {
		if err := receiver.Receive(t.Context(), id, msg); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	err := r.st.QueryRow(t.Context(), `SELECT count(*) FROM problem_payment WHERE reported_by=$1`, paymentcontract.Source).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("Payments reports = %d, %v", count, err)
	}
}

func checkReversedReceipt(t *testing.T, f requestFixture, path string) {
	t.Helper()
	p := problemResult(t, f.call(t, f.maker, path, fraudReport, 200, ""), problemReported)
	// Model an existing reversal link without exercising a reversal writer.
	_, err := f.service.store.Exec(t.Context(), `INSERT INTO ledger_entry
		(journal_id,source,kind,business_reference,content_sha256,effective_on,currency,nil,reverses_entry_id)
		SELECT journal_id,source,'payment_reversal','reversed',content_sha256,effective_on,currency,true,id
		FROM ledger_entry WHERE kind='payment'`)
	if err != nil {
		t.Fatal(err)
	}
	f.call(t, f.maker, path, fraudReport, 409, "receipt_already_reversed")
	f.call(t, f.other, ProblemPaymentsPath+p.Reference+verificationPath, verifyProblem, 409, "receipt_already_reversed")
}
