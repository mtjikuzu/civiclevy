package filing_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	f4cClientRef  = "taxpayer-000000001"
	f4cOwner      = "principal-owner"
	f4cAgentID    = "principal-agent"
	f4cAgentTin   = "000000001"
	f4cMandateRef = "mandate-1"
	f4cValidFrom  = "2027-01-01"
	f4cValidUntil = "2027-02-01"
	f4cVATFields  = `{"box_01_std_sales":"250000.00","box_02_output_vat":"25000.00",` +
		`"box_03_input_vat":"9000.00","box_04_import_vat":"1000.00","box_05_net_tax_due":"15000.00"}`
	f4cAmendedFields = `{"box_01_std_sales":"250000.00","box_02_output_vat":"25000.00",` +
		`"box_03_input_vat":"12000.00","box_04_import_vat":"1000.00","box_05_net_tax_due":"12000.00"}`
	f4cVATMandate  = "mandate-vat"
	f4cPayeMandate = "mandate-paye"
)

type f4cMandate struct {
	ref        string
	principal  string
	client     string
	state      string
	validFrom  string
	validUntil string
	scopes     []filing.MandateScope
}

func f4cAgent() auth.Principal {
	return f4cAgentIDPrincipal(f4cAgentID)
}

func f4cAgentIDPrincipal(id string) auth.Principal {
	return auth.Principal{ID: domain.PrincipalID(id), Roles: []auth.Role{auth.RoleApplicant}}
}

func f4cScope(action, taxType string) filing.MandateScope {
	return filing.MandateScope{Action: action, TaxType: taxType}
}

func f4cSeedMandate(t *testing.T, st *store.Store, m f4cMandate) {
	t.Helper()
	var ended *time.Time
	if m.state != filing.MandateStateAccepted && m.state != filing.MandateStateSuspended {
		at := f1iInstant.UTC()
		ended = &at
	}
	if _, err := st.Exec(t.Context(),
		`INSERT INTO mandate_view
		 (mandate_reference, client_reference, representative_reference,
		  representative_principal, valid_from, valid_until, state, ended_at,
		  revision, updated_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,1,$9)`,
		m.ref, m.client, "taxpayer-rep", m.principal, m.validFrom, m.validUntil,
		m.state, ended, f1iInstant.UTC()); err != nil {
		t.Fatalf("seed mandate %s: %v", m.ref, err)
	}
	for _, scope := range m.scopes {
		if _, err := st.Exec(t.Context(),
			`INSERT INTO mandate_view_scope (mandate_reference, action, tax_type)
			 VALUES ($1, $2, $3)`,
			m.ref, scope.Action, scope.TaxType); err != nil {
			t.Fatalf("seed mandate scope %s: %v", m.ref, err)
		}
	}
}

func f4cSeedVATObligation(t *testing.T, st *store.Store) {
	t.Helper()
	insertFilingView(t, st, "typereg-1", f4cAgentTin, f4cOwner, "A", "vat")
	insertFilingObligation(t, st, f1eObligation{
		ref: "ob-1", registration: "typereg-1", periodStart: "2026-12-01",
		opensOn: "2027-01-01", statutory: "2027-01-20", effective: "2027-02-20", state: "open",
	})
}

func f4cSeedPayeObligation(t *testing.T, st *store.Store) {
	t.Helper()
	insertFilingView(t, st, "typereg-paye", f4cAgentTin, f4cOwner, "A", "paye")
	insertFilingObligation(t, st, f1eObligation{
		ref: "ob-paye", registration: "typereg-paye", returnType: "paye_monthly",
		periodStart: "2026-12-01", opensOn: "2027-01-01",
		statutory: "2027-01-20", effective: "2027-02-20", state: "open",
	})
}

func f4cSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var mandates string
	if err := st.QueryRow(t.Context(), `SELECT
		COALESCE((SELECT string_agg(to_jsonb(m)::text, ',' ORDER BY m.mandate_reference)
		          FROM mandate_view m), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(s)::text, ',' ORDER BY s.mandate_reference, s.action, s.tax_type)
		          FROM mandate_view_scope s), '')`).Scan(&mandates); err != nil {
		t.Fatalf("read mandate snapshot: %v", err)
	}
	return f1sSnapshot(t, st) + "|" + f2iSnapshot(t, st) + "|" + f2gSnapshot(t, st) + "|" +
		obligationDataSnapshot(t, st) + "|" + mandates
}

func f4cAssertUnchanged(t *testing.T, st *store.Store, before, label string) {
	t.Helper()
	if after := f4cSnapshot(t, st); after != before {
		t.Fatalf("%s changed state:\nbefore=%s\nafter=%s", label, before, after)
	}
}

func f4cVersionSubmitter(t *testing.T, st *store.Store, ref string, version int) (string, string) {
	t.Helper()
	var submittedBy, onBehalfOf string
	if err := st.QueryRow(t.Context(),
		`SELECT submitted_by, on_behalf_of FROM return_version
		 WHERE "return" = $1 AND version_no = $2`, ref, version).
		Scan(&submittedBy, &onBehalfOf); err != nil {
		t.Fatalf("read version submitter %s/v%d: %v", ref, version, err)
	}
	return submittedBy, onBehalfOf
}

func f4cAssertVersionRecords(t *testing.T, st *store.Store, ref string, version int,
	wantVersion filing.ReturnVersionView,
) {
	t.Helper()
	submittedBy, onBehalfOf := f4cVersionSubmitter(t, st, ref, version)
	if wantVersion.SubmittedBy != f4cAgentID || wantVersion.OnBehalfOf != f4cClientRef ||
		submittedBy != f4cAgentID || onBehalfOf != f4cClientRef {
		t.Fatalf("version %s/v%d submitter = %s on behalf %s, view %s/%s",
			ref, version, submittedBy, onBehalfOf,
			wantVersion.SubmittedBy, wantVersion.OnBehalfOf)
	}
}

func f4cAssertOneFiledVersion(t *testing.T, st *store.Store, ref string) {
	t.Helper()
	var drafts, versions, receipts, assessments, handoffs, events int64
	if err := st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM return_draft WHERE "return" = $1),
		(SELECT count(*) FROM return_version WHERE "return" = $1),
		(SELECT count(*) FROM filing_receipt WHERE "return" = $1),
		(SELECT count(*) FROM assessment WHERE "return" = $1),
		(SELECT count(*) FROM liability_handoff WHERE "return" = $1),
		(SELECT count(*) FROM outbox WHERE event_type = $2)`,
		ref, filing.EventType(filing.ActionReturnSubmitted)).
		Scan(&drafts, &versions, &receipts, &assessments, &handoffs, &events); err != nil {
		t.Fatalf("read filed version counts: %v", err)
	}
	if drafts != 0 || versions != 1 || receipts != 1 || assessments != 1 ||
		handoffs != 1 || events != 1 {
		t.Fatalf("filed counts = draft %d version %d receipt %d assessment %d handoff %d event %d, "+
			"want 0/1/1/1/1/1", drafts, versions, receipts, assessments, handoffs, events)
	}
}

func f4cAssertDraft(t *testing.T, st *store.Store, ref string, revision int) {
	t.Helper()
	var storedRevision int
	if err := st.QueryRow(t.Context(),
		`SELECT revision FROM return_draft WHERE "return" = $1`, ref).
		Scan(&storedRevision); err != nil {
		t.Fatalf("read draft %s: %v", ref, err)
	}
	if storedRevision != revision {
		t.Fatalf("draft %s revision = %d, want %d", ref, storedRevision, revision)
	}
}

func TestF4cAgentSubmitsClientVATReturnRecordingAgentAndClient(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f4cSeedVATObligation(t, st)
	f4cSeedMandate(t, st, f4cMandate{
		ref: f4cMandateRef, principal: f4cAgentID, client: f4cClientRef,
		state: filing.MandateStateAccepted, validFrom: f4cValidFrom, validUntil: f4cValidUntil,
		scopes: []filing.MandateScope{f4cScope(filing.MandateActionFileReturn, "vat")},
	})
	opened := f1iDecodeReturn(t, f1iRequest(t, handler, f4cAgent(), http.MethodPost,
		"/api/v1/obligations/ob-1/returns", ""), http.StatusCreated)
	f1iDecodeReturn(t, f1iRequest(t, handler, f4cAgent(), http.MethodPut,
		f1iDraftPath(opened.Reference), `{"revision":1,"fields":`+f4cVATFields+`}`),
		http.StatusOK)
	submitted := f1lDecodeVersion(t, f1lSubmit(t, handler, f4cAgent(), opened.Reference,
		`{}`, "f4c-agent-vat"), http.StatusCreated)
	if submitted.Version != 1 || submitted.State != filing.ReturnStateSubmitted ||
		submitted.SubmittedBy != f4cAgentID || submitted.OnBehalfOf != f4cClientRef {
		t.Fatalf("agent submitted version = %+v, want version 1 with agent and client", submitted)
	}
	f4cAssertVersionRecords(t, st, opened.Reference, 1, submitted)
	f4cAssertOneFiledVersion(t, st, opened.Reference)
	detail := f1lDecodeVersion(t, f1lRequest(t, handler, f4cAgent(), http.MethodGet,
		f1lVersionPath(opened.Reference, 1), "", ""), http.StatusOK)
	if detail.SubmittedBy != f4cAgentID || detail.OnBehalfOf != f4cClientRef {
		t.Fatalf("agent read version = %+v, want agent and client recorded", detail)
	}
}

func TestF4cAgentOpenAndSubmitPayrollReturnRefusedMissingTaxType(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f4cSeedVATObligation(t, st)
	f4cSeedPayeObligation(t, st)
	f4cSeedMandate(t, st, f4cMandate{
		ref: f4cMandateRef, principal: f4cAgentID, client: f4cClientRef,
		state: filing.MandateStateAccepted, validFrom: f4cValidFrom, validUntil: f4cValidUntil,
		scopes: []filing.MandateScope{f4cScope(filing.MandateActionFileReturn, "vat")},
	})
	f1iDecodeReturn(t, f1iRequest(t, handler, f4cAgent(), http.MethodPost,
		"/api/v1/obligations/ob-1/returns", ""), http.StatusCreated)
	before := f4cSnapshot(t, st)
	f1iAssertProblem(t, f1iRequest(t, handler, f4cAgent(), http.MethodPost,
		"/api/v1/obligations/ob-paye/returns", ""),
		http.StatusForbidden, "/mandate", "mandate_scope_missing")
	f4cAssertUnchanged(t, st, before, "opening payroll return")

	payeDraft := f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		"/api/v1/obligations/ob-paye/returns", ""), http.StatusCreated)
	before = f4cSnapshot(t, st)
	f1iAssertProblem(t, f1iRequest(t, handler, f4cAgent(), http.MethodPut,
		f1iDraftPath(payeDraft.Reference), `{"revision":1,"fields":{}}`),
		http.StatusForbidden, "/mandate", "mandate_scope_missing")
	f4cAssertUnchanged(t, st, before, "saving payroll draft")
	f1iAssertProblem(t, f1lSubmit(t, handler, f4cAgent(), payeDraft.Reference,
		`{}`, "f4c-paye-submit"),
		http.StatusForbidden, "/mandate", "mandate_scope_missing")
	f4cAssertUnchanged(t, st, before, "submitting payroll return")
	f4cAssertDraft(t, st, payeDraft.Reference, 1)
}

func TestF4cAgentSubmitRefusedWhenMandateExpiredDraftKept(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f4cSeedVATObligation(t, st)
	opened := f1iOpenReturn(t, handler, "ob-1")
	f1sSaveDraft(t, handler, opened.Reference, f4cVATFields)
	f4cSeedMandate(t, st, f4cMandate{
		ref: f4cMandateRef, principal: f4cAgentID, client: f4cClientRef,
		state: filing.MandateStateAccepted, validFrom: "2026-12-01", validUntil: "2027-01-04",
		scopes: []filing.MandateScope{f4cScope(filing.MandateActionFileReturn, "vat")},
	})
	before := f4cSnapshot(t, st)
	f1iAssertProblem(t, f1lSubmit(t, handler, f4cAgent(), opened.Reference,
		`{}`, "f4c-expired-submit"),
		http.StatusForbidden, "/mandate", "mandate_scope_missing")
	f4cAssertUnchanged(t, st, before, "submission under an expired mandate")
	f4cAssertDraft(t, st, opened.Reference, 2)
}

func TestF4cAgentWithoutMandateGetsNotFoundListingObligations(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	handler := filing.NewObligationHandler(st, f1iPack(t), f1iClock())
	f4cSeedVATObligation(t, st)
	before := f4cSnapshot(t, st)
	targets := []string{
		"/api/v1/taxpayers/" + f4cAgentTin + "/obligations",
		"/api/v1/registrations/typereg-1/obligations",
		"/api/v1/obligations/ob-1",
	}
	for _, target := range targets {
		rec := f1iRequest(t, handler, f4cAgent(), http.MethodGet, target, "")
		f1iAssertProblem(t, rec, http.StatusNotFound, "", "")
	}
	f4cAssertUnchanged(t, st, before, "listing obligations without a mandate")
}

func TestF4cAgentListsOnlyObligationsInMandateReadScope(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	handler := filing.NewObligationHandler(st, f1iPack(t), f1iClock())
	f4cSeedVATObligation(t, st)
	f4cSeedPayeObligation(t, st)
	f4cSeedMandate(t, st, f4cMandate{
		ref: f4cVATMandate, principal: f4cAgentID, client: f4cClientRef,
		state: filing.MandateStateAccepted, validFrom: f4cValidFrom, validUntil: f4cValidUntil,
		scopes: []filing.MandateScope{f4cScope(filing.MandateActionReadObligations, "vat")},
	})
	f4cAssertAgentSeesOnlyVAT(t, handler)
	before := f4cSnapshot(t, st)
	for _, target := range []string{
		"/api/v1/registrations/typereg-paye/obligations",
		"/api/v1/obligations/ob-paye",
	} {
		rec := f1iRequest(t, handler, f4cAgent(), http.MethodGet, target, "")
		f1iAssertProblem(t, rec, http.StatusForbidden, "/mandate", "mandate_scope_missing")
	}
	f4cAssertUnchanged(t, st, before, "listing outside mandate tax type")
}

func f4cAssertAgentSeesOnlyVAT(t *testing.T, handler http.Handler) {
	t.Helper()
	page := decodeObligationPage(t, f1iRequest(t, handler, f4cAgent(), http.MethodGet,
		"/api/v1/taxpayers/"+f4cAgentTin+"/obligations", ""), http.StatusOK)
	if len(page.Obligations) != 1 || page.Obligations[0].Reference != "ob-1" ||
		page.Obligations[0].TaxType != "vat" {
		t.Fatalf("agent taxpayer obligations = %+v, want only the VAT obligation", page.Obligations)
	}
	regPage := decodeObligationPage(t, f1iRequest(t, handler, f4cAgent(), http.MethodGet,
		"/api/v1/registrations/typereg-1/obligations", ""), http.StatusOK)
	if len(regPage.Obligations) != 1 || regPage.Obligations[0].Reference != "ob-1" {
		t.Fatalf("agent registration obligations = %+v, want only the VAT obligation",
			regPage.Obligations)
	}
	view := decodeObligationView(t, f1iRequest(t, handler, f4cAgent(), http.MethodGet,
		"/api/v1/obligations/ob-1", ""))
	if view.Reference != "ob-1" || view.TaxType != "vat" {
		t.Fatalf("agent single obligation = %+v, want ob-1 vat", view)
	}
}

func TestF4cAgentListingRefusedForMissingActionOrInvalidMandate(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	handler := filing.NewObligationHandler(st, f1iPack(t), f1iClock())
	f4cSeedVATObligation(t, st)
	f4cSeedMandate(t, st, f4cMandate{
		ref: "mandate-file-only", principal: "principal-agent-file", client: f4cClientRef,
		state: filing.MandateStateAccepted, validFrom: f4cValidFrom, validUntil: f4cValidUntil,
		scopes: []filing.MandateScope{f4cScope(filing.MandateActionFileReturn, "vat")},
	})
	f4cSeedMandate(t, st, f4cMandate{
		ref: "mandate-revoked", principal: "principal-agent-revoked", client: f4cClientRef,
		state: filing.MandateStateRevoked, validFrom: f4cValidFrom, validUntil: f4cValidUntil,
		scopes: []filing.MandateScope{f4cScope(filing.MandateActionReadObligations, "vat")},
	})
	f4cSeedMandate(t, st, f4cMandate{
		ref: "mandate-suspended", principal: "principal-agent-suspended", client: f4cClientRef,
		state: filing.MandateStateSuspended, validFrom: f4cValidFrom, validUntil: f4cValidUntil,
		scopes: []filing.MandateScope{f4cScope(filing.MandateActionReadObligations, "vat")},
	})
	f4cSeedMandate(t, st, f4cMandate{
		ref: "mandate-expired", principal: "principal-agent-expired", client: f4cClientRef,
		state: filing.MandateStateAccepted, validFrom: f4cValidFrom, validUntil: "2027-01-04",
		scopes: []filing.MandateScope{f4cScope(filing.MandateActionReadObligations, "vat")},
	})
	f4cSeedMandate(t, st, f4cMandate{
		ref: "mandate-other", principal: "principal-agent-other", client: "taxpayer-other",
		state: filing.MandateStateAccepted, validFrom: f4cValidFrom, validUntil: f4cValidUntil,
		scopes: []filing.MandateScope{f4cScope(filing.MandateActionReadObligations, "vat")},
	})
	before := f4cSnapshot(t, st)
	target := "/api/v1/taxpayers/" + f4cAgentTin + "/obligations"
	cases := []struct {
		principal string
		status    int
		pointer   string
		reason    string
	}{
		{"principal-agent-file", http.StatusForbidden, "/mandate", "mandate_scope_missing"},
		{"principal-agent-revoked", http.StatusForbidden, "/mandate", "mandate_scope_missing"},
		{"principal-agent-suspended", http.StatusForbidden, "/mandate", "mandate_scope_missing"},
		{"principal-agent-expired", http.StatusForbidden, "/mandate", "mandate_scope_missing"},
		{"principal-agent-other", http.StatusNotFound, "", ""},
		{f4cAgentID, http.StatusNotFound, "", ""},
	}
	for _, tc := range cases {
		rec := f1iRequest(t, handler, f4cAgentIDPrincipal(tc.principal),
			http.MethodGet, target, "")
		f1iAssertProblem(t, rec, tc.status, tc.pointer, tc.reason)
	}
	f4cAssertUnchanged(t, st, before, "refused agent listing")
}

func TestF4cAgentFilesNilReturnForClient(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f4cSeedVATObligation(t, st)
	f4cSeedMandate(t, st, f4cMandate{
		ref: f4cMandateRef, principal: f4cAgentID, client: f4cClientRef,
		state: filing.MandateStateAccepted, validFrom: f4cValidFrom, validUntil: f4cValidUntil,
		scopes: []filing.MandateScope{f4cScope(filing.MandateActionFileReturn, "vat")},
	})
	view := f1lDecodeVersion(t, f1lRequest(t, handler, f4cAgent(), http.MethodPost,
		f1yNilReturnPath("ob-1"), "", "f4c-agent-nil"), http.StatusCreated)
	if view.Return == "" || view.Version != 1 || !view.Nil ||
		view.SubmittedBy != f4cAgentID || view.OnBehalfOf != f4cClientRef {
		t.Fatalf("agent nil version = %+v, want nil return with agent and client", view)
	}
	f4cAssertVersionRecords(t, st, view.Return, 1, view)
	f4cAssertOneFiledVersion(t, st, view.Return)
}

func TestF4cAgentNilReturnRefusals(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f4cSeedVATObligation(t, st)
	f4cSeedMandate(t, st, f4cMandate{
		ref: "mandate-read", principal: "principal-agent-read", client: f4cClientRef,
		state: filing.MandateStateAccepted, validFrom: f4cValidFrom, validUntil: f4cValidUntil,
		scopes: []filing.MandateScope{f4cScope(filing.MandateActionReadObligations, "vat")},
	})
	f4cSeedMandate(t, st, f4cMandate{
		ref: "mandate-paye", principal: "principal-agent-paye", client: f4cClientRef,
		state: filing.MandateStateAccepted, validFrom: f4cValidFrom, validUntil: f4cValidUntil,
		scopes: []filing.MandateScope{f4cScope(filing.MandateActionFileReturn, "paye")},
	})
	f4cSeedMandate(t, st, f4cMandate{
		ref: "mandate-revoked", principal: "principal-agent-revoked", client: f4cClientRef,
		state: filing.MandateStateRevoked, validFrom: f4cValidFrom, validUntil: f4cValidUntil,
		scopes: []filing.MandateScope{f4cScope(filing.MandateActionFileReturn, "vat")},
	})
	before := f4cSnapshot(t, st)
	cases := []struct {
		principal string
		status    int
		pointer   string
		reason    string
	}{
		{"principal-agent-read", http.StatusForbidden, "/mandate", "mandate_scope_missing"},
		{"principal-agent-paye", http.StatusForbidden, "/mandate", "mandate_scope_missing"},
		{"principal-agent-revoked", http.StatusForbidden, "/mandate", "mandate_scope_missing"},
		{f4cAgentID, http.StatusNotFound, "", ""},
	}
	for i, tc := range cases {
		rec := f1lRequest(t, handler, f4cAgentIDPrincipal(tc.principal), http.MethodPost,
			f1yNilReturnPath("ob-1"), "", "f4c-nil-refused-"+jsonNumber(i))
		f1iAssertProblem(t, rec, tc.status, tc.pointer, tc.reason)
	}
	f4cAssertUnchanged(t, st, before, "refused agent nil return")
}

func TestF4cAgentAmendsPostedReturnForClient(t *testing.T) {
	t.Parallel()
	handler, st, ref := f2iPostedReturn(t)
	f4cSeedMandate(t, st, f4cMandate{
		ref: f4cMandateRef, principal: f4cAgentID, client: f4cClientRef,
		state: filing.MandateStateAccepted, validFrom: f4cValidFrom, validUntil: f4cValidUntil,
		scopes: []filing.MandateScope{f4cScope(filing.MandateActionFileReturn, "vat")},
	})
	versionOne := f2iVersionRow(t, st, ref, 1)
	started := f1iDecodeReturn(t, f1iRequest(t, handler, f4cAgent(), http.MethodPost,
		f2iAmendPath(ref), `{"reason":"Correct input VAT"}`), http.StatusCreated)
	if started.UpdatedBy != f4cAgentID || started.Reference != ref {
		t.Fatalf("agent amendment draft = %+v, want draft by agent", started)
	}
	f1iDecodeReturn(t, f1iRequest(t, handler, f4cAgent(), http.MethodPut,
		f1iDraftPath(ref), `{"revision":1,"fields":`+f4cAmendedFields+`}`), http.StatusOK)
	submitted := f1lDecodeVersion(t, f1lSubmit(t, handler, f4cAgent(), ref,
		`{"confirm_supersede":true}`, "f4c-agent-amend"), http.StatusCreated)
	if submitted.Version != 2 || submitted.Kind != filing.ReturnKindTaxpayerAmendment ||
		submitted.SubmittedBy != f4cAgentID || submitted.OnBehalfOf != f4cClientRef {
		t.Fatalf("agent amended version = %+v, want version 2 with agent and client", submitted)
	}
	f4cAssertVersionRecords(t, st, ref, 2, submitted)
	versionTwo := f2iVersionRow(t, st, ref, submitted.Version)
	if !strings.Contains(versionTwo, f4cAgentID) || !strings.Contains(versionTwo, f4cClientRef) {
		t.Fatalf("version 2 row = %s, want agent and client recorded", versionTwo)
	}
	if got := f2iVersionRow(t, st, ref, 1); got != versionOne {
		t.Fatalf("version 1 changed after agent amendment:\nbefore=%s\nafter=%s", versionOne, got)
	}
}

func TestF4cAgentAmendRefusedWithoutFileReturnAction(t *testing.T) {
	t.Parallel()
	handler, st, ref := f2iPostedReturn(t)
	f4cSeedMandate(t, st, f4cMandate{
		ref: f4cMandateRef, principal: f4cAgentID, client: f4cClientRef,
		state: filing.MandateStateAccepted, validFrom: f4cValidFrom, validUntil: f4cValidUntil,
		scopes: []filing.MandateScope{f4cScope(filing.MandateActionReadObligations, "vat")},
	})
	before := f4cSnapshot(t, st)
	f1iAssertProblem(t, f1iRequest(t, handler, f4cAgent(), http.MethodPost,
		f2iAmendPath(ref), `{"reason":"Correct input VAT"}`),
		http.StatusForbidden, "/mandate", "mandate_scope_missing")
	f4cAssertUnchanged(t, st, before, "agent amendment without file_return")
}

func TestF4cAgentRequestsExtensionForClientAndRefusals(t *testing.T) {
	t.Parallel()
	f := newF2fFixture(t)
	f.seedObligation(f2fOpenObligation())
	f4cSeedMandate(t, f.st, f4cMandate{
		ref: "mandate-read", principal: "principal-agent-read", client: f4cClientRef,
		state: filing.MandateStateAccepted, validFrom: f4cValidFrom, validUntil: f4cValidUntil,
		scopes: []filing.MandateScope{f4cScope(filing.MandateActionReadObligations, "vat")},
	})
	f4cSeedMandate(t, f.st, f4cMandate{
		ref: "mandate-paye", principal: "principal-agent-paye", client: f4cClientRef,
		state: filing.MandateStateAccepted, validFrom: f4cValidFrom, validUntil: f4cValidUntil,
		scopes: []filing.MandateScope{f4cScope(filing.MandateActionRequestExtension, "paye")},
	})
	f4cSeedMandate(t, f.st, f4cMandate{
		ref: "mandate-revoked", principal: "principal-agent-revoked", client: f4cClientRef,
		state: filing.MandateStateRevoked, validFrom: f4cValidFrom, validUntil: f4cValidUntil,
		scopes: []filing.MandateScope{f4cScope(filing.MandateActionRequestExtension, "vat")},
	})
	f4cSeedMandate(t, f.st, f4cMandate{
		ref: f4cMandateRef, principal: f4cAgentID, client: f4cClientRef,
		state: filing.MandateStateAccepted, validFrom: f4cValidFrom, validUntil: f4cValidUntil,
		scopes: []filing.MandateScope{f4cScope(filing.MandateActionRequestExtension, "vat")},
	})
	before := f4cSnapshot(t, f.st)
	cases := []struct {
		principal string
		status    int
		pointer   string
		reason    string
	}{
		{"principal-agent-read", http.StatusForbidden, "/mandate", "mandate_scope_missing"},
		{"principal-agent-paye", http.StatusForbidden, "/mandate", "mandate_scope_missing"},
		{"principal-agent-revoked", http.StatusForbidden, "/mandate", "mandate_scope_missing"},
		{"principal-agent-none", http.StatusNotFound, "", ""},
	}
	for _, tc := range cases {
		rec := f2fCall(t, f.handler, f4cAgentIDPrincipal(tc.principal), http.MethodPost,
			"/api/v1/obligations/ob-dec/extension-requests", `{"reason":"Additional time"}`)
		f1iAssertProblem(t, rec, tc.status, tc.pointer, tc.reason)
	}
	f4cAssertUnchanged(t, f.st, before, "refused agent extension request")

	rec := f2fCall(t, f.handler, f4cAgent(), http.MethodPost,
		"/api/v1/obligations/ob-dec/extension-requests", `{"reason":"Additional time"}`)
	view := decodeF2fView(t, rec, http.StatusCreated)
	if view.State != "proposed" || view.ProposedBy != f4cAgentID ||
		view.SubjectReference != "ob-dec" || view.Reason != "Additional time" {
		t.Fatalf("agent extension request = %+v, want proposed for ob-dec by agent", view)
	}
}

func TestF4cAgentReturnReadRefusedWithoutMandateScope(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f4cSeedVATObligation(t, st)
	opened := f1iOpenReturn(t, handler, "ob-1")
	f4cSeedMandate(t, st, f4cMandate{
		ref: "mandate-paye", principal: "principal-agent-paye", client: f4cClientRef,
		state: filing.MandateStateAccepted, validFrom: f4cValidFrom, validUntil: f4cValidUntil,
		scopes: []filing.MandateScope{f4cScope(filing.MandateActionFileReturn, "paye")},
	})
	before := f4cSnapshot(t, st)
	readPath := "/api/v1/returns/" + opened.Reference
	validationPath := readPath + "/validation"
	cases := []struct {
		actor   auth.Principal
		method  string
		target  string
		status  int
		pointer string
		reason  string
	}{
		{f4cAgentIDPrincipal("principal-agent-paye"), http.MethodGet, readPath,
			http.StatusForbidden, "/mandate", "mandate_scope_missing"},
		{f4cAgent(), http.MethodGet, readPath, http.StatusNotFound, "", ""},
		{f4cAgentIDPrincipal("principal-agent-paye"), http.MethodPost, validationPath,
			http.StatusForbidden, "/mandate", "mandate_scope_missing"},
		{f4cAgent(), http.MethodGet, f1lVersionsPath(opened.Reference),
			http.StatusNotFound, "", ""},
	}
	for _, tc := range cases {
		rec := f1iRequest(t, handler, tc.actor, tc.method, tc.target, "")
		f1iAssertProblem(t, rec, tc.status, tc.pointer, tc.reason)
	}
	f4cAssertUnchanged(t, st, before, "refused agent return read")
}

func TestF4cMandateCheckedAtEachCommand(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f4cSeedVATObligation(t, st)
	f4cSeedMandate(t, st, f4cMandate{
		ref: f4cMandateRef, principal: f4cAgentID, client: f4cClientRef,
		state: filing.MandateStateAccepted, validFrom: f4cValidFrom, validUntil: f4cValidUntil,
		scopes: []filing.MandateScope{f4cScope(filing.MandateActionFileReturn, "vat")},
	})
	opened := f1iDecodeReturn(t, f1iRequest(t, handler, f4cAgent(), http.MethodPost,
		"/api/v1/obligations/ob-1/returns", ""), http.StatusCreated)
	f1iDecodeReturn(t, f1iRequest(t, handler, f4cAgent(), http.MethodPut,
		f1iDraftPath(opened.Reference), `{"revision":1,"fields":`+f4cVATFields+`}`),
		http.StatusOK)
	if _, err := st.Exec(t.Context(),
		`UPDATE mandate_view SET valid_until = $2 WHERE mandate_reference = $1`,
		f4cMandateRef, "2027-01-04"); err != nil {
		t.Fatalf("expire mandate: %v", err)
	}
	before := f4cSnapshot(t, st)
	f1iAssertProblem(t, f1iRequest(t, handler, f4cAgent(), http.MethodPut,
		f1iDraftPath(opened.Reference), `{"revision":2,"fields":{}}`),
		http.StatusForbidden, "/mandate", "mandate_scope_missing")
	f1iAssertProblem(t, f1lSubmit(t, handler, f4cAgent(), opened.Reference,
		`{}`, "f4c-expired-key"),
		http.StatusForbidden, "/mandate", "mandate_scope_missing")
	f4cAssertUnchanged(t, st, before, "commands after mandate expiry")
	f4cAssertDraft(t, st, opened.Reference, 2)

	if _, err := st.Exec(t.Context(),
		`UPDATE mandate_view SET valid_until = $2 WHERE mandate_reference = $1`,
		f4cMandateRef, f4cValidUntil); err != nil {
		t.Fatalf("renew mandate: %v", err)
	}
	submitted := f1lDecodeVersion(t, f1lSubmit(t, handler, f4cAgent(), opened.Reference,
		`{}`, "f4c-renewed-key"), http.StatusCreated)
	f4cAssertVersionRecords(t, st, opened.Reference, 1, submitted)
}
