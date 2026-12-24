package registration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func f0oServiceActor(t *testing.T, office string, segments ...string) auth.Principal {
	t.Helper()
	actor := testPrincipal(t, tokenService)
	actor.Office = auth.Office(office)
	actor.Offices = []auth.Office{auth.Office(office)}
	actor.Segments = segments
	return actor
}

func f0oSnapshot(t *testing.T, s *testServer, actor auth.Principal, ref, day, recorded string) Snapshot {
	t.Helper()
	v, err := s.svc.RegistrationSnapshotV1(t.Context(), actor, "f0o-read", ref, day, recorded)
	if err != nil {
		t.Fatalf("read snapshot %s: %v", ref, err)
	}
	return v
}

func f0oSnapshotMap(t *testing.T, v Snapshot) map[string]any {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("decode snapshot JSON: %v", err)
	}
	return out
}

func f0oActivateTypes(t *testing.T, s *testServer, tin string, types ...string) map[string]TypeRegistration {
	t.Helper()
	selections := make([]map[string]any, 0, len(types))
	for _, code := range types {
		selection := map[string]any{"type": code, "requested_start": fixedInstant.Format(time.DateOnly)}
		if code == "vat" {
			selection["voluntary"] = true
		}
		selections = append(selections, selection)
	}
	batch := createLaterTypeBatch(t, s, tokenOwner, tin, selections...)
	out := make(map[string]TypeRegistration, len(batch.Registrations))
	for _, reg := range batch.Registrations {
		rec := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, reg.Reference, "approve"), approveBody(t, 1), "")
		assertStatus(t, rec, http.StatusOK)
		approved := decodeTypeRegistration(t, rec)
		if approved.State != TypeRegistrationStateActive {
			t.Fatalf("activated type %s = %+v", approved.Type, approved)
		}
		out[approved.Type] = approved
	}
	return out
}

func f0oBusinessState(t *testing.T, s *testServer) string {
	t.Helper()
	return scalarString(t, s.store, `SELECT concat_ws('|',
		(SELECT count(*) FROM party),
		(SELECT count(*) FROM taxpayer),
		(SELECT count(*) FROM type_registration),
		(SELECT count(*) FROM type_registration_details),
		(SELECT count(*) FROM segmentation_decision),
		(SELECT count(*) FROM transfer_case),
		(SELECT count(*) FROM party_profile_version),
		(SELECT string_agg(reference || ':' || office || ':' || service_group, ',' ORDER BY reference) FROM party))`)
}

func TestF0oSnapshotCarriesFactsAtCutoff(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	app := approveIndividual(t, s)
	tin := app.Taxpayer.TIN
	verifiedTurnoverProof(t, s, app.Reference)
	vat := f0oActivateTypes(t, s, tin, "vat")["vat"]

	rec := s.request(t, tokenMakerA, http.MethodPost, e5AuthorityPath(tin),
		mustJSON(t, AuthorityTransferRequest{
			ToOffice: "B", ToSegment: countrypack.SizeLarge, Promote: true,
			Address: districtAddress(s, 5), Reason: "review",
		}), "f0o-transfer")
	assertStatus(t, rec, http.StatusOK)
	c := decodeTransferCase(t, rec)
	e5HandOver(t, s, tokenSupervisor, c.Reference, c.Revision)
	clk.Set(fixedInstant.Add(time.Hour))
	assertStatus(t, s.request(t, "large-supervisor-b", http.MethodPost, e5cAcceptPath(c.Reference), "", "f0o-accept"), http.StatusOK)

	actor := f0oServiceActor(t, "B", countrypack.SizeLarge)
	day := fixedInstant.Format(time.DateOnly)
	before := f0oSnapshot(t, s, actor, vat.Reference, day, fixedInstant.Format(time.RFC3339))
	if before.Office != "A" || before.TaxpayerReference != app.TaxpayerRef || before.TIN != tin ||
		before.OwnerPrincipal != "principal-owner" {
		t.Fatalf("snapshot before transfer = %+v", before)
	}
	after := f0oSnapshot(t, s, actor, vat.Reference, day, clk.Now().Format(time.RFC3339))
	if after.Office != "B" || after.Segment != countrypack.SizeLarge ||
		after.TaxpayerReference != app.TaxpayerRef || after.TIN != tin ||
		after.OwnerPrincipal != "principal-owner" || after.FiscalYearEnd != "" {
		t.Fatalf("snapshot after transfer = %+v", after)
	}
	body := f0oSnapshotMap(t, after)
	for _, key := range []string{"taxpayer_reference", "tin", "office", "segment", "owner_principal"} {
		if _, ok := body[key]; !ok {
			t.Fatalf("snapshot JSON missing %q: %v", key, body)
		}
	}
	if _, ok := body["fiscal_year_end"]; ok {
		t.Fatalf("VAT snapshot carried fiscal_year_end: %v", body)
	}
	wantRows(t, "accepted transfers", scalarInt(t, s.store,
		`SELECT count(*) FROM transfer_case WHERE reference = $1 AND state = 'accepted'`, c.Reference), 1)
	wantRows(t, "office assignment history", scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`, app.Party, ActionOfficeAssigned), 1)
}

func TestF0oSnapshotRefusalReleasesNoFactsAndIsAudited(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	verifiedTurnoverProof(t, s, app.Reference)
	ref := f0oActivateTypes(t, s, app.Taxpayer.TIN, "vat")["vat"].Reference

	entitled := s.request(t, tokenService, http.MethodGet, snapshotBase+ref+"/snapshot", "", "")
	assertStatus(t, entitled, http.StatusOK)
	var body map[string]any
	if err := json.Unmarshal(entitled.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode entitled snapshot: %v", err)
	}
	for _, key := range []string{"taxpayer_reference", "tin", "office", "segment", "owner_principal"} {
		if _, ok := body[key]; !ok {
			t.Fatalf("entitled snapshot missing %q: %v", key, body)
		}
	}

	before := f0oBusinessState(t, s)
	denied := r13aRequest(t, s, tokenOwner, http.MethodGet, snapshotBase+ref+"/snapshot", "", "f0o-denied")
	assertStatus(t, denied, http.StatusForbidden)
	for _, key := range []string{"taxpayer_reference", "tin", "office", "segment", "owner_principal", "fiscal_year_end", "eligibility"} {
		if strings.Contains(denied.Body.String(), `"`+key+`"`) {
			t.Fatalf("refusal leaked %q: %s", key, denied.Body.String())
		}
	}
	if got := f0oBusinessState(t, s); got != before {
		t.Fatalf("refusal changed business state: before %s after %s", before, got)
	}
	wantRows(t, "denied refusal audits", scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE request_id = 'f0o-denied' AND action = 'refusal' AND outcome = 'denied' AND actor = 'principal-owner' AND reason = 'forbidden'`), 1)
	wantRows(t, "owner protected reads", scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'protected_read' AND actor = 'principal-owner'`), 0)
	wantRows(t, "service protected reads", scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'protected_read' AND reason = 'registration_snapshot_v1' AND actor = 'principal-service' AND target = $1`, ref), 1)
	if event := r13aEvent(t, s, "f0o-denied"); event.action != "refusal" {
		t.Fatalf("denied snapshot event = %+v", event)
	}
}

func TestF0oSnapshotFiscalYearEndOnlyForIncomeTypes(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := e2gApproveCompany(t, s, e2gCompanyProfile("6201", "06-30", "1 Main St"))
	verifiedTurnoverProof(t, s, app.Reference)
	refs := f0oActivateTypes(t, s, app.Taxpayer.TIN, "income_tax", "vat")
	actor := testPrincipal(t, tokenService)

	income := f0oSnapshot(t, s, actor, refs["income_tax"].Reference, "", "")
	if income.FiscalYearEnd != "06-30" {
		t.Fatalf("income snapshot fiscal year end = %q, want 06-30", income.FiscalYearEnd)
	}
	if got := f0oSnapshotMap(t, income)["fiscal_year_end"]; got != "06-30" {
		t.Fatalf("income snapshot JSON fiscal_year_end = %v", got)
	}
	vat := f0oSnapshot(t, s, actor, refs["vat"].Reference, "", "")
	if vat.FiscalYearEnd != "" {
		t.Fatalf("VAT snapshot fiscal year end = %q, want empty", vat.FiscalYearEnd)
	}
	if _, ok := f0oSnapshotMap(t, vat)["fiscal_year_end"]; ok {
		t.Fatal("VAT snapshot JSON carried fiscal_year_end")
	}
	if s.svc.incomeType("unknown") {
		t.Fatal("unknown tax type treated as income type")
	}
}

func TestF0oSnapshotAssignmentReadFailure(t *testing.T) {
	t.Parallel()
	if _, err := snapshotAssignmentAt(t.Context(), &e12eScriptedTx{}, "party-x",
		registryTime{Date: fixedInstant.Format(time.DateOnly), Cutoff: fixedInstant}); err == nil {
		t.Fatal("snapshot assignment read failure = nil")
	}
}
