package registration

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type e8bFixture struct {
	s      *testServer
	mc     *mutableClock
	client Application
	rep    Application
	repTok string
	agent  RepresentativeAgent
}

func e8bNewFixture(t *testing.T, packMutate func(*testServer)) *e8bFixture {
	t.Helper()
	s := newTestServerWithPack(t, e8aTestPack(t))
	if packMutate != nil {
		packMutate(s)
	}
	mc := useMutableClock(t, s)
	mc.Set(time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC))
	client := e8aApprove(t, s, e12eProfile("000000002", "Ada", "Lovelace"))
	rep := e8bApproveAs(t, s, tokenOther, e12eProfile("000000009", "Grace", "Hopper"))
	agent := e8bRegisterAgent(t, s, tokenOther, rep.Taxpayer.TIN, "PR-000001")
	return &e8bFixture{s: s, mc: mc, client: client, rep: rep, repTok: tokenOther, agent: agent}
}

func (f *e8bFixture) offer(t *testing.T) RepresentativeMandate {
	t.Helper()
	rec := f.s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(f.client.Taxpayer.TIN),
		mustJSON(t, map[string]any{
			"representative": f.agent.Reference,
			"actions":        []string{"read_profile"},
			"tax_types":      []string{"vat"},
			"valid_from":     "2026-05-01",
			"valid_until":    "2026-07-01",
		}), "")
	assertStatus(t, rec, http.StatusOK)
	return decodeMandate(t, rec.Body.Bytes())
}

func (f *e8bFixture) accept(t *testing.T, mandate RepresentativeMandate) {
	t.Helper()
	rec := f.s.request(t, f.repTok, http.MethodPost,
		e8bMandatePath(f.client.Taxpayer.TIN)+"/"+mandate.Reference+"/accept", `{}`, "")
	assertStatus(t, rec, http.StatusOK)
}

func e8bAgentRow(state string) e12eRow {
	return func(dest ...any) error {
		return e12eAssign(dest,
			"rep-agent-1", "tax-rep-1", "tax_practitioner", "PR-000001", state,
			"EXAMPLE-1", 1, fixedInstant, "000000009", "principal-other")
	}
}

func e8bMandateRow(state string) e12eRow {
	return func(dest ...any) error {
		return e12eAssign(dest,
			"mandate-1", "tax-client-1", "tax-rep-1", "rep-agent-1",
			"tax_practitioner", "PR-000001", []string{"read_profile"}, []string{"vat"},
			"2026-05-01", "2026-07-01", state, "principal-owner", fixedInstant,
			"", (*time.Time)(nil), "", (*time.Time)(nil), "", "EXAMPLE-1", 1, fixedInstant,
			"party-client-1", "000000002", "party-rep-1", "000000009", RepresentativeStateVerified)
	}
}

func e8bClientPartyRowRow() e12eRow { return e12ePartyRow("000000002") }

func e8bActiveRepRow() e12eRow {
	return func(dest ...any) error {
		return e12eAssign(dest, "tax-rep-1", "party-rep-1", "000000009", "2026-01-01", TaxpayerStatusActive)
	}
}

func e8bRepPartyRow() e12eRow {
	return func(dest ...any) error {
		return e12eAssign(dest, "party-rep-1", "app-2", "individual", "principal-other", "A", "small", "EXAMPLE-1", 1,
			"Grace", fixedInstant, fixedInstant)
	}
}

func TestE8bOfferRefusalsAndValidation(t *testing.T) {
	t.Parallel()
	t.Run("ownership_missing_and_unknown_agent", runE8bOfferOwnershipRefusals)
	t.Run("same_taxpayer_and_scope_validation", runE8bOfferScopeValidation)
	t.Run("client_inactive_and_not_full", runE8bOfferClientInactive)
	t.Run("representative_inactive_and_not_full", runE8bOfferRepresentativeInactive)
	t.Run("duplicate_active_pair_and_cap", runE8bOfferDuplicateAndCap)
}

func runE8bOfferOwnershipRefusals(t *testing.T) {
	t.Parallel()
	f := e8bNewFixture(t, nil)
	missing := f.s.request(t, tokenMakerA, http.MethodPost, e8bMandatePath("000000024"),
		mustJSON(t, map[string]any{
			"representative": f.agent.Reference, "actions": []string{"read_profile"},
			"valid_from": "2026-05-01", "valid_until": "2026-07-01",
		}), "")
	assertStatus(t, missing, http.StatusForbidden)
	wrongActor := f.s.request(t, tokenOther, http.MethodPost, e8bMandatePath(f.client.Taxpayer.TIN),
		mustJSON(t, map[string]any{
			"representative": f.agent.Reference, "actions": []string{"read_profile"},
			"valid_from": "2026-05-01", "valid_until": "2026-07-01",
		}), "")
	assertStatus(t, wrongActor, http.StatusForbidden)
	noAgent := f.s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(f.client.Taxpayer.TIN),
		mustJSON(t, map[string]any{
			"actions": []string{"read_profile"}, "valid_from": "2026-05-01", "valid_until": "2026-07-01",
		}), "")
	assertStatus(t, noAgent, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, noAgent).Errors, pointerMandateAgent); !ok || issue.Reason != reasonMissing {
		t.Fatalf("missing agent issue = %+v", decodeProblem(t, noAgent).Errors)
	}
	unknown := f.s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(f.client.Taxpayer.TIN),
		mustJSON(t, map[string]any{
			"representative": "rep-missing", "actions": []string{"read_profile"},
			"valid_from": "2026-05-01", "valid_until": "2026-07-01",
		}), "")
	assertStatus(t, unknown, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, unknown).Errors, pointerMandateAgent); !ok || issue.Reason != reasonUnknownAgent {
		t.Fatalf("unknown agent issue = %+v", decodeProblem(t, unknown).Errors)
	}
}

func runE8bOfferScopeValidation(t *testing.T) {
	t.Parallel()
	f := e8bNewFixture(t, nil)
	ownAgent := e8bRegisterAgent(t, f.s, tokenOwner, f.client.Taxpayer.TIN, "PR-000002")
	same := f.s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(f.client.Taxpayer.TIN),
		mustJSON(t, map[string]any{
			"representative": ownAgent.Reference, "actions": []string{"read_profile"},
			"valid_from": "2026-05-01", "valid_until": "2026-07-01",
		}), "")
	assertStatus(t, same, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, same).Errors, pointerMandateAgent); !ok || issue.Reason != reasonSameTaxpayer {
		t.Fatalf("same taxpayer issue = %+v", decodeProblem(t, same).Errors)
	}
	for _, tc := range []struct {
		name    string
		body    map[string]any
		pointer string
		reason  string
	}{
		{"no_actions", map[string]any{"representative": f.agent.Reference, "actions": []string{},
			"valid_from": "2026-05-01", "valid_until": "2026-07-01"}, pointerActions, reasonMissing},
		{"action_not_allowed", map[string]any{"representative": f.agent.Reference, "actions": []string{"nope"},
			"valid_from": "2026-05-01", "valid_until": "2026-07-01"}, pointerActions, reasonActionNotAllowed},
		{"bad_tax_type", map[string]any{"representative": f.agent.Reference, "actions": []string{"read_profile"},
			"tax_types": []string{"nope"}, "valid_from": "2026-05-01", "valid_until": "2026-07-01"}, pointerTaxTypes, reasonUnknownCode},
		{"bad_from", map[string]any{"representative": f.agent.Reference, "actions": []string{"read_profile"},
			"valid_from": "2026-13-01", "valid_until": "2026-07-01"}, pointerValidFrom, reasonInvalidDate},
		{"bad_until", map[string]any{"representative": f.agent.Reference, "actions": []string{"read_profile"},
			"valid_from": "2026-05-01", "valid_until": "bad"}, pointerValidUntil, reasonInvalidDate},
		{"until_not_after", map[string]any{"representative": f.agent.Reference, "actions": []string{"read_profile"},
			"valid_from": "2026-05-01", "valid_until": "2026-05-01"}, pointerValidUntil, reasonInvalidFormat},
		{"beyond_max", map[string]any{"representative": f.agent.Reference, "actions": []string{"read_profile"},
			"valid_from": "2026-05-01", "valid_until": "2028-05-01"}, pointerValidUntil, reasonInvalidFormat},
	} {
		rec := f.s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(f.client.Taxpayer.TIN),
			mustJSON(t, tc.body), "")
		assertStatus(t, rec, http.StatusUnprocessableEntity)
		if issue, ok := findIssue(decodeProblem(t, rec).Errors, tc.pointer); !ok || issue.Reason != tc.reason {
			t.Fatalf("%s issue = %+v", tc.name, decodeProblem(t, rec).Errors)
		}
	}
}

func runE8bOfferClientInactive(t *testing.T) {
	t.Parallel()
	f := e8bNewFixture(t, nil)
	execR7bSQL(t, f.s, `UPDATE party_application SET purpose = 'light' WHERE reference = $1`, f.client.Reference)
	body := mustJSON(t, map[string]any{
		"representative": f.agent.Reference, "actions": []string{"read_profile"},
		"valid_from": "2026-05-01", "valid_until": "2026-07-01",
	})
	notFull := f.s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(f.client.Taxpayer.TIN), body, "")
	assertStatus(t, notFull, http.StatusConflict)

	f2 := e8bNewFixture(t, nil)
	execR7bSQL(t, f2.s, `UPDATE taxpayer SET status = 'dormant' WHERE reference = $1`, f2.client.TaxpayerRef)
	inactive := f2.s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(f2.client.Taxpayer.TIN), body, "")
	assertStatus(t, inactive, http.StatusConflict)
}

func runE8bOfferRepresentativeInactive(t *testing.T) {
	t.Parallel()
	f := e8bNewFixture(t, nil)
	execR7bSQL(t, f.s, `UPDATE taxpayer SET status = 'dormant' WHERE reference = $1`, f.rep.TaxpayerRef)
	body := mustJSON(t, map[string]any{
		"representative": f.agent.Reference, "actions": []string{"read_profile"},
		"valid_from": "2026-05-01", "valid_until": "2026-07-01",
	})
	inactive := f.s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(f.client.Taxpayer.TIN), body, "")
	assertStatus(t, inactive, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, inactive).Errors, pointerMandateAgent); !ok || issue.Reason != reasonNotActive {
		t.Fatalf("inactive representative issue = %+v", decodeProblem(t, inactive).Errors)
	}

	f2 := e8bNewFixture(t, nil)
	execR7bSQL(t, f2.s, `UPDATE party_application SET purpose = 'light' WHERE reference = $1`, f2.rep.Reference)
	body = mustJSON(t, map[string]any{
		"representative": f2.agent.Reference, "actions": []string{"read_profile"},
		"valid_from": "2026-05-01", "valid_until": "2026-07-01",
	})
	notFull := f2.s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(f2.client.Taxpayer.TIN), body, "")
	assertStatus(t, notFull, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, notFull).Errors, pointerMandateAgent); !ok || issue.Reason != reasonNotActive {
		t.Fatalf("light representative issue = %+v", decodeProblem(t, notFull).Errors)
	}
}

func runE8bOfferDuplicateAndCap(t *testing.T) {
	t.Parallel()
	f := e8bNewFixture(t, nil)
	f.offer(t)
	body := mustJSON(t, map[string]any{
		"representative": f.agent.Reference, "actions": []string{"read_profile"},
		"valid_from": "2026-05-01", "valid_until": "2026-07-01",
	})
	dup := f.s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(f.client.Taxpayer.TIN), body, "")
	assertStatus(t, dup, http.StatusConflict)

	f2 := e8bNewFixture(t, func(s *testServer) {
		s.pack.Mandates.MaxAcceptedPerRepresentative = 0
	})
	capRec := f2.s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(f2.client.Taxpayer.TIN),
		mustJSON(t, map[string]any{
			"representative": f2.agent.Reference, "actions": []string{"read_profile"},
			"valid_from": "2026-05-01", "valid_until": "2026-07-01",
		}), "")
	assertStatus(t, capRec, http.StatusConflict)
}

func TestE8bOfferAndActionScriptedEdges(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e8aTestPack(t))
	boom := errors.New("boom")
	rowErr := e12eRow(func(...any) error { return boom })
	noRows := e12eRow(func(...any) error { return pgx.ErrNoRows })
	party := partyRecord{Reference: "party-1", Office: "A", Owner: "principal-owner"}
	client := TaxpayerSummary{Reference: "tax-1", Party: "party-1", TIN: "000000002", Status: TaxpayerStatusActive}
	agent := RepresentativeAgent{Reference: "rep-agent-1", Taxpayer: "tax-rep-1", Kind: "tax_practitioner", State: RepresentativeStateVerified}
	req := OfferMandateRequest{Representative: "rep-agent-1", Actions: []string{"read_profile"},
		ValidFrom: "2026-05-01", ValidUntil: "2026-07-01"}

	activeRepRow := e8bActiveRepRow()
	repPartyRow := e8bRepPartyRow()
	e8bAssertMandateEntryActorErrors(t, s, req, rowErr)

	// Missing party at each core entry.
	e8bAssertMandateCoreEntryErrors(t, s, rowErr, noRows)

	// Offer party validation branches with scripted rows.
	e8bAssertOfferPartyValidationBranches(t, s, rowErr, noRows, party, client, req)

	// requireFullTaxpayer and requireActiveFullRepresentative direct errors.
	e8bAssertRequireActiveFullRepresentativeErrors(t, s, party, agent, e8bRepresentativeRows{
		rowErr: rowErr, noRows: noRows, active: activeRepRow, party: repPartyRow,
	})

	// Scope validation branches.
	e8bAssertMandateScopeValidationErrors(t, s, party, agent, req)

	// newMandate unique and generic insert failures.
	e8bAssertNewMandateInsertErrors(t, s, boom, party, agent)

	// Authorize and filter helpers.
	e8bAssertMandateAuthorizeAndFilterErrors(t, s, rowErr, noRows, activeRepRow, repPartyRow, party)

	// Action authorization and transition branches.
	e8bAssertMandateActionAndTransitionBranches(t, s, rowErr, party)

	// handleMandateWriteRefusal generic error and audit failure.
	e8bAssertMandateWriteRefusalBranches(t, s, rowErr, boom)

	// expireMandatesTx store errors.
	e8bAssertExpireMandatesStoreError(t, s, boom)
}

func e8bAssertMandateEntryActorErrors(t *testing.T, s *testServer,
	req OfferMandateRequest, rowErr e12eRow) {
	t.Helper()
	ctx := t.Context()
	if _, err := s.svc.OfferMandate(ctx, auth.Principal{}, "req", "000000002", req); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("empty offer actor = %v", err)
	}
	if _, err := s.svc.offerMandateCore(ctx, &e12eScriptedTx{rows: []e12eRow{rowErr}}, ownerPrincipal, "req", "000000002", req, fixedInstant); err == nil {
		t.Fatal("offer core failing DB = nil")
	}
	if _, err := s.svc.GetMandate(ctx, auth.Principal{}, "req", "000000002", "mandate-1"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("empty get actor = %v", err)
	}
	if _, err := s.svc.getMandateCore(ctx, &e12eScriptedTx{rows: []e12eRow{rowErr}}, ownerPrincipal, "req", "000000002", "mandate-1"); err == nil {
		t.Fatal("get core failing DB = nil")
	}
	if _, err := s.svc.ListMandates(ctx, auth.Principal{}, "req", "000000002"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("empty list actor = %v", err)
	}
	if _, err := s.svc.ListMandates(ctx, ownerPrincipal, "req", "000000024"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing list tin = %v", err)
	}
	if _, err := s.svc.MandateAction(ctx, auth.Principal{}, "req", "000000002", "mandate-1", mandateActionAccept, MandateActionRequest{}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("empty action actor = %v", err)
	}
}

func e8bAssertMandateCoreEntryErrors(t *testing.T, s *testServer,
	rowErr, noRows e12eRow) {
	t.Helper()
	ctx := t.Context()
	if _, err := s.svc.getMandateCore(ctx, &e12eScriptedTx{rows: []e12eRow{noRows}}, ownerPrincipal, "req", "000000002", "mandate-1"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("get missing tin = %v", err)
	}
	if _, err := s.svc.listMandatesCore(ctx, &e12eScriptedTx{rows: []e12eRow{rowErr}}, ownerPrincipal, "req", "000000002"); err == nil {
		t.Fatal("list core failing DB = nil")
	}
	if _, err := s.svc.listMandatesCore(ctx, &e12eScriptedTx{rows: []e12eRow{noRows}}, ownerPrincipal, "req", "000000002"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("list missing tin = %v", err)
	}
	if _, err := s.svc.mandateActionCore(ctx, &e12eScriptedTx{rows: []e12eRow{rowErr}}, mandateActionInput{actor: ownerPrincipal, requestID: "req", tin: "000000002", reference: "mandate-1", action: mandateActionAccept, req: MandateActionRequest{}, now: fixedInstant}); err == nil {
		t.Fatal("action core failing DB = nil")
	}
	if _, err := s.svc.mandateActionCore(ctx, &e12eScriptedTx{rows: []e12eRow{noRows}}, mandateActionInput{actor: ownerPrincipal, requestID: "req", tin: "000000002", reference: "mandate-1", action: mandateActionAccept, req: MandateActionRequest{}, now: fixedInstant}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("action missing tin = %v", err)
	}
}

func e8bAssertOfferPartyValidationBranches(t *testing.T, s *testServer,
	rowErr, noRows e12eRow, party partyRecord, client TaxpayerSummary, req OfferMandateRequest) {
	t.Helper()
	ctx := t.Context()
	if _, err := s.svc.validateMandateOfferParties(ctx, &e12eScriptedTx{rows: []e12eRow{rowErr}}, party, client, req); err == nil {
		t.Fatal("validate full lookup error = nil")
	}
	if _, err := s.svc.validateMandateOfferParties(ctx, &e12eScriptedTx{rows: []e12eRow{e12eStringRow(purposeLight)}}, party, client, req); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("validate not full = %v", err)
	}
	if _, err := s.svc.validateMandateOfferParties(ctx, &e12eScriptedTx{rows: []e12eRow{e12eStringRow(purposeFull), rowErr}}, party, client, req); err == nil {
		t.Fatal("validate agent lookup error = nil")
	}
	if _, err := s.svc.validateMandateOfferParties(ctx, &e12eScriptedTx{rows: []e12eRow{e12eStringRow(purposeFull), e8bAgentRow("offered")}}, party, client, req); err == nil {
		t.Fatal("validate unverified agent = nil")
	}
	e8bAssertOfferRepTaxpayerBranches(t, s, noRows, party, client, req)
	e8bAssertOfferRepAndCapBranches(t, s, rowErr, noRows, party, client, req)
}

func e8bAssertOfferRepTaxpayerBranches(t *testing.T, s *testServer,
	noRows e12eRow, party partyRecord, client TaxpayerSummary, req OfferMandateRequest) {
	t.Helper()
	ctx := t.Context()
	if _, err := s.svc.validateMandateOfferParties(ctx, &e12eScriptedTx{rows: []e12eRow{e12eStringRow(purposeFull), e8bAgentRow(RepresentativeStateVerified), rowErrForE8b()}}, party, client, req); err == nil {
		t.Fatal("validate rep taxpayer error = nil")
	}
	if _, err := s.svc.validateMandateOfferParties(ctx, &e12eScriptedTx{rows: []e12eRow{e12eStringRow(purposeFull), e8bAgentRow(RepresentativeStateVerified), noRows}}, party, client, req); err == nil {
		t.Fatal("validate missing rep taxpayer = nil")
	}
	inactiveRow := func(dest ...any) error {
		return e12eAssign(dest, "tax-rep-1", "party-rep-1", "000000009", "2026-01-01", TaxpayerStatusDormant)
	}
	if _, err := s.svc.validateMandateOfferParties(ctx, &e12eScriptedTx{rows: []e12eRow{e12eStringRow(purposeFull), e8bAgentRow(RepresentativeStateVerified), inactiveRow}}, party, client, req); err == nil {
		t.Fatal("validate inactive rep taxpayer = nil")
	}
}

func rowErrForE8b() e12eRow {
	return e12eRow(func(...any) error { return errors.New("boom") })
}

func e8bAssertOfferRepAndCapBranches(t *testing.T, s *testServer,
	rowErr, noRows e12eRow, party partyRecord, client TaxpayerSummary, req OfferMandateRequest) {
	t.Helper()
	ctx := t.Context()
	activeRepRow := func(dest ...any) error {
		return e12eAssign(dest, "tax-rep-1", "party-rep-1", "000000009", "2026-01-01", TaxpayerStatusActive)
	}
	if _, err := s.svc.validateMandateOfferParties(ctx, &e12eScriptedTx{rows: []e12eRow{e12eStringRow(purposeFull), e8bAgentRow(RepresentativeStateVerified), activeRepRow, rowErr}}, party, client, req); err == nil {
		t.Fatal("validate rep party error = nil")
	}
	if _, err := s.svc.validateMandateOfferParties(ctx, &e12eScriptedTx{rows: []e12eRow{e12eStringRow(purposeFull), e8bAgentRow(RepresentativeStateVerified), activeRepRow, noRows}}, party, client, req); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("validate missing rep party = %v", err)
	}
	repPartyRow := func(dest ...any) error {
		return e12eAssign(dest, "party-rep-1", "app-2", "individual", "principal-other", "A", "small", "EXAMPLE-1", 1,
			"Grace", fixedInstant, fixedInstant)
	}
	if _, err := s.svc.validateMandateOfferParties(ctx, &e12eScriptedTx{rows: []e12eRow{e12eStringRow(purposeFull), e8bAgentRow(RepresentativeStateVerified), activeRepRow, repPartyRow, rowErr}}, party, client, req); err == nil {
		t.Fatal("validate rep full error = nil")
	}
	if _, err := s.svc.validateMandateOfferParties(ctx, &e12eScriptedTx{rows: []e12eRow{e12eStringRow(purposeFull), e8bAgentRow(RepresentativeStateVerified), activeRepRow, repPartyRow, noRows}}, party, client, req); err == nil {
		t.Fatal("validate rep light = nil")
	}
	if _, err := s.svc.validateMandateOfferParties(ctx, &e12eScriptedTx{rows: []e12eRow{
		e12eStringRow(purposeFull), e8bAgentRow(RepresentativeStateVerified), activeRepRow, repPartyRow,
		e12eStringRow("light")}}, party, client, req); err == nil {
		t.Fatal("validate rep not full = nil")
	}
	pairErr := &e12eScriptedTx{rows: []e12eRow{
		e12eStringRow(purposeFull), e8bAgentRow(RepresentativeStateVerified), activeRepRow, repPartyRow,
		e12eStringRow(purposeFull), rowErr}}
	if _, err := s.svc.validateMandateOfferParties(ctx, pairErr, party, client, req); err == nil {
		t.Fatal("validate pair query error = nil")
	}
	capErr := &e12eScriptedTx{rows: []e12eRow{
		e12eStringRow(purposeFull), e8bAgentRow(RepresentativeStateVerified), activeRepRow, repPartyRow,
		e12eStringRow(purposeFull), noRows, rowErr}}
	if _, err := s.svc.validateMandateOfferParties(ctx, capErr, party, client, req); err == nil {
		t.Fatal("validate cap query error = nil")
	}
	atCap := &e12eScriptedTx{rows: []e12eRow{
		e12eStringRow(purposeFull), e8bAgentRow(RepresentativeStateVerified), activeRepRow, repPartyRow,
		e12eStringRow(purposeFull), noRows, e12eStringRow("")}}
	_ = atCap
}

type e8bRepresentativeRows struct {
	rowErr, noRows, active, party e12eRow
}

func e8bAssertRequireActiveFullRepresentativeErrors(t *testing.T, s *testServer,
	party partyRecord, agent RepresentativeAgent, rows e8bRepresentativeRows) {
	t.Helper()
	ctx := t.Context()
	if err := s.svc.requireFullTaxpayer(ctx, &e12eScriptedTx{rows: []e12eRow{rows.rowErr}}, party); err == nil {
		t.Fatal("requireFullTaxpayer error = nil")
	}
	if _, err := s.svc.requireActiveFullRepresentative(ctx, &e12eScriptedTx{rows: []e12eRow{rows.rowErr}}, party, agent); err == nil {
		t.Fatal("requireActiveFullRepresentative error = nil")
	}
	if _, err := s.svc.requireActiveFullRepresentative(ctx, &e12eScriptedTx{rows: []e12eRow{rows.noRows}}, party, agent); err == nil {
		t.Fatal("requireActive missing representative taxpayer = nil")
	}
	if _, err := s.svc.requireActiveFullRepresentative(ctx, &e12eScriptedTx{rows: []e12eRow{rows.active, rows.rowErr}}, party, agent); err == nil {
		t.Fatal("requireActive party error = nil")
	}
	if _, err := s.svc.requireActiveFullRepresentative(ctx, &e12eScriptedTx{rows: []e12eRow{rows.active, rows.noRows}}, party, agent); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("requireActive missing party = %v", err)
	}
	if _, err := s.svc.requireActiveFullRepresentative(ctx, &e12eScriptedTx{rows: []e12eRow{rows.active, rows.party, rows.rowErr}}, party, agent); err == nil {
		t.Fatal("requireActive full error = nil")
	}
}

func e8bAssertMandateScopeValidationErrors(t *testing.T, s *testServer,
	party partyRecord, agent RepresentativeAgent, req OfferMandateRequest) {
	t.Helper()
	if _, _, _, err := s.svc.validateMandateScope(party, RepresentativeAgent{Kind: "unknown"}, req, fixedInstant); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("unknown kind scope = %v", err)
	}
	if _, _, _, err := s.svc.validateMandateScope(party, agent,
		OfferMandateRequest{Representative: "x", Actions: []string{"bad"}, ValidFrom: "2026-05-01", ValidUntil: "2026-07-01"}, fixedInstant); err == nil {
		t.Fatal("bad action scope = nil")
	}
	if _, _, _, err := s.svc.validateMandateScope(party, agent,
		OfferMandateRequest{Actions: []string{"read_profile"}, TaxTypes: []string{"bad"}, ValidFrom: "2026-05-01", ValidUntil: "2026-07-01"}, fixedInstant); err == nil {
		t.Fatal("bad tax type scope = nil")
	}
}

func e8bAssertNewMandateInsertErrors(t *testing.T, s *testServer,
	boom error, party partyRecord, agent RepresentativeAgent) {
	t.Helper()
	ctx := t.Context()
	if _, err := s.svc.newMandate(ctx, &e12eScriptedTx{execErr: &pgconn.PgError{Code: "23505"}}, mandateOfferInput{clientParty: party, clientRef: "tax-1", actor: ownerPrincipal, agent: agent, actions: []string{"read_profile"}, dates: [2]string{"2026-05-01", "2026-07-01"}, now: fixedInstant}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("unique newMandate = %v", err)
	}
	if _, err := s.svc.newMandate(ctx, &e12eScriptedTx{execErr: boom}, mandateOfferInput{clientParty: party, clientRef: "tax-1", actor: ownerPrincipal, agent: agent, actions: []string{"read_profile"}, dates: [2]string{"2026-05-01", "2026-07-01"}, now: fixedInstant}); err == nil {
		t.Fatal("generic newMandate error = nil")
	}
}

func e8bAssertMandateAuthorizeAndFilterErrors(t *testing.T, s *testServer,
	rowErr, noRows, activeRepRow, repPartyRow e12eRow, party partyRecord) {
	t.Helper()
	e8bAssertMandateOwnerPairErrors(t, s, rowErr, noRows, activeRepRow, repPartyRow)
	e8bAssertMandatePartyErrors(t, s, rowErr, noRows, activeRepRow, repPartyRow, party)
	e8bAssertMandateFilterBranches(t, s, rowErr, activeRepRow, repPartyRow)
}

func e8bAssertMandateOwnerPairErrors(t *testing.T, s *testServer,
	rowErr, noRows, activeRepRow, repPartyRow e12eRow) {
	t.Helper()
	ctx := t.Context()
	if err := s.svc.authorizeMandateOwnerPair(ctx, &e12eScriptedTx{rows: []e12eRow{rowErr}}, ownerPrincipal, "tax-rep-1"); err == nil {
		t.Fatal("owner pair taxpayer error = nil")
	}
	if err := s.svc.authorizeMandateOwnerPair(ctx, &e12eScriptedTx{rows: []e12eRow{noRows}}, ownerPrincipal, "tax-rep-1"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("owner pair missing taxpayer = %v", err)
	}
	if err := s.svc.authorizeMandateOwnerPair(ctx, &e12eScriptedTx{rows: []e12eRow{activeRepRow, rowErr}}, ownerPrincipal, "tax-rep-1"); err == nil {
		t.Fatal("owner pair party error = nil")
	}
	if err := s.svc.authorizeMandateOwnerPair(ctx, &e12eScriptedTx{rows: []e12eRow{activeRepRow, noRows}}, ownerPrincipal, "tax-rep-1"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("owner pair missing party = %v", err)
	}
	if err := s.svc.authorizeMandateOwnerPair(ctx, &e12eScriptedTx{rows: []e12eRow{activeRepRow, repPartyRow}}, ownerPrincipal, "tax-rep-1"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("owner pair forbidden = %v", err)
	}
}

func e8bAssertMandatePartyErrors(t *testing.T, s *testServer,
	rowErr, noRows, activeRepRow, repPartyRow e12eRow, party partyRecord) {
	t.Helper()
	ctx := t.Context()
	if err := s.svc.authorizeMandateParty(ctx, &e12eScriptedTx{rows: []e12eRow{rowErr}}, auth.Principal{ID: "stranger"}, party, RepresentativeMandate{Representative: "tax-rep-1"}); err == nil {
		t.Fatal("authorize party taxpayer error = nil")
	}
	if err := s.svc.authorizeMandateParty(ctx, &e12eScriptedTx{rows: []e12eRow{noRows}}, auth.Principal{ID: "stranger"}, party, RepresentativeMandate{Representative: "tax-rep-1"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("authorize party missing taxpayer = %v", err)
	}
	if err := s.svc.authorizeMandateParty(ctx, &e12eScriptedTx{rows: []e12eRow{activeRepRow, rowErr}}, auth.Principal{ID: "stranger"}, party, RepresentativeMandate{Representative: "tax-rep-1"}); err == nil {
		t.Fatal("authorize party party error = nil")
	}
	if err := s.svc.authorizeMandateParty(ctx, &e12eScriptedTx{rows: []e12eRow{activeRepRow, noRows}}, auth.Principal{ID: "stranger"}, party, RepresentativeMandate{Representative: "tax-rep-1"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("authorize party missing party = %v", err)
	}
	if err := s.svc.authorizeMandateParty(ctx, &e12eScriptedTx{rows: []e12eRow{activeRepRow, repPartyRow}}, auth.Principal{ID: "principal-other"}, party, RepresentativeMandate{Representative: "tax-rep-1"}); err != nil {
		t.Fatalf("authorize party rep owner = %v", err)
	}
}

func e8bAssertMandateFilterBranches(t *testing.T, s *testServer,
	rowErr, activeRepRow, repPartyRow e12eRow) {
	t.Helper()
	ctx := t.Context()
	list := []RepresentativeMandate{{Representative: "tax-rep-1"}}
	if _, err := s.svc.filterMandatesForRepresentativeOwner(ctx, &e12eScriptedTx{rows: []e12eRow{rowErr}}, ownerPrincipal, list); err == nil {
		t.Fatal("filter row error = nil")
	}
	if _, err := s.svc.filterMandatesForRepresentativeOwner(ctx, &e12eScriptedTx{rows: []e12eRow{activeRepRow, repPartyRow}}, auth.Principal{ID: "stranger"}, list); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("filter none = %v", err)
	}
	if out, err := s.svc.filterMandatesForRepresentativeOwner(ctx, &e12eScriptedTx{rows: []e12eRow{activeRepRow, repPartyRow}}, auth.Principal{ID: "principal-other"}, list); err != nil || len(out) != 1 {
		t.Fatalf("filter match = %v, %d", err, len(out))
	}
}

func e8bAssertMandateActionAndTransitionBranches(t *testing.T, s *testServer,
	rowErr e12eRow, party partyRecord) {
	t.Helper()
	ctx := t.Context()
	m := RepresentativeMandate{Reference: "mandate-1", Client: "tax-1", Representative: "tax-rep-1",
		State: MandateStateOffered, ValidFrom: "2026-05-01", ValidUntil: "2026-07-01", Revision: 1}
	empty := ""
	if _, err := s.svc.authorizeMandateAction(ctx, &e12eScriptedTx{rows: []e12eRow{rowErr}}, mandateActionDecisionInput{actor: ownerPrincipal, clientParty: party, m: m, action: mandateActionRevoke, reason: &empty, now: fixedInstant}); err == nil {
		t.Fatal("revoke empty reason = nil")
	}
	if _, err := s.svc.authorizeMandateAction(ctx, &e12eScriptedTx{rows: []e12eRow{rowErr}}, mandateActionDecisionInput{actor: ownerPrincipal, clientParty: party, m: m, action: mandateActionRevoke, reason: ptrString("because"), now: fixedInstant}); err == nil {
		t.Fatal("revoke transition conflict/actor = nil")
	}
	mAccepted := m
	mAccepted.State = MandateStateAccepted
	if _, err := s.svc.authorizeMandateAction(ctx, &e12eScriptedTx{rows: []e12eRow{rowErr}}, mandateActionDecisionInput{actor: ownerPrincipal, clientParty: party, m: mAccepted, action: mandateActionWithdraw, reason: nil, now: fixedInstant}); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("withdraw accepted conflict = %v", err)
	}
	if _, err := s.svc.authorizeMandateAction(ctx, &e12eScriptedTx{rows: []e12eRow{rowErr}}, mandateActionDecisionInput{actor: auth.Principal{ID: "stranger"}, clientParty: party, m: m, action: mandateActionWithdraw, reason: nil, now: fixedInstant}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("withdraw stranger = %v", err)
	}
	if _, err := s.svc.authorizeMandateAction(ctx, &e12eScriptedTx{rows: []e12eRow{rowErr}}, mandateActionDecisionInput{actor: ownerPrincipal, clientParty: party, m: m, action: "unknown", reason: nil, now: fixedInstant}); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("unknown action = %v", err)
	}
	if err := s.svc.authorizeMandateActionActor(ctx, &e12eScriptedTx{rows: []e12eRow{rowErr}}, ownerPrincipal, party, m, "unknown"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("unknown action actor = %v", err)
	}
	expired := m
	expired.ValidUntil = "2026-05-01"
	if _, err := s.svc.authorizeMandateAction(ctx, &e12eScriptedTx{rows: []e12eRow{rowErr}}, mandateActionDecisionInput{actor: auth.Principal{ID: "principal-other"}, clientParty: party, m: expired, action: mandateActionAccept, reason: nil, now: fixedInstant}); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("accept expired = %v", err)
	}
	s.pack.Mandates.MaxAcceptedPerRepresentative = 0
	if _, err := s.svc.authorizeMandateAction(ctx, &e12eScriptedTx{rows: []e12eRow{e12eStringRow("")}}, mandateActionDecisionInput{actor: auth.Principal{ID: "principal-other"}, clientParty: party, m: m, action: mandateActionAccept, reason: nil, now: fixedInstant}); err == nil {
		t.Fatal("accept cap = nil")
	}
	s.pack.Mandates.MaxAcceptedPerRepresentative = 50
	if target, err := s.svc.authorizeMandateAction(ctx, &e12eScriptedTx{rows: []e12eRow{rowErr}}, mandateActionDecisionInput{actor: auth.Principal{ID: "principal-other"}, clientParty: party, m: m, action: mandateActionAccept, reason: nil, now: fixedInstant}); err == nil || target != "" {
		t.Fatalf("accept count error = %v %q", err, target)
	}
	e8bAssertApplyMandateTransitionBranches(t, s, rowErr, party, m, mAccepted)
}

func e8bAssertApplyMandateTransitionBranches(t *testing.T, s *testServer,
	rowErr e12eRow, party partyRecord, m, mAccepted RepresentativeMandate) {
	t.Helper()
	ctx := t.Context()
	if _, err := s.svc.applyMandateTransition(ctx, &e12eScriptedTx{rows: []e12eRow{rowErr}}, mandateTransitionInput{actor: ownerPrincipal, clientParty: party, m: mAccepted, target: MandateStateOffered, reason: nil, requestID: "req", now: fixedInstant}); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("invalid transition = %v", err)
	}
	if _, err := s.svc.applyMandateTransition(ctx, &e12eScriptedTx{}, mandateTransitionInput{actor: ownerPrincipal, clientParty: party, m: m, target: MandateStateAccepted, reason: nil, requestID: "req", now: fixedInstant}); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("no rows update = %v", err)
	}
	if _, err := s.svc.applyMandateTransition(ctx, &e12eScriptedTx{rows: []e12eRow{rowErr}}, mandateTransitionInput{actor: ownerPrincipal, clientParty: party, m: m, target: MandateStateAccepted, reason: nil, requestID: "req", now: fixedInstant}); err == nil {
		t.Fatal("update error = nil")
	}
	if got := mandateEndReason(MandateStateExpired, nil); got != mandateExpiredReason {
		t.Fatalf("expired reason = %q", got)
	}
	if got := mandateEndReason(MandateStateEnded, nil); got != mandateEndedReason {
		t.Fatalf("ended reason = %q", got)
	}
	if got := mandateEndReason(MandateStateDeclined, nil); got != MandateStateDeclined {
		t.Fatalf("fallback reason = %q", got)
	}
	if got := mandateEndReason(MandateStateDeclined, ptrString("  because  ")); got != "because" {
		t.Fatalf("trimmed reason = %q", got)
	}
	if _, ok := MandateTransition(MandateStateExpired, MandateStateAccepted); ok {
		t.Fatal("terminal transition ok")
	}
	if got := MandateEffectiveStart("2026-05-01", nil); got != "" {
		t.Fatalf("nil accepted start = %q", got)
	}
}

func e8bAssertMandateWriteRefusalBranches(t *testing.T, s *testServer,
	rowErr e12eRow, boom error) {
	t.Helper()
	ctx := t.Context()
	var outcome error
	if err := s.svc.handleMandateWriteRefusal(ctx, &e12eScriptedTx{rows: []e12eRow{rowErr}}, ownerPrincipal, "req", boom, &outcome); err == nil {
		t.Fatal("generic refusal passthrough = nil")
	}
	if err := s.svc.handleMandateWriteRefusal(ctx, &e12eScriptedTx{execErr: boom}, ownerPrincipal, "req",
		refuse("target", "", domain.ErrForbidden), &outcome); err == nil {
		t.Fatal("audit failure passthrough = nil")
	}
	if err := s.svc.handleMandateWriteRefusal(ctx, &e12eScriptedTx{rows: []e12eRow{rowErr}}, ownerPrincipal, "req",
		refuseSilent("target", "", domain.ErrForbidden), &outcome); err != nil || !errors.Is(outcome, domain.ErrForbidden) {
		t.Fatalf("silent refusal = %v %v", err, outcome)
	}
}

func e8bAssertExpireMandatesStoreError(t *testing.T, s *testServer, boom error) {
	t.Helper()
	ctx := t.Context()
	if err := s.svc.expireMandatesTx(ctx, &e8bTagTx{writeErr: boom}, servicePrincipal, "req", "2026-07-01", fixedInstant, &DueWorkResult{}); err == nil {
		t.Fatal("expire load error = nil")
	}
}

type e8bTagTx struct {
	pgx.Tx
	tag      pgconn.CommandTag
	writeErr error
}

func (t *e8bTagTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	if t.writeErr != nil {
		return pgconn.CommandTag{}, t.writeErr
	}
	return t.tag, nil
}

func (t *e8bTagTx) QueryRow(context.Context, string, ...any) pgx.Row {
	return failingScanner{err: errors.New("unexpected query")}
}

func (t *e8bTagTx) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected query")
}

func TestE8bStoreMandateCoverage(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	errDB := errDBTX{err: boom}

	e8bAssertStoreMandateInsertAndLoadErrors(t, errDB)
	e8bAssertStoreMandateQueryErrors(t, boom, errDB)
	e8bAssertStoreMandateStateAndAgentErrors(t, errDB)
	e8bAssertStoreMandateDueAndTrimmedUnique(t, boom, errDB)
}

func e8bAssertStoreMandateInsertAndLoadErrors(t *testing.T, errDB errDBTX) {
	t.Helper()
	ctx := t.Context()
	if err := insertMandate(ctx, errDB, RepresentativeMandate{ValidFrom: "bad", ValidUntil: "2026-07-01"}, ""); err == nil {
		t.Fatal("insert bad from = nil")
	}
	if err := insertMandate(ctx, errDB, RepresentativeMandate{ValidFrom: "2026-05-01", ValidUntil: "bad"}, ""); err == nil {
		t.Fatal("insert bad until = nil")
	}
	if err := insertMandate(ctx, errDB, RepresentativeMandate{ValidFrom: "2026-05-01", ValidUntil: "2026-07-01"}, ""); err == nil {
		t.Fatal("insert exec error = nil")
	}
	if _, found, err := loadMandateByReference(ctx, errDB, "mandate-1", false); err == nil || found {
		t.Fatalf("load mandate error = %v found=%v", err, found)
	}
	if _, found, err := loadMandateByReference(ctx, &e12eScriptedTx{rows: []e12eRow{func(...any) error { return pgx.ErrNoRows }}}, "mandate-1", true); err != nil || found {
		t.Fatalf("load mandate missing = %v found=%v", err, found)
	}
}

func e8bAssertStoreMandateQueryErrors(t *testing.T, boom error, errDB errDBTX) {
	t.Helper()
	ctx := t.Context()
	if _, err := loadMandatesForClient(ctx, errDB, "tax-1"); err == nil {
		t.Fatal("load mandates query error = nil")
	}
	if _, err := loadMandatesForClient(ctx, rowsDBTX{rows: &failingRows{remaining: 1, scanErr: boom}}, "tax-1"); err == nil {
		t.Fatal("load mandates scan error = nil")
	}
	if _, err := loadMandatesForClient(ctx, rowsDBTX{rows: &failingRows{remaining: 0, err: boom}}, "tax-1"); err == nil {
		t.Fatal("load mandates rows.Err = nil")
	}
	if _, err := countOpenMandatesForRepresentative(ctx, errDB, "tax-rep-1"); err == nil {
		t.Fatal("count open error = nil")
	}
	if _, err := mandatePairActive(ctx, errDB, "tax-1", "tax-rep-1"); err == nil {
		t.Fatal("pair active error = nil")
	}
	if ok, err := mandatePairActive(ctx, &e12eScriptedTx{rows: []e12eRow{func(...any) error { return pgx.ErrNoRows }}}, "tax-1", "tax-rep-1"); err != nil || ok {
		t.Fatalf("pair active missing = %v %v", ok, err)
	}
	if ok, err := mandatePairActive(ctx, &e12eScriptedTx{rows: []e12eRow{func(dest ...any) error { return e12eAssign(dest, "mandate-1") }}}, "tax-1", "tax-rep-1"); err != nil || !ok {
		t.Fatalf("pair active found = %v %v", ok, err)
	}
}

func e8bAssertStoreMandateStateAndAgentErrors(t *testing.T, errDB errDBTX) {
	t.Helper()
	ctx := t.Context()
	if _, err := updateMandateState(ctx, errDB, RepresentativeMandate{Reference: "m"}, 1, MandateStateOffered, fixedInstant); err == nil {
		t.Fatal("update state error = nil")
	}
	if ok, err := updateMandateState(ctx, &e12eScriptedTx{}, RepresentativeMandate{Reference: "m"}, 1, MandateStateOffered, fixedInstant); err != nil || ok {
		t.Fatalf("update state zero rows = %v %v", ok, err)
	}
	if _, found, err := loadAgentByReference(ctx, errDB, "rep-agent-1"); err == nil || found {
		t.Fatalf("load agent error = %v found=%v", err, found)
	}
	if _, found, err := loadAgentByReference(ctx, &e12eScriptedTx{rows: []e12eRow{func(...any) error { return pgx.ErrNoRows }}}, "rep-agent-1"); err != nil || found {
		t.Fatalf("load agent missing = %v found=%v", err, found)
	}
}

func e8bAssertStoreMandateDueAndTrimmedUnique(t *testing.T, boom error, errDB errDBTX) {
	t.Helper()
	ctx := t.Context()
	if _, err := loadOpenMandatesDue(ctx, errDB, "2026-07-01"); err == nil {
		t.Fatal("load due query error = nil")
	}
	if _, err := loadOpenMandatesDue(ctx, rowsDBTX{rows: &failingRows{remaining: 1, scanErr: boom}}, "2026-07-01"); err == nil {
		t.Fatal("load due scan error = nil")
	}
	if got := trimmedUnique([]string{" a ", "a", "", " b "}); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("trimmedUnique = %v", got)
	}
	if _, err := loadOpenMandatesDue(ctx, rowsDBTX{rows: &failingRows{remaining: 0, err: boom}}, "2026-07-01"); err == nil {
		t.Fatal("load due rows error = nil")
	}
}

func TestE8bGetListAndActionHTTP(t *testing.T) {
	t.Parallel()
	t.Run("list_and_get_visibility", runE8bListAndGetVisibility)
	t.Run("action_refusals_and_reasons", runE8bActionRefusalsAndReasons)
	t.Run("audit_history_and_update_failures", runE8bAuditHistoryFailures)
	t.Run("accept_cap", runE8bAcceptCap)
}

func runE8bListAndGetVisibility(t *testing.T) {
	t.Parallel()
	f := e8bNewFixture(t, nil)
	offered := f.offer(t)
	f.accept(t, offered)
	path := e8bMandatePath(f.client.Taxpayer.TIN)

	listClient := f.s.request(t, tokenOwner, http.MethodGet, path, "", "")
	assertStatus(t, listClient, http.StatusOK)
	var list []RepresentativeMandate
	if err := decodeJSONBytes(listClient.Body.Bytes(), &list); err != nil || len(list) != 1 || list[0].State != MandateStateAccepted {
		t.Fatalf("client list = %+v err=%v", list, err)
	}
	listRep := f.s.request(t, f.repTok, http.MethodGet, path, "", "")
	assertStatus(t, listRep, http.StatusOK)
	stranger := f.s.request(t, tokenMakerA, http.MethodGet, path, "", "")
	assertStatus(t, stranger, http.StatusForbidden)
	missing := f.s.request(t, tokenMakerA, http.MethodGet, e8bMandatePath("000000024"), "", "")
	assertStatus(t, missing, http.StatusForbidden)
	notAllowed := f.s.request(t, tokenOwner, http.MethodPut, path, "", "")
	assertStatus(t, notAllowed, http.StatusMethodNotAllowed)

	getPath := path + "/" + offered.Reference
	getClient := f.s.request(t, tokenOwner, http.MethodGet, getPath, "", "")
	assertStatus(t, getClient, http.StatusOK)
	getRep := f.s.request(t, f.repTok, http.MethodGet, getPath, "", "")
	assertStatus(t, getRep, http.StatusOK)
	getStranger := f.s.request(t, tokenMakerA, http.MethodGet, getPath, "", "")
	assertStatus(t, getStranger, http.StatusForbidden)
	getMissingTin := f.s.request(t, tokenMakerA, http.MethodGet, e8bMandatePath("000000024")+"/"+offered.Reference, "", "")
	assertStatus(t, getMissingTin, http.StatusNotFound)
	getMissingRef := f.s.request(t, tokenOwner, http.MethodGet, path+"/mandate-missing", "", "")
	assertStatus(t, getMissingRef, http.StatusNotFound)
	getWrongClient := f.s.request(t, tokenOther, http.MethodGet, e8bMandatePath(f.rep.Taxpayer.TIN)+"/"+offered.Reference, "", "")
	assertStatus(t, getWrongClient, http.StatusNotFound)
	badMethod := f.s.request(t, tokenOwner, http.MethodPost, getPath, "", "")
	assertStatus(t, badMethod, http.StatusMethodNotAllowed)

	h := handler{svc: f.s.svc}
	rec := httptest.NewRecorder()
	h.handleMandates(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no principal list status = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.handleMandateGet(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, getPath, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no principal get status = %d", rec.Code)
	}

	// Handler bad-body branches.
	badOffer := f.s.request(t, tokenOwner, http.MethodPost, path, "{", "")
	assertStatus(t, badOffer, http.StatusBadRequest)
	badAction := f.s.request(t, f.repTok, http.MethodPost, getPath+"/accept", "{", "")
	assertStatus(t, badAction, http.StatusBadRequest)
	rec = httptest.NewRecorder()
	h.handleMandateAction(mandateActionAccept)(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, getPath+"/accept", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("action wrong method status = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.handleMandateAction(mandateActionAccept)(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, getPath+"/accept", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("action no principal status = %d", rec.Code)
	}
}

func runE8bActionRefusalsAndReasons(t *testing.T) {
	t.Parallel()
	f := e8bNewFixture(t, nil)
	m := f.offer(t)
	path := e8bMandatePath(f.client.Taxpayer.TIN) + "/" + m.Reference

	e8bAssertActionRefusals(t, f, m, path)
	e8bAssertActionTransitions(t, f, path)
	e8bAssertDeclineFallback(t)
	e8bAssertAcceptedTransitionsAndExpiry(t)
}

func e8bAssertActionRefusals(t *testing.T, f *e8bFixture, m RepresentativeMandate, path string) {
	t.Helper()
	missingTin := f.s.request(t, tokenMakerA, http.MethodPost, e8bMandatePath("000000024")+"/"+m.Reference+"/withdraw", `{}`, "")
	assertStatus(t, missingTin, http.StatusNotFound)
	missingRef := f.s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(f.client.Taxpayer.TIN)+"/mandate-missing/withdraw", `{}`, "")
	assertStatus(t, missingRef, http.StatusNotFound)
	wrongClient := f.s.request(t, tokenOther, http.MethodPost, e8bMandatePath(f.rep.Taxpayer.TIN)+"/"+m.Reference+"/withdraw", `{}`, "")
	assertStatus(t, wrongClient, http.StatusNotFound)
	stale := f.s.request(t, tokenOwner, http.MethodPost, path+"/withdraw", `{"revision":99}`, "")
	assertStatus(t, stale, http.StatusConflict)
	emptyReason := f.s.request(t, tokenOwner, http.MethodPost, path+"/revoke", `{}`, "")
	assertStatus(t, emptyReason, http.StatusUnprocessableEntity)
	blankReason := f.s.request(t, tokenOwner, http.MethodPost, path+"/revoke", `{"reason":"   "}`, "")
	assertStatus(t, blankReason, http.StatusUnprocessableEntity)
	stranger := f.s.request(t, tokenMakerA, http.MethodPost, path+"/withdraw", `{}`, "")
	assertStatus(t, stranger, http.StatusForbidden)
	repWithdraw := f.s.request(t, f.repTok, http.MethodPost, path+"/withdraw", `{}`, "")
	assertStatus(t, repWithdraw, http.StatusForbidden)
	clientAccept := f.s.request(t, tokenOwner, http.MethodPost, path+"/accept", `{}`, "")
	assertStatus(t, clientAccept, http.StatusForbidden)
}

func e8bAssertActionTransitions(t *testing.T, f *e8bFixture, path string) {
	t.Helper()
	withdraw := f.s.request(t, tokenOwner, http.MethodPost, path+"/withdraw", `{"reason":"client requested"}`, "")
	assertStatus(t, withdraw, http.StatusOK)
	w := decodeMandate(t, withdraw.Body.Bytes())
	if w.State != MandateStateWithdrawn || w.EndedBy != "principal-owner" || w.EndReason != "client requested" || w.EndedAt == nil {
		t.Fatalf("withdrawn = %+v", w)
	}
	again := f.s.request(t, tokenOwner, http.MethodPost, path+"/withdraw", `{}`, "")
	assertStatus(t, again, http.StatusConflict)
}

func e8bAssertDeclineFallback(t *testing.T) {
	t.Helper()
	// Decline without reason falls back to target as end reason.
	f2 := e8bNewFixture(t, nil)
	m2 := f2.offer(t)
	decline := f2.s.request(t, f2.repTok, http.MethodPost,
		e8bMandatePath(f2.client.Taxpayer.TIN)+"/"+m2.Reference+"/decline", `{}`, "")
	assertStatus(t, decline, http.StatusOK)
	if d := decodeMandate(t, decline.Body.Bytes()); d.State != MandateStateDeclined || d.EndReason != MandateStateDeclined {
		t.Fatalf("declined = %+v", d)
	}
}

func e8bAssertAcceptedTransitionsAndExpiry(t *testing.T) {
	t.Helper()
	// Accepted renounce and revoke plus expired accept.
	f3 := e8bNewFixture(t, nil)
	m3 := f3.offer(t)
	f3.accept(t, m3)
	acceptAgain := f3.s.request(t, f3.repTok, http.MethodPost,
		e8bMandatePath(f3.client.Taxpayer.TIN)+"/"+m3.Reference+"/accept", `{}`, "")
	assertStatus(t, acceptAgain, http.StatusConflict)
	renounce := f3.s.request(t, f3.repTok, http.MethodPost,
		e8bMandatePath(f3.client.Taxpayer.TIN)+"/"+m3.Reference+"/renounce", `{"reason":"leaving"}`, "")
	assertStatus(t, renounce, http.StatusOK)
	if r := decodeMandate(t, renounce.Body.Bytes()); r.State != MandateStateRenounced || r.EndReason != "leaving" {
		t.Fatalf("renounced = %+v", r)
	}

	f4 := e8bNewFixture(t, nil)
	m4 := f4.offer(t)
	f4.mc.Set(time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC))
	expiredAccept := f4.s.request(t, f4.repTok, http.MethodPost,
		e8bMandatePath(f4.client.Taxpayer.TIN)+"/"+m4.Reference+"/accept", `{}`, "")
	assertStatus(t, expiredAccept, http.StatusConflict)

	// Wrong role for decline (client cannot decline).
	f5 := e8bNewFixture(t, nil)
	m5 := f5.offer(t)
	clientDecline := f5.s.request(t, tokenOwner, http.MethodPost,
		e8bMandatePath(f5.client.Taxpayer.TIN)+"/"+m5.Reference+"/decline", `{}`, "")
	assertStatus(t, clientDecline, http.StatusForbidden)
}

func runE8bAuditHistoryFailures(t *testing.T) {
	t.Parallel()
	f := e8bNewFixture(t, nil)
	m := f.offer(t)

	cleanupGet := failRelation(t, f.s, "e8b_fail_read_audit", "audit_record", "INSERT")
	getFail := f.s.request(t, tokenOwner, http.MethodGet, e8bMandatePath(f.client.Taxpayer.TIN)+"/"+m.Reference, "", "")
	cleanupGet()
	assertStatus(t, getFail, http.StatusInternalServerError)

	cleanupRead := failRelation(t, f.s, "e8b_fail_list_audit", "audit_record", "INSERT")
	listFail := f.s.request(t, tokenOwner, http.MethodGet, e8bMandatePath(f.client.Taxpayer.TIN), "", "")
	cleanupRead()
	assertStatus(t, listFail, http.StatusInternalServerError)

	cleanupUpdate := failRelation(t, f.s, "e8b_fail_mandate_update", "representative_mandate", "UPDATE")
	updateFail := f.s.request(t, f.repTok, http.MethodPost,
		e8bMandatePath(f.client.Taxpayer.TIN)+"/"+m.Reference+"/accept", `{}`, "")
	cleanupUpdate()
	assertStatus(t, updateFail, http.StatusInternalServerError)

	installTriggerFailure(t, f.s.store, "e8b_fail_accept_history", ActionMandateAccepted)
	historyFail := f.s.request(t, f.repTok, http.MethodPost,
		e8bMandatePath(f.client.Taxpayer.TIN)+"/"+m.Reference+"/accept", `{}`, "")
	assertStatus(t, historyFail, http.StatusInternalServerError)
}

func runE8bAcceptCap(t *testing.T) {
	t.Parallel()
	f := e8bNewFixture(t, nil)
	m1 := f.offer(t)
	// Create a second client and mandate for the same representative.
	client2 := e8aApprove(t, f.s, e12eProfile("000000011", "Katherine", "Johnson"))
	rec := f.s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(client2.Taxpayer.TIN),
		mustJSON(t, map[string]any{
			"representative": f.agent.Reference, "actions": []string{"read_profile"},
			"valid_from": "2026-05-01", "valid_until": "2026-07-01",
		}), "")
	// The second client is owned by tokenOwner as well.
	assertStatus(t, rec, http.StatusOK)
	m2 := decodeMandate(t, rec.Body.Bytes())
	f.accept(t, m1)
	f.s.pack.Mandates.MaxAcceptedPerRepresentative = 0
	capRec := f.s.request(t, f.repTok, http.MethodPost,
		e8bMandatePath(client2.Taxpayer.TIN)+"/"+m2.Reference+"/accept", `{}`, "")
	assertStatus(t, capRec, http.StatusConflict)
}

var _ = func() {
	_ = e8bClientPartyRowRow
	_ = e8bMandateRow
}
