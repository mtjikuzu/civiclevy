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

func TestF4dBatchJobResumesAfterStopWithoutFilingTwice(t *testing.T) {
	t.Parallel()
	st := openF3cInternalFilingStore(t)
	now := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	fixed := clock.NewFixedClock(now)
	pack, err := countrypack.Default(fixed)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(f4dInternalVATFields), &fields); err != nil {
		t.Fatalf("decode fields: %v", err)
	}
	items := make([]SubmissionBatchItemInput, 0, 10)
	for index := 1; index <= 10; index++ {
		tin := f4dInternalSeedClient(t, st, index, now)
		items = append(items, SubmissionBatchItemInput{
			TIN: tin, ReturnType: "vat_monthly", PeriodStart: "2026-12-01", Fields: fields,
		})
	}
	actor := auth.Principal{ID: "principal-agent", Roles: []auth.Role{auth.RoleApplicant}}
	service := NewSubmissionBatchService(st, pack, fixed, WithReceiptSigner(f4dInternalSigner{}))
	accepted, err := service.SubmitBatch(t.Context(), actor, SubmissionBatchInput{Items: items})
	if err != nil {
		t.Fatalf("SubmitBatch: %v", err)
	}
	stopErr := errors.New("stopped after five items")
	service.afterItem = func(_ context.Context, _ string, position int) error {
		if position == 4 {
			return stopErr
		}
		return nil
	}
	if err := service.RunBatch(t.Context(), accepted.Reference); !errors.Is(err, stopErr) {
		t.Fatalf("first RunBatch error = %v, want stop error", err)
	}
	mid, err := service.GetBatch(t.Context(), actor, accepted.Reference)
	if err != nil {
		t.Fatalf("GetBatch mid-way: %v", err)
	}
	if mid.State != SubmissionBatchStateProcessing || mid.TotalCount != 10 ||
		mid.AcceptedCount != 5 || mid.RefusedCount != 0 {
		t.Fatalf("mid-way batch = %+v, want five accepted and five pending", mid)
	}
	if got := f4dInternalCount(t, st,
		`SELECT count(*) FROM submission_batch_item
		 WHERE batch = $1 AND outcome = $2`, accepted.Reference,
		SubmissionBatchItemPending); got != 5 {
		t.Fatalf("pending items mid-way = %d, want 5", got)
	}
	if got := f4dInternalCount(t, st, `SELECT count(*) FROM return_version`); got != 5 {
		t.Fatalf("return_version rows mid-way = %d, want 5", got)
	}

	service.afterItem = nil
	if err := service.RunBatch(t.Context(), accepted.Reference); err != nil {
		t.Fatalf("resume RunBatch: %v", err)
	}
	final, err := service.GetBatch(t.Context(), actor, accepted.Reference)
	if err != nil {
		t.Fatalf("GetBatch final: %v", err)
	}
	if final.State != SubmissionBatchStateCompleted || final.TotalCount != 10 ||
		final.AcceptedCount != 10 || final.RefusedCount != 0 {
		t.Fatalf("final batch = %+v, want ten accepted", final)
	}
	for _, check := range []struct {
		name  string
		query string
	}{
		{"return versions", `SELECT count(*) FROM return_version`},
		{"duplicate returns", `SELECT count(*) FROM (
			SELECT "return" FROM return_version GROUP BY "return" HAVING count(*) > 1) d`},
		{"receipts", `SELECT count(*) FROM filing_receipt`},
		{"assessments", `SELECT count(*) FROM assessment`},
		{"handoffs", `SELECT count(*) FROM liability_handoff`},
		{"submitted events", `SELECT count(*) FROM outbox WHERE event_type = $1`},
	} {
		args := []any{}
		want := int64(10)
		if check.name == "duplicate returns" {
			want = 0
		}
		if check.name == "submitted events" {
			args = append(args, EventType(ActionReturnSubmitted))
		}
		if got := f4dInternalCount(t, st, check.query, args...); got != want {
			t.Fatalf("%s = %d, want %d", check.name, got, want)
		}
	}
	if got := f4dInternalCount(t, st,
		`SELECT count(*) FROM submission_batch_item
		 WHERE batch = $1 AND outcome = $2`, accepted.Reference,
		SubmissionBatchItemAccepted); got != 10 {
		t.Fatalf("accepted items = %d, want 10", got)
	}
	if got := f4dInternalCount(t, st,
		`SELECT count(DISTINCT idempotency_key) FROM submission_batch_item
		 WHERE batch = $1`, accepted.Reference); got != 10 {
		t.Fatalf("distinct derived idempotency keys = %d, want 10", got)
	}
	var progress int64
	var completed bool
	if err := st.QueryRow(t.Context(),
		`SELECT progress, completed_at IS NOT NULL FROM job_run
		 WHERE job = $1 AND scope = $2`,
		SubmissionBatchJob, accepted.Reference).Scan(&progress, &completed); err != nil {
		t.Fatalf("read job run: %v", err)
	}
	if progress != 10 || !completed {
		t.Fatalf("job run = progress %d completed %v, want 10/true", progress, completed)
	}
}

func f4dInternalCount(t *testing.T, st *store.Store, query string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := st.QueryRow(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatalf("count query %q: %v", query, err)
	}
	return count
}

func TestF4dBatchItemShapeAndRefusalHelpers(t *testing.T) {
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
	badItem := SubmissionBatchItemInput{
		Fields: map[string]json.RawMessage{"box_01_std_sales": json.RawMessage("{")},
	}
	if err := insertSubmissionBatchItem(t.Context(), nil, "batch-x", 0, badItem); err == nil {
		t.Fatal("insertSubmissionBatchItem accepted invalid raw JSON")
	}
}
