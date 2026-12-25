package filing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const f4dInternalVATFields = `{"box_01_std_sales":"250000.00","box_02_output_vat":"25000.00",` +
	`"box_03_input_vat":"9000.00","box_04_import_vat":"1000.00","box_05_net_tax_due":"15000.00"}`

type f4dInternalSigner struct{}

func (f4dInternalSigner) SignReceipt(in ReceiptSigningInput) (SignedReceipt, error) {
	serial := "CLRECEIPT-" + strings.NewReplacer(":", "-", "/", "-").Replace(in.IssuanceKey)
	return SignedReceipt{Serial: serial, Credential: "signed-" + in.Digest}, nil
}

func f4dInternalSeedClient(t *testing.T, st *store.Store, index int, now time.Time) string {
	t.Helper()
	tin := fmt.Sprintf("%09d", index)
	taxpayer := "taxpayer-" + tin
	registration := fmt.Sprintf("typereg-%d", index)
	obligation := fmt.Sprintf("ob-%d", index)
	if _, err := st.Exec(t.Context(),
		`INSERT INTO registration_view
		 (registration_reference, taxpayer_reference, tin, tax_type, office, segment,
		  owner_principal, parent_state, state, effective_start, frequency,
		  fiscal_year_end, view_state, revision)
		 VALUES ($1, $2, $3, 'vat', 'A', 'small', $4, 'active', 'active', '2026-12-15',
		         'monthly', '12-31', $5, 1)`,
		registration, taxpayer, tin, fmt.Sprintf("principal-owner-%d", index), ViewReady); err != nil {
		t.Fatalf("insert registration view %d: %v", index, err)
	}
	if _, err := st.Exec(t.Context(),
		`INSERT INTO obligation
		 (reference, registration_reference, return_type, period_start, period_end,
		  opens_on, statutory_due_date, effective_due_date, extended_due_date,
		  state, filed_return, revision)
		 VALUES ($1, $2, 'vat_monthly', '2026-12-01', '2027-01-01', '2027-01-01',
		         '2027-01-20', '2027-02-20', '', 'open', '', 1)`,
		obligation, registration); err != nil {
		t.Fatalf("insert obligation %d: %v", index, err)
	}
	mandate := fmt.Sprintf("mandate-%d", index)
	if _, err := st.Exec(t.Context(),
		`INSERT INTO mandate_view
		 (mandate_reference, client_reference, representative_reference,
		  representative_principal, valid_from, valid_until, state, ended_at,
		  revision, updated_at)
		 VALUES ($1, $2, 'taxpayer-rep', 'principal-agent', '2027-01-01',
		         '2027-02-01', $3, NULL, 1, $4)`,
		mandate, taxpayer, MandateStateAccepted, now); err != nil {
		t.Fatalf("insert mandate %d: %v", index, err)
	}
	if _, err := st.Exec(t.Context(),
		`INSERT INTO mandate_view_scope (mandate_reference, action, tax_type)
		 VALUES ($1, $2, 'vat')`, mandate, MandateActionFileReturn); err != nil {
		t.Fatalf("insert mandate scope %d: %v", index, err)
	}
	return tin
}

func f4dInternalFields(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(f4dInternalVATFields), &fields); err != nil {
		t.Fatalf("decode fields: %v", err)
	}
	return fields
}

func f4dInternalItems(t *testing.T, st *store.Store, now time.Time) []SubmissionBatchItemInput {
	t.Helper()
	fields := f4dInternalFields(t)
	items := make([]SubmissionBatchItemInput, 0, 10)
	for index := 1; index <= 10; index++ {
		tin := f4dInternalSeedClient(t, st, index, now)
		items = append(items, SubmissionBatchItemInput{
			TIN: tin, ReturnType: "vat_monthly", PeriodStart: "2026-12-01", Fields: fields,
		})
	}
	return items
}

func f4dInternalSubmitTen(t *testing.T) (*store.Store, *SubmissionBatchService,
	auth.Principal, string,
) {
	t.Helper()
	st := openF3cInternalFilingStore(t)
	now := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	fixed := clock.NewFixedClock(now)
	pack, err := countrypack.Default(fixed)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	actor := auth.Principal{ID: "principal-agent", Roles: []auth.Role{auth.RoleApplicant}}
	service := NewSubmissionBatchService(st, pack, fixed, WithReceiptSigner(f4dInternalSigner{}))
	accepted, err := service.SubmitBatch(t.Context(), actor,
		SubmissionBatchInput{Items: f4dInternalItems(t, st, now)})
	if err != nil {
		t.Fatalf("SubmitBatch: %v", err)
	}
	return st, service, actor, accepted.Reference
}

func f4dInternalAssertMidway(t *testing.T, st *store.Store, service *SubmissionBatchService,
	actor auth.Principal, reference string,
) {
	t.Helper()
	mid, err := service.GetBatch(t.Context(), actor, reference)
	if err != nil {
		t.Fatalf("GetBatch mid-way: %v", err)
	}
	if mid.State != SubmissionBatchStateProcessing || mid.TotalCount != 10 ||
		mid.AcceptedCount != 5 || mid.RefusedCount != 0 {
		t.Fatalf("mid-way batch = %+v, want five accepted and five pending", mid)
	}
	if got := f4dInternalCount(t, st,
		`SELECT count(*) FROM submission_batch_item
		 WHERE batch = $1 AND outcome = $2`, reference,
		SubmissionBatchItemPending); got != 5 {
		t.Fatalf("pending items mid-way = %d, want 5", got)
	}
	if got := f4dInternalCount(t, st, `SELECT count(*) FROM return_version`); got != 5 {
		t.Fatalf("return_version rows mid-way = %d, want 5", got)
	}
}

func f4dInternalAssertFinalCounts(t *testing.T, st *store.Store) {
	t.Helper()
	checks := []struct {
		name  string
		query string
		args  []any
		want  int64
	}{
		{"return versions", `SELECT count(*) FROM return_version`, nil, 10},
		{"duplicate returns", `SELECT count(*) FROM (
			SELECT "return" FROM return_version GROUP BY "return" HAVING count(*) > 1) d`, nil, 0},
		{"receipts", `SELECT count(*) FROM filing_receipt`, nil, 10},
		{"assessments", `SELECT count(*) FROM assessment`, nil, 10},
		{"handoffs", `SELECT count(*) FROM liability_handoff`, nil, 10},
		{"submitted events", `SELECT count(*) FROM outbox WHERE event_type = $1`,
			[]any{EventType(ActionReturnSubmitted)}, 10},
	}
	for _, check := range checks {
		if got := f4dInternalCount(t, st, check.query, check.args...); got != check.want {
			t.Fatalf("%s = %d, want %d", check.name, got, check.want)
		}
	}
}

func f4dInternalAssertFinalItems(t *testing.T, st *store.Store, reference string) {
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
			[]any{reference, SubmissionBatchItemAccepted}, 10},
		{"distinct derived idempotency keys",
			`SELECT count(DISTINCT idempotency_key) FROM submission_batch_item
			 WHERE batch = $1`, []any{reference}, 10},
	}
	for _, check := range checks {
		if got := f4dInternalCount(t, st, check.query, check.args...); got != check.want {
			t.Fatalf("%s = %d, want %d", check.name, got, check.want)
		}
	}
}

func f4dInternalAssertJobRun(t *testing.T, st *store.Store, reference string) {
	t.Helper()
	var progress int64
	var completed bool
	if err := st.QueryRow(t.Context(),
		`SELECT progress, completed_at IS NOT NULL FROM job_run
		 WHERE job = $1 AND scope = $2`,
		SubmissionBatchJob, reference).Scan(&progress, &completed); err != nil {
		t.Fatalf("read job run: %v", err)
	}
	if progress != 10 || !completed {
		t.Fatalf("job run = progress %d completed %v, want 10/true", progress, completed)
	}
}

func f4dInternalAssertFinal(t *testing.T, st *store.Store, service *SubmissionBatchService,
	actor auth.Principal, reference string,
) {
	t.Helper()
	final, err := service.GetBatch(t.Context(), actor, reference)
	if err != nil {
		t.Fatalf("GetBatch final: %v", err)
	}
	if final.State != SubmissionBatchStateCompleted || final.TotalCount != 10 ||
		final.AcceptedCount != 10 || final.RefusedCount != 0 {
		t.Fatalf("final batch = %+v, want ten accepted", final)
	}
	f4dInternalAssertFinalCounts(t, st)
	f4dInternalAssertFinalItems(t, st, reference)
	f4dInternalAssertJobRun(t, st, reference)
}

func TestF4dBatchJobResumesAfterStopWithoutFilingTwice(t *testing.T) {
	t.Parallel()
	st, service, actor, reference := f4dInternalSubmitTen(t)
	stopErr := errors.New("stopped after five items")
	service.afterItem = func(_ context.Context, _ string, position int) error {
		if position == 4 {
			return stopErr
		}
		return nil
	}
	if err := service.RunBatch(t.Context(), reference); !errors.Is(err, stopErr) {
		t.Fatalf("first RunBatch error = %v, want stop error", err)
	}
	f4dInternalAssertMidway(t, st, service, actor, reference)
	service.afterItem = nil
	if err := service.RunBatch(t.Context(), reference); err != nil {
		t.Fatalf("resume RunBatch: %v", err)
	}
	f4dInternalAssertFinal(t, st, service, actor, reference)
}

func f4dInternalCount(t *testing.T, st *store.Store, query string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := st.QueryRow(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatalf("count query %q: %v", query, err)
	}
	return count
}

func TestF4dBatchItemFieldValidation(t *testing.T) {
	t.Parallel()
	missing := validateSubmissionBatchItemFields(submissionBatchItemRecord{position: 2})
	if missing == nil || missing.reason != reasonFieldRequired || len(missing.issues) != 3 {
		t.Fatalf("missing item refusal = %+v", missing)
	}
	if missing.issues[0].Pointer != "/items/2/tin" ||
		missing.issues[1].Pointer != "/items/2/return_type" ||
		missing.issues[2].Pointer != "/items/2/period_start" {
		t.Fatalf("missing item pointers = %+v", missing.issues)
	}
	valid := submissionBatchItemRecord{
		position: 0, clientTIN: "000000001", returnType: "vat_monthly",
		periodStart: "2026-12-01",
	}
	if got := validateSubmissionBatchItemFields(valid); got != nil {
		t.Fatalf("valid item refusal = %+v", got)
	}
	badDate := valid
	badDate.periodStart = "not-a-date"
	if got := validateSubmissionBatchItemFields(badDate); got == nil ||
		got.reason != reasonFieldWrongType || len(got.issues) != 1 {
		t.Fatalf("bad date refusal = %+v", got)
	}
}

func TestF4dBatchIssuePrefixAndRefusalClassification(t *testing.T) {
	t.Parallel()
	prefixed := prefixSubmissionBatchIssues([]api.FieldError{
		{Pointer: "/fields/a", Reason: "r1", Detail: "d1"},
		{Pointer: "", Reason: "r2"},
		{Pointer: "/", Reason: "r3"},
		{Pointer: "rel", Reason: "r4"},
	}, 3)
	wantPointers := []string{"/items/3/fields/a", "/items/3", "/items/3", "/items/3/rel"}
	for index, want := range wantPointers {
		if prefixed[index].Pointer != want || prefixed[index].Reason == "" {
			t.Fatalf("prefixed[%d] = %+v, want pointer %s", index, prefixed[index], want)
		}
	}
	if got := prefixSubmissionBatchIssues(nil, 0); len(got) != 0 {
		t.Fatalf("empty issues prefixed = %+v", got)
	}
	refusal, ok := classifySubmissionBatchRefusal(&ReturnValidationError{}, 1)
	if !ok || refusal == nil || refusal.reason != "invalid" {
		t.Fatalf("empty validation refusal = %+v, %v", refusal, ok)
	}
	if refusal, ok := classifySubmissionBatchRefusal(errors.New("other"), 1); ok || refusal != nil {
		t.Fatalf("plain error refusal = %+v, %v", refusal, ok)
	}
}

func TestF4dBatchItemInsertRejectsInvalidJSON(t *testing.T) {
	t.Parallel()
	badItem := SubmissionBatchItemInput{
		Fields: map[string]json.RawMessage{"box_01_std_sales": json.RawMessage("{")},
	}
	if err := insertSubmissionBatchItem(t.Context(), nil, "batch-x", 0, badItem); err == nil {
		t.Fatal("insertSubmissionBatchItem accepted invalid raw JSON")
	}
}

func TestF4eBatchJudgesItemMandateWhenAccepted(t *testing.T) {
	t.Parallel()
	st := openF3cInternalFilingStore(t)
	now := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	fixed := clock.NewFixedClock(now)
	pack, err := countrypack.Default(fixed)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	actor := auth.Principal{ID: "principal-agent", Roles: []auth.Role{auth.RoleApplicant}}
	service := NewSubmissionBatchService(st, pack, fixed, WithReceiptSigner(f4dInternalSigner{}))
	first := f4dInternalSeedClient(t, st, 1, now)
	second := f4dInternalSeedClient(t, st, 2, now)
	fields := f4dInternalFields(t)
	accepted, err := service.SubmitBatch(t.Context(), actor, SubmissionBatchInput{
		Items: []SubmissionBatchItemInput{
			{TIN: first, ReturnType: "vat_monthly", PeriodStart: "2026-12-01", Fields: fields},
			{TIN: second, ReturnType: "vat_monthly", PeriodStart: "2026-12-01", Fields: fields},
		},
	})
	if err != nil {
		t.Fatalf("SubmitBatch: %v", err)
	}
	service.afterItem = func(ctx context.Context, _ string, position int) error {
		if position != 0 {
			return nil
		}
		_, err := st.Exec(ctx,
			`UPDATE mandate_view SET state = $2, ended_at = $3
			 WHERE mandate_reference = $1`,
			"mandate-2", MandateStateRevoked, now)
		return err
	}
	if err := service.RunBatch(t.Context(), accepted.Reference); err != nil {
		t.Fatalf("RunBatch: %v", err)
	}
	items, err := service.ListItems(t.Context(), actor, accepted.Reference, true)
	if err != nil {
		t.Fatalf("ListItems: %v", err)
	}
	if len(items) != 2 || items[0].Outcome != SubmissionBatchItemAccepted ||
		items[1].Outcome != SubmissionBatchItemRefused ||
		items[1].Reason != "mandate_scope_missing" ||
		len(items[1].Issues) != 1 ||
		items[1].Issues[0].Reason != "mandate_scope_missing" {
		t.Fatalf("revoked mid-batch items = %+v", items)
	}
	if got := f4dInternalCount(t, st, `SELECT count(*) FROM return_version`); got != 1 {
		t.Fatalf("return_version rows = %d, want 1", got)
	}
}

func TestF4eDecodeBatchItemIssues(t *testing.T) {
	t.Parallel()
	for _, raw := range [][]byte{nil, {}, []byte("[]"), []byte("null")} {
		issues, err := decodeSubmissionBatchItemIssues(raw)
		if err != nil || len(issues) != 0 {
			t.Fatalf("decode %q = %+v, %v; want empty issues", raw, issues, err)
		}
	}
	issues, err := decodeSubmissionBatchItemIssues([]byte(
		`[{"pointer":"/items/1/fields/a","reason":"required","detail":"missing"}]`))
	if err != nil || len(issues) != 1 || issues[0].Pointer != "/items/1/fields/a" ||
		issues[0].Reason != "required" || issues[0].Detail != "missing" {
		t.Fatalf("decoded issues = %+v, %v", issues, err)
	}
	if _, err := decodeSubmissionBatchItemIssues([]byte("{")); err == nil {
		t.Fatal("decode malformed issues succeeded")
	}
}
