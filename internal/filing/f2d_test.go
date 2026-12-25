package filing_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func f2dFixture(t *testing.T, at time.Time) (*store.Store, http.Handler, *dailyTestClock) {
	t.Helper()
	st := openFilingTestStore(t)
	pack := f1iPack(t)
	c := newDailyTestClock(at)
	handler := filing.NewReturnHandler(st, pack, c, f1oTestOptions()...)
	insertFilingView(t, st, "typereg-1", "000000001", "principal-owner", "A", "vat")
	insertFilingObligation(t, st, f1eObligation{
		ref: "ob-late", registration: "typereg-1", periodStart: "2027-01-01",
		opensOn: "2027-01-01", statutory: "2027-01-20", effective: "2027-01-20",
		state: "open",
	})
	return st, handler, c
}

func f2dSubmitClean(t *testing.T, handler http.Handler, obligation, key string) string {
	t.Helper()
	opened := f1iOpenReturn(t, handler, obligation)
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(opened.Reference), `{"revision":1,"fields":`+f1jCleanDraft+`}`),
		http.StatusOK)
	view := f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, key), http.StatusCreated)
	if view.State != filing.ReturnStateSubmitted || view.Version != 1 {
		t.Fatalf("submitted version = %+v, want submitted version 1", view)
	}
	return opened.Reference
}

func f2dSeedEarlierObligation(t *testing.T, st *store.Store, registration, ref, period,
	dueDate, filedOn string,
) {
	t.Helper()
	insertFilingObligation(t, st, f1eObligation{
		ref: ref, registration: registration, periodStart: period,
		opensOn: period, statutory: dueDate, effective: dueDate, state: "filed",
	})
	if _, err := st.Exec(t.Context(),
		`UPDATE obligation SET first_filed_on = $2 WHERE reference = $1`,
		ref, filedOn); err != nil {
		t.Fatalf("record first filing day for %s: %v", ref, err)
	}
}

func f2dLatestHandoff(t *testing.T, st *store.Store, returnRef string,
) filing.LiabilityHandoffRequested {
	t.Helper()
	var raw []byte
	if err := st.QueryRow(t.Context(),
		`SELECT data FROM outbox
		 WHERE event_type = $1 AND data->>'return_reference' = $2
		 ORDER BY id DESC LIMIT 1`,
		filing.EventType(filing.ActionLiabilityHandoffRequested), returnRef).
		Scan(&raw); err != nil {
		t.Fatalf("read liability_handoff_requested for %s: %v", returnRef, err)
	}
	payload, err := filing.ReadLiabilityHandoffRequested(raw)
	if err != nil {
		t.Fatalf("read liability_handoff_requested payload for %s: %v; body=%s",
			returnRef, err, raw)
	}
	return payload
}

func f2dAssertLateness(t *testing.T, label string, got, want filing.LiabilityHandoffLateness) {
	t.Helper()
	if got != want {
		t.Fatalf("%s lateness = %+v, want %+v", label, got, want)
	}
}

func f2dReadAssessmentLateness(t *testing.T, st *store.Store, returnRef string,
	version int,
) (int, filing.LiabilityHandoffLateness) {
	t.Helper()
	var daysLate int
	var raw []byte
	if err := st.QueryRow(t.Context(),
		`SELECT COALESCE(days_late, -1), lateness FROM assessment
		 WHERE "return" = $1 AND version_no = $2`, returnRef, version).
		Scan(&daysLate, &raw); err != nil {
		t.Fatalf("read assessment lateness for %s/v%d: %v", returnRef, version, err)
	}
	var lateness filing.LiabilityHandoffLateness
	if err := json.Unmarshal(raw, &lateness); err != nil {
		t.Fatalf("decode assessment lateness for %s/v%d: %v", returnRef, version, err)
	}
	return daysLate, lateness
}

func TestF2dLateReturnPinsLatenessOnAssessmentAndHandoff(t *testing.T) {
	t.Parallel()
	st, handler, _ := f2dFixture(t, time.Date(2027, 2, 20, 10, 0, 0, 0, time.UTC))
	f2dSeedEarlierObligation(t, st, "typereg-1", "ob-earlier-late", "2026-11-01",
		"2026-12-20", "2026-12-25")
	f2dSeedEarlierObligation(t, st, "typereg-1", "ob-earlier-on-time", "2026-10-01",
		"2026-11-20", "2026-11-15")
	f2dSeedEarlierObligation(t, st, "typereg-1", "ob-too-old", "2025-11-01",
		"2025-12-20", "2025-12-25")
	f2dSeedEarlierObligation(t, st, "typereg-2", "ob-other-registration", "2026-12-01",
		"2027-01-20", "2027-01-25")

	ref := f2dSubmitClean(t, handler, "ob-late", "f2d-late")
	payload := f2dLatestHandoff(t, st, ref)
	want := filing.LiabilityHandoffLateness{
		DaysLate:              31,
		Nil:                   false,
		Deemed:                false,
		LateFilingsInLookback: 1,
	}
	f2dAssertLateness(t, "handoff", payload.Lateness, want)
	if payload.FiledOn != "2027-02-20" || payload.FirstFiledOn != "2027-02-20" ||
		payload.DueDate != "2027-01-20" {
		t.Fatalf("handoff dates = filed %s first %s due %s",
			payload.FiledOn, payload.FirstFiledOn, payload.DueDate)
	}
	daysLate, storedLateness := f2dReadAssessmentLateness(t, st, ref, 1)
	if daysLate != 31 || storedLateness != want {
		t.Fatalf("stored assessment lateness = %d/%+v, want 31/%+v",
			daysLate, storedLateness, want)
	}
	view := f1pDecodeAssessment(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1pAssessmentPath(ref, 1), "", ""))
	if view.DaysLate != 31 || view.Lateness != want {
		t.Fatalf("served assessment lateness = %d/%+v, want 31/%+v",
			view.DaysLate, view.Lateness, want)
	}
}

func TestF2dExtensionMovesDueDateUsedForLateness(t *testing.T) {
	t.Parallel()
	st, handler, _ := f2dFixture(t, time.Date(2027, 2, 10, 10, 0, 0, 0, time.UTC))
	if _, err := st.Exec(t.Context(),
		`UPDATE obligation SET effective_due_date = '2027-02-19',
		        extended_due_date = '2027-02-19' WHERE reference = 'ob-late'`); err != nil {
		t.Fatalf("seed approved extension: %v", err)
	}
	ref := f2dSubmitClean(t, handler, "ob-late", "f2d-extension")
	payload := f2dLatestHandoff(t, st, ref)
	f2dAssertLateness(t, "extension handoff", payload.Lateness,
		filing.LiabilityHandoffLateness{DaysLate: 0, LateFilingsInLookback: 0})
	if payload.DueDate != "2027-02-19" || payload.StatutoryDueDate != "2027-01-20" {
		t.Fatalf("extension handoff dates = due %s statutory %s",
			payload.DueDate, payload.StatutoryDueDate)
	}
	daysLate, storedLateness := f2dReadAssessmentLateness(t, st, ref, 1)
	if daysLate != 0 || storedLateness.DaysLate != 0 {
		t.Fatalf("extension assessment days late = %d/%+v, want 0",
			daysLate, storedLateness)
	}
}

func TestF2dAmendedVersionKeepsFirstFiledOnAndZeroDaysLate(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	st, handler, c := f2dFixture(t, at)
	ref := f2dSubmitClean(t, handler, "ob-late", "f2d-first")
	first := f2dLatestHandoff(t, st, ref)
	if first.FirstFiledOn != "2027-01-05" || first.Lateness.DaysLate != 0 {
		t.Fatalf("first handoff = first %s lateness %+v", first.FirstFiledOn, first.Lateness)
	}

	c.Set(time.Date(2027, 2, 20, 10, 0, 0, 0, time.UTC))
	lateAmendment := time.Date(2027, 2, 20, 10, 0, 0, 0, time.UTC)
	if err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx,
			`UPDATE return_version SET state = 'posted', revision = revision + 1
			 WHERE "return" = $1 AND version_no = 1`, ref); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO return_version
			 ("return", version_no, kind, prior_version, state, channel, definition_code,
			  definition_version, content, content_digest, nil, reason, acknowledged_warnings,
			  submitted_by, on_behalf_of, filed_at, filed_on, revision)
			 SELECT "return", 2, 'taxpayer_amendment', 1, 'submitted', channel,
			        definition_code, definition_version, content, content_digest, nil,
			        'late amendment', acknowledged_warnings, submitted_by, on_behalf_of,
			        $2, '2027-02-20', 1
			 FROM return_version WHERE "return" = $1 AND version_no = 1`, ref,
			lateAmendment); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO return_version_history
			 ("return", version_no, sequence, from_state, to_state, cause, actor, recorded_at)
			 VALUES ($1, 2, 1, '', 'submitted', 'submitted', 'principal-owner', $2)`,
			ref, lateAmendment); err != nil {
			return err
		}
		_, err := tx.Exec(ctx,
			`UPDATE tax_return SET latest_version_no = 2, standing_version = 0,
			        revision = revision + 1 WHERE reference = $1`, ref)
		return err
	}); err != nil {
		t.Fatalf("seed late amendment version: %v", err)
	}
	if err := filing.NewAssessmentService(st, f1iPack(t), c).Sweep(t.Context()); err != nil {
		t.Fatalf("assess amendment sweep: %v", err)
	}
	amended := f2dLatestHandoff(t, st, ref)
	if len(amended.Entries) != 1 || amended.Entries[0].VersionNo != 2 ||
		amended.FiledOn != "2027-02-20" || amended.FirstFiledOn != "2027-01-05" ||
		amended.Lateness.DaysLate != 0 {
		t.Fatalf("amendment handoff = %+v, want version 2 filed 2027-02-20 first 2027-01-05 days_late 0",
			amended)
	}
	daysLate, storedLateness := f2dReadAssessmentLateness(t, st, ref, 2)
	if daysLate != 0 || storedLateness.DaysLate != 0 {
		t.Fatalf("amendment assessment days late = %d/%+v, want 0",
			daysLate, storedLateness)
	}
}
