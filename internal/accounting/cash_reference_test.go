package accounting

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
)

const (
	treasuryRole       = "treasury_officer"
	collectionsJournal = "/api/v1/cash-journals/collections"
	cashJournalRead    = "/api/v1/cash-journals/cash"
)

func postReceiptForCash(t *testing.T, f requestFixture) {
	t.Helper()
	d := voucherDraft(t, f, receiptDraft)
	path := RequestsPath + d.Reference
	f.submitVoucher(t, path, revOne, firstReceiptVoucher)
	f.call(t, checker(firstSigner, supervisorRole), path+decisionPath, approveTwo, 200, "")
}

func readCashLines(t *testing.T, f requestFixture, path string, actor auth.Principal) []cashLine {
	t.Helper()
	var journal cashJournal
	if err := json.Unmarshal([]byte(f.call(t, actor, path, "", 200, "")), &journal); err != nil {
		t.Fatal(err)
	}
	return journal.Lines
}

func cashLinePath(ref string) string {
	return "/api/v1/cash-lines/" + ref + "/bank-reference"
}

func ledgerLineRow(t *testing.T, f requestFixture, ref string) string {
	t.Helper()
	var row string
	if err := f.service.store.QueryRow(t.Context(),
		`SELECT row_to_json(l)::text FROM ledger_line l WHERE l.id::text=$1`, ref).Scan(&row); err != nil {
		t.Fatal(err)
	}
	return row
}

func TestBankReferenceAddsAndRefusesDuplicates(t *testing.T) {
	t.Parallel()
	f := voucherSetup(t)
	postReceiptForCash(t, f)
	f.handler = NewChartHandler(f.service.store, f.service.pack, audit.NewWriter(f.service.clock))
	treasury := checker("treasury-a", treasuryRole)
	lines := readCashLines(t, f, collectionsJournal, treasury)
	if len(lines) != 1 || lines[0].BankReference != "" {
		t.Fatalf("cash lines = %+v", lines)
	}
	ref := lines[0].Reference
	before := ledgerLineRow(t, f, ref)

	f.key = "add-reference"
	first := f.call(t, treasury, cashLinePath(ref), `{"bank_reference":"  BANK-REF-0001  "}`, 200, "")
	if f.call(t, treasury, cashLinePath(ref), `{"bank_reference":"  BANK-REF-0001  "}`, 200, "") != first {
		t.Fatal("idempotent retry returned different work")
	}
	f.call(t, treasury, cashLinePath(ref), `{"bank_reference":"BANK-REF-0002"}`, 409, "idempotency_key_conflict")
	f.key = ""

	var got CashReference
	if err := json.Unmarshal([]byte(first), &got); err != nil ||
		got != (CashReference{LineReference: ref, BankReference: "BANK-REF-0001", AddedBy: "treasury-a"}) {
		t.Fatalf("stored reference = %s, %v", first, err)
	}
	if after := ledgerLineRow(t, f, ref); after != before {
		t.Fatalf("posted line changed from %s to %s", before, after)
	}
	if shown := readCashLines(t, f, collectionsJournal, treasury); len(shown) != 1 || shown[0].BankReference != "BANK-REF-0001" {
		t.Fatalf("cash journal = %+v", shown)
	}
	if _, err := f.service.store.Exec(t.Context(),
		`UPDATE cash_reference SET bank_reference='OTHER' WHERE line_id::text=$1`, ref); err == nil {
		t.Fatal("cash reference update accepted")
	}
	if _, err := f.service.store.Exec(t.Context(),
		`DELETE FROM cash_reference WHERE line_id::text=$1`, ref); err == nil {
		t.Fatal("cash reference delete accepted")
	}
	f.call(t, treasury, cashLinePath(ref), `{"bank_reference":"BANK-REF-0002"}`, 409, "bank_reference_present")
	if shown := readCashLines(t, f, collectionsJournal, treasury); len(shown) != 1 || shown[0].BankReference != "BANK-REF-0001" {
		t.Fatalf("reference changed after conflict: %+v", shown)
	}
}

func addBankReconciliationRequest(t *testing.T, f requestFixture, bank, from, to, state string) {
	t.Helper()
	payload := fmt.Sprintf(`{"bank_account":%q,"from_on":%q,"to_on":%q}`, bank, from, to)
	var id int64
	if err := f.service.store.QueryRow(t.Context(), `INSERT INTO request (kind, office, payload, amount_minor, maker)
		VALUES ($1,$2,$3::jsonb,$4,$5) RETURNING id`,
		bankReconciliationKind, "A", payload, 0, "maker-a").Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.store.Exec(t.Context(), `UPDATE request SET state=$2 WHERE id=$1`, id, state); err != nil {
		t.Fatal(err)
	}
	if state == completedState {
		if _, err := f.service.store.Exec(t.Context(), `INSERT INTO bank_reconciliation
  (request_id,bank_account,from_on,to_on,state,book_balance_minor,bank_balance_minor,unexplained_minor,items)
  VALUES($1,$2,$3::text::date,$4::text::date,'approved_locked',0,0,0,'{}')`, id, bank, from, to); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBankReferenceRefusesApprovedReconciliation(t *testing.T) {
	t.Parallel()
	f := voucherSetup(t)
	postReceiptForCash(t, f)
	f.handler = NewChartHandler(f.service.store, f.service.pack, audit.NewWriter(f.service.clock))
	treasury := checker("treasury-a", treasuryRole)
	collections := readCashLines(t, f, collectionsJournal, treasury)[0].Reference
	cash := readCashLines(t, f, cashJournalRead, treasury)[0].Reference

	addBankReconciliationRequest(t, f, "collections", "2026-01-01", "2026-12-31", completedState)
	f.call(t, treasury, cashLinePath(collections), `{"bank_reference":"BANK-REF-0001"}`, 409, "reconciliation_locked")
	var count int
	if err := f.service.store.QueryRow(t.Context(), `SELECT count(*) FROM cash_reference`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("references = %d, %v", count, err)
	}

	addBankReconciliationRequest(t, f, "cash", "2026-01-01", "2026-12-31", pendingState)
	f.call(t, treasury, cashLinePath(cash), `{"bank_reference":"BANK-REF-0002"}`, 200, "")
}

func TestBankReferenceAccessValidationAndNotFound(t *testing.T) {
	t.Parallel()
	f := voucherSetup(t)
	postReceiptForCash(t, f)
	f.handler = NewChartHandler(f.service.store, f.service.pack, audit.NewWriter(f.service.clock))
	treasury := checker("treasury-a", treasuryRole)
	ref := readCashLines(t, f, collectionsJournal, treasury)[0].Reference
	path := cashLinePath(ref)
	const body = `{"bank_reference":"BANK-REF-0001"}`

	f.call(t, auth.Principal{}, path, body, 401, "")
	f.call(t, checker("applicant", auth.RoleApplicant), path, body, 403, "role_missing")
	f.call(t, checker("officer-a", officer), path, body, 403, "role_missing")
	unassigned := treasury
	unassigned.Office = ""
	unassigned.Offices = nil
	f.call(t, unassigned, path, body, 404, "")
	f.call(t, treasury, path, "", 405, "")

	f.call(t, treasury, "/api/v1/cash-lines/999999/bank-reference", body, 404, "")
	f.call(t, treasury, "/api/v1/cash-lines/abc/bank-reference", body, 404, "")
	f.call(t, treasury, "/api/v1/cash-lines/0/bank-reference", body, 404, "")
	var revenue string
	if err := f.service.store.QueryRow(t.Context(),
		`SELECT id::text FROM ledger_line WHERE ledger_account='4100' LIMIT 1`).Scan(&revenue); err != nil {
		t.Fatal(err)
	}
	f.call(t, treasury, cashLinePath(revenue), body, 404, "")

	for _, invalid := range []string{`{"bank_reference":"   "}`, `{"bank_reference":""}`, `{}`} {
		if out := f.call(t, treasury, path, invalid, 422, "invalid"); !strings.Contains(out, bankReferenceField) {
			t.Fatalf("blank reference answer = %s", out)
		}
	}
	f.call(t, treasury, path, `{"bank_reference":"BANK-REF-0001","extra":1}`, 400, "")
	f.call(t, treasury, path, `not json`, 400, "")

	f.handler = NewChartHandler(nil, f.service.pack, nil)
	f.call(t, treasury, path, body, 503, "")
}
