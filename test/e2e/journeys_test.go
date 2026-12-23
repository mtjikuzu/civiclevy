package e2e

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type suiteState struct {
	orgReference string
	orgParty     string
	orgTIN       string
}

type suiteSession struct {
	app   *app
	state suiteState
}

// registryJourneys returns the real R1 through R14 journeys in explicit order.
func registryJourneys(s *suiteSession) []Journey {
	return []Journey{
		{Capability: R1, Name: "foundation health, readiness and authentication", Run: s.journeyR1},
		{Capability: R2, Name: "country pack choices", Run: s.journeyR2},
		{Capability: R3, Name: "party drafts and completeness", Run: s.journeyR3},
		{Capability: R4, Name: "permanent TIN allocation and taxpayer lookup", Run: s.journeyR4},
		{Capability: R5, Name: "duplicate identity prevention", Run: s.journeyR5},
		// Activate tax types before the turnover amendment reserves the taxpayer for transfer.
		{Capability: R7, Name: "tax type request and activation", Run: s.journeyR7},
		{Capability: R6, Name: "return, correction and amendment decision", Run: s.journeyR6},
		{Capability: R8, Name: "segmentation and preserved decision history", Run: s.journeyR8},
		{Capability: R9, Name: "parent suspension with independent checker", Run: s.journeyR9},
		{Capability: R10, Name: "limited pass issue, use and revocation", Run: s.journeyR10},
		{Capability: R11, Name: "verification hold and withdrawal", Run: s.journeyR11},
		{Capability: R12, Name: "trader enquiry sharing restriction", Run: s.journeyR12},
		{Capability: R13, Name: "audit timeline and applicant progress", Run: s.journeyR13},
		{Capability: R14, Name: "cross-capability registry state summary", Run: s.journeyR14},
	}
}

func require(condition bool, format string, args ...any) error {
	if condition {
		return nil
	}
	return fmt.Errorf(format, args...)
}

func (s *suiteSession) do(ctx context.Context, method, path, token, body, key string) (httpResult, error) {
	if s.app == nil {
		return httpResult{}, fmt.Errorf("journey has no running application")
	}
	return s.app.do(ctx, method, path, token, body, key)
}

func (s *suiteSession) journeyR1(ctx context.Context) error {
	health, err := s.do(ctx, http.MethodGet, "/healthz", "", "", "")
	if err != nil {
		return err
	}
	if err := expectStatus("healthz", health, http.StatusOK); err != nil {
		return err
	}
	if err := require(strings.Contains(string(health.Body), `"status":"ok"`),
		"healthz body = %s, want status ok", string(health.Body)); err != nil {
		return err
	}
	ready, err := s.do(ctx, http.MethodGet, "/readyz", "", "", "")
	if err != nil {
		return err
	}
	if err := expectStatus("readyz", ready, http.StatusOK); err != nil {
		return err
	}
	if err := require(strings.Contains(string(ready.Body), `"status":"ready"`),
		"readyz body = %s, want status ready", string(ready.Body)); err != nil {
		return err
	}
	unauthenticated, err := s.do(ctx, http.MethodGet, "/api/v1/pack", "", "", "")
	if err != nil {
		return err
	}
	return checkProblem("unauthenticated pack", unauthenticated, http.StatusUnauthorized)
}

func (s *suiteSession) journeyR2(ctx context.Context) error {
	resp, err := s.do(ctx, http.MethodGet, "/api/v1/pack", testTokenApplicant1, "", "")
	if err != nil {
		return err
	}
	if err := expectStatus("pack choices", resp, http.StatusOK); err != nil {
		return err
	}
	var pack struct {
		Edition string `json:"edition"`
		Name    string `json:"name"`
	}
	if err := decodeBody("pack choices", resp, &pack); err != nil {
		return err
	}
	if err := require(pack.Edition == "EXAMPLE-1", "pack edition = %q, want EXAMPLE-1", pack.Edition); err != nil {
		return err
	}
	return require(pack.Name != "", "pack name is empty")
}

func (s *suiteSession) journeyR3(ctx context.Context) error {
	body, err := draftBody("individual", "full", validIndividualProfile())
	if err != nil {
		return err
	}
	created, err := s.do(ctx, http.MethodPost, "/api/v1/parties/drafts", testTokenApplicant2, body, "")
	if err != nil {
		return err
	}
	if err := expectStatus("create draft", created, http.StatusCreated); err != nil {
		return err
	}
	var draft draftResponse
	if err := decodeBody("create draft", created, &draft); err != nil {
		return err
	}
	if err := require(draft.Reference != "" && draft.State == "draft" && draft.Revision == 1,
		"created draft = %+v", draft); err != nil {
		return err
	}
	if err := require(draft.Owner == "principal-applicant-2", "draft owner = %q", draft.Owner); err != nil {
		return err
	}
	revisedProfile := validIndividualProfile()
	revisedProfile["contact"] = map[string]any{"email": "ada.revised@example.test", "phone": "+12345678"}
	reviseBody, err := encodeBody(map[string]any{"revision": 1, "profile": revisedProfile})
	if err != nil {
		return err
	}
	revised, err := s.do(ctx, http.MethodPut, "/api/v1/parties/drafts/"+draft.Reference,
		testTokenApplicant2, reviseBody, "")
	if err != nil {
		return err
	}
	if err := expectStatus("revise draft", revised, http.StatusOK); err != nil {
		return err
	}
	var revisedDraft draftResponse
	if err := decodeBody("revise draft", revised, &revisedDraft); err != nil {
		return err
	}
	if err := require(revisedDraft.Revision == 2 && revisedDraft.State == "draft",
		"revised draft = %+v", revisedDraft); err != nil {
		return err
	}
	read, err := s.do(ctx, http.MethodGet, "/api/v1/parties/drafts/"+draft.Reference, testTokenApplicant2, "", "")
	if err != nil {
		return err
	}
	if err := expectStatus("read draft", read, http.StatusOK); err != nil {
		return err
	}
	complete, err := s.do(ctx, http.MethodGet, "/api/v1/parties/drafts/"+draft.Reference+"/completeness",
		testTokenApplicant2, "", "")
	if err != nil {
		return err
	}
	if err := expectStatus("draft completeness", complete, http.StatusOK); err != nil {
		return err
	}
	var completeness struct {
		Reference string `json:"reference"`
		Revision  int    `json:"revision"`
	}
	if err := decodeBody("draft completeness", complete, &completeness); err != nil {
		return err
	}
	if err := require(completeness.Reference == draft.Reference && completeness.Revision == 2,
		"completeness = %+v, want reference %s revision 2", completeness, draft.Reference); err != nil {
		return err
	}
	withdrawn, err := s.do(ctx, http.MethodPost, "/api/v1/registrations/"+draft.Reference+"/withdraw", testTokenApplicant2, `{"revision":2,"reason":"discard practice draft"}`, "")
	if err != nil {
		return err
	}
	return expectStatus("withdraw practice draft", withdrawn, http.StatusOK)
}

func (s *suiteSession) journeyR4(ctx context.Context) error {
	body, err := draftBody("organisation", "full", validOrganisationProfile())
	if err != nil {
		return err
	}
	created, err := s.do(ctx, http.MethodPost, "/api/v1/parties/drafts", testTokenApplicant1, body, "")
	if err != nil {
		return err
	}
	if err := expectStatus("create organisation draft", created, http.StatusCreated); err != nil {
		return err
	}
	var draft draftResponse
	if err := decodeBody("create organisation draft", created, &draft); err != nil {
		return err
	}
	submitBody, err := encodeBody(map[string]any{"revision": 1})
	if err != nil {
		return err
	}
	submitted, err := s.do(ctx, http.MethodPost, "/api/v1/registrations/"+draft.Reference+"/submit",
		testTokenApplicant1, submitBody, "journey-r4-submit")
	if err != nil {
		return err
	}
	if err := expectStatus("submit organisation registration", submitted, http.StatusOK); err != nil {
		return err
	}
	var pending applicationResponse
	if err := decodeBody("submit organisation registration", submitted, &pending); err != nil {
		return err
	}
	if err := require(pending.State == "submitted", "submitted state = %q", pending.State); err != nil {
		return err
	}
	if err := require(pending.RiskPreview != nil, "submitted application has no risk preview"); err != nil {
		return err
	}
	approved, err := s.do(ctx, http.MethodPost, "/api/v1/registrations/"+draft.Reference+"/approve",
		testTokenCheckerA, mustApprove(1), "")
	if err != nil {
		return err
	}
	if err := expectStatus("approve organisation registration", approved, http.StatusOK); err != nil {
		return err
	}
	var completed applicationResponse
	if err := decodeBody("approve organisation registration", approved, &completed); err != nil {
		return err
	}
	if err := require(completed.State == "completed" && completed.Party != "" &&
		completed.Taxpayer != nil && completed.Taxpayer.TIN != "" && completed.Taxpayer.Status == "active",
		"completed organisation application = %+v", completed); err != nil {
		return err
	}
	s.state.orgReference = draft.Reference
	s.state.orgParty = completed.Party
	s.state.orgTIN = completed.Taxpayer.TIN
	lookup, err := s.do(ctx, http.MethodGet, "/api/v1/taxpayers/"+s.state.orgTIN, testTokenCheckerA, "", "")
	if err != nil {
		return err
	}
	if err := expectStatus("taxpayer lookup", lookup, http.StatusOK); err != nil {
		return err
	}
	var view profileView
	if err := decodeBody("taxpayer lookup", lookup, &view); err != nil {
		return err
	}
	if err := require(view.Taxpayer.TIN == s.state.orgTIN && view.Party == s.state.orgParty &&
		view.DisplayName == "Example H. L.", "taxpayer lookup view = %+v", view); err != nil {
		return err
	}
	profile, err := s.do(ctx, http.MethodGet, "/api/v1/profile", testTokenApplicant1, "", "")
	if err != nil {
		return err
	}
	if err := expectStatus("own profile", profile, http.StatusOK); err != nil {
		return err
	}
	var own profileView
	if err := decodeBody("own profile", profile, &own); err != nil {
		return err
	}
	return require(own.Taxpayer.TIN == s.state.orgTIN && own.Revision == 1,
		"own profile = %+v, want TIN %s revision 1", own, s.state.orgTIN)
}

func mustApprove(revision int) string {
	body, err := approveBody(revision)
	if err != nil {
		return "{}"
	}
	return body
}

func (s *suiteSession) journeyR5(ctx context.Context) error {
	body, err := draftBody("organisation", "full", validOrganisationProfile())
	if err != nil {
		return err
	}
	created, err := s.do(ctx, http.MethodPost, "/api/v1/parties/drafts", testTokenApplicant1, body, "")
	if err != nil {
		return err
	}
	if err := expectStatus("create duplicate draft", created, http.StatusCreated); err != nil {
		return err
	}
	var draft draftResponse
	if err := decodeBody("create duplicate draft", created, &draft); err != nil {
		return err
	}
	submitBody, err := encodeBody(map[string]any{"revision": 1})
	if err != nil {
		return err
	}
	submit, err := s.do(ctx, http.MethodPost, "/api/v1/registrations/"+draft.Reference+"/submit",
		testTokenApplicant1, submitBody, "")
	if err != nil {
		return err
	}
	if err := expectStatus("duplicate submission", submit, http.StatusOK); err != nil {
		return err
	}
	read, err := s.do(ctx, http.MethodGet, "/api/v1/registrations/"+draft.Reference, testTokenApplicant1, "", "")
	if err != nil {
		return err
	}
	if err := expectStatus("held duplicate application", read, http.StatusOK); err != nil {
		return err
	}
	var after applicationResponse
	if err := decodeBody("held duplicate application", read, &after); err != nil {
		return err
	}
	return require(after.State == "held" && after.Revision == 1 && after.Taxpayer == nil &&
		!strings.Contains(string(read.Body), s.state.orgReference) && !strings.Contains(string(submit.Body), s.state.orgTIN),
		"expected a private duplicate hold, got %+v", after)
}

func (s *suiteSession) journeyR6(ctx context.Context) error {
	amended := validOrganisationProfile()
	amended["contact"] = map[string]any{"email": "amended@example.test", "phone": "+12345678"}
	amended["annual_turnover"] = "10000000.00"
	amended["financial_year_end"] = "12-31"
	body, err := draftBody("organisation", "profile_amendment", amended)
	if err != nil {
		return err
	}
	created, err := s.do(ctx, http.MethodPost, "/api/v1/parties/drafts", testTokenApplicant1, body, "")
	if err != nil {
		return err
	}
	if err := expectStatus("create amendment draft", created, http.StatusCreated); err != nil {
		return err
	}
	var draft draftResponse
	if err := decodeBody("create amendment draft", created, &draft); err != nil {
		return err
	}
	if err := require(draft.Purpose == "profile_amendment" && draft.SubjectParty == s.state.orgParty &&
		draft.PriorPartyRevision == 1, "amendment draft = %+v", draft); err != nil {
		return err
	}
	submitBody, err := encodeBody(map[string]any{
		"revision": 1, "step_up_proof": "step-up-proof-123",
		"evidence_references": []string{"COMPANY12345"},
	})
	if err != nil {
		return err
	}
	submitted, err := s.do(ctx, http.MethodPost, "/api/v1/registrations/"+draft.Reference+"/submit",
		testTokenApplicant1, submitBody, "")
	if err != nil {
		return err
	}
	if err := expectStatus("submit amendment", submitted, http.StatusOK); err != nil {
		return err
	}
	returnBody, err := actionBody("correct contact details")
	if err != nil {
		return err
	}
	returned, err := s.do(ctx, http.MethodPost, "/api/v1/registrations/"+draft.Reference+"/return",
		testTokenCheckerA, returnBody, "")
	if err != nil {
		return err
	}
	if err := expectStatus("return amendment", returned, http.StatusOK); err != nil {
		return err
	}
	var returnedApp applicationResponse
	if err := decodeBody("return amendment", returned, &returnedApp); err != nil {
		return err
	}
	if err := require(returnedApp.State == "returned", "returned state = %q", returnedApp.State); err != nil {
		return err
	}
	corrected := validOrganisationProfile()
	corrected["contact"] = map[string]any{"email": "amended@example.test", "phone": "+12345679"}
	corrected["annual_turnover"] = "10000000.00"
	corrected["financial_year_end"] = "12-31"
	reviseBody, err := encodeBody(map[string]any{
		"revision": 1, "reason": "corrected contact", "profile": corrected,
	})
	if err != nil {
		return err
	}
	revised, err := s.do(ctx, http.MethodPost, "/api/v1/registrations/"+draft.Reference+"/revise",
		testTokenApplicant1, reviseBody, "")
	if err != nil {
		return err
	}
	if err := expectStatus("revise returned amendment", revised, http.StatusOK); err != nil {
		return err
	}
	var revisedApp applicationResponse
	if err := decodeBody("revise returned amendment", revised, &revisedApp); err != nil {
		return err
	}
	if err := require(revisedApp.State == "draft" && revisedApp.Revision == 2,
		"revised amendment = %+v", revisedApp); err != nil {
		return err
	}
	resubmitBody, err := encodeBody(map[string]any{
		"revision": 2, "step_up_proof": "step-up-proof-123",
		"evidence_references": []string{"COMPANY12345"},
	})
	if err != nil {
		return err
	}
	resubmitted, err := s.do(ctx, http.MethodPost, "/api/v1/registrations/"+draft.Reference+"/submit",
		testTokenApplicant1, resubmitBody, "")
	if err != nil {
		return err
	}
	if err := expectStatus("resubmit amendment", resubmitted, http.StatusOK); err != nil {
		return err
	}
	approved, err := s.do(ctx, http.MethodPost, "/api/v1/registrations/"+draft.Reference+"/approve",
		testTokenCheckerA, mustApprove(2), "")
	if err != nil {
		return err
	}
	if err := expectStatus("approve amendment", approved, http.StatusOK); err != nil {
		return err
	}
	var completed applicationResponse
	if err := decodeBody("approve amendment", approved, &completed); err != nil {
		return err
	}
	if err := require(completed.State == "completed" && completed.Party == s.state.orgParty &&
		completed.Taxpayer != nil && completed.Taxpayer.TIN == s.state.orgTIN,
		"completed amendment = %+v", completed); err != nil {
		return err
	}
	profile, err := s.do(ctx, http.MethodGet, "/api/v1/profile", testTokenApplicant1, "", "")
	if err != nil {
		return err
	}
	if err := expectStatus("profile after amendment", profile, http.StatusOK); err != nil {
		return err
	}
	var view profileView
	if err := decodeBody("profile after amendment", profile, &view); err != nil {
		return err
	}
	return require(view.Revision == 2 && view.Taxpayer.TIN == s.state.orgTIN,
		"profile after amendment = %+v", view)
}

func (s *suiteSession) journeyR7(ctx context.Context) error {
	if err := s.verifyTurnover(ctx); err != nil {
		return err
	}
	today := testInstant.Format(time.DateOnly)
	batch, err := s.requestJourneyTaxTypes(ctx, today)
	if err != nil {
		return err
	}
	if err := require(len(batch.Registrations) == 3 && batch.TIN == s.state.orgTIN,
		"tax type batch = %+v", batch); err != nil {
		return err
	}
	taxTypes := []string{"vat", "income_tax", "customs_excise"}
	for _, taxType := range taxTypes {
		if err := s.approveJourneyTaxType(ctx, batch, taxType); err != nil {
			return err
		}
	}
	registrations, err := s.journeyMembership(ctx, today)
	if err != nil {
		return err
	}
	return requireActiveJourneyMembership(registrations, taxTypes)
}

func (s *suiteSession) requestJourneyTaxTypes(ctx context.Context, today string) (typeRegistrationBatch, error) {
	var batch typeRegistrationBatch
	selections := []any{
		map[string]any{"type": "vat", "requested_start": today},
		map[string]any{"type": "income_tax", "requested_start": today},
		map[string]any{"type": "customs_excise", "requested_start": today},
	}
	body, err := encodeBody(map[string]any{"selections": selections})
	if err != nil {
		return batch, err
	}
	requested, err := s.do(ctx, http.MethodPost, "/api/v1/taxpayers/"+s.state.orgTIN+"/tax-types",
		testTokenApplicant1, body, "")
	if err != nil {
		return batch, err
	}
	if err := expectStatus("request tax types", requested, http.StatusOK); err != nil {
		return batch, err
	}
	if err := decodeBody("request tax types", requested, &batch); err != nil {
		return batch, err
	}
	return batch, nil
}

func (s *suiteSession) approveJourneyTaxType(ctx context.Context, batch typeRegistrationBatch, taxType string) error {
	reference := registrationReferenceForType(batch.Registrations, taxType)
	if reference == "" {
		return fmt.Errorf("tax type %s missing from batch %+v", taxType, batch)
	}
	approved, err := s.do(ctx, http.MethodPost,
		"/api/v1/taxpayers/"+s.state.orgTIN+"/tax-types/"+reference+"/approve",
		testTokenCheckerA, mustApprove(1), "")
	if err != nil {
		return err
	}
	if err := expectStatus("approve tax type "+taxType, approved, http.StatusOK); err != nil {
		return err
	}
	var reg typeRegistration
	if err := decodeBody("approve tax type "+taxType, approved, &reg); err != nil {
		return err
	}
	return require(reg.State == "active" && reg.Type == taxType,
		"approved tax type %s = %+v, want active", taxType, reg)
}

func registrationReferenceForType(registrations []typeRegistration, taxType string) string {
	for _, reg := range registrations {
		if reg.Type == taxType {
			return reg.Reference
		}
	}
	return ""
}

func (s *suiteSession) journeyMembership(ctx context.Context, today string) ([]typeRegistration, error) {
	membership, err := s.do(ctx, http.MethodGet,
		"/api/v1/taxpayers/"+s.state.orgTIN+"/membership?date="+today, testTokenApplicant1, "", "")
	if err != nil {
		return nil, err
	}
	if err := expectStatus("dated membership", membership, http.StatusOK); err != nil {
		return nil, err
	}
	var registrations []typeRegistration
	if err := decodeBody("dated membership", membership, &registrations); err != nil {
		return nil, err
	}
	return registrations, nil
}

func requireActiveJourneyMembership(registrations []typeRegistration, taxTypes []string) error {
	for _, taxType := range taxTypes {
		if !hasActiveJourneyType(registrations, taxType) {
			return fmt.Errorf("membership missing active %s: %+v", taxType, registrations)
		}
	}
	return nil
}

func hasActiveJourneyType(registrations []typeRegistration, taxType string) bool {
	for _, reg := range registrations {
		if reg.Type == taxType && reg.State == "active" {
			return true
		}
	}
	return false
}

func (s *suiteSession) journeyR8(ctx context.Context) error {
	viewResp, err := s.do(ctx, http.MethodGet, "/api/v1/taxpayers/"+s.state.orgTIN+"/segmentation",
		testTokenAuditorA, "", "")
	if err != nil {
		return err
	}
	if err := expectStatus("current segmentation", viewResp, http.StatusOK); err != nil {
		return err
	}
	var view segmentationView
	if err := decodeBody("current segmentation", viewResp, &view); err != nil {
		return err
	}
	if err := require(view.Party == s.state.orgParty && view.Current.ProfileRevision == 2 &&
		view.Current.Outcome == "classified" && view.Current.Size == "large" &&
		view.Current.ServiceGroup == "large", "segmentation view = %+v", view); err != nil {
		return err
	}
	if err := require(len(view.History) >= 2, "segmentation history length = %d, want at least 2", len(view.History)); err != nil {
		return err
	}
	foundFirst, foundSecond := false, false
	for _, record := range view.History {
		if record.ProfileRevision == 1 && record.Size != "" {
			foundFirst = true
		}
		if record.ProfileRevision == 2 && record.Size == "large" {
			foundSecond = true
		}
	}
	if err := require(foundFirst && foundSecond, "segmentation history missing revisions: %+v", view.History); err != nil {
		return err
	}
	revision, err := s.do(ctx, http.MethodGet, "/api/v1/taxpayers/"+s.state.orgTIN+"/segmentation/1",
		testTokenAuditorA, "", "")
	if err != nil {
		return err
	}
	if err := expectStatus("segmentation revision 1", revision, http.StatusOK); err != nil {
		return err
	}
	var record segmentationRecord
	if err := decodeBody("segmentation revision 1", revision, &record); err != nil {
		return err
	}
	return require(record.ProfileRevision == 1 && record.Size != "", "segmentation revision 1 = %+v", record)
}

func (s *suiteSession) journeyR9(ctx context.Context) error {
	body, err := encodeBody(map[string]any{
		"revision": 1, "proposed_state": "suspended", "reason": "journey compliance suspension",
	})
	if err != nil {
		return err
	}
	proposed, err := s.do(ctx, http.MethodPost,
		"/api/v1/taxpayers/"+s.state.orgTIN+"/status-requests", testTokenMakerA, body, "")
	if err != nil {
		return err
	}
	if err := expectStatus("propose taxpayer suspension", proposed, http.StatusOK); err != nil {
		return err
	}
	var request statusRequestResponse
	if err := decodeBody("propose taxpayer suspension", proposed, &request); err != nil {
		return err
	}
	if err := require(request.Reference != "" && request.DecisionState == "pending" &&
		request.ProposedState == "suspended" && request.PreviousState == "active",
		"suspension proposal = %+v", request); err != nil {
		return err
	}
	decisionBody, err := actionBody("suspension verified")
	if err != nil {
		return err
	}
	approved, err := s.do(ctx, http.MethodPost,
		"/api/v1/taxpayers/"+s.state.orgTIN+"/status-requests/"+request.Reference+"/approve",
		testTokenCheckerA, decisionBody, "")
	if err != nil {
		return err
	}
	if err := expectStatus("approve taxpayer suspension", approved, http.StatusOK); err != nil {
		return err
	}
	var view statusView
	if err := decodeBody("approve taxpayer suspension", approved, &view); err != nil {
		return err
	}
	if err := require(view.Status == "suspended" && view.TIN == s.state.orgTIN,
		"approved status view = %+v", view); err != nil {
		return err
	}
	current, err := s.do(ctx, http.MethodGet, "/api/v1/taxpayers/"+s.state.orgTIN+"/status",
		testTokenApplicant1, "", "")
	if err != nil {
		return err
	}
	if err := expectStatus("read taxpayer status", current, http.StatusOK); err != nil {
		return err
	}
	var currentView statusView
	if err := decodeBody("read taxpayer status", current, &currentView); err != nil {
		return err
	}
	return require(currentView.Status == "suspended", "current taxpayer status = %+v", currentView)
}

func (s *suiteSession) journeyR10(ctx context.Context) error {
	profile := validIndividualProfile()
	for _, field := range []string{"annual_turnover", "employee_count", "expected_refund", "bank_reference"} {
		delete(profile, field)
	}
	body, err := encodeBody(map[string]any{
		"kind": "individual", "profile": profile, "pass_reason": "occasional_trade",
	})
	if err != nil {
		return err
	}
	submitted, err := s.do(ctx, http.MethodPost, "/api/v1/registrations/light", testTokenApplicant2, body, "")
	if err != nil {
		return err
	}
	if err := expectStatus("submit light entry", submitted, http.StatusOK); err != nil {
		return err
	}
	var pending applicationResponse
	if err := decodeBody("submit light entry", submitted, &pending); err != nil {
		return err
	}
	if err := require(pending.State == "submitted" && pending.Pass == nil,
		"pending light application = %+v", pending); err != nil {
		return err
	}
	approved, err := s.do(ctx, http.MethodPost, "/api/v1/registrations/"+pending.Reference+"/approve",
		testTokenCheckerA, mustApprove(1), "")
	if err != nil {
		return err
	}
	if err := expectStatus("approve light entry", approved, http.StatusOK); err != nil {
		return err
	}
	var issued applicationResponse
	if err := decodeBody("approve light entry", approved, &issued); err != nil {
		return err
	}
	if err := require(issued.State == "completed" && issued.Pass != nil &&
		issued.Pass.Identifier == "TEMP00000001" && issued.Pass.State == "live" &&
		issued.Pass.Starts == "2026-12-15" && issued.Pass.Ends == "2027-01-14" &&
		issued.Pass.Revision == 1, "issued pass = %+v", issued.Pass); err != nil {
		return err
	}
	useBody, err := actionBody("presentation-1")
	if err != nil {
		return err
	}
	used, err := s.do(ctx, http.MethodPost, "/api/v1/registrations/"+issued.Reference+"/pass/use",
		testTokenApplicant2, useBody, "")
	if err != nil {
		return err
	}
	if err := expectStatus("use pass", used, http.StatusOK); err != nil {
		return err
	}
	requestBody, err := actionBody("document lost")
	if err != nil {
		return err
	}
	requested, err := s.do(ctx, http.MethodPost, "/api/v1/registrations/"+issued.Reference+"/pass/revocation",
		testTokenMakerA, requestBody, "")
	if err != nil {
		return err
	}
	if err := expectStatus("request pass revocation", requested, http.StatusOK); err != nil {
		return err
	}
	decisionBody, err := actionBody("loss verified")
	if err != nil {
		return err
	}
	revoked, err := s.do(ctx, http.MethodPost,
		"/api/v1/registrations/"+issued.Reference+"/pass/revocation/approve",
		testTokenCheckerA, decisionBody, "")
	if err != nil {
		return err
	}
	if err := expectStatus("approve pass revocation", revoked, http.StatusOK); err != nil {
		return err
	}
	read, err := s.do(ctx, http.MethodGet, "/api/v1/registrations/"+issued.Reference, testTokenApplicant2, "", "")
	if err != nil {
		return err
	}
	if err := expectStatus("read revoked pass", read, http.StatusOK); err != nil {
		return err
	}
	var after applicationResponse
	if err := decodeBody("read revoked pass", read, &after); err != nil {
		return err
	}
	return require(after.Pass != nil && after.Pass.State == "revoked" && after.Pass.Revision == 2,
		"revoked pass = %+v", after.Pass)
}

func (s *suiteSession) journeyR11(ctx context.Context) error {
	profile := validIndividualProfile()
	profile["given_names"] = "Unknown"
	profile["family_name"] = "Person"
	profile["identity"] = map[string]any{
		"document_kind": "card", "issuing_country": "HOME", "document_number": "999999999",
	}
	body, err := draftBody("individual", "full", profile)
	if err != nil {
		return err
	}
	created, err := s.do(ctx, http.MethodPost, "/api/v1/parties/drafts", testTokenApplicant2, body, "")
	if err != nil {
		return err
	}
	if err := expectStatus("create unverified draft", created, http.StatusCreated); err != nil {
		return err
	}
	var draft draftResponse
	if err := decodeBody("create unverified draft", created, &draft); err != nil {
		return err
	}
	submitBody, err := encodeBody(map[string]any{"revision": 1})
	if err != nil {
		return err
	}
	submitted, err := s.do(ctx, http.MethodPost, "/api/v1/registrations/"+draft.Reference+"/submit",
		testTokenApplicant2, submitBody, "")
	if err != nil {
		return err
	}
	if err := expectStatus("submit unverified identity", submitted, http.StatusOK); err != nil {
		return err
	}
	var held applicationResponse
	if err := decodeBody("submit unverified identity", submitted, &held); err != nil {
		return err
	}
	if err := require(held.State == "held" && held.Taxpayer == nil,
		"unverified submission = %+v, want held with no taxpayer", held); err != nil {
		return err
	}
	approve, err := s.do(ctx, http.MethodPost, "/api/v1/registrations/"+draft.Reference+"/approve",
		testTokenCheckerA, mustApprove(1), "")
	if err != nil {
		return err
	}
	if err := checkConflictProblem("approve held application", approve, "/state", "application_state_refused"); err != nil {
		return err
	}
	withdrawBody, err := actionBody("verification failed")
	if err != nil {
		return err
	}
	withdrawn, err := s.do(ctx, http.MethodPost, "/api/v1/registrations/"+draft.Reference+"/withdraw",
		testTokenApplicant2, withdrawBody, "")
	if err != nil {
		return err
	}
	if err := expectStatus("withdraw held application", withdrawn, http.StatusOK); err != nil {
		return err
	}
	var after applicationResponse
	if err := decodeBody("withdraw held application", withdrawn, &after); err != nil {
		return err
	}
	return require(after.State == "cancelled", "withdrawn application state = %q", after.State)
}

func (s *suiteSession) journeyR12(ctx context.Context) error {
	for _, recipient := range []string{"customs", "single_window"} {
		resp, err := s.do(ctx, http.MethodGet,
			"/api/v1/trader-enquiries/"+recipient+"/"+s.state.orgTIN, testTokenService, "", "")
		if err != nil {
			return err
		}
		if err := expectStatus("trader enquiry "+recipient, resp, http.StatusOK); err != nil {
			return err
		}
		var enquiry map[string]string
		if err := decodeBody("trader enquiry "+recipient, resp, &enquiry); err != nil {
			return err
		}
		if err := require(enquiry["recipient"] == recipient && enquiry["outcome"] == "restricted" &&
			enquiry["reason"] == "suspended_parent", "trader enquiry %s = %+v", recipient, enquiry); err != nil {
			return err
		}
		if _, leaked := enquiry["official_display_name"]; leaked {
			return fmt.Errorf("trader enquiry %s released a personal field: %+v", recipient, enquiry)
		}
	}
	unknown, err := s.do(ctx, http.MethodGet,
		"/api/v1/trader-enquiries/unknown/"+s.state.orgTIN, testTokenService, "", "")
	if err != nil {
		return err
	}
	return checkProblem("unknown enquiry recipient", unknown, http.StatusUnprocessableEntity)
}

func (s *suiteSession) journeyR13(ctx context.Context) error {
	timelineURL := "/api/v1/audit/timeline?target_type=registration-application&target=" +
		url.QueryEscape(s.state.orgReference) + "&limit=50"
	timelineResp, err := s.do(ctx, http.MethodGet, timelineURL, testTokenAuditorA, "", "")
	if err != nil {
		return err
	}
	if err := expectStatus("audit timeline", timelineResp, http.StatusOK); err != nil {
		return err
	}
	var page timelinePage
	if err := decodeBody("audit timeline", timelineResp, &page); err != nil {
		return err
	}
	if err := require(len(page.Entries) > 0, "audit timeline returned no entries"); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, entry := range page.Entries {
		seen[entry.Action] = true
	}
	for _, action := range []string{"draft_created", "application_approved", "registration_completed"} {
		if !seen[action] {
			return fmt.Errorf("audit timeline missing action %q; entries=%+v", action, page.Entries)
		}
	}
	progressURL := "/api/v1/audit/progress?target_type=registration-application&target=" +
		url.QueryEscape(s.state.orgReference)
	progressResp, err := s.do(ctx, http.MethodGet, progressURL, testTokenApplicant1, "", "")
	if err != nil {
		return err
	}
	if err := expectStatus("applicant progress", progressResp, http.StatusOK); err != nil {
		return err
	}
	var progress progressView
	if err := decodeBody("applicant progress", progressResp, &progress); err != nil {
		return err
	}
	if err := require(len(progress.Progress) > 0 && progress.Target == s.state.orgReference,
		"progress view = %+v", progress); err != nil {
		return err
	}
	return require(!strings.Contains(string(progressResp.Body), `"actor"`),
		"applicant progress leaked actor: %s", string(progressResp.Body))
}

func (s *suiteSession) journeyR14(ctx context.Context) error {
	profileResp, err := s.do(ctx, http.MethodGet, "/api/v1/profile", testTokenApplicant1, "", "")
	if err != nil {
		return err
	}
	if err := expectStatus("summary profile", profileResp, http.StatusOK); err != nil {
		return err
	}
	var view profileView
	if err := decodeBody("summary profile", profileResp, &view); err != nil {
		return err
	}
	if err := require(view.Taxpayer.TIN == s.state.orgTIN && view.Party == s.state.orgParty &&
		view.DisplayName == "Example Holdings Ltd" && view.Revision >= 2,
		"summary profile = %+v", view); err != nil {
		return err
	}
	lookup, err := s.do(ctx, http.MethodGet, "/api/v1/taxpayers/"+s.state.orgTIN, testTokenCheckerA, "", "")
	if err != nil {
		return err
	}
	if err := expectStatus("summary lookup", lookup, http.StatusOK); err != nil {
		return err
	}
	segmentation, err := s.do(ctx, http.MethodGet, "/api/v1/taxpayers/"+s.state.orgTIN+"/segmentation",
		testTokenAuditorA, "", "")
	if err != nil {
		return err
	}
	if err := expectStatus("summary segmentation", segmentation, http.StatusOK); err != nil {
		return err
	}
	var segView segmentationView
	if err := decodeBody("summary segmentation", segmentation, &segView); err != nil {
		return err
	}
	if err := require(len(segView.History) >= 2, "summary segmentation history = %+v", segView.History); err != nil {
		return err
	}
	statusResp, err := s.do(ctx, http.MethodGet, "/api/v1/taxpayers/"+s.state.orgTIN+"/status",
		testTokenApplicant1, "", "")
	if err != nil {
		return err
	}
	if err := expectStatus("summary status", statusResp, http.StatusOK); err != nil {
		return err
	}
	var status statusView
	if err := decodeBody("summary status", statusResp, &status); err != nil {
		return err
	}
	return require(status.Status == "suspended" && status.TIN == s.state.orgTIN,
		"summary status = %+v", status)
}

func (s *suiteSession) verifyTurnover(ctx context.Context) error {
	path := "/api/v1/parties/drafts/" + s.state.orgReference + "/evidence"
	body, err := encodeBody(map[string]any{"revision": 1, "reference": "TURNOVERPROOF", "media_type": "application/pdf", "content": []byte("%PDF-1.7\nscan\n%%EOF")})
	if err != nil {
		return err
	}
	uploaded, err := s.do(ctx, http.MethodPost, path, testTokenApplicant1, body, "")
	if err != nil {
		return err
	}
	if err := expectStatus("attach turnover proof", uploaded, http.StatusCreated); err != nil {
		return err
	}
	review, err := encodeBody(map[string]any{"revision": 1, "version": 1, "action": "verify"})
	if err != nil {
		return err
	}
	verified, err := s.do(ctx, http.MethodPost, path+"/TURNOVERPROOF", testTokenCheckerA, review, "")
	if err != nil {
		return err
	}
	return expectStatus("verify turnover proof", verified, http.StatusOK)
}
