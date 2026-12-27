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

// TestFilingJ04NilReturnThroughHTTP proves F1y and J4 on the production build:
// a nil return is filed in one call from the form's nil template, the version
// is marked nil with zero content, the obligation moves to filed, a signed
// receipt is issued, assessment records zero tax due and Accounting
// acknowledges a zero-amount handoff. Repeating the idempotency key replays
// the stored reply and a missing key is refused without changing state.
func TestFilingJ04NilReturnThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startAppWithDelivery(t, newTestDatabase(t, "filingj04").url, nil, deliveryStepped, map[string]string{accountingFixtureDir: ""})
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)

	clk := newFilingClock(t, a)
	clk.atLocal("2027-01-05", "09:00:00")
	clk.runDailyWork()
	obligation := filingOpenObligation(t, a, testTokenApplicant1, vat.Reference)
	path := "/api/v1/obligations/" + obligation.Reference + "/nil-return"

	before := filingSnapshot(t, a)
	missing := a.filingSubmitCall(t, "file nil return without idempotency key",
		http.MethodPost, path, testTokenApplicant1, "", "")
	problem := journeyProblemResponse(t, "file nil return without idempotency key",
		missing, http.StatusBadRequest)
	foundKeyIssue := false
	for _, issue := range problem.Errors {
		if issue.Pointer == "/idempotency_key" && issue.Reason == "idempotency_key_required" &&
			issue.Detail != "" {
			foundKeyIssue = true
		}
	}
	if !foundKeyIssue {
		t.Fatalf("missing key problem errors = %+v, want idempotency_key_required", problem.Errors)
	}
	if got := filingSnapshot(t, a); got != before {
		t.Fatalf("missing key changed snapshot: before=%+v after=%+v", before, got)
	}

	filed := a.filingSubmitCall(t, "owner files nil return", http.MethodPost,
		path, testTokenApplicant1, "", "nil-j04")
	version := journeyDecodeResponse[filing.ReturnVersionView](t,
		"owner files nil return", filed, http.StatusCreated)
	filingAssertJ04Version(t, version)
	filingAssertJ04Replay(t, a, path, filed, version)
	filingAssertJ04Obligation(t, a, obligation, version)
	filingAssertJ04NoticesAndHandoff(t, a, version)
}

func filingAssertJ04Version(t *testing.T, version filing.ReturnVersionView) {
	t.Helper()
	if version.Return == "" || version.Version != 1 || version.Kind != filing.ReturnKindOriginal ||
		version.State != filing.ReturnStateSubmitted || version.Channel != filing.ReturnChannelAPI ||
		version.DefinitionCode != "vat_monthly" || !version.Nil || !version.Content.Nil ||
		len(version.Digest) != 64 || version.FiledOn != "2027-01-05" ||
		version.FiledAt.Format("2006-01-02T15:04:05Z07:00") != "2027-01-05T09:00:00Z" ||
		version.Receipt == nil {
		t.Fatalf("nil return version = %+v", version)
	}
	if len(version.Content.Fields) != 5 {
		t.Fatalf("nil return content fields = %+v, want all five zero boxes", version.Content.Fields)
	}
	for id, raw := range version.Content.Fields {
		if string(raw) != `"0.00"` {
			t.Fatalf("nil return field %s = %s, want \"0.00\"", id, raw)
		}
	}
	filingAssertReceiptMatchesVersion(t, *version.Receipt, version)
}

func filingAssertJ04Replay(t *testing.T, a *app, path string,
	filed httpResult, version filing.ReturnVersionView,
) {
	t.Helper()
	replay := a.filingSubmitCall(t, "repeat nil return with same key", http.MethodPost,
		path, testTokenApplicant1, "", "nil-j04")
	replayed := journeyDecodeResponse[filing.ReturnVersionView](t,
		"repeat nil return with same key", replay, http.StatusCreated)
	if snapshotBody(replay) != snapshotBody(filed) || replayed.Digest != version.Digest ||
		replayed.Return != version.Return {
		t.Fatalf("nil idempotent replay differs: first=%s replay=%s", filed.Body, replay.Body)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.filing_receipt WHERE "return" = $1`,
		version.Return); got != 1 {
		t.Fatalf("nil return receipts after replay = %d, want 1", got)
	}
}

func filingAssertJ04Obligation(t *testing.T, a *app, obligation filing.ObligationView,
	version filing.ReturnVersionView,
) {
	t.Helper()
	read := journeyDecodeResponse[filing.ObligationView](t, "read filed nil obligation",
		a.filingSubmitCall(t, "read filed nil obligation", http.MethodGet,
			"/api/v1/obligations/"+obligation.Reference, testTokenApplicant1, "", ""),
		http.StatusOK)
	if read.State != "filed" || read.FiledReturn != version.Return {
		t.Fatalf("obligation after nil return = %+v, want filed for %s", read, version.Return)
	}
}

func filingAssertJ04NoticesAndHandoff(t *testing.T, a *app,
	version filing.ReturnVersionView,
) {
	t.Helper()
	a.dispatchPass(t)
	a.dispatchPass(t)
	assessment := journeyDecodeResponse[filing.AssessmentView](t, "read nil assessment",
		a.filingSubmitCall(t, "read nil assessment", http.MethodGet,
			"/api/v1/returns/"+version.Return+"/versions/1/assessment",
			testTokenApplicant1, "", ""), http.StatusOK)
	if assessment.Outcome != filing.AssessmentOutcomePassed ||
		assessment.DeclaredTaxDue != "0.00" || assessment.AssessedTaxDue != "0.00" ||
		assessment.Computed["box_05_net_tax_due"] != "0.00" {
		t.Fatalf("nil assessment = %+v, want passed 0.00", assessment)
	}
	detail := journeyDecodeResponse[filing.ReturnVersionView](t, "read posted nil version",
		a.filingSubmitCall(t, "read posted nil version", http.MethodGet,
			"/api/v1/returns/"+version.Return+"/versions/1",
			testTokenApplicant1, "", ""), http.StatusOK)
	if detail.State != filing.ReturnStatePosted || !detail.Nil ||
		detail.Digest != version.Digest {
		t.Fatalf("posted nil version = %+v, want posted nil version", detail)
	}
	handoff := readJSONString(t, a.filingStore,
		`SELECT state || ':' || journal_reference FROM filing.liability_handoff
		 WHERE "return" = $1`, version.Return)
	if handoff != filing.HandoffStateAcknowledged+":JRN-000001" {
		t.Fatalf("nil handoff = %s, want acknowledged with journal JRN-000001", handoff)
	}
	if amount := readJSONString(t, a.filingStore,
		`SELECT amount::text FROM filing.liability_handoff_entry e
		 JOIN filing.liability_handoff h ON h.reference = e.handoff
		 WHERE h."return" = $1`, version.Return); amount != "0" {
		t.Fatalf("nil handoff entry amount = %s, want 0", amount)
	}
	journal := readJSONString(t, a.accountingStore,
		`SELECT COALESCE(string_agg(kind || ':' || amount || ':' || currency, ',' ORDER BY id), '')
		 FROM accounting.journal`)
	if journal != "post:0.00:example" {
		t.Fatalf("Accounting journal = %q, want one zero posting", journal)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.return_draft WHERE "return" = $1`,
		version.Return); got != 0 {
		t.Fatalf("nil return drafts = %d, want 0", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionReturnSubmitted)); got != 1 {
		t.Fatalf("return_submitted events = %d, want 1", got)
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
