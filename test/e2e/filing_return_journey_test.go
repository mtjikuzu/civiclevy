package e2e

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
)

type filingJ07Snapshot struct {
	Filing           filingSnapshotState
	Returns          int64
	Drafts           int64
	Versions         int64
	VersionHistory   int64
	SubmittedEvents  int64
	VersionBody      string
	ObligationState  string
	ObligationReturn string
}

func filingJ07ReadSnapshot(t *testing.T, a *app, returnRef, obligationRef string) filingJ07Snapshot {
	t.Helper()
	versions := journeyCall(t, a, "read filing versions snapshot", http.MethodGet,
		"/api/v1/returns/"+returnRef+"/versions", testTokenApplicant1, "")
	journeyStatus(t, "read filing versions snapshot", versions, http.StatusOK)
	obligation := journeyCall(t, a, "read filing obligation snapshot", http.MethodGet,
		"/api/v1/obligations/"+obligationRef, testTokenApplicant1, "")
	obligationView := journeyDecodeResponse[filing.ObligationView](t,
		"read filing obligation snapshot", obligation, http.StatusOK)
	return filingJ07Snapshot{
		Filing: filingSnapshot(t, a),
		Returns: readJSONCount(t, a.filingStore,
			`SELECT count(*) FROM filing.tax_return`),
		Drafts: readJSONCount(t, a.filingStore,
			`SELECT count(*) FROM filing.return_draft`),
		Versions: readJSONCount(t, a.filingStore,
			`SELECT count(*) FROM filing.return_version`),
		VersionHistory: readJSONCount(t, a.filingStore,
			`SELECT count(*) FROM filing.return_version_history`),
		SubmittedEvents: readJSONCount(t, a.filingStore,
			`SELECT count(*) FROM filing.outbox WHERE event_type = $1`,
			filing.EventType(filing.ActionReturnSubmitted)),
		VersionBody:      snapshotBody(versions),
		ObligationState:  obligationView.State,
		ObligationReturn: obligationView.FiledReturn,
	}
}

func filingJ07AssertUnchanged(t *testing.T, a *app, after filingJ07Snapshot,
	opened filing.ReturnView, obligation filing.ObligationView, step string,
) {
	t.Helper()
	if got := filingJ07ReadSnapshot(t, a, opened.Reference, obligation.Reference); got != after {
		t.Fatalf("%s changed Filing state: before=%+v after=%+v", step, after, got)
	}
}

func filingJ07AssertReturnAlreadyFiled(t *testing.T, step string, resp httpResult, ref string) {
	t.Helper()
	problem := journeyProblemResponse(t, step, resp, http.StatusConflict)
	if len(problem.Errors) != 1 {
		t.Fatalf("%s: errors = %+v, want one issue", step, problem.Errors)
	}
	issue := problem.Errors[0]
	if issue.Pointer != "/return" || issue.Reason != "return_already_filed" ||
		!strings.Contains(issue.Detail, ref) {
		t.Fatalf("%s: issue = %+v, want /return return_already_filed naming %s",
			step, issue, ref)
	}
}

// TestFilingJ07SamePeriodTwiceThroughHTTP proves F1m on the production build:
// a filed period refuses a second return with return_already_filed naming the
// existing return, a second original submission is refused the same way, the
// original idempotency key replays the stored reply, the same key with a
// different body conflicts, and every refusal leaves exactly one return,
// version, history row and return_submitted event.
func TestFilingJ07SamePeriodTwiceThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "filingj07").url)
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)

	clk := newFilingClock(t, a)
	clk.atLocal("2027-01-05", "09:00:00")
	clk.runDailyWork()
	obligation := filingOpenObligation(t, a, testTokenApplicant1, vat.Reference)
	opened := filingSaveCleanDraft(t, a, testTokenApplicant1, obligation.Reference)
	submitPath := "/api/v1/returns/" + opened.Reference + "/submission"
	const (
		originalKey  = "j7-original-key"
		originalBody = `{"acknowledged_warnings":[]}`
	)
	submitted := a.filingSubmitCall(t, "owner files original return", http.MethodPost,
		submitPath, testTokenApplicant1, originalBody, originalKey)
	version := journeyDecodeResponse[filing.ReturnVersionView](t,
		"owner files original return", submitted, http.StatusCreated)
	if version.Return != opened.Reference || version.Version != 1 ||
		version.State != filing.ReturnStateSubmitted {
		t.Fatalf("original return version = %+v", version)
	}
	before := filingJ07ReadSnapshot(t, a, opened.Reference, obligation.Reference)
	if before.Returns != 1 || before.Drafts != 0 || before.Versions != 1 ||
		before.VersionHistory != 3 || before.SubmittedEvents != 1 {
		t.Fatalf("filed snapshot = %+v, want one return/version, submitted, assessed and handed over history, and one submitted event with no draft", before)
	}

	reopen := journeyCall(t, a, "owner opens another return for filed period",
		http.MethodPost, "/api/v1/obligations/"+obligation.Reference+"/returns",
		testTokenApplicant1, "")
	filingJ07AssertReturnAlreadyFiled(t, "owner opens another return for filed period",
		reopen, opened.Reference)
	filingJ07AssertUnchanged(t, a, before, opened, obligation, "refused open")

	second := a.filingSubmitCall(t, "owner submits a second original", http.MethodPost,
		submitPath, testTokenApplicant1, originalBody, "j7-second-key")
	filingJ07AssertReturnAlreadyFiled(t, "owner submits a second original",
		second, opened.Reference)
	filingJ07AssertUnchanged(t, a, before, opened, obligation, "refused second original")

	replay := a.filingSubmitCall(t, "owner retries original submission", http.MethodPost,
		submitPath, testTokenApplicant1, originalBody, originalKey)
	replayView := journeyDecodeResponse[filing.ReturnVersionView](t,
		"owner retries original submission", replay, http.StatusCreated)
	if snapshotBody(replay) != snapshotBody(submitted) || replayView.Digest != version.Digest {
		t.Fatalf("idempotent replay differs: first=%s replay=%s", submitted.Body, replay.Body)
	}
	filingJ07AssertUnchanged(t, a, before, opened, obligation, "idempotent replay")

	conflict := a.filingSubmitCall(t, "owner reuses original key with another body",
		http.MethodPost, submitPath, testTokenApplicant1,
		`{"acknowledged_warnings":["unexpected"]}`, originalKey)
	journeyConflict(t, "owner reuses original key with another body", conflict,
		"/idempotency_key", "idempotency_key_conflict")
	filingJ07AssertUnchanged(t, a, before, opened, obligation, "key reuse conflict")
}
