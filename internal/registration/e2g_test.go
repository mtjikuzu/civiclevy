package registration

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/outbound"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func e2gCompanyProfile(sector, yearEnd, firstLine string) map[string]any {
	profile := withAddress(validOrganisation(), firstLine)
	profile["primary_sector"] = sector
	if yearEnd != "" {
		profile["financial_year_end"] = yearEnd
	}
	return profile
}

func e2gApproveCompany(t *testing.T, s *testServer, profile map[string]any) Application {
	t.Helper()
	draft := createDraft(t, s, tokenOwner, "organisation", "full", profile)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	return decodeApp(t, rec)
}

func e2gCompanyAmendment(t *testing.T, s *testServer, profile map[string]any) string {
	t.Helper()
	e2mForceReview(s)
	draft := createDraft(t, s, tokenOwner, "organisation", PurposeProfileAmendment, profile)
	rec := s.request(t, tokenOwner, http.MethodPost, submitPath(draft.Reference), mustJSON(t, map[string]any{
		"revision": 1, "step_up_proof": "step-up-proof-123",
		"evidence_references": []string{"EVIDENCE12345"},
	}), "")
	assertStatus(t, rec, http.StatusOK)
	return draft.Reference
}

func e2gRequests(t *testing.T, s *testServer, amendment, kind string) []outbound.Request {
	t.Helper()
	requests, err := outbound.ListByAmendment(t.Context(), s.store, amendment)
	if err != nil {
		t.Fatalf("list outbound requests: %v", err)
	}
	out := make([]outbound.Request, 0, len(requests))
	for _, req := range requests {
		if kind == "" || req.Kind == kind {
			out = append(out, req)
		}
	}
	return out
}

func TestE2gCase1YearEndMoveQueuesTransitionalYearEndChange(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	base := e2gCompanyProfile("6201", "02-28", "1 Main St")
	approved := e2gApproveCompany(t, s, base)
	if approved.State != StateCompleted {
		t.Fatalf("approved company state = %q", approved.State)
	}
	proposed := e2gCompanyProfile("6201", "12-31", "1 Main St")
	amendment := e2gCompanyAmendment(t, s, proposed)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment), reviewApproveBody(t, 1), ""), http.StatusOK)

	requests := e2gRequests(t, s, amendment, "")
	if len(requests) != 1 {
		t.Fatalf("outbound requests = %+v, want exactly 1 year-end change", requests)
	}
	req := requests[0]
	if req.Kind != outbound.KindYearEndChange || req.Destination != outbound.DestinationFiling ||
		req.Action != outbound.ActionYearEndChange {
		t.Fatalf("year-end request routing = %+v", req)
	}
	if req.PreviousYearEnd != "02-28" || req.NewYearEnd != "12-31" {
		t.Fatalf("year-end request dates = previous %q new %q, want 02-28 and 12-31",
			req.PreviousYearEnd, req.NewYearEnd)
	}
	if req.Party != approved.Party || req.Taxpayer != approved.TaxpayerRef {
		t.Fatalf("year-end request party/taxpayer = %q/%q", req.Party, req.Taxpayer)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM outbound_request WHERE amendment = $1 AND kind = 'year_end_change'
		 AND previous_year_end = '02-28' AND new_year_end = '12-31'`, amendment); got != 1 {
		t.Fatalf("stored year-end requests = %d, want 1", got)
	}
}

func TestE2gCase2ReplayQueuesOneTransferAndOneCertificateReplacement(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	designated := firstLargeTaxpayerSector(t, s.pack)
	base := e2gCompanyProfile("6201", "02-28", "1 Main St")
	approved := e2gApproveCompany(t, s, base)
	proposed := e2gCompanyProfile(designated, "02-28", "2 Printed Road")
	amendment := e2gCompanyAmendment(t, s, proposed)

	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment), reviewApproveBody(t, 1), "e2g-approve-case2")
	assertStatus(t, rec, http.StatusOK)
	replay := s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment), reviewApproveBody(t, 1), "e2g-approve-case2")
	assertStatus(t, replay, http.StatusOK)
	if replay.Body.String() != rec.Body.String() {
		t.Fatal("idempotent approval replay returned a different body")
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment), reviewApproveBody(t, 1), ""), http.StatusConflict)

	transfers := e2gRequests(t, s, amendment, outbound.KindSectorTransfer)
	if len(transfers) != 1 {
		t.Fatalf("sector transfer requests = %+v, want exactly 1", transfers)
	}
	if transfers[0].PreviousSector != "6201" || transfers[0].NewSector != designated ||
		transfers[0].Party != approved.Party || transfers[0].Destination != outbound.DestinationSectorTransfer {
		t.Fatalf("sector transfer request = %+v", transfers[0])
	}
	certificates := e2gRequests(t, s, amendment, outbound.KindCertificateReplacement)
	if len(certificates) != 1 {
		t.Fatalf("certificate replacement requests = %+v, want exactly 1", certificates)
	}
	if len(certificates[0].ChangedFields) != 1 ||
		certificates[0].ChangedFields[0] != "/profile/addresses/0/first_line" {
		t.Fatalf("certificate changed fields = %v", certificates[0].ChangedFields)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM outbound_request WHERE amendment = $1`, amendment); got != 2 {
		t.Fatalf("total outbound requests = %d, want 2", got)
	}
}

func TestE2gCase3RejectionQueuesNothing(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	designated := firstLargeTaxpayerSector(t, s.pack)
	base := e2gCompanyProfile("6201", "02-28", "1 Main St")
	e2gApproveCompany(t, s, base)
	proposed := e2gCompanyProfile(designated, "02-28", "2 Printed Road")
	amendment := e2gCompanyAmendment(t, s, proposed)
	rec := s.request(t, tokenCheckerA, http.MethodPost, rejectPath(amendment), actionBody(t, 1, "not accepted"), "")
	assertStatus(t, rec, http.StatusOK)
	if got := decodeApp(t, rec).State; got != StateRejected {
		t.Fatalf("rejected amendment state = %q", got)
	}
	if requests := e2gRequests(t, s, amendment, ""); len(requests) != 0 {
		t.Fatalf("rejected amendment outbound requests = %+v, want none", requests)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM outbound_request WHERE amendment = $1`, amendment); got != 0 {
		t.Fatalf("rejected amendment stored outbound requests = %d, want 0", got)
	}
}

func TestE2gYearEndChangeReplayConvergesToOne(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	base := e2gCompanyProfile("6201", "02-28", "1 Main St")
	e2gApproveCompany(t, s, base)
	amendment := e2gCompanyAmendment(t, s, e2gCompanyProfile("6201", "12-31", "1 Main St"))
	first := s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment), reviewApproveBody(t, 1), "e2g-approve-replay")
	assertStatus(t, first, http.StatusOK)
	replay := s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment), reviewApproveBody(t, 1), "e2g-approve-replay")
	assertStatus(t, replay, http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment), reviewApproveBody(t, 1), ""), http.StatusConflict)
	if got := len(e2gRequests(t, s, amendment, outbound.KindYearEndChange)); got != 1 {
		t.Fatalf("replayed year-end change requests = %d, want 1", got)
	}
}

func TestE2gPackWithoutDesignationsQueuesNoTransferOrCertificate(t *testing.T) {
	t.Parallel()
	base, err := testpack.Default(clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatalf("load default pack: %v", err)
	}
	custom := *base
	custom.ProfileFollowUp = countrypack.ProfileFollowUpRules{}
	s := newTestServerWithPack(t, &custom)
	e2gApproveCompany(t, s, e2gCompanyProfile("6201", "02-28", "1 Main St"))
	amendment := e2gCompanyAmendment(t, s, e2gCompanyProfile("4690", "02-28", "2 Printed Road"))
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment), reviewApproveBody(t, 1), ""), http.StatusOK)
	if got := len(e2gRequests(t, s, amendment, outbound.KindSectorTransfer)); got != 0 {
		t.Fatalf("pack without designated sectors queued %d transfer requests, want 0", got)
	}
	if got := len(e2gRequests(t, s, amendment, outbound.KindCertificateReplacement)); got != 0 {
		t.Fatalf("pack without certificate fields queued %d certificate requests, want 0", got)
	}
}

func TestE2gFailedApprovalRollsBackQueuedFollowUp(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	base := e2gCompanyProfile("6201", "02-28", "1 Main St")
	approved := e2gApproveCompany(t, s, base)
	amendment := e2gCompanyAmendment(t, s, e2gCompanyProfile("6201", "12-31", "1 Main St"))
	installTriggerFailure(t, s.store, "fail_e2g_approval", ActionApproved)

	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusInternalServerError)
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, amendment); got != StateSubmitted {
		t.Fatalf("amendment state after failed approval = %q, want submitted", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM outbound_request WHERE amendment = $1`, amendment); got != 0 {
		t.Fatalf("queued requests after failed approval = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT revision FROM party WHERE reference = $1`, approved.Party); got != 1 {
		t.Fatalf("party revision after failed approval = %d, want 1", got)
	}
}

func firstLargeTaxpayerSector(t *testing.T, pack *countrypack.Pack) string {
	t.Helper()
	if len(pack.ProfileFollowUp.LargeTaxpayerSectors) == 0 {
		t.Fatal("reference pack designates no large-taxpayer sector")
	}
	return pack.ProfileFollowUp.LargeTaxpayerSectors[0]
}

func TestE2gTradingNameAmendmentQueuesCertificateReplacement(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	base := e2gCompanyProfile("6201", "02-28", "1 Main St")
	base["trading_names"] = []any{"Exco Wholesale"}
	e2gApproveCompany(t, s, base)
	proposed := e2gCompanyProfile("6201", "02-28", "1 Main St")
	proposed["trading_names"] = []any{"Exco Wholesale", "Exco Retail"}
	amendment := e2gCompanyAmendment(t, s, proposed)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment), reviewApproveBody(t, 1), ""), http.StatusOK)

	certificates := e2gRequests(t, s, amendment, outbound.KindCertificateReplacement)
	if len(certificates) != 1 {
		t.Fatalf("certificate replacement requests = %+v, want exactly 1", certificates)
	}
	if len(certificates[0].ChangedFields) != 1 ||
		certificates[0].ChangedFields[0] != "/profile/trading_names/1" {
		t.Fatalf("certificate changed fields = %v, want [/profile/trading_names/1]", certificates[0].ChangedFields)
	}
}
