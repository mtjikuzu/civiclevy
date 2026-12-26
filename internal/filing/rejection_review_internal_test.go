package filing

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestF7lCounterToleranceBoundary(t *testing.T) {
	t.Parallel()
	pack, err := countrypack.Default(clock.NewFixedClock(time.Date(2027, 1, 5, 0, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	const start = "2026-12-01"
	def, ok := pack.ReturnDefinition("vat_monthly", start)
	if !ok {
		t.Fatal("missing VAT definition")
	}
	for _, tc := range []struct {
		total               int
		outcome             string
		issues, corrections int
	}{
		{1499900, AssessmentOutcomeCorrected, 0, 1},
		{1499899, AssessmentOutcomeFailed, 1, 0},
		{1500000, AssessmentOutcomePassed, 0, 0},
	} {
		content := fmt.Sprintf(`{"fields":{"box_01_std_sales":25000000,"box_02_output_vat":2500000,
   "box_03_input_vat":900000,"box_04_import_vat":100000,"box_05_net_tax_due":%d}}`, tc.total)
		input, err := computeAssessmentWithPack(pack, def, assessmentVersionRecord{
			channel: ReturnChannelCounter, content: []byte(content), periodStart: start,
		}, time.Time{})
		if err != nil || input.view.Outcome != tc.outcome || len(input.view.Issues) != tc.issues || len(input.corrections) != tc.corrections {
			t.Fatalf("counter total %d = %+v, %v", tc.total, input.view, err)
		}
	}
}

func TestF7lReviewStopsOnIssueAndVersionStorageFailures(t *testing.T) {
	t.Parallel()
	failure := errors.New("storage unavailable")
	ctx := t.Context()
	r := assessmentVersionRecord{returnRef: "capture", versionNo: 1}
	in := assessmentInput{view: AssessmentView{Issues: []AssessmentIssue{{Reason: reasonFieldRequired}}}}
	tx := &f1sStubTx{exec: f1sExecFailingAt(1, failure)}
	if err := openRejectionReview(ctx, tx, nil, r, in); !errors.Is(err, failure) || tx.rows != 0 {
		t.Fatalf("issue failure should stop before transition: %v", err)
	}
	record := f2mInternalRowFunc(f2mInternalVersionRow(amendmentReviewVersionRecord{returnRef: r.returnRef, versionNo: 1}))
	broken := f2mInternalErrorRow(failure)
	for _, tx := range []*f1sStubTx{f2mInternalTx(broken), f2mInternalTx(record, broken)} {
		if err := openRejectionReview(ctx, tx, nil, r, in); !errors.Is(err, failure) {
			t.Fatalf("version failure = %v", err)
		}
	}
	if err := openRejectionReview(ctx, f2mInternalTx(), nil, r, in); err == nil {
		t.Fatal("accepted a missing version")
	}
	if _, err := loadAssessmentIssues(ctx, f2mInternalTx(broken), r.returnRef, 1); !errors.Is(err, failure) {
		t.Fatalf("issue read failure = %v", err)
	}
	empty := f1pFakeQueryer{row: f1pFakeRow{scan: func(...any) error { return nil }}}
	if _, err := loadAssessmentIssues(ctx, empty, r.returnRef, 1); err == nil {
		t.Fatal("accepted a failed assessment without issues")
	}
}

func TestF7lCannotReplaceChangedCapture(t *testing.T) {
	t.Parallel()
	row := f2mInternalRowFunc(f2mInternalRow{values: []any{"review", 2, 2}})
	conflict := f2mInternalErrorRow(pgx.ErrNoRows)
	updated := f2mInternalRowFunc(f2mInternalRow{values: []any{3}})
	history := f2mInternalRowFunc(f2mInternalRow{values: []any{3}})
	record := returnSubmissionRecord{hasDraft: true}
	record.draft.BasedOnVersion = 1
	for _, tx := range []*f1sStubTx{
		f2mInternalTx(f2mInternalErrorRow(errors.New("lock failed"))),
		f2mInternalTx(row, conflict),
		f2mInternalTx(row, updated, history, conflict),
	} {
		if changed, err := replaceSentBackCapture(t.Context(), tx, record, auth.Principal{ID: "filer"}, returnSubmissionCommand{}); err == nil || changed {
			t.Fatalf("replacement = %v, %v", changed, err)
		}
	}
}
