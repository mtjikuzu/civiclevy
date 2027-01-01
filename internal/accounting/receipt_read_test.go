package accounting

import (
	"context"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func newReceiptReadFixture(t *testing.T) assessmentFixture {
	t.Helper()
	f := newAssessmentFixture(t)
	_, err := f.store.Exec(t.Context(), `INSERT INTO registration_view
		(registration_reference,tax_type,taxpayer_reference,office,registration_status,tax_type_status,registry_revision)
		VALUES ($1,'vat',$2,'A','active','active',1)`, f.Registration, f.Taxpayer)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f assessmentFixture) firstAccountReference(t *testing.T) string {
	t.Helper()
	var ref string
	if err := f.store.QueryRow(t.Context(), `SELECT account_reference FROM taxpayer_account ORDER BY id LIMIT 1`).Scan(&ref); err != nil {
		t.Fatal(err)
	}
	return ref
}

func (f assessmentFixture) units(t *testing.T, value string) int64 {
	t.Helper()
	money, err := f.Pack.Money(value)
	if err != nil {
		t.Fatal(err)
	}
	return money.MinorUnits()
}

func TestReceiptReadShowsSplitAllocationsAndUnspentRemainder(t *testing.T) {
	t.Parallel()
	f := newReceiptReadFixture(t)
	first := f.Handoff("JAN", 30000)
	first["period_start"], first["period_end"] = "2026-01-01", "2026-02-01"
	first["due_date"], first["statutory_due_date"] = "2026-01-10", "2026-01-10"
	f.post(t, first)
	second := f.Handoff("DEC", 50000)
	second["period_start"], second["period_end"] = "2025-12-01", "2026-01-01"
	second["due_date"], second["statutory_due_date"] = "2026-01-20", "2026-01-20"
	f.post(t, second)
	if err := f.pay(t, "PAY-SPLIT", 90000); err != nil {
		t.Fatal(err)
	}
	account := f.firstAccountReference(t)
	var receiptRef string
	if err := f.store.QueryRow(t.Context(), `SELECT receipt_reference FROM receipt WHERE payment_reference='PAY-SPLIT'`).Scan(&receiptRef); err != nil {
		t.Fatal(err)
	}
	h := NewAccountHandler(f.store, f.Pack, f.Clock, nil, projectedOffice)

	listPath := accountURL + account + "/receipts"
	var receipts []ReceiptSummary
	getLedgerResource(t, h, accountOfficer(), listPath, http.StatusOK, &receipts)
	if len(receipts) != 1 || receipts[0].ReceiptReference != receiptRef || receipts[0].PaymentReference != "PAY-SPLIT" ||
		receipts[0].AccountReference != account || receipts[0].Amount != "900.00" ||
		receipts[0].Currency != f.Pack.Currency || receipts[0].ValueOn != "2026-02-16" ||
		receipts[0].Channel != "bank_transfer" || receipts[0].BankAccount != "collections" ||
		receipts[0].State != "applied" || receipts[0].Revision != 1 {
		t.Fatalf("account receipts = %+v", receipts)
	}
	checkReadAudit(t, f.store, listPath, audit.ActionProtectedRead, account, audit.OutcomeSuccess)

	detailPath := "/api/v1/receipts/" + receiptRef
	var detail ReceiptDetail
	getLedgerResource(t, h, accountOfficer(), detailPath, http.StatusOK, &detail)
	if detail.ReceiptReference != receiptRef || detail.PaymentReference != "PAY-SPLIT" ||
		detail.AccountReference != account || detail.Amount != "900.00" ||
		detail.Allocated != "800.00" || detail.Unspent != "100.00" ||
		detail.State != "applied" || detail.RegistrationReference != f.Registration ||
		detail.TaxType != "vat" || detail.Currency != f.Pack.Currency ||
		detail.Source != paymentcontract.Source || detail.ValueOn != "2026-02-16" {
		t.Fatalf("receipt detail = %+v", detail)
	}
	if len(detail.Allocations) != 2 || detail.Allocations[0].LiabilityReference != "LIAB-1" ||
		detail.Allocations[1].LiabilityReference != "LIAB-2" ||
		detail.Allocations[0].Component != "TAXLB" || detail.Allocations[1].Component != "TAXLB" ||
		detail.Allocations[0].Amount != "300.00" || detail.Allocations[1].Amount != "500.00" ||
		detail.Allocations[0].JournalReference == "" || detail.Allocations[1].JournalReference == "" ||
		detail.Allocations[0].ReversesJournalReference != "" || detail.Allocations[1].ReversesJournalReference != "" {
		t.Fatalf("receipt allocations = %+v", detail.Allocations)
	}
	var allocatedFromRows int64
	for _, allocation := range detail.Allocations {
		allocatedFromRows += f.units(t, allocation.Amount)
	}
	amount, allocated, unspent := f.units(t, detail.Amount), f.units(t, detail.Allocated), f.units(t, detail.Unspent)
	if allocatedFromRows != allocated || allocated+unspent != amount {
		t.Fatalf("amount=%d allocated=%d unspent=%d allocations=%d", amount, allocated, unspent, allocatedFromRows)
	}
	checkReadAudit(t, f.store, detailPath, audit.ActionProtectedRead, account, audit.OutcomeSuccess)

	creditsPath := accountURL + account + "/credits"
	var credits []CreditSummary
	getLedgerResource(t, h, accountOfficer(), creditsPath, http.StatusOK, &credits)
	if len(credits) != 1 || credits[0].CreditReference != "CR-1" || credits[0].AccountReference != account ||
		credits[0].Currency != f.Pack.Currency || credits[0].Origin != "payment" ||
		credits[0].OriginReference != "PAY-SPLIT" || credits[0].EffectiveOn != "2026-02-16" ||
		credits[0].Swept || credits[0].Granted != "900.00" || credits[0].Spent != "800.00" ||
		credits[0].Unspent != "100.00" {
		t.Fatalf("account credits = %+v", credits)
	}
	checkReadAudit(t, f.store, creditsPath, audit.ActionProtectedRead, account, audit.OutcomeSuccess)
}

func TestReceiptReadShowsReversedAllocation(t *testing.T) {
	t.Parallel()
	f := newReceiptReadFixture(t)
	f.post(t, f.Handoff("DEBT", 10000))
	if err := f.pay(t, "PAY-REV", 10000); err != nil {
		t.Fatal(err)
	}
	zero := f.Handoff("ZERO", 0)
	zero["period_start"], zero["period_end"] = "2025-12-01", "2026-01-01"
	f.post(t, zero)
	var carrier int64
	var reversalJournal string
	err := f.store.QueryRow(t.Context(), `SELECT e.id, j.journal_reference FROM ledger_entry e
		JOIN ledger_journal j ON j.id=e.journal_id WHERE e.business_reference='ZERO/v1/post/1'`).
		Scan(&carrier, &reversalJournal)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Exec(t.Context(), `INSERT INTO allocation
		(entry_id,credit_id,liability_id,component,amount_minor,policy,reverses_allocation_id)
		SELECT $1,credit_id,liability_id,component,amount_minor,policy,id
		FROM allocation ORDER BY id LIMIT 1`, carrier); err != nil {
		t.Fatal(err)
	}
	var receiptRef, originalJournal string
	err = f.store.QueryRow(t.Context(), `SELECT r.receipt_reference, j.journal_reference
		FROM receipt r JOIN allocation a ON a.credit_id=r.credit_id
		JOIN ledger_entry e ON e.id=a.entry_id JOIN ledger_journal j ON j.id=e.journal_id
		WHERE r.payment_reference='PAY-REV' ORDER BY a.id LIMIT 1`).Scan(&receiptRef, &originalJournal)
	if err != nil {
		t.Fatal(err)
	}
	h := NewAccountHandler(f.store, f.Pack, f.Clock, nil, projectedOffice)
	var detail ReceiptDetail
	getLedgerResource(t, h, accountOfficer(), "/api/v1/receipts/"+receiptRef, http.StatusOK, &detail)
	if len(detail.Allocations) != 2 {
		t.Fatalf("reversed allocations = %+v", detail.Allocations)
	}
	original, reversal := detail.Allocations[0], detail.Allocations[1]
	if original.JournalReference != originalJournal || reversal.JournalReference != reversalJournal ||
		original.LiabilityReference != "LIAB-1" || reversal.LiabilityReference != "LIAB-1" ||
		original.Component != "TAXLB" || reversal.Component != "TAXLB" ||
		original.Amount != "100.00" || reversal.Amount != "100.00" ||
		original.ReversesJournalReference != "" || original.ReversedByJournalReference != reversalJournal ||
		reversal.ReversesJournalReference != originalJournal || reversal.ReversedByJournalReference != "" {
		t.Fatalf("original=%+v reversal=%+v", original, reversal)
	}
	if detail.Allocated != "0.00" || detail.Unspent != "100.00" {
		t.Fatalf("net allocated and unspent = %q / %q", detail.Allocated, detail.Unspent)
	}
}

func TestReceiptReadScopeSuspenseAndErrors(t *testing.T) {
	t.Parallel()
	f := newReceiptReadFixture(t)
	if err := f.pay(t, "PAY-OPEN", 2000); err != nil {
		t.Fatal(err)
	}
	suspense := f.ClearedPayment("PAY-SUSPENSE", 10000)
	suspense["currency"], suspense["value_date"], suspense["settled_amount"] = foreignUnit, quoteDay, "1850.00"
	suspense["target"] = acctest.Payload{"registration_reference": "CLREG-0000000000009999", "tax_type": "vat"}
	if err := f.service.ReceivePayment(t.Context(), paymentcontract.Source, "suspense-event", handoffJSON(t, suspense)); err != nil {
		t.Fatal(err)
	}
	account := f.firstAccountReference(t)
	var openRef, suspenseRef string
	err := f.store.QueryRow(t.Context(), `SELECT
		coalesce(max(receipt_reference) FILTER (WHERE payment_reference='PAY-OPEN'),''),
		coalesce(max(receipt_reference) FILTER (WHERE payment_reference='PAY-SUSPENSE'),'') FROM receipt`).
		Scan(&openRef, &suspenseRef)
	if err != nil || openRef == "" || suspenseRef == "" {
		t.Fatalf("receipt references = %q/%q, %v", openRef, suspenseRef, err)
	}
	lookup := func(context.Context, string, domain.PrincipalID) (domain.PrincipalID, []AccountMandate, error) {
		return accountOwner, nil, nil
	}
	h := NewAccountHandler(f.store, f.Pack, f.Clock, lookup, projectedOffice)
	owner := auth.Principal{ID: accountOwner, Roles: []auth.Role{auth.RoleApplicant}}

	var receipts []ReceiptSummary
	getLedgerResource(t, h, owner, accountURL+account+"/receipts", http.StatusOK, &receipts)
	if len(receipts) != 1 || receipts[0].PaymentReference != "PAY-OPEN" {
		t.Fatalf("owner account receipts = %+v", receipts)
	}
	other := auth.Principal{ID: "other", Roles: []auth.Role{auth.RoleApplicant}}
	getLedgerResource(t, h, other, accountURL+account+"/receipts", http.StatusNotFound, nil)
	var openDetail ReceiptDetail
	getLedgerResource(t, h, owner, "/api/v1/receipts/"+openRef, http.StatusOK, &openDetail)
	if openDetail.PaymentReference != "PAY-OPEN" || openDetail.Unspent != "20.00" ||
		openDetail.Allocations == nil || len(openDetail.Allocations) != 0 {
		t.Fatalf("owner receipt detail = %+v", openDetail)
	}
	getLedgerResource(t, h, other, "/api/v1/receipts/"+openRef, http.StatusNotFound, nil)

	suspensePath := "/api/v1/receipts/" + suspenseRef
	var held ReceiptDetail
	getLedgerResource(t, h, accountOfficer(), suspensePath, http.StatusOK, &held)
	if held.State != "suspense" || held.AccountReference != "" ||
		held.RegistrationReference != "CLREG-0000000000009999" || held.TaxType != "vat" ||
		held.Currency != f.Pack.Currency || held.Amount != "1850.00" ||
		held.SettledAmount != "1850.00" || held.OriginalCurrency != foreignUnit ||
		held.OriginalAmount != "100.00" || held.FxRate != "18.50" ||
		held.Allocations == nil || len(held.Allocations) != 0 ||
		held.Allocated != "0.00" || held.Unspent != "1850.00" {
		t.Fatalf("suspense receipt detail = %+v", held)
	}
	// A receipt held in suspense is audited against the receipt reference.
	var heldAudit int
	err = f.store.QueryRow(t.Context(), `SELECT count(*) FROM core.audit_record
		WHERE request_id=$1 AND action=$2 AND target=$3 AND outcome=$4
		AND actor='staff' AND office='A' AND channel='staff' AND target_kind='receipt'`,
		suspensePath, audit.ActionProtectedRead, suspenseRef, audit.OutcomeSuccess).Scan(&heldAudit)
	if err != nil || heldAudit != 1 {
		t.Fatalf("suspense receipt audit = %d, %v", heldAudit, err)
	}
	getLedgerResource(t, h, owner, suspensePath, http.StatusNotFound, nil)

	missingMandate := func(_ context.Context, taxpayer string, actor domain.PrincipalID) (domain.PrincipalID, []AccountMandate, error) {
		return accountOwner, []AccountMandate{{
			Representative: actor, Client: taxpayer, State: "accepted",
			ValidFrom: "2026-01-01", ValidUntil: "2027-01-01",
		}}, nil
	}
	agentHandler := NewAccountHandler(f.store, f.Pack, f.Clock, missingMandate, projectedOffice)
	var problem api.Problem
	agent := auth.Principal{ID: "agent", Roles: []auth.Role{auth.RoleApplicant}}
	getLedgerResource(t, agentHandler, agent, accountURL+account+"/credits", http.StatusForbidden, &problem)
	if len(problem.Errors) != 1 || problem.Errors[0].Reason != "mandate_action_missing" {
		t.Fatalf("agent refusal = %+v", problem)
	}
	maker := auth.Principal{ID: "maker", Roles: []auth.Role{auth.RoleMaker}}
	getLedgerResource(t, h, maker, accountURL+account+"/receipts", http.StatusForbidden, nil)
	getLedgerResource(t, h, accountOfficer(), accountURL+"ACC-999/receipts", http.StatusNotFound, nil)
	getLedgerResource(t, h, accountOfficer(), "/api/v1/receipts/RCT-999", http.StatusNotFound, nil)
	nilStore := NewAccountHandler(nil, f.Pack, f.Clock, nil, projectedOffice)
	getLedgerResource(t, nilStore, accountOfficer(), "/api/v1/receipts/"+openRef, http.StatusServiceUnavailable, nil)

	f.Pack.FractionalDigits = -1
	getLedgerResource(t, h, accountOfficer(), accountURL+account+"/receipts", http.StatusInternalServerError, nil)
	getLedgerResource(t, h, accountOfficer(), accountURL+account+"/credits", http.StatusInternalServerError, nil)
	getLedgerResource(t, h, accountOfficer(), "/api/v1/receipts/"+openRef, http.StatusInternalServerError, nil)
	f.Pack.FractionalDigits = 2
}
