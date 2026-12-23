package registration

import (
	"net/http"
	"strings"
	"testing"
)

func TestE13rTwoPayrollOutletsUnderOneTIN(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := e7aCompanyProfile()
	profile["employee_count"] = 25
	profile["annual_turnover"] = "1000000.00"
	taxpayer := approveBranchCompany(t, s, profile).Taxpayer
	tin := taxpayer.TIN
	first := map[string]any{"type": "paye", "branch_reference": "BR2"}
	second := map[string]any{"type": "paye", "branch_reference": "BR25"}
	batch := createLaterTypeBatch(t, s, tokenOwner, tin, first, second)
	if batch.TIN != tin || len(batch.Registrations) != 2 {
		t.Fatal(batch)
	}
	seen := map[string]bool{}
	for i, reg := range batch.Registrations {
		rec := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, reg.Reference, "approve"), approveBody(t, 1), "")
		assertStatus(t, rec, http.StatusOK)
		got := decodeTypeRegistration(t, rec)
		if got.State != TypeRegistrationStateActive || got.Taxpayer != taxpayer.Reference || got.BranchReference != []string{"BR2", "BR25"}[i] || !strings.HasPrefix(got.FIN, "PAYE-") || seen[got.FIN] {
			t.Fatal(got)
		}
		seen[got.FIN] = true
		wantRows(t, "approval history for "+reg.Reference, historyRows(t, s, reg.Reference, "type_registration_approved"), 1)
		wantRows(t, "activation history for "+reg.Reference, historyRows(t, s, reg.Reference, "type_registration_activated"), 1)
		if saved := loadTypeRegistrationByRef(t, s, tin, reg.Reference); saved.FIN != got.FIN {
			t.Fatal(saved)
		}
	}
	// Stored outcome: two distinct payroll account numbers on the one taxpayer row, and no second taxpayer or TIN for a branch.
	wantRows(t, "distinct PAYE FINs", scalarInt(t, s.store, `SELECT count(DISTINCT fin) FROM type_registration WHERE taxpayer = $1 AND fin LIKE 'PAYE-%' AND branch_reference IN ('BR2','BR25')`, taxpayer.Reference), 2)
	wantRows(t, "taxpayers under the TIN", scalarInt(t, s.store, `SELECT count(*) FROM taxpayer WHERE tin = $1`, tin), 1)
	rec := s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(tin), requestTaxTypesBody(t, []any{first}), "")
	assertStatus(t, rec, http.StatusConflict)
	createLaterTypeBatch(t, s, tokenOwner, tin, map[string]any{"type": "paye"}, map[string]any{"type": "vat", "branch_reference": "BR2"})
	for _, selection := range []any{map[string]any{"type": "paye", "branch_reference": "BR26"}, map[string]any{"type": "income_tax", "branch_reference": "BR2"}} {
		assertStatus(t, s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(tin), requestTaxTypesBody(t, []any{selection}), ""), http.StatusUnprocessableEntity)
	}
	// Each refusal is audited against the taxpayer's party and nothing extra was requested: the duplicate
	// branch request is a conflict and the two invalid selections are validation failures.
	refusals := func(reason string) int64 {
		return scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE target = $1 AND action = 'refusal' AND reason = $2`, taxpayer.Party, reason)
	}
	wantRows(t, "conflict refusal audits", refusals("conflict"), 1)
	wantRows(t, "validation refusal audits", refusals("validation_failed"), 2)
}

func TestE13rGoingConcernRetainsPredecessorVATFINAfterClosure(t *testing.T) {
	t.Parallel()
	f := newSuccessionFixture(t, "acquisition")
	tin := f.old.Taxpayer.TIN
	fin := loadTypeRegistrationByRef(t, f.testServer, tin, f.registration).FIN
	if !strings.HasPrefix(fin, "VAT-") {
		t.Fatal(fin)
	}
	f.body = strings.Replace(f.body, "{", `{"going_concern":true,`, 1)
	f.record(t)
	f.approve(t, tokenCheckerA, http.StatusOK)
	closed := proposeAndApproveStatus(t, f.testServer, tin, f.registration, TypeStatusProposalClose, "cessation", map[string]any{"supporting_reference": "SALE-01", "event_date": "2026-12-15"})
	if closed.State != TypeRegistrationStateClosed || closed.FIN != fin || scalarString(t, f.store, "SELECT predecessor_fin FROM business_succession WHERE reference=$1 AND going_concern", f.ref) != fin {
		t.Fatal(closed)
	}
	// Stored outcome: the closed registration still holds its VAT FIN, succession approval and closure are in history.
	wantRows(t, "stored FIN after closure", scalarInt(t, f.store, `SELECT count(*) FROM type_registration WHERE reference = $1 AND fin = $2 AND state = 'closed'`, f.registration, fin), 1)
	wantRows(t, "succession approval history", historyRows(t, f.testServer, f.ref, "succession_approved"), 1)
	wantRows(t, "closure history", historyRows(t, f.testServer, f.registration, "type_registration_closed"), 1)
}

func TestE13rIssuedIdentityCannotBeReassigned(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	tin := approveBusiness(t, s, "000000975", "Sam", "Hill", "500000.00", []any{}).Taxpayer.TIN
	regs := activateTypes(t, s, tin, "2026-12-15", "vat", "income_tax")
	if regs["income_tax"].FIN != "" {
		t.Fatal("unconfigured type received a FIN")
	}
	for _, query := range []string{"UPDATE type_registration SET fin=NULL WHERE reference=$1", "UPDATE type_registration SET branch_reference='BR1' WHERE reference=$1"} {
		if _, err := s.store.Exec(t.Context(), query, regs["vat"].Reference); err == nil {
			t.Fatal("account identity changed")
		}
	}
}
