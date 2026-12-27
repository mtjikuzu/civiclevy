package accounting

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	reconciliationPath = "/api/v1/bank-reconciliations"
	reconciliationDay  = `{"bank_account":"collections","from_on":"2026-02-16","to_on":"2026-02-16"}`
	incompleteSequence = "statement_sequence_incomplete"
)

func TestBankReconciliationNeedsCompleteStatementsAndExplainedBalance(t *testing.T) {
	t.Parallel()
	m := matchingSetup(t)
	p := checker(matchTreasuryID, treasuryRole)
	m.call(t, p, reconciliationPath, reconciliationDay, 409, incompleteSequence)
	file := statementCSV(1, matchValueDate, "0.00", "250.00", statementLineCSV(matchEntryRef, matchValueDate, "250.00", ""))
	created := decodeBankStatement(t, m.bank().upload(t, p, matchBank, file, 200, "", ""))
	m.call(t, p, reconciliationPath, `{"bank_account":"collections","from_on":"2026-02-16","to_on":"2026-02-17"}`, 409, incompleteSequence)
	zero, err := domain.ParseDecimal("0.00", 2)
	if err != nil {
		t.Fatal(err)
	}
	m.service.pack.Accounting.BankReconciliation.AmountTolerance = zero
	body := m.call(t, p, reconciliationPath, reconciliationDay, 200, "")
	got := decodeReconciliation(t, body)
	if got.Unexplained != "250.00" || got.State != "open" {
		t.Fatalf("opened = %s", body)
	}
	submit := RequestsPath + got.RequestReference + submitPath
	m.call(t, p, submit, revOne, 409, "unexplained_difference")
	runLine(t, m.statements, postLine(p, explanationPath(created.Lines[0].LineReference), `{"reason":"Awaiting voucher"}`, 200, "", ""))
	body = m.call(t, p, reconciliationPath+"/"+got.Reference, "", 200, "")
	got = decodeReconciliation(t, body)
	if got.State != "reconciling" || got.Unexplained != "0.00" || len(got.Explained) != 1 || got.Explained[0].ExplainedReason != "Awaiting voucher" {
		t.Fatalf("explained = %s", body)
	}
	m.call(t, p, submit, revOne, 200, "")

	// A gap in the middle also fails, even with consecutive file numbers.
	next := statementCSV(2, matchWithinDate, "250.00", "251.00", statementLineCSV(matchEntryTwo, matchWithinDate, "1.00", ""))
	m.bank().upload(t, p, matchBank, next, 200, "", "")
	m.call(t, p, reconciliationPath, `{"bank_account":"collections","from_on":"2026-02-16","to_on":"2026-02-18"}`, 409, incompleteSequence)
}

func decodeReconciliation(t *testing.T, body string) BankReconciliation {
	t.Helper()
	var b BankReconciliation
	if err := json.Unmarshal([]byte(body), &b); err != nil || b.Reference == "" || b.RequestReference == "" {
		t.Fatalf("reconciliation = %s, %v", body, err)
	}
	return b
}

func TestBankReconciliationApprovalLocksMatchesAndReferences(t *testing.T) {
	t.Parallel()
	m := matchingSetup(t)
	p := checker(matchTreasuryID, treasuryRole)
	postMatchVoucher(t, m.requestFixture, receiptDraftBody(matchAmount), matchReceiptOne)
	file := statementCSV(1, matchValueDate, "0.00", matchAmount, statementLineCSV(matchEntryRef, matchValueDate, matchAmount, ""))
	m.bank().upload(t, p, matchBank, file, 200, "", "")
	m.key = "open-bank"
	body := m.call(t, p, reconciliationPath, reconciliationDay, 200, "")
	if m.call(t, p, reconciliationPath, reconciliationDay, 200, "") != body {
		t.Fatal("replay changed the statement")
	}
	m.call(t, checker(matchTreasuryID, officer), reconciliationPath, reconciliationDay, 403, "")
	moved := p
	moved.Office = "B"
	moved.Offices = []auth.Office{"B"}
	m.call(t, moved, reconciliationPath, reconciliationDay, 403, "")
	b := decodeReconciliation(t, body)
	if b.BookBalance != matchAmount || b.BankBalance != matchAmount || b.Unexplained != "0.00" || len(b.Matched) != 1 || len(b.Matched[0].LedgerLines) != 1 {
		t.Fatalf("matched = %+v", b)
	}
	m.key = ""
	detail := reconciliationPath + "/" + b.Reference
	request := RequestsPath + b.RequestReference
	reviewer := checker(firstSigner, supervisorRole)
	m.call(t, reviewer, detail, "", 404, "")
	m.call(t, moved, detail, "", 404, "")
	m.call(t, p, request+submitPath, revOne, 200, "")
	m.call(t, p, request+decisionPath, approveTwo, 403, "maker_is_approver")
	pending := decodeReconciliation(t, m.call(t, reviewer, detail, "", 200, ""))
	if pending.State != pendingState || pending.RequestRevision != 2 {
		t.Fatalf("pending = %+v", pending)
	}
	m.call(t, reviewer, request+decisionPath, approveTwo, 200, "")
	locked := decodeReconciliation(t, m.call(t, reviewer, detail, "", 200, ""))
	if locked.State != "approved_locked" || len(locked.Matched) != 1 {
		t.Fatalf("approved = %+v", locked)
	}
	line := b.Matched[0]
	runLine(t, m.statements, deleteLine(p, matchLinePath(line.LineReference), 409, reconciliationLocked))
	m.useChart()
	m.call(t, p, cashLinePath(line.LedgerLines[0]), fmt.Sprintf(matchReferenceBody, matchRef), 409, reconciliationLocked)
}

func TestBankReconciliationRechecksEvidenceAndAllowsSendBack(t *testing.T) {
	t.Parallel()
	m := matchingSetup(t)
	p := checker(matchTreasuryID, treasuryRole)
	postMatchVoucher(t, m.requestFixture, receiptDraftBody("1.00"), matchReceiptOne)
	file := statementCSV(1, matchValueDate, "1.00", "0.99", statementLineCSV(matchEntryRef, matchValueDate, "-0.01", ""))
	created := decodeBankStatement(t, m.bank().upload(t, p, matchBank, file, 200, "", ""))
	b := decodeReconciliation(t, m.call(t, p, reconciliationPath, reconciliationDay, 200, ""))
	if b.Unexplained != "-0.01" {
		t.Fatalf("signed difference = %s", b.Unexplained)
	}
	request := RequestsPath + b.RequestReference
	m.call(t, p, request+submitPath, revOne, 200, "")
	runLine(t, m.statements, postLine(p, explanationPath(created.Lines[0].LineReference), `{"reason":"Charge"}`, 200, "", ""))
	reviewer := checker(firstSigner, supervisorRole)
	// The bank may have left the pack between submission and review.
	banks := m.service.pack.Accounting.BankAccounts
	m.service.pack.Accounting.BankAccounts = nil
	m.call(t, reviewer, request+decisionPath, approveTwo, 422, "bank_account_unknown")
	m.service.pack.Accounting.BankAccounts = banks
	m.call(t, reviewer, request+decisionPath, approveTwo, 409, "revision_conflict")
	m.call(t, reviewer, request+decisionPath, `{"revision":2,"decision":"send_back","reason":"Check charge"}`, 200, "")
	returned := decodeReconciliation(t, m.call(t, p, reconciliationPath+"/"+b.Reference, "", 200, ""))
	if returned.State != "reconciling" || returned.RequestRevision != 3 || returned.Unexplained != "0.00" {
		t.Fatalf("returned = %+v", returned)
	}
	m.call(t, p, request+submitPath, `{"revision":3}`, 200, "")
	m.call(t, checker(lastSigner, supervisorRole), request+decisionPath, `{"revision":4,"decision":"approve"}`, 200, "")
}

func TestBankReconciliationAccessAndRange(t *testing.T) {
	t.Parallel()
	m := matchingSetup(t)
	p := checker(matchTreasuryID, treasuryRole)
	m.call(t, m.maker, reconciliationPath, reconciliationDay, 403, "role_missing")
	m.call(t, p, reconciliationPath, "bad", 400, "")
	m.call(t, p, reconciliationPath, `{"bank_account":"unknown"}`, 422, "bank_account_unknown")
	m.call(t, p, reconciliationPath, `{"bank_account":"collections"}`, 422, "invalid")
	m.call(t, p, reconciliationPath, `{"bank_account":"collections","from_on":"2026-02-17","to_on":"2026-02-16"}`, 422, "invalid")
	postMatchVoucher(t, m.requestFixture, receiptDraftBody("1.00"), matchReceiptOne)
	file := statementCSV(1, matchValueDate, "1.00", "0.98", statementLineCSV(matchEntryRef, matchValueDate, "-0.02", ""))
	m.bank().upload(t, p, matchBank, file, 200, "", "")
	b := decodeReconciliation(t, m.call(t, p, reconciliationPath, reconciliationDay, 200, ""))
	m.call(t, p, RequestsPath+b.RequestReference+submitPath, revOne, 409, "unexplained_difference")
	m.call(t, p, RequestsPath+b.RequestReference+cancelPath, revOne, 200, "")
	const nextDay = "2026-02-17"
	next := statementCSV(2, nextDay, "0.98", "1.00", statementLineCSV(matchEntryTwo, nextDay, "0.02", ""))
	m.bank().upload(t, p, matchBank, next, 200, "", "")
	both := decodeReconciliation(t, m.call(t, p, reconciliationPath, `{"bank_account":"collections","from_on":"2026-02-16","to_on":"2026-02-17"}`, 200, ""))
	if both.BookBalance != "1.00" || both.BankBalance != "1.00" || both.Unexplained != "0.00" {
		t.Fatalf("range totals = %+v", both)
	}
}

func TestBankReconciliationProtectsBothSidesOfAutomaticMatching(t *testing.T) {
	t.Parallel()
	m := matchingSetup(t)
	p := checker(matchTreasuryID, treasuryRole)
	file := statementCSV(1, matchValueDate, "0.00", "0.01", statementLineCSV(matchEntryRef, matchWithinDate, "0.01", ""))
	created := decodeBankStatement(t, m.bank().upload(t, p, matchBank, file, 200, "", ""))
	b := decodeReconciliation(t, m.call(t, p, reconciliationPath, reconciliationDay, 200, ""))
	request := RequestsPath + b.RequestReference
	m.call(t, p, request+submitPath, revOne, 200, "")
	reviewer := checker(firstSigner, supervisorRole)
	postMatchVoucher(t, m.requestFixture, receiptDraftBody(matchSmall), matchReceiptOne)
	m.call(t, reviewer, request+decisionPath, approveTwo, 409, "unexplained_difference")
	postMatchVoucher(t, m.requestFixture, paymentDraftBody(matchSmall), matchPaymentOne)
	m.call(t, reviewer, request+decisionPath, approveTwo, 200, "")
	postMatchVoucher(t, m.requestFixture, receiptDraftBody("0.01"), matchReceiptTwo)
	next := statementCSV(2, matchWithinDate, "0.01", "500.01", statementLineCSV(matchEntryTwo, matchWithinDate, matchSmall, ""))
	second := decodeBankStatement(t, m.bank().upload(t, p, matchBank, next, 200, "", ""))
	if matches := readBankMatches(t, m.service.store); len(matches) != 0 {
		t.Fatalf("automatic matches crossed locked dates: %+v", matches)
	}
	runLine(t, m.statements, postLine(p, explanationPath(created.Lines[0].LineReference), `{"reason":"late"}`, 409, reconciliationLocked, ""))
	m.useChart()
	cash := cashRefByAmount(t, matchLines(t, m), matchSmall)
	runLine(t, m.statements, postLine(p, matchLinePath(second.Lines[0].LineReference), fmt.Sprintf(`{"ledger_lines":[%q]}`, cash), 409, reconciliationLocked, ""))
}

func TestBankReconciliationRequiresApprovalPolicy(t *testing.T) {
	t.Parallel()
	fx := acctest.New(t)
	delete(fx.Pack.Accounting.Approvals, bankReconciliationKind)
	service := NewRequests(nil, fx.Pack, fx.Clock)
	if _, err := service.OfficerHandler(); err == nil {
		t.Fatal("registered bank reconciliation without a checker policy")
	}
}

func TestBankReconciliationRejectsCorruptReplay(t *testing.T) {
	t.Parallel()
	fx := acctest.New(t)
	service := NewRequests(nil, fx.Pack, fx.Clock)
	if _, err := service.replayMakerRequest(reconcileBank)(t.Context(), []byte("{")); err == nil {
		t.Fatal("accepted truncated reconciliation evidence")
	}
}
