package filing_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestF7mCaptureCommitsWithDraftDiscardAndCorrectsOnce(t *testing.T) {
	t.Parallel()
	handler, st := f1yScenario(t)
	draft := f1lPrepareCleanDraft(t, handler)
	const stamp = "2027-01-02"
	if _, err := st.Exec(t.Context(), `UPDATE obligation SET state='filed', first_filed_on=$1 WHERE reference='ob-1'`, stamp); err != nil {
		t.Fatal(err)
	}
	pack := f1iPack(t)
	svc := filing.NewReturnService(st, pack, f1iClock())
	var content filing.ReturnDraftContent
	if err := json.Unmarshal([]byte(f5gFieldsWithinTolerance), &content.Fields); err != nil {
		t.Fatal(err)
	}
	submit := func(ctx context.Context, tx pgx.Tx) error {
		ref, version, err := svc.SubmitCaptured(ctx, tx, auth.Principal{ID: f7lCapture}, draft.Obligation, stamp, content)
		if err == nil && (ref != draft.Reference || version != 1) {
			return errors.New("capture did not reuse the draft return as version one")
		}
		return err
	}
	f7mCommitOnce(t, st, submit)
	assessment := filing.NewAssessmentService(st, pack, f1iClock())
	for range 2 {
		assessment.AfterSubmission(t.Context(), draft.Reference, 1)
	}
	f5gAssertAssessments(t, handler, draft.Reference)
	f5gAssertVersionHistories(t, handler, draft.Reference)
	f5gAssertCorrectionItem(t, st, draft.Reference, 2, 1499950, 1500000, -50)
	for _, action := range []string{filing.ActionFilingDraftDiscarded, filing.ActionReturnSubmitted} {
		if count := f1pCount(t, st, `SELECT count(*) FROM outbox WHERE event_type=$1`, filing.EventType(action)); count != 1 {
			t.Fatalf("%s events = %d, want 1", action, count)
		}
	}
	versions := f1lDecodeVersions(t, f1iRequest(t, handler, f1eOwner1(), http.MethodGet, f1lVersionsPath(draft.Reference), ""))
	if len(versions) != 2 || f1pCount(t, st, `SELECT count(*) FROM liability_handoff`) != 1 {
		t.Fatal("expected two versions and one handoff")
	}
	for _, v := range versions {
		if v.FiledOn != stamp || v.Channel != filing.ReturnChannelCounter {
			t.Fatalf("correction lost counter filing facts: %+v", v)
		}
	}
}

func TestF7mCaptureWithoutDraftUsesOrdinaryDigest(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, f1sRegistration)
	f1iSeedObligation(t, st, f1sRegistration, "ob-1", f1sPeriodStart, f1sPeriodEnd, "filed")
	svc := filing.NewReturnService(st, f1iPack(t), f1iClock())
	var content filing.ReturnDraftContent
	if err := json.Unmarshal([]byte(f1jCleanDraft), &content.Fields); err != nil {
		t.Fatal(err)
	}
	ref := f7mSubmit(t, st, svc, content)
	v := f1lDecodeVersion(t, f1iRequest(t, handler, f1eOwner1(), http.MethodGet, f1lVersionPath(ref, 1), ""), http.StatusOK)
	if v.Digest != f1lExpectedDigest(t) || v.State != filing.ReturnStateSubmitted || v.SubmittedBy != f7lCapture ||
		f1pCount(t, st, `SELECT count(*) FROM outbox WHERE event_type=$1`, filing.EventType(filing.ActionFilingDraftDiscarded)) != 0 {
		t.Fatalf("capture without draft = %+v", v)
	}
}

func TestF7mMissingScheduleKeyReachesReviewWithAllRows(t *testing.T) {
	t.Parallel()
	pack := f1iPack(t)
	for i := range pack.Filing.Definitions {
		def := &pack.Filing.Definitions[i]
		if def.ReturnType == "vat_monthly" {
			def.Schedules = []countrypack.ReturnSchedule{{Code: "items", RowKey: "code", MaxRows: 10, Columns: []countrypack.ReturnColumn{
				{ID: "code", Type: countrypack.FieldTypeText, Required: true}, {ID: "price", Type: countrypack.FieldTypeMoney},
			}}}
		}
	}
	st := openFilingTestStore(t)
	f1iSeedRegistration(t, st, f1sRegistration)
	f1iSeedObligation(t, st, f1sRegistration, "ob-1", f1sPeriodStart, f1sPeriodEnd, "filed")
	svc := filing.NewReturnService(st, pack, f1iClock())
	var content filing.ReturnDraftContent
	if err := json.Unmarshal([]byte(`{"fields":`+f1jCleanDraft+`,"schedules":{"items":[{"code":"a","price":"20.00"},{"price":"30.00"}]}}`), &content); err != nil {
		t.Fatal(err)
	}
	ref := f7mSubmit(t, st, svc, content)
	filing.NewAssessmentService(st, pack, f1iClock()).AfterSubmission(t.Context(), ref, 1)
	v, err := svc.GetVersion(t.Context(), f1eOwner1(), ref, 1)
	if err != nil || v.State != filing.ReturnStateAwaitingApproval || len(v.Content.Schedules["items"]) != 2 ||
		string(v.Content.Schedules["items"][1]["price"]) != `"30.00"` {
		t.Fatalf("incomplete schedule = %+v, %v", v, err)
	}
	if n := f1pCount(t, st, `SELECT count(*) FROM assessment_issue WHERE pointer='/schedules/items/rows/2/code' AND reason='required'`); n != 1 {
		t.Fatalf("missing row key issues = %d", n)
	}
}

func f7mCommitOnce(t *testing.T, st *store.Store, submit func(context.Context, pgx.Tx) error) {
	t.Helper()
	before := f5gSnapshot(t, st)
	for _, write := range []string{
		"INSERT INTO return_version", "UPDATE obligation", "DELETE FROM return_draft",
		filing.EventType(filing.ActionReturnSubmitted), filing.EventType(filing.ActionFilingDraftDiscarded),
	} {
		failure := errors.New("failed capture write: " + write)
		err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			return submit(ctx, f7mFailWrite{Tx: tx, write: write, failure: failure})
		})
		if !errors.Is(err, failure) || f5gSnapshot(t, st) != before {
			t.Fatalf("expected rollback on %s, got %v", write, err)
		}
	}
	if err := st.WithTx(t.Context(), submit); err != nil {
		t.Fatal(err)
	}
	before = f5gSnapshot(t, st)
	var conflict *domain.Error
	err := st.WithTx(t.Context(), submit)
	if !errors.As(err, &conflict) || conflict.Code() != domain.CodeConflict || conflict.Reason() != domain.ReasonInvalidState ||
		conflict.Pointer() != "/obligation" || conflict.Detail() == "" || f5gSnapshot(t, st) != before {
		t.Fatalf("duplicate capture should leave the submission unchanged: %v", err)
	}
}

func f7mSubmit(t *testing.T, st *store.Store, svc *filing.ReturnService, content filing.ReturnDraftContent) string {
	t.Helper()
	var ref string
	if err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		ref, _, err = svc.SubmitCaptured(ctx, tx, auth.Principal{ID: f7lCapture}, "ob-1", f1sFiledOn, content)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return ref
}

// Keep the actual transaction up to the selected write, including the
// draft deletion that must roll back if the owner notice cannot be queued.
type f7mFailWrite struct {
	pgx.Tx
	write   string
	failure error
}

func (tx f7mFailWrite) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.HasPrefix(sql, tx.write) || (strings.HasPrefix(sql, "INSERT INTO filing.outbox") && args[2] == tx.write) {
		return pgconn.CommandTag{}, tx.failure
	}
	return tx.Tx.Exec(ctx, sql, args...)
}
