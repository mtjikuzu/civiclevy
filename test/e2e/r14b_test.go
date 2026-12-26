package e2e

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

func runRegistrySuite(t *testing.T, label string) Result {
	t.Helper()
	db := newTestDatabase(t, label)
	a := startApp(t, db.url)
	defer a.stop(t)
	session := &suiteSession{app: a}
	runner := DefaultRunner(registryJourneys(session))
	return runner.Run(t.Context())
}

func statusFor(t *testing.T, result Result, capability Capability) Status {
	t.Helper()
	status := Status("")
	for _, capabilityResult := range result.Results {
		if capabilityResult.Capability != capability {
			continue
		}
		if status != "" && status != capabilityResult.Status {
			t.Fatalf("capability %s has conflicting recorded outcomes %q and %q", capability, status, capabilityResult.Status)
		}
		status = capabilityResult.Status
	}
	if status == "" {
		t.Fatalf("capability %s has no recorded result\n%s", capability, FormatReport(result))
	}
	return status
}

func TestR14bCase1TwoIndependentCleanRuns(t *testing.T) {
	t.Parallel()
	required := RequiredCapabilities()
	runs := []Result{
		runRegistrySuite(t, "run-1"),
		runRegistrySuite(t, "run-2"),
	}
	for i, result := range runs {
		assertCleanRegistryRun(t, i+1, result, required)
	}
	assertMatchingRunOutcomes(t, required, runs)

	t.Run("skipped required capability fails", runSkippedRequiredCapabilityCase)
	t.Run("unexecuted required capability fails", runUnexecutedRequiredCapabilityCase)
}

func assertCleanRegistryRun(t *testing.T, index int, result Result, required []Capability) {
	t.Helper()
	if !result.Success() {
		t.Fatalf("clean run %d failed:\n%s", index, FormatReport(result))
	}
	if len(result.Required) != len(required) {
		t.Fatalf("run %d required capabilities = %v, want %v", index, result.Required, required)
	}
	for j, capability := range required {
		if result.Required[j] != capability {
			t.Fatalf("run %d required[%d] = %s, want %s", index, j, result.Required[j], capability)
		}
		if status := statusFor(t, result, capability); status != StatusPassed {
			t.Fatalf("run %d capability %s recorded %s, want executed_passed", index, capability, status)
		}
	}
	for _, capabilityResult := range result.Results {
		if capabilityResult.Status == StatusSkipped {
			t.Fatalf("run %d skipped capability %s", index, capabilityResult.Capability)
		}
	}
}

func assertMatchingRunOutcomes(t *testing.T, required []Capability, runs []Result) {
	t.Helper()
	for _, capability := range required {
		first := statusFor(t, runs[0], capability)
		second := statusFor(t, runs[1], capability)
		if first != second {
			t.Fatalf("capability %s outcomes differ between runs: %s vs %s", capability, first, second)
		}
	}
}

func runSkippedRequiredCapabilityCase(t *testing.T) {
	t.Parallel()
	synthetic := Capability("SYNTHETIC-SKIP")
	runner := NewRunner([]Capability{R1, synthetic}, []Journey{
		{Capability: R1, Name: "passing", Run: func(context.Context) error { return nil }},
		{Capability: synthetic, Name: "deliberately skipped", Run: func(context.Context) error { return ErrSkipped }},
	})
	result := runner.Run(t.Context())
	if result.Success() {
		t.Fatal("result.Success = true with a skipped required capability")
	}
	if got := statusFor(t, result, synthetic); got != StatusSkipped {
		t.Fatalf("synthetic status = %s, want %s", got, StatusSkipped)
	}
	report := FormatReport(result)
	if !strings.Contains(report, string(synthetic)) || !strings.Contains(report, "FAILURE (success withheld)") {
		t.Fatalf("report did not name skipped capability or withhold success:\n%s", report)
	}
}

func runUnexecutedRequiredCapabilityCase(t *testing.T) {
	t.Parallel()
	synthetic := Capability("SYNTHETIC-ABSENT")
	runner := NewRunner([]Capability{R1, synthetic}, []Journey{
		{Capability: R1, Name: "passing", Run: func(context.Context) error { return nil }},
	})
	result := runner.Run(t.Context())
	if result.Success() {
		t.Fatal("result.Success = true with an unexecuted required capability")
	}
	if got := statusFor(t, result, synthetic); got != StatusNotExecuted {
		t.Fatalf("synthetic status = %s, want %s", got, StatusNotExecuted)
	}
	report := FormatReport(result)
	if !strings.Contains(report, string(synthetic)) || !strings.Contains(report, "FAILURE (success withheld)") {
		t.Fatalf("report did not name unexecuted capability or withhold success:\n%s", report)
	}
}

func TestR14bCase2DeliberatelyFailingJourneyReport(t *testing.T) {
	t.Parallel()
	failing := Capability("SYNTHETIC-FAIL")
	failure := errors.New("deliberate journey regression")
	runner := NewRunner([]Capability{R1, failing}, []Journey{
		{Capability: R1, Name: "passing", Run: func(context.Context) error { return nil }},
		{Capability: failing, Name: "deliberately failing", Run: func(context.Context) error { return failure }},
	})
	result := runner.Run(t.Context())
	if result.Success() {
		t.Fatal("result.Success = true with a deliberately failing journey")
	}
	if got := statusFor(t, result, failing); got != StatusFailed {
		t.Fatalf("synthetic status = %s, want %s", got, StatusFailed)
	}
	report := FormatReport(result)
	if !strings.Contains(report, string(failing)) || !strings.Contains(report, "deliberately failing") {
		t.Fatalf("report did not name the failing capability:\n%s", report)
	}
	if !strings.Contains(report, "deliberate journey regression") ||
		!strings.Contains(report, "FAILURE (success withheld)") {
		t.Fatalf("report did not include the failure or withhold success:\n%s", report)
	}
	if strings.Contains(report, "overall: success") {
		t.Fatalf("report reported success for a failing journey:\n%s", report)
	}
}

func TestR14bRegistryJourneysCoverRequiredCapabilities(t *testing.T) {
	t.Parallel()
	required := RequiredCapabilities()
	journeys := registryJourneys(&suiteSession{})
	if len(journeys) != len(required) {
		t.Fatalf("registered journeys = %d, want %d", len(journeys), len(required))
	}
	for i, capability := range required {
		if journeys[i].Capability != capability {
			t.Fatalf("journey[%d] capability = %s, want %s", i, journeys[i].Capability, capability)
		}
		if journeys[i].Name == "" || journeys[i].Run == nil {
			t.Fatalf("journey %s incomplete: %+v", capability, journeys[i])
		}
	}
	runner := DefaultRunner(journeys)
	if len(runner.Required) != len(required) {
		t.Fatalf("default runner required = %v, want %v", runner.Required, required)
	}
	copied := RequiredCapabilities()
	copied[0] = Capability("MUTATED")
	if RequiredCapabilities()[0] != R1 {
		t.Fatal("RequiredCapabilities returned shared storage")
	}
}

func TestR14bBlankDatabaseResetEmptiesSchemaAndReappliesMigrations(t *testing.T) {
	t.Parallel()
	db := newTestDatabase(t, "reset")
	if db.tableCount(t) == 0 {
		t.Fatal("new test database was not cloned from the migrated template")
	}
	a := startApp(t, db.url)
	body, err := draftBody("individual", "full", validIndividualProfile())
	if err != nil {
		t.Fatalf("encode draft: %v", err)
	}
	created, err := a.do(t.Context(), http.MethodPost, "/api/v1/parties/drafts", testTokenApplicant2, body, "")
	if err != nil {
		t.Fatalf("create draft: %v", err)
	}
	if err := expectStatus("create draft", created, http.StatusCreated); err != nil {
		t.Fatal(err)
	}
	var draft draftResponse
	if err := decodeBody("create draft", created, &draft); err != nil {
		t.Fatal(err)
	}
	if db.tableCount(t) == 0 {
		t.Fatal("migrations did not create schema tables")
	}
	a.stop(t)

	if err := db.reset(); err != nil {
		t.Fatalf("reset database: %v", err)
	}
	if got := db.tableCount(t); got != 0 {
		t.Fatalf("reset database table count = %d, want 0", got)
	}
	blankStore, err := store.New(t.Context(), db.url)
	if err != nil {
		t.Fatalf("open blank store: %v", err)
	}
	version, err := blankStore.SchemaVersion(t.Context())
	blankStore.Close()
	if err != nil {
		t.Fatalf("read blank schema version: %v", err)
	}
	if version != 0 {
		t.Fatalf("blank schema version = %d, want 0", version)
	}

	restarted := startApp(t, db.cloneAfterReset())
	defer restarted.stop(t)
	read, err := restarted.do(t.Context(), http.MethodGet, "/api/v1/parties/drafts/"+draft.Reference,
		testTokenApplicant2, "", "")
	if err != nil {
		t.Fatalf("read reset draft: %v", err)
	}
	if err := checkProblem("read reset draft", read, http.StatusNotFound); err != nil {
		t.Fatal(err)
	}
	recreated, err := restarted.do(t.Context(), http.MethodPost, "/api/v1/parties/drafts", testTokenApplicant2, body, "")
	if err != nil {
		t.Fatalf("create draft after reset: %v", err)
	}
	if err := expectStatus("create draft after reset", recreated, http.StatusCreated); err != nil {
		t.Fatal(err)
	}
	if db.tableCount(t) == 0 {
		t.Fatal("migrations did not recreate schema tables after reset")
	}

	if err := (&testDatabase{name: "postgres"}).reset(); err == nil {
		t.Fatal("reset of unowned database returned nil, want guard error")
	}
	if err := (&testDatabase{name: "postgres", owned: true}).reset(); err == nil {
		t.Fatal("reset of non-test database name returned nil, want guard error")
	}
}

func TestR14bRestartTearsDownRebuildsAndPreservesState(t *testing.T) {
	t.Parallel()
	db := newTestDatabase(t, "restart")
	a := startApp(t, db.url)
	body, err := draftBody("organisation", "full", validOrganisationProfile())
	if err != nil {
		t.Fatalf("encode draft: %v", err)
	}
	created, err := a.do(t.Context(), http.MethodPost, "/api/v1/parties/drafts", testTokenApplicant1, body, "")
	if err != nil {
		t.Fatalf("create draft: %v", err)
	}
	if err := expectStatus("create draft", created, http.StatusCreated); err != nil {
		t.Fatal(err)
	}
	var draft draftResponse
	if err := decodeBody("create draft", created, &draft); err != nil {
		t.Fatal(err)
	}
	submitBody, err := encodeBody(map[string]any{"revision": 1})
	if err != nil {
		t.Fatalf("encode submit: %v", err)
	}
	submitted, err := a.do(t.Context(), http.MethodPost, "/api/v1/registrations/"+draft.Reference+"/submit",
		testTokenApplicant1, submitBody, "")
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if err := expectStatus("submit", submitted, http.StatusOK); err != nil {
		t.Fatal(err)
	}

	oldStore := a.store
	a.stop(t)
	if err := oldStore.Ready(t.Context()); err == nil {
		t.Fatal("stopped application store is still ready")
	}

	restarted := startApp(t, db.url)
	defer restarted.stop(t)
	read, err := restarted.do(t.Context(), http.MethodGet, "/api/v1/registrations/"+draft.Reference,
		testTokenApplicant1, "", "")
	if err != nil {
		t.Fatalf("read after restart: %v", err)
	}
	if err := expectStatus("read after restart", read, http.StatusOK); err != nil {
		t.Fatal(err)
	}
	var restored applicationResponse
	if err := decodeBody("read after restart", read, &restored); err != nil {
		t.Fatal(err)
	}
	if restored.State != "submitted" || restored.Revision != 1 || restored.Reference != draft.Reference {
		t.Fatalf("restored application = %+v", restored)
	}
	approved, err := restarted.do(t.Context(), http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/approve", testTokenCheckerA, mustApprove(1), "")
	if err != nil {
		t.Fatalf("approve after restart: %v", err)
	}
	if err := expectStatus("approve after restart", approved, http.StatusOK); err != nil {
		t.Fatal(err)
	}
	var completed applicationResponse
	if err := decodeBody("approve after restart", approved, &completed); err != nil {
		t.Fatal(err)
	}
	if completed.State != "completed" || completed.Taxpayer == nil || completed.Taxpayer.TIN == "" {
		t.Fatalf("completed after restart = %+v", completed)
	}
}

func TestR14bDenialsReturnProblemAndChangeNoState(t *testing.T) {
	t.Parallel()
	db := newTestDatabase(t, "denials")
	a := startApp(t, db.url)
	defer a.stop(t)
	body, err := draftBody("individual", "full", validIndividualProfile())
	if err != nil {
		t.Fatalf("encode draft: %v", err)
	}
	created, err := a.do(t.Context(), http.MethodPost, "/api/v1/parties/drafts", testTokenApplicant1, body, "")
	if err != nil {
		t.Fatalf("create draft: %v", err)
	}
	if err := expectStatus("create draft", created, http.StatusCreated); err != nil {
		t.Fatal(err)
	}
	var draft draftResponse
	if err := decodeBody("create draft", created, &draft); err != nil {
		t.Fatal(err)
	}
	before, err := a.do(t.Context(), http.MethodGet, "/api/v1/parties/drafts/"+draft.Reference,
		testTokenApplicant1, "", "")
	if err != nil {
		t.Fatalf("read owner draft: %v", err)
	}
	if err := expectStatus("read owner draft", before, http.StatusOK); err != nil {
		t.Fatal(err)
	}
	snapshot := snapshotBody(before)
	mutationProfile := validIndividualProfile()
	mutationProfile["contact"] = map[string]any{"email": "denied@example.test", "phone": "+12345678"}
	mutationBody, err := encodeBody(map[string]any{"revision": 1, "profile": mutationProfile})
	if err != nil {
		t.Fatalf("encode mutation: %v", err)
	}
	draftPath := "/api/v1/parties/drafts/" + draft.Reference
	denials := []struct {
		name   string
		method string
		path   string
		token  string
		body   string
		status int
	}{
		{name: "unauthenticated write", method: http.MethodPut, path: draftPath, body: mutationBody, status: http.StatusUnauthorized},
		{name: "unauthenticated read", method: http.MethodGet, path: draftPath, status: http.StatusUnauthorized},
		{name: "authenticated unauthorised role", method: http.MethodPut, path: draftPath, token: testTokenCheckerA, body: mutationBody, status: http.StatusForbidden},
		{name: "cross-owner write", method: http.MethodPut, path: draftPath, token: testTokenApplicant2, body: mutationBody, status: http.StatusNotFound},
		{name: "cross-owner read", method: http.MethodGet, path: draftPath, token: testTokenApplicant2, status: http.StatusNotFound},
		{name: "cross-office read", method: http.MethodGet, path: draftPath, token: testTokenMakerB, status: http.StatusNotFound},
		{name: "review queue forbidden", method: http.MethodGet, path: "/api/v1/registrations/review-queue", token: testTokenApplicant1, status: http.StatusForbidden},
	}
	for _, denial := range denials {
		resp, err := a.do(t.Context(), denial.method, denial.path, denial.token, denial.body, "")
		if err != nil {
			t.Fatalf("%s: %v", denial.name, err)
		}
		if err := checkProblem(denial.name, resp, denial.status); err != nil {
			t.Fatal(err)
		}
	}
	after, err := a.do(t.Context(), http.MethodGet, draftPath, testTokenApplicant1, "", "")
	if err != nil {
		t.Fatalf("read draft after denials: %v", err)
	}
	if err := expectStatus("read draft after denials", after, http.StatusOK); err != nil {
		t.Fatal(err)
	}
	if snapshotBody(after) != snapshot {
		t.Fatalf("denied attempts changed draft:\nbefore=%s\nafter=%s", snapshot, snapshotBody(after))
	}
	if got := readJSONCount(t, a.store,
		`SELECT revision FROM party_application WHERE reference = $1`, draft.Reference); got != 1 {
		t.Fatalf("stored revision after denials = %d, want 1", got)
	}
	if got := readJSONCount(t, a.store, `SELECT count(*) FROM party_application`); got != 1 {
		t.Fatalf("stored applications after denials = %d, want 1", got)
	}
}

func TestR14bRecoveryLeavesNoPartialState(t *testing.T) {
	t.Parallel()
	db := newTestDatabase(t, "recovery")
	a := startApp(t, db.url)
	defer a.stop(t)
	body, err := draftBody("individual", "full", validIndividualProfile())
	if err != nil {
		t.Fatalf("encode draft: %v", err)
	}
	baseline, err := a.do(t.Context(), http.MethodPost, "/api/v1/parties/drafts", testTokenApplicant1, body, "")
	if err != nil {
		t.Fatalf("create baseline draft: %v", err)
	}
	if err := expectStatus("create baseline draft", baseline, http.StatusCreated); err != nil {
		t.Fatal(err)
	}
	var first draftResponse
	if err := decodeBody("create baseline draft", baseline, &first); err != nil {
		t.Fatal(err)
	}

	a.resolver.SetFailure(errors.New("injected dependency outage"))
	failedCreate, err := a.do(t.Context(), http.MethodPost, "/api/v1/parties/drafts", testTokenApplicant1, body, "")
	if err != nil {
		t.Fatalf("create during outage: %v", err)
	}
	if err := checkProblem("create during outage", failedCreate, http.StatusUnauthorized); err != nil {
		t.Fatal(err)
	}
	mutationProfile := validIndividualProfile()
	mutationProfile["contact"] = map[string]any{"email": "partial@example.test", "phone": "+12345678"}
	mutationBody, err := encodeBody(map[string]any{"revision": 1, "profile": mutationProfile})
	if err != nil {
		t.Fatalf("encode mutation: %v", err)
	}
	failedWrite, err := a.do(t.Context(), http.MethodPut, "/api/v1/parties/drafts/"+first.Reference,
		testTokenApplicant1, mutationBody, "")
	if err != nil {
		t.Fatalf("write during outage: %v", err)
	}
	if err := checkProblem("write during outage", failedWrite, http.StatusUnauthorized); err != nil {
		t.Fatal(err)
	}
	if got := readJSONCount(t, a.store, `SELECT count(*) FROM party_application`); got != 1 {
		t.Fatalf("applications after failed operations = %d, want 1", got)
	}
	if got := readJSONCount(t, a.store,
		`SELECT revision FROM party_application WHERE reference = $1`, first.Reference); got != 1 {
		t.Fatalf("baseline revision after failed operations = %d, want 1", got)
	}

	a.resolver.SetFailure(nil)
	recovered, err := a.do(t.Context(), http.MethodPost, "/api/v1/parties/drafts", testTokenApplicant2, body, "")
	if err != nil {
		t.Fatalf("create after recovery: %v", err)
	}
	if err := expectStatus("create after recovery", recovered, http.StatusCreated); err != nil {
		t.Fatal(err)
	}
	var second draftResponse
	if err := decodeBody("create after recovery", recovered, &second); err != nil {
		t.Fatal(err)
	}
	if second.Reference == first.Reference {
		t.Fatal("recovered create reused the baseline reference")
	}
	if got := readJSONCount(t, a.store, `SELECT count(*) FROM party_application`); got != 2 {
		t.Fatalf("applications after recovery = %d, want 2 (no partial row)", got)
	}
	submitBody, err := encodeBody(map[string]any{"revision": 1})
	if err != nil {
		t.Fatalf("encode submit: %v", err)
	}
	submitted, err := a.do(t.Context(), http.MethodPost, "/api/v1/registrations/"+second.Reference+"/submit",
		testTokenApplicant2, submitBody, "")
	if err != nil {
		t.Fatalf("submit after recovery: %v", err)
	}
	if err := expectStatus("submit after recovery", submitted, http.StatusOK); err != nil {
		t.Fatal(err)
	}
	var app applicationResponse
	if err := decodeBody("submit after recovery", submitted, &app); err != nil {
		t.Fatal(err)
	}
	if app.State != "submitted" {
		t.Fatalf("state after recovery = %q, want submitted", app.State)
	}
}

func TestR14bReportFormatterEmptyCapabilitySetIsFailure(t *testing.T) {
	t.Parallel()
	empty := Result{}
	if empty.Success() {
		t.Fatal("empty result reported success")
	}
	report := FormatReport(empty)
	if !strings.Contains(report, "FAILURE (success withheld)") ||
		!strings.Contains(report, "no capabilities were executed") ||
		strings.Contains(report, "overall: success") {
		t.Fatalf("empty report = %q", report)
	}
	noResults := Result{Required: RequiredCapabilities()}
	if noResults.Success() {
		t.Fatal("required capabilities with no results reported success")
	}
	report = FormatReport(noResults)
	if !strings.Contains(report, "FAILURE (success withheld)") || !strings.Contains(report, string(R14)) {
		t.Fatalf("no-results report = %q", report)
	}
	noRequired := Result{Results: []CapabilityResult{{Capability: R1, Name: "pass", Status: StatusPassed}}}
	if noRequired.Success() {
		t.Fatal("result with empty required capability set reported success")
	}
	if report := FormatReport(noRequired); !strings.Contains(report, "FAILURE (success withheld)") {
		t.Fatalf("no-required report = %q", report)
	}
}

type runnerOutcomeCase struct {
	name       string
	capability Capability
	run        func(context.Context) error
	want       Status
	wantError  string
}

func TestR14bRunnerOutcomeCollection(t *testing.T) {
	t.Parallel()
	tests := []runnerOutcomeCase{
		{name: "passed", capability: Capability("PASS"), run: func(context.Context) error { return nil }, want: StatusPassed},
		{name: "failed", capability: Capability("FAIL"), run: func(context.Context) error { return errors.New("boom") }, want: StatusFailed, wantError: "boom"},
		{name: "skipped", capability: Capability("SKIP"), run: func(context.Context) error { return ErrSkipped }, want: StatusSkipped, wantError: "skipped"},
		{name: "nil run", capability: Capability("NIL"), run: nil, want: StatusFailed, wantError: "no run function"},
		{name: "panic", capability: Capability("PANIC"), run: func(context.Context) error { panic("exploded") }, want: StatusFailed, wantError: "panicked"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertRunnerOutcomeCase(t, tt)
		})
	}
	t.Run("all required passed reports success", runAllRequiredPassedCase)
	t.Run("missing required capability appended not executed", runMissingRequiredCase)
	t.Run("duplicate failures reported once", runDuplicateFailuresCase)
	t.Run("optional skipped result does not fail a passing required set", runOptionalSkippedCase)
}

func assertRunnerOutcomeCase(t *testing.T, tt runnerOutcomeCase) {
	t.Helper()
	runner := NewRunner([]Capability{tt.capability}, []Journey{{Capability: tt.capability, Name: tt.name, Run: tt.run}})
	result := runner.Run(t.Context())
	if len(result.Results) != 1 {
		t.Fatalf("results = %+v, want one", result.Results)
	}
	got := result.Results[0]
	if got.Status != tt.want {
		t.Fatalf("status = %s, want %s", got.Status, tt.want)
	}
	if tt.wantError != "" && (got.Err == nil || !strings.Contains(got.Err.Error(), tt.wantError)) {
		t.Fatalf("error = %v, want substring %q", got.Err, tt.wantError)
	}
	report := FormatReport(result)
	if !strings.Contains(report, string(tt.capability)) {
		t.Fatalf("report = %q", report)
	}
	if tt.want == StatusPassed {
		assertPassingOutcomeReport(t, result, report)
		return
	}
	if result.Success() {
		t.Fatalf("result.Success = true for %s outcome", tt.want)
	}
	if !strings.Contains(report, "FAILURE (success withheld)") {
		t.Fatalf("report = %q", report)
	}
}

func assertPassingOutcomeReport(t *testing.T, result Result, report string) {
	t.Helper()
	if !result.Success() || !strings.Contains(report, "overall: success") {
		t.Fatalf("passing result reported failure: %+v / %q", result, report)
	}
}

func runAllRequiredPassedCase(t *testing.T) {
	t.Parallel()
	passed := Journey{Capability: R1, Name: "passing", Run: func(context.Context) error { return nil }}
	result := NewRunner([]Capability{R1}, []Journey{passed}).Run(t.Context())
	if !result.Success() {
		t.Fatalf("result.Success = false: %+v", result)
	}
	report := FormatReport(result)
	if !strings.Contains(report, "overall: success") || strings.Contains(report, "withheld") {
		t.Fatalf("success report = %q", report)
	}
	if len(result.FailingCapabilities()) != 0 {
		t.Fatalf("failing capabilities = %v, want none", result.FailingCapabilities())
	}
}

func runMissingRequiredCase(t *testing.T) {
	t.Parallel()
	runner := NewRunner([]Capability{R1, R2}, []Journey{{
		Capability: R1, Name: "passing", Run: func(context.Context) error { return nil },
	}})
	result := runner.Run(t.Context())
	if len(result.Results) != 2 || result.Results[1].Capability != R2 || result.Results[1].Status != StatusNotExecuted {
		t.Fatalf("results = %+v", result.Results)
	}
	if result.Success() {
		t.Fatal("missing required capability reported success")
	}
}

func runDuplicateFailuresCase(t *testing.T) {
	t.Parallel()
	result := Result{Required: []Capability{R1}, Results: []CapabilityResult{
		{Capability: R1, Status: StatusFailed, Err: errors.New("first")},
		{Capability: R1, Status: StatusFailed, Err: errors.New("second")},
	}}
	failing := result.FailingCapabilities()
	if len(failing) != 1 || failing[0] != R1 {
		t.Fatalf("failing capabilities = %v, want [R1]", failing)
	}
}

func runOptionalSkippedCase(t *testing.T) {
	t.Parallel()
	result := Result{Required: []Capability{R1}, Results: []CapabilityResult{
		{Capability: R1, Status: StatusPassed},
		{Capability: Capability("OPTIONAL"), Status: StatusSkipped, Err: ErrSkipped},
	}}
	if !result.Success() {
		t.Fatalf("optional skip failed required set: %+v", result)
	}
	if len(result.FailingCapabilities()) != 0 {
		t.Fatalf("failing capabilities = %v, want none", result.FailingCapabilities())
	}
	report := FormatReport(result)
	if !strings.Contains(report, "OPTIONAL") || !strings.Contains(report, "overall: success") {
		t.Fatalf("report = %q", report)
	}
}
