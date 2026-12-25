package filing_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func f4dHandler(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	st := openFilingTestStore(t)
	return filing.NewSubmissionBatchHandler(st, f1iPack(t), f1iClock(), f1oTestOptions()...), st
}

func f4dSeedClient(t *testing.T, st *store.Store, index int) string {
	t.Helper()
	tin := fmt.Sprintf("%09d", index)
	insertFilingView(t, st, fmt.Sprintf("typereg-%d", index), tin,
		fmt.Sprintf("principal-owner-%d", index), "A", "vat")
	insertFilingObligation(t, st, f1eObligation{
		ref:          fmt.Sprintf("ob-%d", index),
		registration: fmt.Sprintf("typereg-%d", index),
		periodStart:  "2026-12-01", opensOn: "2027-01-01",
		statutory: "2027-01-20", effective: "2027-02-20", state: "open",
	})
	return tin
}

func f4dItem(t *testing.T, tin, fieldsJSON string) filing.SubmissionBatchItemInput {
	t.Helper()
	item := filing.SubmissionBatchItemInput{
		TIN: tin, ReturnType: "vat_monthly", PeriodStart: "2026-12-01",
	}
	if fieldsJSON != "" {
		if err := json.Unmarshal([]byte(fieldsJSON), &item.Fields); err != nil {
			t.Fatalf("decode fields %s: %v", fieldsJSON, err)
		}
	}
	return item
}

func f4dBatchBody(t *testing.T, items []filing.SubmissionBatchItemInput) string {
	t.Helper()
	body, err := json.Marshal(filing.SubmissionBatchInput{Items: items})
	if err != nil {
		t.Fatalf("encode batch body: %v", err)
	}
	return string(body)
}

func f4dRequest(t *testing.T, handler http.Handler, actor auth.Principal,
	method, target, body, key string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
		method, target, strings.NewReader(body))
	if body == "" {
		req.Body = http.NoBody
	}
	if key != "" {
		req.Header.Set(idempotency.HeaderKey, key)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f4dDecodeBatch(t *testing.T, rec *httptest.ResponseRecorder,
	want int,
) filing.SubmissionBatchView {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, want, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	var view filing.SubmissionBatchView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode submission batch: %v; body=%s", err, rec.Body.String())
	}
	return view
}

func f4dBatchPath(reference string) string {
	return "/api/v1/return-submission-batches/" + reference
}

func f4dSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var batches string
	if err := st.QueryRow(t.Context(), `SELECT
		COALESCE((SELECT string_agg(to_jsonb(b)::text, ',' ORDER BY b.reference)
		          FROM submission_batch b), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(i)::text, ',' ORDER BY i.batch, i.position)
		          FROM submission_batch_item i), '')`).Scan(&batches); err != nil {
		t.Fatalf("read submission batch snapshot: %v", err)
	}
	return f4cSnapshot(t, st) + "|" + batches
}

func f4dSeedMandateFor(t *testing.T, st *store.Store, ref, client, state, action string) {
	t.Helper()
	f4cSeedMandate(t, st, f4cMandate{
		ref: ref, principal: f4cAgentID, client: client, state: state,
		validFrom: f4cValidFrom, validUntil: f4cValidUntil,
		scopes: []filing.MandateScope{f4cScope(action, "vat")},
	})
}

func f4dSeedTenItemClient(t *testing.T, st *store.Store, index int) string {
	t.Helper()
	tin := f4dSeedClient(t, st, index)
	client := "taxpayer-" + tin
	if index <= 8 {
		f4dSeedMandateFor(t, st, fmt.Sprintf("mandate-%d", index), client,
			filing.MandateStateAccepted, filing.MandateActionFileReturn)
		return tin
	}
	if index == 9 {
		f4dSeedMandateFor(t, st, "mandate-9", client,
			filing.MandateStateAccepted, filing.MandateActionReadObligations)
		return tin
	}
	f4dSeedMandateFor(t, st, "mandate-10", client,
		filing.MandateStateRevoked, filing.MandateActionFileReturn)
	return tin
}

func f4dTenItemInputs(t *testing.T, st *store.Store) []filing.SubmissionBatchItemInput {
	t.Helper()
	items := make([]filing.SubmissionBatchItemInput, 0, 10)
	for index := 1; index <= 10; index++ {
		tin := f4dSeedTenItemClient(t, st, index)
		items = append(items, f4dItem(t, tin, f4cVATFields))
	}
	return items
}

func f4dAssertTenFiledCounts(t *testing.T, st *store.Store) {
	t.Helper()
	checks := []struct {
		name  string
		query string
		args  []any
		want  int64
	}{
		{"return_version", `SELECT count(*) FROM return_version`, nil, 8},
		{"filing_receipt", `SELECT count(*) FROM filing_receipt`, nil, 8},
		{"assessment", `SELECT count(*) FROM assessment`, nil, 8},
		{"liability_handoff", `SELECT count(*) FROM liability_handoff`, nil, 8},
		{"return_submitted events",
			`SELECT count(*) FROM outbox WHERE event_type = $1`,
			[]any{filing.EventType(filing.ActionReturnSubmitted)}, 8},
		{"filed obligations",
			`SELECT count(*) FROM obligation WHERE state = 'filed'`, nil, 8},
		{"open obligations",
			`SELECT count(*) FROM obligation WHERE state = 'open'`, nil, 2},
	}
	for _, check := range checks {
		if got := f1sCount(t, st, check.query, check.args...); got != check.want {
			t.Fatalf("%s = %d, want %d", check.name, got, check.want)
		}
	}
}

func f4dAssertTenBatchItems(t *testing.T, st *store.Store, reference string) {
	t.Helper()
	checks := []struct {
		name  string
		query string
		args  []any
		want  int64
	}{
		{"accepted items",
			`SELECT count(*) FROM submission_batch_item
			 WHERE batch = $1 AND outcome = $2`,
			[]any{reference, filing.SubmissionBatchItemAccepted}, 8},
		{"refused mandate items",
			`SELECT count(*) FROM submission_batch_item
			 WHERE batch = $1 AND outcome = $2 AND reason = 'mandate_scope_missing'
			   AND resulting_return = '' AND resulting_version = 0`,
			[]any{reference, filing.SubmissionBatchItemRefused}, 2},
		{"derived idempotency keys",
			`SELECT count(DISTINCT idempotency_key) FROM submission_batch_item
			 WHERE batch = $1 AND idempotency_key LIKE $2`,
			[]any{reference, "submission-batch:" + reference + ":item:%"}, 10},
	}
	for _, check := range checks {
		if got := f1sCount(t, st, check.query, check.args...); got != check.want {
			t.Fatalf("%s = %d, want %d", check.name, got, check.want)
		}
	}
}

func TestF4dBatchProcessesTenItemsWithEightAcceptedAndTwoRefusedNoMandate(t *testing.T) {
	t.Parallel()
	handler, st := f4dHandler(t)
	items := f4dTenItemInputs(t, st)
	rec := f4dRequest(t, handler, f4cAgent(), http.MethodPost,
		filing.ReturnSubmissionBatchesPath, f4dBatchBody(t, items), "f4d-ten")
	accepted := f4dDecodeBatch(t, rec, http.StatusAccepted)
	if accepted.Reference == "" || accepted.State != filing.SubmissionBatchStatePending ||
		accepted.TotalCount != 10 || accepted.AcceptedCount != 0 || accepted.RefusedCount != 0 ||
		accepted.Revision != 1 ||
		accepted.StatusLink != f4dBatchPath(accepted.Reference) ||
		rec.Header().Get("Location") != accepted.StatusLink {
		t.Fatalf("accepted batch = %+v Location=%q", accepted, rec.Header().Get("Location"))
	}

	daily := filing.NewDaily(st, f1iPack(t), f1iClock(),
		filing.WithDailyReceiptSigner(f1oFakeSigner{}))
	if err := daily.RunSubmissionBatches(t.Context()); err != nil {
		t.Fatalf("RunSubmissionBatches: %v", err)
	}
	finished := f4dDecodeBatch(t, f4dRequest(t, handler, f4cAgent(), http.MethodGet,
		f4dBatchPath(accepted.Reference), "", ""), http.StatusOK)
	if finished.Reference != accepted.Reference ||
		finished.State != filing.SubmissionBatchStateCompleted ||
		finished.TotalCount != 10 || finished.AcceptedCount != 8 ||
		finished.RefusedCount != 2 || finished.Revision != 11 ||
		finished.StatusLink != accepted.StatusLink {
		t.Fatalf("finished batch = %+v", finished)
	}
	f4dAssertTenFiledCounts(t, st)
	f4dAssertTenBatchItems(t, st, accepted.Reference)

	service := filing.NewSubmissionBatchService(st, f1iPack(t), f1iClock(), f1oTestOptions()...)
	if err := service.RunBatch(t.Context(), accepted.Reference); err != nil {
		t.Fatalf("completed batch RunBatch: %v", err)
	}
	rerun := f4dDecodeBatch(t, f4dRequest(t, handler, f4cAgent(), http.MethodGet,
		f4dBatchPath(accepted.Reference), "", ""), http.StatusOK)
	if rerun.State != filing.SubmissionBatchStateCompleted ||
		rerun.AcceptedCount != 8 || rerun.RefusedCount != 2 {
		t.Fatalf("completed batch changed after rerun: %+v", rerun)
	}
}

func TestF4dBatchMalformedItemFailsOnlyThatItemWithPrefixedPointer(t *testing.T) {
	t.Parallel()
	handler, st := f4dHandler(t)
	goodTin := f4dSeedClient(t, st, 1)
	badTin := f4dSeedClient(t, st, 2)
	for index, tin := range []string{goodTin, badTin} {
		f4dSeedMandateFor(t, st, fmt.Sprintf("mandate-%d", index+1), "taxpayer-"+tin,
			filing.MandateStateAccepted, filing.MandateActionFileReturn)
	}
	badFields := `{"box_01_std_sales":"250000.00","box_02_output_vat":"25000.00",` +
		`"box_03_input_vat":"9000.00","box_04_import_vat":"1000.00"}`
	items := []filing.SubmissionBatchItemInput{
		f4dItem(t, goodTin, f4cVATFields),
		f4dItem(t, badTin, badFields),
	}
	accepted := f4dDecodeBatch(t, f4dRequest(t, handler, f4cAgent(), http.MethodPost,
		filing.ReturnSubmissionBatchesPath, f4dBatchBody(t, items), "f4d-malformed"),
		http.StatusAccepted)
	service := filing.NewSubmissionBatchService(st, f1iPack(t), f1iClock(), f1oTestOptions()...)
	if err := service.RunBatch(t.Context(), accepted.Reference); err != nil {
		t.Fatalf("RunBatch: %v", err)
	}
	finished := f4dDecodeBatch(t, f4dRequest(t, handler, f4cAgent(), http.MethodGet,
		f4dBatchPath(accepted.Reference), "", ""), http.StatusOK)
	if finished.State != filing.SubmissionBatchStateCompleted ||
		finished.AcceptedCount != 1 || finished.RefusedCount != 1 {
		t.Fatalf("batch = %+v, want one accepted and one refused", finished)
	}
	var reason string
	var issuesRaw []byte
	if err := st.QueryRow(t.Context(),
		`SELECT reason, issues FROM submission_batch_item
		 WHERE batch = $1 AND position = 1`, accepted.Reference).
		Scan(&reason, &issuesRaw); err != nil {
		t.Fatalf("read refused item: %v", err)
	}
	if reason != "required" {
		t.Fatalf("refused item reason = %q, want required", reason)
	}
	var issues []struct {
		Pointer string `json:"pointer"`
		Reason  string `json:"reason"`
		Detail  string `json:"detail"`
	}
	if err := json.Unmarshal(issuesRaw, &issues); err != nil {
		t.Fatalf("decode item issues: %v; raw=%s", err, issuesRaw)
	}
	if len(issues) != 1 ||
		issues[0].Pointer != "/items/1/fields/box_05_net_tax_due" ||
		issues[0].Reason != "required" || issues[0].Detail == "" {
		t.Fatalf("refused item issues = %+v", issues)
	}
	if got := f1sCount(t, st, `SELECT count(*) FROM return_version`); got != 1 {
		t.Fatalf("return_version rows = %d, want 1", got)
	}
}

func TestF4dBatchRefusesEmptyAndAbovePackLimitWithoutStoringAnything(t *testing.T) {
	t.Parallel()
	handler, st := f4dHandler(t)
	before := f4dSnapshot(t, st)

	empty := f4dRequest(t, handler, f4cAgent(), http.MethodPost,
		filing.ReturnSubmissionBatchesPath, `{"items":[]}`, "f4d-empty")
	f1iAssertProblem(t, empty, http.StatusUnprocessableEntity, "/items", "batch_empty")
	if after := f4dSnapshot(t, st); after != before {
		t.Fatalf("empty batch changed state: before=%s after=%s", before, after)
	}

	missingKey := f4dRequest(t, handler, f4cAgent(), http.MethodPost,
		filing.ReturnSubmissionBatchesPath,
		f4dBatchBody(t, []filing.SubmissionBatchItemInput{
			f4dItem(t, "000000001", f4cVATFields),
		}), "")
	f1iAssertProblem(t, missingKey, http.StatusBadRequest, "/idempotency_key",
		"idempotency_key_required")
	if after := f4dSnapshot(t, st); after != before {
		t.Fatalf("missing idempotency key changed state: before=%s after=%s", before, after)
	}

	items := make([]filing.SubmissionBatchItemInput, 0, 51)
	for index := 0; index < 51; index++ {
		items = append(items, filing.SubmissionBatchItemInput{
			TIN: "000000001", ReturnType: "vat_monthly", PeriodStart: "2026-12-01",
		})
	}
	tooLarge := f4dRequest(t, handler, f4cAgent(), http.MethodPost,
		filing.ReturnSubmissionBatchesPath, f4dBatchBody(t, items), "f4d-too-large")
	f1iAssertProblem(t, tooLarge, http.StatusUnprocessableEntity, "/items", "batch_too_large")
	if after := f4dSnapshot(t, st); after != before {
		t.Fatalf("oversized batch changed state: before=%s after=%s", before, after)
	}

	malformed := f4dRequest(t, handler, f4cAgent(), http.MethodPost,
		filing.ReturnSubmissionBatchesPath, `{`, "f4d-malformed-json")
	f1iAssertProblem(t, malformed, http.StatusBadRequest, "", "")
	if after := f4dSnapshot(t, st); after != before {
		t.Fatalf("malformed batch body changed state: before=%s after=%s", before, after)
	}

	notFound := f4dRequest(t, handler, f4cAgent(), http.MethodGet,
		"/api/v1/return-submission-batches/a/b", "", "")
	f1iAssertProblem(t, notFound, http.StatusNotFound, "", "")
	method := f4dRequest(t, handler, f4cAgent(), http.MethodDelete,
		filing.ReturnSubmissionBatchesPath, "", "")
	f1iAssertProblem(t, method, http.StatusMethodNotAllowed, "", "")
}

func TestF4dBatchSameKeyReturnsOriginalReferenceAndScopesReadsToSubmitter(t *testing.T) {
	t.Parallel()
	handler, st := f4dHandler(t)
	body := f4dBatchBody(t, []filing.SubmissionBatchItemInput{
		f4dItem(t, "000000001", f4cVATFields),
	})
	firstRec := f4dRequest(t, handler, f4cAgent(), http.MethodPost,
		filing.ReturnSubmissionBatchesPath, body, "f4d-replay")
	first := f4dDecodeBatch(t, firstRec, http.StatusAccepted)
	secondRec := f4dRequest(t, handler, f4cAgent(), http.MethodPost,
		filing.ReturnSubmissionBatchesPath, body, "f4d-replay")
	second := f4dDecodeBatch(t, secondRec, http.StatusAccepted)
	if first.Reference == "" || second.Reference != first.Reference ||
		secondRec.Body.String() != firstRec.Body.String() ||
		secondRec.Header().Get("Location") != firstRec.Header().Get("Location") {
		t.Fatalf("replay first=%+v second=%+v bodies %q/%q", first, second,
			firstRec.Body.String(), secondRec.Body.String())
	}
	if got := f1sCount(t, st, `SELECT count(*) FROM submission_batch`); got != 1 {
		t.Fatalf("submission_batch rows = %d, want 1", got)
	}
	if got := f1sCount(t, st, `SELECT count(*) FROM submission_batch_item`); got != 1 {
		t.Fatalf("submission_batch_item rows = %d, want 1", got)
	}

	before := f4dSnapshot(t, st)
	otherAgent := auth.Principal{
		ID: "principal-agent-2", Roles: []auth.Role{auth.RoleApplicant},
	}
	other := f4dRequest(t, handler, otherAgent, http.MethodGet,
		f4dBatchPath(first.Reference), "", "")
	f1iAssertProblem(t, other, http.StatusNotFound, "", "")
	unknown := f4dRequest(t, handler, f4cAgent(), http.MethodGet,
		f4dBatchPath("submission-batch-missing"), "", "")
	f1iAssertProblem(t, unknown, http.StatusNotFound, "", "")
	notApplicant := f4dRequest(t, handler, f1eCheckerA(), http.MethodGet,
		f4dBatchPath(first.Reference), "", "")
	f1iAssertProblem(t, notApplicant, http.StatusForbidden, "/roles", "role_missing")
	if after := f4dSnapshot(t, st); after != before {
		t.Fatalf("refused batch reads changed state: before=%s after=%s", before, after)
	}
}

func TestF4dBatchRefusesNonApplicantAndMalformedItemShapePerItem(t *testing.T) {
	t.Parallel()
	handler, st := f4dHandler(t)
	clientTin := f4dSeedClient(t, st, 1)
	unmandatedTin := f4dSeedClient(t, st, 2)
	for _, method := range []string{"submit", "run", "pending", "get"} {
		nilService := filing.NewSubmissionBatchService(nil, nil, nil)
		var err error
		switch method {
		case "submit":
			_, err = nilService.SubmitBatch(t.Context(), f4cAgent(), filing.SubmissionBatchInput{
				Items: []filing.SubmissionBatchItemInput{{TIN: clientTin}},
			})
		case "run":
			err = nilService.RunBatch(t.Context(), "submission-batch-missing")
		case "pending":
			err = nilService.RunPending(t.Context())
		default:
			_, err = nilService.GetBatch(t.Context(), f4cAgent(), "submission-batch-missing")
		}
		if err == nil {
			t.Fatalf("nil batch service %s succeeded", method)
		}
	}

	before := f4dSnapshot(t, st)
	forbidden := f4dRequest(t, handler, f1eCheckerA(), http.MethodPost,
		filing.ReturnSubmissionBatchesPath,
		f4dBatchBody(t, []filing.SubmissionBatchItemInput{
			f4dItem(t, clientTin, f4cVATFields),
		}), "f4d-checker")
	f1iAssertProblem(t, forbidden, http.StatusForbidden, "/roles", "role_missing")
	if after := f4dSnapshot(t, st); after != before {
		t.Fatalf("non-applicant batch changed state: before=%s after=%s", before, after)
	}

	items := []filing.SubmissionBatchItemInput{
		{ReturnType: "vat_monthly", PeriodStart: "2026-12-01"},
		{TIN: clientTin, PeriodStart: "2026-12-01"},
		{TIN: clientTin, ReturnType: "vat_monthly", PeriodStart: "not-a-date"},
		{TIN: "999999999", ReturnType: "vat_monthly", PeriodStart: "2026-12-01"},
		{TIN: unmandatedTin, ReturnType: "vat_monthly", PeriodStart: "2026-12-01"},
	}
	accepted := f4dDecodeBatch(t, f4dRequest(t, handler, f4cAgent(), http.MethodPost,
		filing.ReturnSubmissionBatchesPath, f4dBatchBody(t, items), "f4d-shape"),
		http.StatusAccepted)
	service := filing.NewSubmissionBatchService(st, f1iPack(t), f1iClock(), f1oTestOptions()...)
	if err := service.RunBatch(t.Context(), accepted.Reference); err != nil {
		t.Fatalf("RunBatch malformed shape: %v", err)
	}
	finished := f4dDecodeBatch(t, f4dRequest(t, handler, f4cAgent(), http.MethodGet,
		f4dBatchPath(accepted.Reference), "", ""), http.StatusOK)
	if finished.State != filing.SubmissionBatchStateCompleted ||
		finished.TotalCount != 5 || finished.AcceptedCount != 0 ||
		finished.RefusedCount != 5 {
		t.Fatalf("shape batch = %+v, want all five refused", finished)
	}
	var reasons string
	if err := st.QueryRow(t.Context(),
		`SELECT string_agg(reason, ',' ORDER BY position)
		 FROM submission_batch_item WHERE batch = $1`, accepted.Reference).
		Scan(&reasons); err != nil {
		t.Fatalf("read shape item reasons: %v", err)
	}
	if reasons != "required,required,wrong_type,not_found,not_found" {
		t.Fatalf("shape item reasons = %q", reasons)
	}
	if err := service.RunBatch(t.Context(), "submission-batch-missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("RunBatch missing error = %v, want not found", err)
	}
}
