package registration

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func proposeTerminalBody(t *testing.T, revision int, proposed, reason, proof, eventDate string) string {
	t.Helper()
	extra := map[string]any{}
	if proof != "" {
		extra["supporting_reference"] = proof
	}
	if eventDate != "" {
		extra["event_date"] = eventDate
	}
	if proof != "" && isTerminalTaxpayerStatus(proposed) {
		proofKind := ProofClosureEvidence
		if proposed == TaxpayerStatusDeceased {
			proofKind = ProofDeathCertificate
		}
		extra["verification"] = map[string]any{
			"source":              VerificationSourceDocumentary,
			"evidence_items":      []string{proofKind},
			"evidence_references": []string{proof},
			"event_date":          eventDate,
		}
	}
	return proposeStatusBody(t, revision, proposed, reason, extra)
}

func r9cAssertBlockedDeregistration(t *testing.T, s *testServer, app Application, tin, requestRef, draftRef string, beforeHistory int64) {
	t.Helper()
	r9cAssertString(t, s, `SELECT status FROM taxpayer WHERE tin = $1`, tin, TaxpayerStatusActive,
		"status after blocked deregistration")
	r9cAssertString(t, s, `SELECT decision_state FROM taxpayer_status_request WHERE reference = $1`, requestRef,
		TypeStatusRequestPending, "request state after blocked deregistration")
	r9cAssertString(t, s, `SELECT state FROM party_application WHERE reference = $1`, draftRef,
		StateDraft, "outstanding application state")
	r9cAssertCount(t, s,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2 AND reason LIKE '%' || $3 || '%'`,
		1, "closure blocked history rows referencing "+draftRef, app.TaxpayerRef, ActionTaxpayerClosureBlocked, draftRef)
	r9cAssertCount(t, s,
		`SELECT count(*) FROM taxpayer_status_decision WHERE target = $1 AND action = $2`,
		1, "closure blocked decision rows", app.TaxpayerRef, DecisionClosureBlocked)
	r9cAssertCount(t, s, `SELECT count(*) FROM history_record WHERE target = $1`,
		beforeHistory+1, "history after blocked closure", app.TaxpayerRef)
	statusView := decodeTaxpayerStatusView(t, s.request(t, tokenOwner, http.MethodGet, taxpayerStatusPath(tin), "", ""))
	if len(statusView.OutstandingRequests) != 1 || statusView.OutstandingRequests[0].Reference != draftRef {
		t.Fatalf("outstanding requests view = %+v", statusView.OutstandingRequests)
	}
}

func r9cAssertDeregisteredView(t *testing.T, view TaxpayerStatusView, requestRef, today string) {
	t.Helper()
	if view.Status != TaxpayerStatusDeregistered || !view.Archived || view.ArchivedAt == "" ||
		view.TerminalEventDate != today || view.ClosureEvidence != "CESS-301" ||
		view.ClosureRequest != requestRef {
		t.Fatalf("deregistered view = %+v", view)
	}
	if view.Request == nil || view.Request.DecisionState != TypeStatusRequestApproved ||
		view.Request.SupportingReference != "CESS-301" || view.Request.EventDate != today ||
		view.Request.EffectiveDate != today || view.Request.DecidedBy != "principal-checker-a" {
		t.Fatalf("preserved terminal proof = %+v", view.Request)
	}
}

func r9cAssertDeregisteredRows(t *testing.T, s *testServer, app Application, tin string, typeRefs []string, today string) {
	t.Helper()
	// Active and suspended types both close with today's exclusive end; all prior
	// rows and proof remain in place.
	r9cAssertTypesClosed(t, s, typeRefs, today, "closed type row")
	for _, ref := range typeRefs {
		r9cAssertCount(t, s,
			`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2 AND next_state = 'closed'`,
			1, "closed type history rows", ref, ActionTypeRegistrationClosed)
	}
	r9cAssertString(t, s, `SELECT status FROM taxpayer WHERE tin = $1`, tin, TaxpayerStatusDeregistered,
		"terminal taxpayer status")
	r9cAssertCount(t, s,
		`SELECT count(*) FROM taxpayer_status_decision WHERE target = $1 AND action = $2`,
		1, "deregistered decision rows", app.TaxpayerRef, DecisionDeregistered)
	r9cAssertCount(t, s,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		1, "deregistered history rows", app.TaxpayerRef, ActionTaxpayerDeregistered)
	r9cAssertString(t, s, `SELECT state FROM identity_record WHERE party = $1`, app.Party,
		"archived", "archived identity record state")
	r9cAssertCount(t, s, `SELECT count(*) FROM party_profile_version WHERE party = $1`,
		1, "preserved profile versions", app.Party)
}

func TestR9cDeregistrationBlocksOnOutstandingLocalRequestThenArchivesAndReservesTIN(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()
	app := approveBusiness(t, s, "000000301", "Dana", "Dune", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	active := activateTypes(t, s, tin, today, "vat", "income_tax")
	suspendParent := proposeAndApproveStatus(t, s, tin, active["income_tax"].Reference,
		TypeStatusProposalSuspended, "temporary suspension", nil)
	if suspendParent.State != TypeRegistrationStateSuspended {
		t.Fatalf("suspended income type = %+v", suspendParent)
	}

	// Create an outstanding draft application before proposing deregistration;
	// an unsent draft holds no reservation, so the whole-taxpayer closure
	// proposal can proceed while the local request stays unresolved.
	pendingDraft := createAmendment(t, s, withAddress(individualWith("000000301", "Dana", "Dune"), "2 Pending Road"))
	seedZeroBalances(t, s, activeReferences(active)...)

	propose := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeTerminalBody(t, 1, TaxpayerStatusDeregistered, "cessation confirmed", "CESS-301", today), "")
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	if statusReq.ProposedState != TaxpayerStatusDeregistered ||
		statusReq.SupportingReference != "CESS-301" || statusReq.EventDate != today {
		t.Fatalf("deregistration proposal = %+v", statusReq)
	}

	beforeHistory := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1`, app.TaxpayerRef)
	blocked := s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve"),
		actionBody(t, 1, "closure review"), "")
	assertStatus(t, blocked, http.StatusConflict)
	r9cAssertBlockedDeregistration(t, s, app, tin, statusReq.Reference, pendingDraft.Reference, beforeHistory)

	// Resolve the outstanding request; the same pending status request can then
	// complete without recreating it.
	withdraw := s.request(t, tokenOwner, http.MethodPost, withdrawPath(pendingDraft.Reference),
		actionBody(t, 1, "resolved before closure"), "")
	assertStatus(t, withdraw, http.StatusOK)

	approved := s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve"),
		actionBody(t, 1, "cessation verified"), "")
	assertStatus(t, approved, http.StatusOK)
	r9cAssertDeregisteredView(t, decodeTaxpayerStatusView(t, approved), statusReq.Reference, today)
	r9cAssertDeregisteredRows(t, s, app, tin,
		[]string{active["vat"].Reference, active["income_tax"].Reference}, today)

	// A terminal taxpayer cannot reactivate, request types or start amendments.
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeTerminalBody(t, 1, TaxpayerStatusActive, "reactivate", "CURE-301", today), ""), http.StatusConflict)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(tin),
		requestTaxTypesBody(t, []any{map[string]any{"type": "customs_excise", "requested_start": today}}), ""), http.StatusConflict)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		createBody(t, "individual", PurposeProfileAmendment,
			withAddress(individualWith("000000301", "Dana", "Dune"), "2 Archive Road")), ""), http.StatusConflict)

	// The TIN stays on the terminal row and archived identity keys still block
	// re-registration, so the identifier cannot be reused.
	r9cAssertCount(t, s, `SELECT count(*) FROM taxpayer WHERE tin = $1 AND status = $2`,
		1, "reserved TIN rows", tin, TaxpayerStatusDeregistered)
	draft := createDraft(t, s, tokenOther, "individual", "full", individualWith("000000301", "Dana", "Dune"))
	submitted := submitDraft(t, s, tokenOther, draft.Reference, 1, "")
	assertStatus(t, submitted, http.StatusOK)
	held := decodeApp(t, submitted)
	if held.State != StateHeld || !hasHold(held, HoldPossibleMatch) || len(held.Candidates) != 0 || held.Taxpayer != nil {
		t.Fatalf("expected private hold on archived identity, got %+v", held)
	}
	for _, protected := range []string{app.Reference, app.Party, app.TaxpayerRef, tin} {
		if strings.Contains(submitted.Body.String(), protected) {
			t.Fatal("archived taxpayer disclosed to applicant")
		}
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), approveBody(t, 1), ""), http.StatusConflict)
	other := approveBusiness(t, s, "000000302", "Eli", "Edge", "100000.00", []any{})
	if other.Taxpayer.TIN == tin {
		t.Fatalf("new taxpayer reused terminal TIN %q", tin)
	}

	// Persistence trigger makes the terminal row immutable.
	if _, err := s.store.Exec(ctx, `UPDATE taxpayer SET status = 'active' WHERE tin = $1`, tin); err == nil {
		t.Fatal("terminal taxpayer update unexpectedly succeeded")
	}
	if _, err := s.store.Exec(ctx, `DELETE FROM taxpayer WHERE tin = $1`, tin); err == nil {
		t.Fatal("terminal taxpayer delete unexpectedly succeeded")
	}
}

func r9cAssertString(t *testing.T, s *testServer, query string, arg any, want, label string) {
	t.Helper()
	if got := scalarString(t, s.store, query, arg); got != want {
		t.Fatalf("%s = %q, want %q", label, got, want)
	}
}

func r9cAssertCount(t *testing.T, s *testServer, query string, want int64, label string, args ...any) {
	t.Helper()
	if got := scalarInt(t, s.store, query, args...); got != want {
		t.Fatalf("%s = %d, want %d", label, got, want)
	}
}

func r9cAssertDeceasedView(t *testing.T, view TaxpayerStatusView, today string) {
	t.Helper()
	if view.Status != TaxpayerStatusDeceased || !view.Archived || view.ClosureEvidence != "DEATH-311" ||
		view.TerminalEventDate != today {
		t.Fatalf("deceased view = %+v", view)
	}
	if view.Request == nil || view.Request.SupportingReference != "DEATH-311" ||
		view.Request.EventDate != today || view.Request.DecisionState != TypeStatusRequestApproved {
		t.Fatalf("preserved death proof = %+v", view.Request)
	}
}

func r9cAssertTypesClosed(t *testing.T, s *testServer, refs []string, today, label string) {
	t.Helper()
	for _, ref := range refs {
		r9cAssertString(t, s,
			`SELECT state || ':' || COALESCE(to_char(effective_end, 'YYYY-MM-DD'), '') FROM type_registration WHERE reference = $1`,
			ref, TypeRegistrationStateClosed+":"+today, label)
	}
}

func r9cAssertDeathCancellations(t *testing.T, s *testServer, app Application, vatRef, pendingTypeRef, pendingStatusRef string, amendmentRefs []string) {
	t.Helper()
	r9cAssertString(t, s, `SELECT state FROM type_registration WHERE reference = $1`, pendingTypeRef,
		TypeRegistrationStateCancelled, "pending type after death")
	r9cAssertString(t, s, `SELECT decision_state FROM type_registration_status_request WHERE reference = $1`, pendingStatusRef,
		TypeStatusRequestCancelled, "pending type status request after death")
	for _, ref := range amendmentRefs {
		r9cAssertString(t, s, `SELECT state FROM party_application WHERE reference = $1`, ref,
			StateCancelled, "pending application "+ref+" after death")
	}
	r9cAssertCount(t, s,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2 AND reason LIKE '%death%'`,
		1, "cancelled pending type history rows", pendingTypeRef, ActionTypeRegistrationWithdrawn)
	r9cAssertCount(t, s,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		1, "cancelled type status history rows", vatRef, ActionTypeStatusCancelled)
	r9cAssertCount(t, s,
		`SELECT count(*) FROM taxpayer_status_decision WHERE target = $1 AND action = $2`,
		1, "deceased decision rows", app.TaxpayerRef, DecisionDeceased)
	r9cAssertCount(t, s,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		1, "deceased history rows", app.TaxpayerRef, ActionTaxpayerDeceased)
	r9cAssertString(t, s, `SELECT state FROM identity_record WHERE party = $1`, app.Party,
		"archived", "identity state after death")
}

func r9cCheckDeathEvidenceGuards(t *testing.T, s *testServer, today string) {
	t.Helper()
	early := approveBusiness(t, s, "000000312", "Gail", "Grove", "100000.00", []any{})
	earlyTin := early.Taxpayer.TIN
	beforeBirth := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(earlyTin),
		proposeTerminalBody(t, 1, TaxpayerStatusDeceased, "invalid death date", "DEATH-312", "1989-12-31"), "")
	assertStatus(t, beforeBirth, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, beforeBirth).Errors, "/event_date"); !ok || issue.Reason != "before_birth" {
		t.Fatalf("before-birth issues = %+v", decodeProblem(t, beforeBirth).Errors)
	}
	missingProof := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(earlyTin),
		proposeTerminalBody(t, 1, TaxpayerStatusDeceased, "no proof", "", today), "")
	assertStatus(t, missingProof, http.StatusUnprocessableEntity)

	orgDraft := createDraft(t, s, tokenOwner, "organisation", "full", validOrganisation())
	assertStatus(t, submitDraft(t, s, tokenOwner, orgDraft.Reference, 1, ""), http.StatusOK)
	orgApprove := s.request(t, tokenCheckerA, http.MethodPost, approvePath(orgDraft.Reference), approveBody(t, 1), "")
	assertStatus(t, orgApprove, http.StatusOK)
	orgApp := decodeApp(t, orgApprove)
	orgDeceased := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(orgApp.Taxpayer.TIN),
		proposeTerminalBody(t, 1, TaxpayerStatusDeceased, "organisation cannot die", "DEATH-ORG", today), "")
	assertStatus(t, orgDeceased, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, orgDeceased).Errors, "/proposed_state"); !ok || issue.Reason != "not_allowed" {
		t.Fatalf("organisation death issues = %+v", decodeProblem(t, orgDeceased).Errors)
	}
}

func TestR9cConfirmedDeathCancelsPendingWorkClosesTypesAndArchivesIndividual(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000311", "Faye", "Fern", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	active := activateTypes(t, s, tin, today, "vat", "income_tax")
	suspended := proposeAndApproveStatus(t, s, tin, active["income_tax"].Reference,
		TypeStatusProposalSuspended, "temporary suspension", nil)
	if suspended.State != TypeRegistrationStateSuspended {
		t.Fatalf("suspended type = %+v", suspended)
	}

	futureStart := fixedInstant.AddDate(0, 0, 10).Format("2006-01-02")
	pendingBatch := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "paye", "requested_start": futureStart})
	pendingType := pendingBatch.Registrations[0]
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(tin, pendingType.Reference, "approve"), approveBody(t, 1), ""), http.StatusOK)
	pendingStatus := s.request(t, tokenMakerA, http.MethodPost,
		typeStatusRequestsPath(tin, active["vat"].Reference),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "planned closure",
			map[string]any{"event_date": today}), "")
	assertStatus(t, pendingStatus, http.StatusOK)
	pendingStatusReq := decodeTypeStatusRequest(t, pendingStatus)

	e2mForceReview(s)
	draftAmendment := createAmendment(t, s, withAddress(individualWith("000000311", "Faye", "Fern"), "2 Estate Road"))
	submittedAmendment := createAmendment(t, s, withAddress(individualWith("000000311", "Faye", "Fern"), "3 Estate Road"))

	propose := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeTerminalBody(t, 1, TaxpayerStatusDeceased, "death confirmed", "DEATH-311", today), "")
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	approved := s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve"),
		actionBody(t, 1, "death certificate verified"), "")
	assertStatus(t, approved, http.StatusOK)
	r9cAssertDeceasedView(t, decodeTaxpayerStatusView(t, approved), today)

	r9cAssertTypesClosed(t, s, []string{active["vat"].Reference, active["income_tax"].Reference}, today, "type row after death")
	r9cAssertDeathCancellations(t, s, app, active["vat"].Reference, pendingType.Reference,
		pendingStatusReq.Reference, []string{draftAmendment.Reference, submittedAmendment.Reference})

	// Neither terminal state can reactivate.
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeTerminalBody(t, 1, TaxpayerStatusActive, "reactivate", "CURE-311", today), ""), http.StatusConflict)

	// Death evidence and kind guards.
	r9cCheckDeathEvidenceGuards(t, s, today)
}

func TestR9cDormantAndSuspendedTaxpayersCanReachTerminalStates(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	base := fixedInstant
	day := func(offset int) time.Time { return base.AddDate(0, 0, offset) }

	dormant := approveBusiness(t, s, "000000321", "Hana", "Hill", "100000.00", []any{})
	suspended := approveBusiness(t, s, "000000322", "Ivan", "Isle", "100000.00", []any{})
	clk.Set(day(365))
	if result := r9bRunDailyHTTP(t, s); result.DormantCount != 2 {
		t.Fatalf("dormancy result = %+v, want 2", result)
	}
	clk.Set(day(366))
	today := day(366).Format("2006-01-02")
	// Dormancy advances the taxpayer revision to two; suspend one from Dormant.
	suspend := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(suspended.Taxpayer.TIN),
		proposeStatusBody(t, 2, TaxpayerStatusSuspended, "compliance grounds", nil), "")
	assertStatus(t, suspend, http.StatusOK)
	suspendReq := decodeTaxpayerStatusRequest(t, suspend)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(suspended.Taxpayer.TIN, suspendReq.Reference, "approve"),
		actionBody(t, 2, "suspension verified"), ""), http.StatusOK)

	for _, item := range []struct {
		tin      string
		proposed string
		proof    string
	}{
		{dormant.Taxpayer.TIN, TaxpayerStatusDeregistered, "CESS-321"},
		{suspended.Taxpayer.TIN, TaxpayerStatusDeceased, "DEATH-322"},
	} {
		propose := s.request(t, tokenMakerCheckerA, http.MethodPost, taxpayerStatusRequestsPath(item.tin),
			proposeTerminalBody(t, 2, item.proposed, "terminal transition", item.proof, today), "")
		assertStatus(t, propose, http.StatusOK)
		statusReq := decodeTaxpayerStatusRequest(t, propose)
		approve := s.request(t, tokenCheckerA, http.MethodPost,
			taxpayerStatusDecisionPath(item.tin, statusReq.Reference, "approve"),
			actionBody(t, 2, "verified terminal event"), "")
		assertStatus(t, approve, http.StatusOK)
		if view := decodeTaxpayerStatusView(t, approve); view.Status != item.proposed || !view.Archived {
			t.Fatalf("terminal view for %s = %+v", item.tin, view)
		}
	}

	// The daily job ignores terminal taxpayers.
	clk.Set(day(1000))
	later := r9bRunDailyHTTP(t, s)
	if later.DormantCount != 0 {
		t.Fatalf("dormancy after terminal closure = %+v, want none", later)
	}
}

func TestR9cOutstandingRequestsRecordAllLocalKinds(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000331", "Jade", "Juniper", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	active := activateTypes(t, s, tin, today, "vat")
	futureStart := fixedInstant.AddDate(0, 0, 10).Format("2006-01-02")
	pendingType := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "paye", "requested_start": futureStart}).Registrations[0]
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(tin, pendingType.Reference, "approve"), approveBody(t, 1), ""), http.StatusOK)
	pendingStatus := s.request(t, tokenMakerA, http.MethodPost,
		typeStatusRequestsPath(tin, active["vat"].Reference),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "planned",
			map[string]any{"event_date": today}), "")
	assertStatus(t, pendingStatus, http.StatusOK)
	pendingStatusReq := decodeTypeStatusRequest(t, pendingStatus)
	draftAmendment := createAmendment(t, s, withAddress(individualWith("000000331", "Jade", "Juniper"), "2 Pending Road"))

	view := decodeTaxpayerStatusView(t, s.request(t, tokenOwner, http.MethodGet, taxpayerStatusPath(tin), "", ""))
	if len(view.OutstandingRequests) != 3 {
		t.Fatalf("outstanding requests = %+v, want three kinds", view.OutstandingRequests)
	}
	seen := map[string]bool{}
	for _, request := range view.OutstandingRequests {
		seen[request.Kind] = true
	}
	if !seen["application"] || !seen["type_registration"] || !seen["type_status_request"] {
		t.Fatalf("outstanding request kinds = %+v", view.OutstandingRequests)
	}

	propose := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeTerminalBody(t, 1, TaxpayerStatusDeregistered, "cessation", "CESS-331", today), "")
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	blocked := s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve"),
		actionBody(t, 1, "closure review"), "")
	assertStatus(t, blocked, http.StatusConflict)
	for _, ref := range []string{draftAmendment.Reference, pendingType.Reference, pendingStatusReq.Reference} {
		if got := scalarInt(t, s.store,
			`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2 AND reason LIKE '%' || $3 || '%'`,
			app.TaxpayerRef, ActionTaxpayerClosureBlocked, ref); got != 1 {
			t.Fatalf("blocked history for %s = %d, want 1", ref, got)
		}
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, draftAmendment.Reference); got != StateDraft {
		t.Fatalf("draft amendment after blocked closure = %q, want draft", got)
	}
}

func r9cCheckTerminalClassification(t *testing.T, today string) {
	t.Helper()
	if !isTerminalTaxpayerStatus(TaxpayerStatusDeregistered) ||
		!isTerminalTaxpayerStatus(TaxpayerStatusDeceased) ||
		isTerminalTaxpayerStatus(TaxpayerStatusActive) {
		t.Fatal("isTerminalTaxpayerStatus classification failed")
	}
	closeReason, cancelReason, archiveReason := terminalClosureReasons(TaxpayerStatusRequest{}, TaxpayerStatusDeregistered)
	if closeReason != "terminal closure" || !strings.Contains(cancelReason, "deregistration") ||
		!strings.Contains(archiveReason, "deregistered") {
		t.Fatalf("deregistration fallback reasons = %q/%q/%q", closeReason, cancelReason, archiveReason)
	}
	_, cancelReason, archiveReason = terminalClosureReasons(TaxpayerStatusRequest{Reason: "  confirmed  "}, TaxpayerStatusDeceased)
	if !strings.Contains(cancelReason, "confirmed death") || !strings.Contains(archiveReason, "confirmed death") {
		t.Fatalf("death reasons = %q/%q", cancelReason, archiveReason)
	}
	if got := outstandingRequestSummary([]OutstandingRequest{{Kind: "type_registration", Reference: "ref-1", State: "pending"}}); got != "type_registration:ref-1:pending" {
		t.Fatalf("outstanding summary = %q", got)
	}

	for name, tc := range map[string]struct {
		request TaxpayerStatusRequest
		today   string
		want    string
	}{
		"missing proof and date": {TaxpayerStatusRequest{}, today, reasonMissing},
		"invalid date":           {TaxpayerStatusRequest{SupportingReference: "P", EventDate: "not-a-day"}, today, reasonInvalidFormat},
		"future date":            {TaxpayerStatusRequest{SupportingReference: "P", EventDate: "2026-12-16"}, today, "future_date"},
	} {
		issues := terminalEvidenceIssues(tc.request, tc.today)
		if len(issues) == 0 || issues[0].Reason != tc.want {
			t.Fatalf("%s evidence issues = %+v, want %q", name, issues, tc.want)
		}
	}
	if issues := terminalEvidenceIssues(TaxpayerStatusRequest{SupportingReference: "P", EventDate: today}, today); len(issues) != 0 {
		t.Fatalf("valid evidence issues = %+v", issues)
	}
}

func r9cCheckTerminalGuards(t *testing.T, s *testServer, app Application, today string) {
	t.Helper()
	if err := validateTerminalProposalForParty(t.Context(), s.store,
		partyRecord{Reference: app.Party, Kind: "individual", Revision: 1}, TaxpayerStatusDeregistered, ""); err != nil {
		t.Fatalf("deregistration proposal guard = %v", err)
	}
	if err := validateTerminalProposalForParty(t.Context(), s.store,
		partyRecord{Reference: app.Party, Kind: "individual", Revision: 1}, TaxpayerStatusDeceased, ""); err != nil {
		t.Fatalf("death proposal guard without date = %v", err)
	}
	if err := s.svc.verifyParentTerminalRequest(t.Context(), s.store,
		partyRecord{Reference: app.Party, Kind: "individual", Revision: 1},
		TaxpayerStatusRequest{ProposedState: TaxpayerStatusDeregistered, SupportingReference: "P", EventDate: today}, today); err != nil {
		t.Fatalf("valid terminal decision request = %v", err)
	}
	if err := s.svc.verifyParentTerminalRequest(t.Context(), s.store,
		partyRecord{Reference: app.Party, Kind: "individual", Revision: 1},
		TaxpayerStatusRequest{ProposedState: TaxpayerStatusDeregistered, SupportingReference: "P", EventDate: "2025-01-01"}, "2025-01-01"); err == nil {
		t.Fatal("pack validity guard unexpectedly passed")
	}
	if err := s.svc.verifyParentTerminalRequest(t.Context(), s.store,
		partyRecord{Reference: app.Party, Kind: "individual", Revision: 1},
		TaxpayerStatusRequest{ProposedState: TaxpayerStatusDeceased, SupportingReference: "P", EventDate: "1989-12-31"}, today); err == nil {
		t.Fatal("decision before-birth guard unexpectedly passed")
	}
	if err := s.svc.verifyParentTerminalRequest(t.Context(), s.store,
		partyRecord{Reference: app.Party, Kind: "organisation", Revision: 1},
		TaxpayerStatusRequest{ProposedState: TaxpayerStatusDeceased, SupportingReference: "P", EventDate: today}, today); err == nil {
		t.Fatal("organisation death decision guard unexpectedly passed")
	}
	if err := s.svc.verifyParentTerminalRequest(t.Context(), s.store,
		partyRecord{Reference: "party-missing", Kind: "individual", Revision: 1},
		TaxpayerStatusRequest{ProposedState: TaxpayerStatusDeceased, SupportingReference: "P", EventDate: today}, today); err != nil {
		t.Fatalf("missing-profile death verification = %v", err)
	}
	var issues issueList
	if err := addDeceasedPartyIssues(t.Context(), s.store,
		partyRecord{Reference: app.Party, Kind: "individual", Revision: 1}, "", &issues); err != nil || len(issues) != 0 {
		t.Fatalf("empty death date issues = %+v/%v", issues, err)
	}
}

func r9cCheckTerminalArchiveEdges(t *testing.T, s *testServer, app Application, today string) {
	t.Helper()
	if archivedAt, eventDate, reason, evidence, requestRef, archived, err := loadTaxpayerArchive(t.Context(), s.store, "taxpayer-missing"); err != nil || archived || archivedAt != "" || eventDate != "" || reason != "" || evidence != "" || requestRef != "" {
		t.Fatalf("missing archive = %q/%q/%q/%q/%q/%v/%v", archivedAt, eventDate, reason, evidence, requestRef, archived, err)
	}
	if updated, err := archiveTaxpayerTerminalRow(t.Context(), s.store, taxpayerTerminalArchiveInput{
		reference: "taxpayer-missing", fromStatus: TaxpayerStatusActive, toStatus: TaxpayerStatusDeregistered,
		eventDate: "not-a-day", reason: "reason", evidence: "proof", requestRef: "req", now: fixedInstant,
	}); err == nil || updated {
		t.Fatalf("invalid archive date = %v/%v, want error", updated, err)
	}
	if updated, err := archiveTaxpayerTerminalRow(t.Context(), s.store, taxpayerTerminalArchiveInput{
		reference: "taxpayer-missing", fromStatus: TaxpayerStatusActive, toStatus: TaxpayerStatusDeregistered,
		reason: "reason", evidence: "proof", requestRef: "req", now: fixedInstant,
	}); err != nil || updated {
		t.Fatalf("missing archive row = %v/%v", updated, err)
	}
	if err := requireActiveTaxpayerForAmendment(t.Context(), s.store, "party-missing"); err != nil {
		t.Fatalf("missing taxpayer amendment guard = %v", err)
	}
	if err := requireActiveTaxpayerForAmendment(t.Context(), s.store, app.Party); err != nil {
		t.Fatalf("active taxpayer amendment guard = %v", err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := requireActiveTaxpayerForAmendment(canceled, s.store, app.Party); err == nil {
		t.Fatal("canceled amendment guard unexpectedly succeeded")
	}
	if _, _, _, _, _, _, err := loadTaxpayerArchive(canceled, s.store, app.TaxpayerRef); err == nil {
		t.Fatal("canceled archive load unexpectedly succeeded")
	}
	if _, err := archiveTaxpayerTerminalRow(canceled, s.store, taxpayerTerminalArchiveInput{
		reference: app.TaxpayerRef, fromStatus: TaxpayerStatusActive, toStatus: TaxpayerStatusDeregistered,
		eventDate: today, reason: "reason", evidence: "proof", requestRef: "req", now: fixedInstant,
	}); err == nil {
		t.Fatal("canceled archive update unexpectedly succeeded")
	}
	if _, err := loadOutstandingLocalRequests(canceled, s.store, app.TaxpayerRef, app.Party); err == nil {
		t.Fatal("canceled outstanding request query unexpectedly succeeded")
	}
}

func TestR9cTerminalValidationAndHelperEdges(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000341", "Kai", "Knoll", "100000.00", []any{})
	today := fixedInstant.Format("2006-01-02")

	r9cCheckTerminalClassification(t, today)
	r9cCheckTerminalGuards(t, s, app, today)
	r9cCheckTerminalArchiveEdges(t, s, app, today)
}

func r9cCheckTerminalMissingEdges(ctx context.Context, t *testing.T, s *testServer, tx pgx.Tx) error {
	t.Helper()
	if err := s.svc.closeTypesForTerminal(ctx, tx, terminalTypesInput{taxpayerRef: "taxpayer-missing", actor: "actor", office: "A", closeReason: "close", cancelReason: "cancel", now: fixedInstant, today: fixedInstant.Format("2006-01-02"), requestID: "req", cancelPending: true}); err != nil {
		return err
	}
	if err := s.svc.cancelPendingApplicationsForTerminal(ctx, tx, terminalApplicationsInput{partyRef: "party-missing", actor: "actor", office: "A", reason: "cancel", now: fixedInstant, requestID: "req"}); err != nil {
		return err
	}
	if err := s.svc.cancelPendingTypeForTerminal(ctx, tx, terminalTypeInput{reg: TypeRegistration{Reference: "typereg-missing", State: TypeRegistrationStateActive}, actor: "actor", office: "A", reason: "cancel", now: fixedInstant, requestID: "req"}); err == nil {
		t.Fatal("invalid pending transition unexpectedly succeeded")
	}
	if err := s.svc.cancelPendingTypeForTerminal(ctx, tx, terminalTypeInput{reg: TypeRegistration{Reference: "typereg-missing", Revision: 1, State: TypeRegistrationStatePending}, actor: "actor", office: "A", reason: "cancel", now: fixedInstant, requestID: "req"}); err == nil {
		t.Fatal("missing pending type unexpectedly cancelled")
	}
	if err := s.svc.closeActiveTypeForTerminal(ctx, tx, terminalTypeInput{reg: TypeRegistration{Reference: "typereg-missing", State: TypeRegistrationStateActive, Revision: 1}, actor: "actor", office: "A", reason: "close", now: fixedInstant, today: fixedInstant.Format("2006-01-02"), requestID: "req"}); err == nil {
		t.Fatal("active type without start unexpectedly closed")
	}
	if err := s.svc.closeActiveTypeForTerminal(ctx, tx, terminalTypeInput{reg: TypeRegistration{Reference: "typereg-missing", State: TypeRegistrationStatePending, Revision: 1, EffectiveStart: fixedInstant.Format("2006-01-02")}, actor: "actor", office: "A", reason: "close", now: fixedInstant, today: fixedInstant.Format("2006-01-02"), requestID: "req"}); err == nil {
		t.Fatal("pending type unexpectedly closed")
	}
	if err := s.svc.closeActiveTypeForTerminal(ctx, tx, terminalTypeInput{reg: TypeRegistration{Reference: "typereg-missing", State: TypeRegistrationStateActive, Revision: 1, EffectiveStart: fixedInstant.Format("2006-01-02")}, actor: "actor", office: "A", reason: "close", now: fixedInstant, today: fixedInstant.Format("2006-01-02"), requestID: "req"}); err == nil {
		t.Fatal("missing active type unexpectedly closed")
	}
	if err := s.svc.cancelTerminalApplication(ctx, tx, terminalApplicationInput{app: Application{Reference: "app-missing", Revision: 1, State: StateDraft, Office: "A"}, actor: "actor", office: "A", reason: "cancel", now: fixedInstant, requestID: "req"}); err == nil {
		t.Fatal("missing application unexpectedly cancelled")
	}
	if err := s.svc.archivePartyIdentityForTerminal(ctx, tx, "party-missing", "actor", "A", "reason", "req"); err != nil {
		return err
	}
	return nil
}

func r9cCheckTerminalCanceledEdges(ctx context.Context, t *testing.T, s *testServer, tx pgx.Tx) {
	t.Helper()
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.svc.archivePartyIdentityForTerminal(canceledCtx, tx, "party-missing", "actor", "A", "reason", "req"); err == nil {
		t.Fatal("canceled archive query unexpectedly succeeded")
	}
	if _, err := s.svc.loadTypeRegistrationsForTerminal(canceledCtx, tx, "taxpayer"); err == nil {
		t.Fatal("canceled terminal type load unexpectedly succeeded")
	}
	if err := s.svc.cancelPendingTypeStatusRequestsForType(canceledCtx, tx,
		terminalTypeInput{reg: TypeRegistration{Reference: "typereg"}, actor: "actor", office: "A", reason: "reason", now: fixedInstant, requestID: "req"}); err == nil {
		t.Fatal("canceled pending type status query unexpectedly succeeded")
	}
	if err := s.svc.cancelPendingApplicationsForTerminal(canceledCtx, tx, terminalApplicationsInput{partyRef: "party",
		actor: "actor", office: "A", reason: "reason", now: fixedInstant, requestID: "req"}); err == nil {
		t.Fatal("canceled pending application query unexpectedly succeeded")
	}
	if err := (&Service{}).cancelTerminalApplication(canceledCtx, tx,
		terminalApplicationInput{app: Application{Reference: "app", Revision: 1, State: StateDraft, Office: "A"},
			actor: "actor", office: "A", reason: "reason", now: fixedInstant, requestID: "req"}); err == nil {
		t.Fatal("canceled application update unexpectedly succeeded")
	}
}

func r9cAssertTerminalFailureRollback(t *testing.T, s *testServer, app Application, tin, vatRef, requestRef string) {
	t.Helper()
	r9cAssertString(t, s, `SELECT status FROM taxpayer WHERE tin = $1`, tin, TaxpayerStatusActive,
		"status after failed terminal history")
	r9cAssertString(t, s, `SELECT state FROM type_registration WHERE reference = $1`, vatRef, TypeRegistrationStateActive,
		"type after failed terminal history")
	r9cAssertString(t, s, `SELECT decision_state FROM taxpayer_status_request WHERE reference = $1`, requestRef, TypeStatusRequestPending,
		"request after failed terminal history")
	r9cAssertString(t, s, `SELECT state FROM identity_record WHERE party = $1`, app.Party, "active",
		"identity after failed terminal history")
}

func TestR9cTerminalServiceAndRollbackEdges(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()

	if err := (&Service{}).archivePartyIdentityForTerminal(ctx, nil, "party", "actor", "A", "reason", "req"); err != nil {
		t.Fatalf("nil duplicate archive = %v", err)
	}
	if err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := r9cCheckTerminalMissingEdges(ctx, t, s, tx); err != nil {
			return err
		}
		r9cCheckTerminalCanceledEdges(ctx, t, s, tx)
		return nil
	}); err != nil {
		t.Fatalf("terminal service edge transaction: %v", err)
	}

	app := approveBusiness(t, s, "000000351", "Lena", "Lark", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	active := activateTypes(t, s, tin, today, "vat")
	seedZeroBalances(t, s, activeReferences(active)...)
	propose := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeTerminalBody(t, 1, TaxpayerStatusDeregistered, "cessation", "CESS-351", today), "")
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	installTriggerFailure(t, s.store, "fail_terminal_history", ActionTaxpayerDeregistered)
	failed := s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve"),
		actionBody(t, 1, "closure review"), "")
	assertStatus(t, failed, http.StatusInternalServerError)
	r9cAssertTerminalFailureRollback(t, s, app, tin, active["vat"].Reference, statusReq.Reference)
}

func r9cAssertRollbackState(t *testing.T, s *testServer, failureAction string, app Application, vatRef, amendmentRef, statusRef string) {
	t.Helper()
	r9cAssertString(t, s, `SELECT status FROM taxpayer WHERE tin = $1`, app.Taxpayer.TIN, TaxpayerStatusActive,
		"status after failed "+failureAction+" effect")
	r9cAssertString(t, s, `SELECT state FROM type_registration WHERE reference = $1`, vatRef, TypeRegistrationStateActive,
		"type after failed "+failureAction+" effect")
	r9cAssertString(t, s, `SELECT state FROM party_application WHERE reference = $1`, amendmentRef, StateDraft,
		"amendment after failed "+failureAction+" effect")
	r9cAssertString(t, s, `SELECT state FROM identity_record WHERE party = $1`, app.Party, "active",
		"identity after failed "+failureAction+" effect")
	r9cAssertString(t, s, `SELECT decision_state FROM taxpayer_status_request WHERE reference = $1`, statusRef, TypeStatusRequestPending,
		"request after failed "+failureAction+" effect")
}

func TestR9cRollbackClosure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		action string
	}{
		{"closed", ActionTypeRegistrationClosed},
		{"withdrawn", ActionWithdrawn},
	} {
		failureAction := tc.action
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			app := approveBusiness(t, s, "000000361", "Mia", "Moss", "500000.00", []any{})
			tin := app.Taxpayer.TIN
			today := fixedInstant.Format("2006-01-02")
			active := activateTypes(t, s, tin, today, "vat")
			e2mForceReview(s)
			amendment := createAmendment(t, s, withAddress(individualWith("000000361", "Mia", "Moss"), "2 Rollback Road"))
			propose := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
				proposeTerminalBody(t, 1, TaxpayerStatusDeceased, "death confirmed", "DEATH-361", today), "")
			assertStatus(t, propose, http.StatusOK)
			statusReq := decodeTaxpayerStatusRequest(t, propose)
			installTriggerFailure(t, s.store, "fail_terminal_effect", failureAction)
			failed := s.request(t, tokenCheckerA, http.MethodPost,
				taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve"),
				actionBody(t, 1, "closure review"), "")
			assertStatus(t, failed, http.StatusInternalServerError)
			r9cAssertRollbackState(t, s, failureAction, app, active["vat"].Reference,
				amendment.Reference, statusReq.Reference)
		})
	}
}

func TestR9cClosureProposalConflictsWithActiveReservation(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000371", "Nora", "Nolan", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	activateTypes(t, s, tin, today, "vat")
	e2mForceReview(s)
	amendment := createAmendment(t, s, withAddress(individualWith("000000371", "Nora", "Nolan"), "2 Active Road"))
	assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusOK)

	propose := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeTerminalBody(t, 1, TaxpayerStatusDeregistered, "cessation", "CESS-371", today), "")
	assertStatus(t, propose, http.StatusConflict)
	problem := decodeProblem(t, propose)
	issue, ok := findIssue(problem.Errors, "/active_reservation")
	if !ok || issue.Reason != "reservation_conflict" || !strings.Contains(issue.Detail, amendment.Reference) {
		t.Fatalf("closure conflict issues = %+v, want reservation_conflict naming %s", problem.Errors, amendment.Reference)
	}
	if got := scalarString(t, s.store, `SELECT status FROM taxpayer WHERE tin = $1`, tin); got != TaxpayerStatusActive {
		t.Fatalf("status after conflicted closure proposal = %q, want active", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM taxpayer_status_request WHERE taxpayer = $1 AND decision_state = 'pending'`, app.TaxpayerRef); got != 0 {
		t.Fatalf("pending status requests after conflicted closure proposal = %d, want 0", got)
	}
}
