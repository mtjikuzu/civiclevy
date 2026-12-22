package registration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

func e2cPack(t *testing.T) *countrypack.Pack {
	t.Helper()
	base, err := countrypack.Default(clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatalf("load base pack: %v", err)
	}
	pack := *base
	pack.LegalForms = append([]countrypack.LegalForm{}, base.LegalForms...)
	pack.LegalForms = append(pack.LegalForms,
		countrypack.LegalForm{Code: "trust", Label: "Trust", Issuers: []string{"HOME", "AWAY"}},
		countrypack.LegalForm{Code: "private_company", Label: "Private Company", Issuers: []string{"HOME", "AWAY"}},
	)
	pack.LegalFormTransitions = append([]countrypack.LegalFormTransition{}, base.LegalFormTransitions...)
	pack.LegalFormTransitions = append(pack.LegalFormTransitions,
		countrypack.LegalFormTransition{From: "trust", To: "private_company", Allowed: false, Rule: "legal_form.trust_immutable"},
		countrypack.LegalFormTransition{From: "trust", To: "company", Allowed: false, Rule: "legal_form.trust_immutable"},
		countrypack.LegalFormTransition{From: "cooperative", To: "company", Allowed: false, Rule: "legal_form.cooperative_lock"},
		countrypack.LegalFormTransition{From: "private_company", To: "trust", Allowed: false, Rule: "legal_form.reincorporation_required"},
		countrypack.LegalFormTransition{From: "company", To: "private_company", Allowed: true, Rule: "legal_form.reincorporation"},
		countrypack.LegalFormTransition{From: "private_company", To: "company", Allowed: true, Rule: "legal_form.reincorporation"},
		countrypack.LegalFormTransition{From: "company", To: "cooperative", Allowed: true, Rule: "legal_form.reincorporation"},
	)
	pack.Taxes.Types = append([]countrypack.TaxType{}, base.Taxes.Types...)
	for i := range pack.Taxes.Types {
		if pack.Taxes.Types[i].Code == countrypack.TaxTypeIncome {
			pack.Taxes.Types[i].LegalForms = []string{"company", "cooperative", "trust"}
		}
	}
	return &pack
}

func newE2cServer(t *testing.T) *testServer {
	t.Helper()
	return newTestServerWithPack(t, e2cPack(t))
}

func e2cOrgProfile(legalForm string) map[string]any {
	profile := validOrganisation()
	profile["legal_form"] = legalForm
	if legalForm == "trust" {
		profile["ownership"] = trustDeclarations()
	}
	return profile
}

func e2cProfileWithForm(form string) party.Profile {
	return party.Profile{LegalForm: &form}
}

func e2cOwnerPrincipal() auth.Principal {
	return auth.Principal{ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant}}
}

func e2cCheckerPrincipal() auth.Principal {
	return auth.Principal{
		ID: "principal-checker-a", Roles: []auth.Role{auth.RoleChecker},
		Office: "A", Offices: []auth.Office{"A"},
	}
}

func e2cDraft(t *testing.T, s *testServer, kind, purpose string, profile map[string]any, selections []any) party.Draft {
	t.Helper()
	body := mustJSON(t, map[string]any{
		"kind": kind, "purpose": purpose, "profile": profile, "selections": selections,
	})
	rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", body, "")
	assertStatus(t, rec, http.StatusCreated)
	var draft party.Draft
	if err := json.Unmarshal(rec.Body.Bytes(), &draft); err != nil {
		t.Fatalf("decode draft: %v", err)
	}
	return draft
}

func e2cApproveOrg(t *testing.T, s *testServer, profile map[string]any, selections []any) Application {
	t.Helper()
	draft := e2cDraft(t, s, "organisation", "full", profile, selections)
	if len(selections) > 0 {
		verifiedProof(t, s, draft.Reference, turnoverProof)
	}
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.State != StateCompleted || app.Party == "" || app.Taxpayer == nil {
		t.Fatalf("approved organisation = %+v", app)
	}
	return app
}

func e2cAmendment(t *testing.T, s *testServer, profile map[string]any) party.Draft {
	t.Helper()
	return e2cDraft(t, s, "organisation", PurposeProfileAmendment, profile, nil)
}

func e2cChangeLegalForm(profile map[string]any, target string) map[string]any {
	changed := make(map[string]any, len(profile))
	for key, value := range profile {
		changed[key] = value
	}
	changed["legal_form"] = target
	if target == "cooperative" {
		changed["ownership"] = profile["ownership"].([]map[string]any)[:1]
	}
	return changed
}

func e2cAssertPartyLegalForm(t *testing.T, s *testServer, partyRef string, revision int, wantForm string) {
	t.Helper()
	if got := scalarString(t, s.store,
		`SELECT profile->>'legal_form' FROM party_profile_version WHERE party = $1 AND revision = $2`,
		partyRef, revision); got != wantForm {
		t.Fatalf("party profile revision %d legal form = %q, want %q", revision, got, wantForm)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_profile_version WHERE party = $1`, partyRef); got != int64(revision) {
		t.Fatalf("party profile version rows = %d, want %d", got, revision)
	}
}

func TestE2cCase1ProhibitedTransitionOnSubmission(t *testing.T) {
	t.Parallel()
	s := newE2cServer(t)
	approved := e2cApproveOrg(t, s, e2cOrgProfile("trust"), []any{})
	amendment := e2cAmendment(t, s, e2cOrgProfile("private_company"))

	revision := 1
	_, err := s.svc.Submit(t.Context(), e2cOwnerPrincipal(), "req-e2c-1", amendment.Reference,
		SubmitRequest{Revision: &revision})
	var prohibited *ProhibitedLegalFormTransitionError
	if !errors.As(err, &prohibited) {
		t.Fatalf("Submit error = %v, want *ProhibitedLegalFormTransitionError", err)
	}
	if prohibited.From != "trust" || prohibited.To != "private_company" ||
		prohibited.Rule != "legal_form.trust_immutable" || prohibited.PackVersion != "EXAMPLE-1" {
		t.Fatalf("prohibited transition error = %+v", prohibited)
	}
	if !errors.Is(err, ErrProhibitedLegalFormTransition) || !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("Submit error = %v, want sentinel and invalid domain code", err)
	}

	rec := submitDraft(t, s, tokenOwner, amendment.Reference, 1, "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	problem := decodeProblem(t, rec)
	issue, ok := findIssue(problem.Errors, "/profile/legal_form")
	if !ok || issue.Reason != reasonProhibitedLegalFormTransition {
		t.Fatalf("submit problem errors = %+v", problem.Errors)
	}
	for _, want := range []string{"trust", "private_company", "EXAMPLE-1", "legal_form.trust_immutable"} {
		if !strings.Contains(issue.Detail, want) {
			t.Fatalf("prohibited detail %q does not identify %q", issue.Detail, want)
		}
	}

	e2cAssertPartyLegalForm(t, s, approved.Party, 1, "trust")
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, amendment.Reference); got != StateDraft {
		t.Fatalf("amendment state after refused submission = %q, want draft", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM profile_change_set`); got != 0 {
		t.Fatalf("change sets after refused submission = %d, want 0", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_submitted'`,
		amendment.Reference); got != 0 {
		t.Fatalf("submission history rows after refusal = %d, want 0", got)
	}
}

func TestE2cCase2InvalidatesActiveTaxTypeSubmissionBeforeAndAfterClose(t *testing.T) {
	t.Parallel()
	s := newE2cServer(t)
	e2mForceReview(s)
	profile := e2cOrgProfile("company")
	profile["annual_turnover"] = "500000.00"
	selections := []any{
		map[string]any{"type": "income_tax"},
		map[string]any{"type": "vat"},
	}
	approved := e2cApproveOrg(t, s, profile, selections)
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration WHERE taxpayer = $1 AND state = 'pending'`,
		approved.TaxpayerRef); got != 2 {
		t.Fatalf("pending tax registrations = %d, want 2", got)
	}
	amendment := e2cAmendment(t, s, e2cChangeLegalForm(profile, "private_company"))

	revision := 1
	_, err := s.svc.Submit(t.Context(), e2cOwnerPrincipal(), "req-e2c-2a", amendment.Reference,
		SubmitRequest{Revision: &revision})
	var invalidated *InvalidatesActiveTaxTypeError
	if !errors.As(err, &invalidated) {
		t.Fatalf("first Submit error = %v, want *InvalidatesActiveTaxTypeError", err)
	}
	if invalidated.From != "company" || invalidated.To != "private_company" ||
		invalidated.PackVersion != "EXAMPLE-1" ||
		len(invalidated.TaxTypes) != 1 || invalidated.TaxTypes[0] != "income_tax" {
		t.Fatalf("invalidated tax type error = %+v", invalidated)
	}
	if !errors.Is(err, ErrLegalFormInvalidatesTaxType) || !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("first Submit error = %v, want sentinel and invalid domain code", err)
	}

	rec := submitDraft(t, s, tokenOwner, amendment.Reference, 1, "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	issue, ok := findIssue(decodeProblem(t, rec).Errors, "/profile/legal_form")
	if !ok || issue.Reason != reasonInvalidatesActiveTaxType || !strings.Contains(issue.Detail, "income_tax") {
		t.Fatalf("submit problem errors = %+v", decodeProblem(t, rec).Errors)
	}
	e2cAssertPartyLegalForm(t, s, approved.Party, 1, "company")
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, amendment.Reference); got != StateDraft {
		t.Fatalf("amendment state after first refusal = %q, want draft", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM profile_change_set`); got != 0 {
		t.Fatalf("change sets after first refusal = %d, want 0", got)
	}

	if _, err := s.store.Exec(t.Context(),
		`UPDATE type_registration SET state = 'closed', updated_at = $2
		 WHERE taxpayer = $1 AND type = 'income_tax'`,
		approved.TaxpayerRef, fixedInstant); err != nil {
		t.Fatalf("close income tax registration: %v", err)
	}
	rec = submitDraft(t, s, tokenOwner, amendment.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	if app := decodeApp(t, rec); app.State != StateSubmitted {
		t.Fatalf("second submission state = %q, want submitted", app.State)
	}
	e2cAssertPartyLegalForm(t, s, approved.Party, 1, "company")
}

func TestE2cCase3ApprovalGuardRejectsNewlyOpenTaxType(t *testing.T) {
	t.Parallel()
	s := newE2cServer(t)
	e2mForceReview(s)
	approved := e2cApproveOrg(t, s, e2cOrgProfile("company"), []any{})
	amendment := e2cAmendment(t, s, e2cOrgProfile("private_company"))
	rec := submitDraft(t, s, tokenOwner, amendment.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	if app := decodeApp(t, rec); app.State != StateSubmitted {
		t.Fatalf("submitted amendment state = %q, want submitted", app.State)
	}

	if _, err := s.store.Exec(t.Context(),
		`INSERT INTO type_registration
		 (reference, taxpayer, type, state, requested_start, requester, requested_at,
		  voluntary, pack_version, source_application, revision, created_at, updated_at)
		 VALUES ('typereg-e2c-open', $1, 'income_tax', 'active', $2, 'principal-owner', $3,
		         false, 'EXAMPLE-1', 'manual-e2c', 1, $3, $3)`,
		approved.TaxpayerRef, fixedInstant, fixedInstant); err != nil {
		t.Fatalf("insert open tax registration: %v", err)
	}

	revision := 1
	_, err := s.svc.Approve(t.Context(), e2cCheckerPrincipal(), "req-e2c-3a", amendment.Reference,
		ApproveRequest{Revision: &revision, EvidenceReferences: []string{e2mReviewEvidence}})
	var invalidated *InvalidatesActiveTaxTypeError
	if !errors.As(err, &invalidated) {
		t.Fatalf("Approve error = %v, want *InvalidatesActiveTaxTypeError", err)
	}
	if len(invalidated.TaxTypes) != 1 || invalidated.TaxTypes[0] != "income_tax" {
		t.Fatalf("approval invalidated tax types = %+v", invalidated)
	}

	rec = s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	issue, ok := findIssue(decodeProblem(t, rec).Errors, "/profile/legal_form")
	if !ok || issue.Reason != reasonInvalidatesActiveTaxType || !strings.Contains(issue.Detail, "income_tax") {
		t.Fatalf("approval problem errors = %+v", decodeProblem(t, rec).Errors)
	}
	e2cAssertPartyLegalForm(t, s, approved.Party, 1, "company")
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, amendment.Reference); got != StateSubmitted {
		t.Fatalf("amendment state after refused approval = %q, want submitted", got)
	}

	if _, err := s.store.Exec(t.Context(),
		`UPDATE type_registration SET state = 'closed', updated_at = $1 WHERE reference = 'typereg-e2c-open'`,
		fixedInstant); err != nil {
		t.Fatalf("close income tax registration: %v", err)
	}
	rec = s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	if app := decodeApp(t, rec); app.State != StateCompleted {
		t.Fatalf("approval after close state = %q, want completed", app.State)
	}
	e2cAssertPartyLegalForm(t, s, approved.Party, 2, "private_company")
}

func TestE2cCase3ApprovalGuardRejectsNewlyProhibitedTransition(t *testing.T) {
	t.Parallel()
	s := newE2cServer(t)
	e2mForceReview(s)
	approved := e2cApproveOrg(t, s, e2cOrgProfile("company"), []any{})
	amendment := e2cAmendment(t, s, e2cOrgProfile("private_company"))
	rec := submitDraft(t, s, tokenOwner, amendment.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)

	mutated := false
	for i := range s.pack.LegalFormTransitions {
		rule := &s.pack.LegalFormTransitions[i]
		if rule.From == "company" && rule.To == "private_company" {
			rule.Allowed = false
			rule.Rule = "legal_form.reincorporation_closed"
			mutated = true
		}
	}
	if !mutated {
		t.Fatal("fixture transition company -> private_company not found")
	}

	revision := 1
	_, err := s.svc.Approve(t.Context(), e2cCheckerPrincipal(), "req-e2c-3b", amendment.Reference,
		ApproveRequest{Revision: &revision, EvidenceReferences: []string{e2mReviewEvidence}})
	var prohibited *ProhibitedLegalFormTransitionError
	if !errors.As(err, &prohibited) {
		t.Fatalf("Approve error = %v, want *ProhibitedLegalFormTransitionError", err)
	}
	if prohibited.From != "company" || prohibited.To != "private_company" ||
		prohibited.Rule != "legal_form.reincorporation_closed" || prohibited.PackVersion != "EXAMPLE-1" {
		t.Fatalf("approval prohibited transition error = %+v", prohibited)
	}

	rec = s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	issue, ok := findIssue(decodeProblem(t, rec).Errors, "/profile/legal_form")
	if !ok || issue.Reason != reasonProhibitedLegalFormTransition ||
		!strings.Contains(issue.Detail, "legal_form.reincorporation_closed") {
		t.Fatalf("approval problem errors = %+v", decodeProblem(t, rec).Errors)
	}
	e2cAssertPartyLegalForm(t, s, approved.Party, 1, "company")
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, amendment.Reference); got != StateSubmitted {
		t.Fatalf("amendment state after refused approval = %q, want submitted", got)
	}
}

func TestE2cCase4HappyPathApprovedLegalFormChange(t *testing.T) {
	t.Parallel()
	s := newE2cServer(t)
	e2mForceReview(s)
	profile := e2cOrgProfile("company")
	profile["annual_turnover"] = "500000.00"
	selections := []any{
		map[string]any{"type": "income_tax"},
		map[string]any{"type": "vat"},
	}
	approved := e2cApproveOrg(t, s, profile, selections)
	amendment := e2cAmendment(t, s, e2cChangeLegalForm(profile, "cooperative"))

	rec := s.request(t, tokenOwner, http.MethodPost, submitPath(amendment.Reference), mustJSON(t, map[string]any{"revision": 1, "step_up_proof": "proof", "evidence_references": []string{"OWNERSHIP1"}}), "")
	assertStatus(t, rec, http.StatusOK)
	if app := decodeApp(t, rec); app.State != StateSubmitted {
		t.Fatalf("submitted amendment state = %q, want submitted", app.State)
	}
	rec = s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	completed := decodeApp(t, rec)
	if completed.State != StateCompleted || completed.Party != approved.Party {
		t.Fatalf("completed amendment = %+v", completed)
	}
	e2cAssertPartyLegalForm(t, s, approved.Party, 2, "cooperative")
	if got := scalarInt(t, s.store, `SELECT revision FROM party WHERE reference = $1`, approved.Party); got != 2 {
		t.Fatalf("party revision after completion = %d, want 2", got)
	}
}

func TestE2cTransitionMatrixGuardAcrossForms(t *testing.T) {
	t.Parallel()
	s := newE2cServer(t)
	cases := []struct {
		name           string
		from           string
		to             string
		wantProhibited bool
		wantRule       string
	}{
		{name: "trust to private company", from: "trust", to: "private_company", wantProhibited: true, wantRule: "legal_form.trust_immutable"},
		{name: "trust to company", from: "trust", to: "company", wantProhibited: true, wantRule: "legal_form.trust_immutable"},
		{name: "cooperative to company", from: "cooperative", to: "company", wantProhibited: true, wantRule: "legal_form.cooperative_lock"},
		{name: "private company to trust", from: "private_company", to: "trust", wantProhibited: true, wantRule: "legal_form.reincorporation_required"},
		{name: "company to private company", from: "company", to: "private_company", wantProhibited: false},
		{name: "private company to company", from: "private_company", to: "company", wantProhibited: false},
		{name: "company to cooperative", from: "company", to: "cooperative", wantProhibited: false},
		{name: "trust to cooperative", from: "trust", to: "cooperative", wantProhibited: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e2cAssertTransitionGuard(t, s, tc.from, tc.to, tc.wantProhibited, tc.wantRule)
		})
	}
}

func e2cAssertTransitionGuard(t *testing.T, s *testServer, from, to string,
	wantProhibited bool, wantRule string) {
	t.Helper()
	var guardErr error
	err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		guardErr = s.svc.validateLegalFormChange(ctx, tx, "party-without-taxpayer",
			e2cProfileWithForm(from), e2cProfileWithForm(to))
		return nil
	})
	if err != nil {
		t.Fatalf("guard transaction: %v", err)
	}
	if !wantProhibited {
		if guardErr != nil {
			t.Fatalf("allowed transition %s -> %s returned %v", from, to, guardErr)
		}
		return
	}
	var prohibited *ProhibitedLegalFormTransitionError
	if !errors.As(guardErr, &prohibited) {
		t.Fatalf("transition %s -> %s error = %v, want prohibited transition", from, to, guardErr)
	}
	if prohibited.From != from || prohibited.To != to || prohibited.Rule != wantRule {
		t.Fatalf("prohibited error = %+v, want %s -> %s rule %q", prohibited, from, to, wantRule)
	}
}
