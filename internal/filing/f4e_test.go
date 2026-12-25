package filing_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func f4eItemsPath(reference string) string {
	return f4dBatchPath(reference) + "/items"
}

func f4eDecodeItems(t *testing.T, rec *httptest.ResponseRecorder) []filing.SubmissionBatchItemView {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("items status = %d, want %d; body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("items Content-Type = %q, want application/json", got)
	}
	var items []filing.SubmissionBatchItemView
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode submission batch items: %v; body=%s", err, rec.Body.String())
	}
	return items
}

func f4eReceiptByReturn(t *testing.T, st *store.Store) map[string]string {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT "return", reference FROM filing_receipt`)
	if err != nil {
		t.Fatalf("read filing receipts: %v", err)
	}
	defer rows.Close()
	receipts := make(map[string]string)
	for rows.Next() {
		var ref, receipt string
		if err := rows.Scan(&ref, &receipt); err != nil {
			t.Fatalf("scan filing receipt: %v", err)
		}
		receipts[ref] = receipt
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate filing receipts: %v", err)
	}
	return receipts
}

func f4eAssertAcceptedItems(t *testing.T, items []filing.SubmissionBatchItemView,
	wantTINs []string, receipts map[string]string,
) {
	t.Helper()
	for index, item := range items[:8] {
		if item.Position != index || item.TIN != wantTINs[index] ||
			item.ReturnType != "vat_monthly" || item.PeriodStart != "2026-12-01" ||
			item.Outcome != filing.SubmissionBatchItemAccepted || item.Reason != "" ||
			len(item.Issues) != 0 || item.ResultingReturn == "" ||
			item.ResultingVersion != 1 {
			t.Fatalf("accepted item %d = %+v", index, item)
		}
		if item.ResultingReceipt == "" || item.ResultingReceipt != receipts[item.ResultingReturn] {
			t.Fatalf("accepted item %d receipt = %q, want %q",
				index, item.ResultingReceipt, receipts[item.ResultingReturn])
		}
	}
}

func f4eAssertRefusedItems(t *testing.T, items []filing.SubmissionBatchItemView,
	wantTINs []string,
) {
	t.Helper()
	for offset, item := range items[8:] {
		index := offset + 8
		if item.Position != index || item.TIN != wantTINs[index] ||
			item.ReturnType != "vat_monthly" || item.PeriodStart != "2026-12-01" ||
			item.Outcome != filing.SubmissionBatchItemRefused ||
			item.Reason != "mandate_scope_missing" ||
			item.ResultingReturn != "" || item.ResultingVersion != 0 ||
			item.ResultingReceipt != "" || len(item.Issues) != 1 ||
			item.Issues[0].Pointer != "/mandate" ||
			item.Issues[0].Reason != "mandate_scope_missing" ||
			item.Issues[0].Detail == "" {
			t.Fatalf("refused item %d = %+v", index, item)
		}
	}
}

func f4eRunTenItemBatch(t *testing.T) (http.Handler, *store.Store,
	[]filing.SubmissionBatchItemInput, string,
) {
	t.Helper()
	handler, st := f4dHandler(t)
	items := f4dTenItemInputs(t, st)
	accepted := f4dDecodeBatch(t, f4dRequest(t, handler, f4cAgent(), http.MethodPost,
		filing.ReturnSubmissionBatchesPath, f4dBatchBody(t, items), "f4e-ten"),
		http.StatusAccepted)
	daily := filing.NewDaily(st, f1iPack(t), f1iClock(),
		filing.WithDailyReceiptSigner(f1oFakeSigner{}))
	if err := daily.RunSubmissionBatches(t.Context()); err != nil {
		t.Fatalf("RunSubmissionBatches: %v", err)
	}
	return handler, st, items, accepted.Reference
}

func TestF4eListsTenItemOutcomesWithRefusalsAndReceipts(t *testing.T) {
	t.Parallel()
	handler, st, inputs, reference := f4eRunTenItemBatch(t)
	wantTINs := make([]string, 0, len(inputs))
	for _, input := range inputs {
		wantTINs = append(wantTINs, input.TIN)
	}
	receipts := f4eReceiptByReturn(t, st)
	if len(receipts) != 8 {
		t.Fatalf("filing receipts = %d, want 8", len(receipts))
	}

	before := f4dSnapshot(t, st)
	items := f4eDecodeItems(t, f4dRequest(t, handler, f4cAgent(), http.MethodGet,
		f4eItemsPath(reference), "", ""))
	if len(items) != 10 {
		t.Fatalf("items = %d, want 10", len(items))
	}
	f4eAssertAcceptedItems(t, items, wantTINs, receipts)
	f4eAssertRefusedItems(t, items, wantTINs)
	accepted := 0
	refused := 0
	for _, item := range items {
		switch item.Outcome {
		case filing.SubmissionBatchItemAccepted:
			accepted++
		case filing.SubmissionBatchItemRefused:
			refused++
		}
	}
	if accepted != 8 || refused != 2 {
		t.Fatalf("items = %d accepted / %d refused, want 8/2", accepted, refused)
	}
	complete := f4eDecodeItems(t, f4dRequest(t, handler, f4cAgent(), http.MethodGet,
		f4eItemsPath(reference)+"?complete=true", "", ""))
	if len(complete) != len(items) {
		t.Fatalf("complete items = %d, want %d", len(complete), len(items))
	}
	if after := f4dSnapshot(t, st); after != before {
		t.Fatalf("listing items changed state: before=%s after=%s", before, after)
	}
}

func f4eValidationScenario(t *testing.T) (http.Handler, *store.Store, string) {
	t.Helper()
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
		filing.ReturnSubmissionBatchesPath, f4dBatchBody(t, items), "f4e-validation"),
		http.StatusAccepted)
	service := filing.NewSubmissionBatchService(st, f1iPack(t), f1iClock(), f1oTestOptions()...)
	if err := service.RunBatch(t.Context(), accepted.Reference); err != nil {
		t.Fatalf("RunBatch: %v", err)
	}
	return handler, st, accepted.Reference
}

func f4eSingleValidationIssues(t *testing.T, st *store.Store, obligation string,
	badFields string,
) []api.FieldError {
	t.Helper()
	returns := filing.NewReturnHandler(st, f1iPack(t), f1iClock(), f1oTestOptions()...)
	opened := f1iDecodeReturn(t, f1iRequest(t, returns, f4cAgent(), http.MethodPost,
		"/api/v1/obligations/"+obligation+"/returns", ""), http.StatusCreated)
	f1iDecodeReturn(t, f1iRequest(t, returns, f4cAgent(), http.MethodPut,
		f1iDraftPath(opened.Reference), `{"revision":1,"fields":`+badFields+`}`),
		http.StatusOK)
	return f1jDecodeValidation(t, f1iRequest(t, returns, f4cAgent(), http.MethodPost,
		f1jValidationPath(opened.Reference), "")).Issues
}

func TestF4eValidationIssuesMatchSingleValidationEndpoint(t *testing.T) {
	t.Parallel()
	handler, st, reference := f4eValidationScenario(t)
	badFields := `{"box_01_std_sales":"250000.00","box_02_output_vat":"25000.00",` +
		`"box_03_input_vat":"9000.00","box_04_import_vat":"1000.00"}`
	validation := f4eSingleValidationIssues(t, st, "ob-2", badFields)
	if len(validation) != 1 || validation[0].Pointer != "/fields/box_05_net_tax_due" ||
		validation[0].Reason != "required" || validation[0].Detail == "" {
		t.Fatalf("single validation issues = %+v", validation)
	}

	items := f4eDecodeItems(t, f4dRequest(t, handler, f4cAgent(), http.MethodGet,
		f4eItemsPath(reference), "", ""))
	if len(items) != 2 {
		t.Fatalf("items = %d, want 2", len(items))
	}
	refused := items[1]
	if refused.Position != 1 || refused.Outcome != filing.SubmissionBatchItemRefused ||
		refused.Reason != validation[0].Reason || len(refused.Issues) != len(validation) {
		t.Fatalf("refused validation item = %+v", refused)
	}
	want := validation[0]
	want.Pointer = "/items/1" + want.Pointer
	if refused.Issues[0] != want {
		t.Fatalf("refused issues = %+v, want %+v", refused.Issues[0], want)
	}
}

func f4eSubmitPendingBatch(t *testing.T, handler http.Handler) string {
	t.Helper()
	accepted := f4dDecodeBatch(t, f4dRequest(t, handler, f4cAgent(), http.MethodPost,
		filing.ReturnSubmissionBatchesPath, f4dBatchBody(t, []filing.SubmissionBatchItemInput{
			f4dItem(t, "000000001", f4cVATFields),
		}), "f4e-pending"), http.StatusAccepted)
	return accepted.Reference
}

func f4eAssertItemsReadRefusals(t *testing.T, handler http.Handler, st *store.Store,
	reference string, before string,
) {
	t.Helper()
	otherAgent := auth.Principal{
		ID: "principal-agent-2", Roles: []auth.Role{auth.RoleApplicant},
	}
	cases := []struct {
		name    string
		actor   auth.Principal
		method  string
		target  string
		status  int
		pointer string
		reason  string
	}{
		{"another agent reads items", otherAgent, http.MethodGet,
			f4eItemsPath(reference), http.StatusNotFound, "", ""},
		{"unknown batch items", f4cAgent(), http.MethodGet,
			f4eItemsPath("submission-batch-missing"), http.StatusNotFound, "", ""},
		{"non-applicant reads items", f1eCheckerA(), http.MethodGet,
			f4eItemsPath(reference), http.StatusForbidden, "/roles", "role_missing"},
		{"delete items", f4cAgent(), http.MethodDelete,
			f4eItemsPath(reference), http.StatusMethodNotAllowed, "", ""},
		{"invalid complete query", f4cAgent(), http.MethodGet,
			f4eItemsPath(reference) + "?complete=maybe", http.StatusUnprocessableEntity,
			"/complete", "wrong_type"},
		{"complete pending items", f4cAgent(), http.MethodGet,
			f4eItemsPath(reference) + "?complete=true", http.StatusConflict,
			"/items", "batch_not_complete"},
	}
	for _, tc := range cases {
		rec := f4dRequest(t, handler, tc.actor, tc.method, tc.target, "", "")
		f1iAssertProblem(t, rec, tc.status, tc.pointer, tc.reason)
		if after := f4dSnapshot(t, st); after != before {
			t.Fatalf("%s changed state: before=%s after=%s", tc.name, before, after)
		}
	}
}

func f4eAssertPendingItems(t *testing.T, handler http.Handler, reference string) {
	t.Helper()
	items := f4eDecodeItems(t, f4dRequest(t, handler, f4cAgent(), http.MethodGet,
		f4eItemsPath(reference), "", ""))
	if len(items) != 1 {
		t.Fatalf("pending items = %d, want 1", len(items))
	}
	item := items[0]
	if item.Position != 0 || item.TIN != "000000001" || item.ReturnType != "vat_monthly" ||
		item.PeriodStart != "2026-12-01" || item.Outcome != filing.SubmissionBatchItemPending ||
		item.Reason != "" || len(item.Issues) != 0 || item.ResultingReturn != "" ||
		item.ResultingVersion != 0 || item.ResultingReceipt != "" {
		t.Fatalf("pending item = %+v", item)
	}
	explicit := f4eDecodeItems(t, f4dRequest(t, handler, f4cAgent(), http.MethodGet,
		f4eItemsPath(reference)+"?complete=false", "", ""))
	if len(explicit) != 1 || !reflect.DeepEqual(explicit[0], item) {
		t.Fatalf("complete=false items = %+v, want %+v", explicit, item)
	}
}

func TestF4eBatchFiftyItemsWithTwoRefused(t *testing.T) {
	t.Parallel()
	handler, st := f4dHandler(t)
	items := make([]filing.SubmissionBatchItemInput, 0, 50)
	for index := 1; index <= 50; index++ {
		tin := f4dSeedClient(t, st, index)
		client := "taxpayer-" + tin
		switch {
		case index <= 48:
			f4dSeedMandateFor(t, st, fmt.Sprintf("mandate-%d", index), client,
				filing.MandateStateAccepted, filing.MandateActionFileReturn)
		case index == 49:
			f4dSeedMandateFor(t, st, "mandate-49", client,
				filing.MandateStateAccepted, filing.MandateActionReadObligations)
		default:
			f4dSeedMandateFor(t, st, "mandate-50", client,
				filing.MandateStateRevoked, filing.MandateActionFileReturn)
		}
		items = append(items, f4dItem(t, tin, f4cVATFields))
	}
	accepted := f4dDecodeBatch(t, f4dRequest(t, handler, f4cAgent(), http.MethodPost,
		filing.ReturnSubmissionBatchesPath, f4dBatchBody(t, items), "f4e-fifty"),
		http.StatusAccepted)
	service := filing.NewSubmissionBatchService(st, f1iPack(t), f1iClock(), f1oTestOptions()...)
	if err := service.RunBatch(t.Context(), accepted.Reference); err != nil {
		t.Fatalf("RunBatch fifty: %v", err)
	}
	finished := f4dDecodeBatch(t, f4dRequest(t, handler, f4cAgent(), http.MethodGet,
		f4dBatchPath(accepted.Reference), "", ""), http.StatusOK)
	if finished.State != filing.SubmissionBatchStateCompleted ||
		finished.TotalCount != 50 || finished.AcceptedCount != 48 ||
		finished.RefusedCount != 2 {
		t.Fatalf("fifty item batch = %+v", finished)
	}
	outcomes := f4eDecodeItems(t, f4dRequest(t, handler, f4cAgent(), http.MethodGet,
		f4eItemsPath(accepted.Reference)+"?complete=true", "", ""))
	if len(outcomes) != 50 {
		t.Fatalf("fifty item outcomes = %d, want 50", len(outcomes))
	}
	for index, item := range outcomes {
		wantOutcome := filing.SubmissionBatchItemAccepted
		wantReason := ""
		if index >= 48 {
			wantOutcome = filing.SubmissionBatchItemRefused
			wantReason = "mandate_scope_missing"
		}
		if item.Position != index || item.Outcome != wantOutcome || item.Reason != wantReason {
			t.Fatalf("fifty item %d = %+v", index, item)
		}
	}
	for _, check := range []struct {
		query string
		want  int64
	}{
		{`SELECT count(*) FROM return_version`, 48},
		{`SELECT count(*) FROM filing_receipt`, 48},
		{`SELECT count(*) FROM submission_batch_item WHERE outcome = 'accepted'`, 48},
		{`SELECT count(*) FROM submission_batch_item WHERE outcome = 'refused'`, 2},
	} {
		if got := f1sCount(t, st, check.query); got != check.want {
			t.Fatalf("%s = %d, want %d", check.query, got, check.want)
		}
	}
}

func TestF4eBatchItemBootstrappingViewRefusedRegistrationViewNotReady(t *testing.T) {
	t.Parallel()
	handler, st := f4dHandler(t)
	tin := f4dSeedClient(t, st, 1)
	f4dSeedMandateFor(t, st, "mandate-1", "taxpayer-"+tin,
		filing.MandateStateAccepted, filing.MandateActionFileReturn)
	if _, err := st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2 WHERE tin = $1`,
		tin, filing.ViewBootstrapping); err != nil {
		t.Fatalf("mark registration view bootstrapping: %v", err)
	}
	accepted := f4dDecodeBatch(t, f4dRequest(t, handler, f4cAgent(), http.MethodPost,
		filing.ReturnSubmissionBatchesPath,
		f4dBatchBody(t, []filing.SubmissionBatchItemInput{
			f4dItem(t, tin, f4cVATFields),
		}), "f4e-view"), http.StatusAccepted)
	service := filing.NewSubmissionBatchService(st, f1iPack(t), f1iClock(), f1oTestOptions()...)
	if err := service.RunBatch(t.Context(), accepted.Reference); err != nil {
		t.Fatalf("RunBatch bootstrapping: %v", err)
	}
	before := f4dSnapshot(t, st)
	items := f4eDecodeItems(t, f4dRequest(t, handler, f4cAgent(), http.MethodGet,
		f4eItemsPath(accepted.Reference), "", ""))
	if len(items) != 1 || items[0].Outcome != filing.SubmissionBatchItemRefused ||
		items[0].Reason != "registration_view_not_ready" || len(items[0].Issues) != 1 ||
		items[0].Issues[0].Pointer != "/registration_reference" ||
		items[0].Issues[0].Reason != "registration_view_not_ready" ||
		items[0].ResultingReturn != "" {
		t.Fatalf("bootstrapping item = %+v", items)
	}
	if got := f1sCount(t, st, `SELECT count(*) FROM return_version`); got != 0 {
		t.Fatalf("return_version rows = %d, want 0", got)
	}
	if after := f4dSnapshot(t, st); after != before {
		t.Fatalf("reading bootstrapping item changed state: before=%s after=%s", before, after)
	}
}

func TestF4eScopesItemsReadAndRequiresCompleteResult(t *testing.T) {
	t.Parallel()
	handler, st := f4dHandler(t)
	f4dSeedTenItemClient(t, st, 1)
	reference := f4eSubmitPendingBatch(t, handler)
	before := f4dSnapshot(t, st)
	f4eAssertItemsReadRefusals(t, handler, st, reference, before)
	f4eAssertPendingItems(t, handler, reference)
	if after := f4dSnapshot(t, st); after != before {
		t.Fatalf("pending item reads changed state: before=%s after=%s", before, after)
	}
}

func TestF4eNilServiceListItemsRefused(t *testing.T) {
	t.Parallel()
	service := filing.NewSubmissionBatchService(nil, nil, nil)
	if _, err := service.ListItems(t.Context(), f4cAgent(), "submission-batch-x", false); err == nil {
		t.Fatal("nil batch service ListItems succeeded")
	}
}
