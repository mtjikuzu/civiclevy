package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	reporterIsVerifier = "reporter_is_verifier"
	verifyProblem      = `{"decision":"verify","revision":1}`
	fraudReport        = `{"class":"fraudulent","source_party":"taxpayer"}`
	verificationPath   = "/verification"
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
	var closed []PaymentProblemClosed
	s.SetProblemClosedPublisher(func(_ context.Context, _ pgx.Tx, _ time.Time, c PaymentProblemClosed) error {
		closed = append(closed, c)
		return nil
	})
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
	checkProblemClosure(t, f, path)
	if len(closed) != 1 || closed[0].PaymentReference != "PAY-40" || closed[0].ProblemReference == "" ||
		closed[0].Outcome != ProblemClosedNoReversal ||
		closed[0].Schema() != domain.VersionOne(SchemaPaymentProblemClosed) {
		t.Fatalf("closed after no-reversal closure = %+v", closed)
	}
	checkProblemEvidence(t, r)
	for _, body := range []string{
		`{"class":"dishonoured","source_party":"authority"}`,
		`{"class":"unclaimed","source_party":"taxpayer"}`,
	} {
		report := problemResult(t, f.call(t, maker, path, body, 200, ""), problemReported)
		problemResult(t, f.call(t, other, ProblemPaymentsPath+report.Reference+verificationPath, verifyProblem, 200, ""), problemVerified)
	}
	pending := problemResult(t, f.call(t, maker, path, dishonourReport, 200, ""), problemReported)
	checkFraudReport(t, f, path)
	if len(closed) != 2 || closed[1].PaymentReference != "PAY-40" ||
		closed[1].Outcome != ProblemClosedReversed {
		t.Fatalf("closed after reversed closure = %+v", closed)
	}
	checkReversedReceipt(t, f, path, pending)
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
	f.call(t, other, verify, `{"decision":"close","revision":1,"reason":"resolved","evidence":" "}`, 422, "evidence_required")
	f.call(t, other, verify, `{"decision":"accept","revision":1}`, 422, "invalid")
	f.call(t, other, verify, `{"decision":"close"}`, 422, "invalid")
	p := problemResult(t, f.call(t, other, verify, `{"decision":"close","revision":1,"reason":" resolved ","evidence":"custody-1"}`, 200, ""), problemClosed)
	if p.Reason != "resolved" || p.AuditReferral || p.DecidedBy != other.ID {
		t.Fatal(p)
	}
	f.call(t, other, verify, `{"decision":"close","revision":1,"reason":" resolved ","evidence":"custody-1"}`, 409, "revision_conflict")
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
	f.call(t, f.maker, verify, verifyProblem, 403, reporterIsVerifier)
	f.call(t, f.maker, verify, `{"decision":"close","revision":1,"reason":"error"}`, 403, reporterIsVerifier)
	f.call(t, f.other, verify, `{"decision":"verify","revision":2}`, 409, "revision_conflict")
	f.call(t, checker("elsewhere", officer), verify, verifyProblem, 404, "")
	reviewer := f.other
	reviewer.Roles = []auth.Role{supervisorRole}
	f.key = "check"
	for range 2 {
		verified := problemResult(t, f.call(t, reviewer, verify, verifyProblem, 200, ""), problemReversed)
		if !verified.AuditReferral || verified.Revision != 3 {
			t.Fatal(verified)
		}
	}
	f.key = ""
	f.call(t, reviewer, verify, `{"decision":"verify","revision":3}`, 409, "invalid_state")
	saved := problemResult(t, f.call(t, f.maker, detail, "", 200, ""), problemReversed)
	if !saved.AuditReferral || saved.DecidedBy != reviewer.ID || saved.ReportedBy != f.maker.ID {
		t.Fatal(saved)
	}
	f.call(t, checker("elsewhere", officer), detail, "", 404, "")
	checkReferralOutcome(t, f, verify)
	history, err := audit.ReadHistory(t.Context(), f.service.store, p.Reference)
	if err != nil || len(history) != 4 || history[0].NextState != problemReported ||
		history[1].NextState != problemVerified || history[2].NextState != problemReversed || history[3].NextState != problemClosed {
		t.Fatalf("problem history = %+v, %v", history, err)
	}
}

func checkReferralOutcome(t *testing.T, f requestFixture, verify string) {
	t.Helper()
	const outcome = `{"decision":"close","revision":3,"reason":"Referral completed","evidence":"Outcome-7"}`
	f.call(t, f.other, verify, outcome, 403, "verifier_is_closer")
	f.call(t, f.maker, verify, outcome, 403, reporterIsVerifier)
	closer := f.other
	closer.ID = "closer"
	f.call(t, closer, verify, `{"decision":"close","revision":3,"reason":"Referral completed"}`, 422, "evidence_required")
	saved := problemResult(t, f.call(t, closer, verify, outcome, 200, ""), problemClosed)
	if saved.Revision != 4 || saved.AuditReferral || saved.Evidence != "Outcome-7" || saved.ClosedBy != closer.ID || saved.DecidedBy != f.other.ID {
		t.Fatal(saved)
	}
}

func checkProblemEvidence(t *testing.T, r receiptFixture) {
	t.Helper()
	msg := &paymentcontract.PaymentProblemReported{PaymentReference: "missing", Problem: paymentcontract.Problem{Class: "written_back", SourceParty: "authority"}}
	if err := (ProblemReceiver{}).Receive(t.Context(), "no-store", msg); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unconfigured receiver = %v", err)
	}
	var applied []InstructionApplied
	receiver := ProblemReceiver{Store: r.st, Clock: r.Clock,
		PublishApplied: func(_ context.Context, _ pgx.Tx, _ time.Time, a InstructionApplied) error {
			applied = append(applied, a)
			return nil
		}}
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
	var ref string
	err := r.st.QueryRow(t.Context(), `SELECT count(*), min(problem_reference) FROM problem_payment
		WHERE reported_by=$1`, paymentcontract.Source).Scan(&count, &ref)
	if err != nil || count != 1 {
		t.Fatalf("Payments reports = %d, %v", count, err)
	}
	if len(applied) != 1 || applied[0].Message != "payment_problem_reported" ||
		applied[0].Reference != ref || applied[0].Subject != "PAY-40" ||
		applied[0].Schema() != domain.VersionOne(SchemaInstructionApplied) {
		t.Fatalf("applied = %+v, report %s", applied, ref)
	}
}

func TestProblemClosedAnswerRejectsMissingReferences(t *testing.T) {
	t.Parallel()
	s := NewRequests(nil, nil, nil)
	published := false
	s.SetProblemClosedPublisher(func(context.Context, pgx.Tx, time.Time, PaymentProblemClosed) error {
		published = true
		return nil
	})
	err := s.publishClosedProblem(t.Context(), nil, problemPayment{})
	if !errors.Is(err, domain.ErrMalformedPayload) || published {
		t.Fatalf("malformed closure answer = %v, published %v", err, published)
	}
}

func checkReversedReceipt(t *testing.T, f requestFixture, path string, pending problemPayment) {
	t.Helper()
	f.call(t, f.maker, path, fraudReport, 409, "receipt_already_reversed")
	detail := ProblemPaymentsPath + pending.Reference
	f.call(t, f.other, detail+verificationPath, verifyProblem, 409, "receipt_already_reversed")
	problemResult(t, f.call(t, f.maker, detail, "", 200, ""), problemReported)
	var ok bool
	err := f.service.store.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM ledger_journal)=2
		AND (SELECT count(*) FROM ledger_entry WHERE kind='payment_reversal')=1
		AND (SELECT count(*) FROM ledger_entry WHERE kind='dishonour_penalty')=1
		AND (SELECT count(*) FROM accounting.outbox WHERE event_type='io.civiclevy.accounting.payment_reversed')=1
		AND (SELECT available_minor=0 FROM credit_balance)`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("expected one reversal and no remaining credit, %v", err)
	}
}
