package filing_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

const (
	f1sRegistration    = "typereg-1"
	f1sCurrency        = "example"
	f1sPeriodStart     = "2026-12-01"
	f1sPeriodEnd       = "2027-01-01"
	f1sFiledOn         = "2027-01-05"
	f1sStatutoryDue    = "2027-01-20"
	f1sDueDate         = "2027-02-20"
	f1sAmount42500     = "42500.00"
	f1sCleanDraft42500 = `{"box_01_std_sales":"425000.00","box_02_output_vat":"42500.00",` +
		`"box_03_input_vat":"0.00","box_04_import_vat":"0.00","box_05_net_tax_due":"42500.00"}`
)

func f1sOpenStore(t *testing.T) (string, *store.Store) {
	t.Helper()
	base := storetest.URL(t)
	registry, err := store.New(t.Context(), base)
	if err != nil {
		t.Fatalf("open registry store: %v", err)
	}
	t.Cleanup(registry.Close)
	if err := registry.Init(t.Context()); err != nil {
		t.Fatalf("apply registry migrations: %v", err)
	}
	st, err := store.New(t.Context(), base,
		store.WithSchema(filing.Schema),
		store.WithRuntimeRole(filing.RuntimeRole),
		store.WithVersionTable(filing.VersionTable),
		store.WithMigrations(filing.Migrations()),
		store.WithFilingSchemaBootstrap(),
	)
	if err != nil {
		t.Fatalf("open filing store: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.Init(t.Context()); err != nil {
		t.Fatalf("apply filing migrations: %v", err)
	}
	return base, st
}

func f1sSaveDraft(t *testing.T, handler http.Handler, ref, fields string) {
	t.Helper()
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(ref), `{"revision":1,"fields":`+fields+`}`), http.StatusOK)
}

func f1sSeedAndOpen(t *testing.T, handler http.Handler, st *store.Store, fields string) filing.ReturnView {
	t.Helper()
	f1iSeedRegistration(t, st, f1sRegistration)
	f1iSeedObligation(t, st, f1sRegistration, "ob-1", f1sPeriodStart, f1sPeriodEnd, "open")
	opened := f1iOpenReturn(t, handler, "ob-1")
	f1sSaveDraft(t, handler, opened.Reference, fields)
	return opened
}

func f1sCount(t *testing.T, st *store.Store, query string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := st.QueryRow(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatalf("count query %q: %v", query, err)
	}
	return count
}

func f1sSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(), `SELECT
		COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.reference)
		          FROM liability_handoff h), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(e)::text, ',' ORDER BY e.handoff, e.sequence)
		          FROM liability_handoff_entry e), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(s)::text, ',' ORDER BY s."return", s.sequence)
		          FROM return_standing s), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(tr)::text, ',' ORDER BY tr.reference)
		          FROM tax_return tr), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(v)::text, ',' ORDER BY v."return", v.version_no)
		          FROM return_version v), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(vh)::text, ',' ORDER BY vh.id)
		          FROM return_version_history vh), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(a)::text, ',' ORDER BY a."return", a.version_no)
		          FROM assessment a), '') || '|' ||
		COALESCE((SELECT string_agg(event_id || ':' || event_type || ':' || data::text, ',' ORDER BY event_id)
		          FROM outbox), '') || '|' ||
		COALESCE((SELECT string_agg(checksum || ':' || edition::text, ',' ORDER BY checksum)
		          FROM pack_archive), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("read F1s snapshot: %v", err)
	}
	return snapshot
}

func f1sAssertFirstHandoffRow(t *testing.T, st *store.Store, returnRef string,
	assessedMinor int64, currency string,
) (string, filing.LiabilityHandoffRequested) {
	t.Helper()
	if got := f1sCount(t, st, `SELECT count(*) FROM liability_handoff`); got != 1 {
		t.Fatalf("liability_handoff rows = %d, want 1", got)
	}
	reference := f1sAssertHandoffRow(t, st, returnRef)
	f1sAssertHandoffEntryRow(t, st, returnRef, reference, assessedMinor, currency)
	f1sAssertStandingRow(t, st, returnRef, reference)
	f1sAssertReturnCounters(t, st, returnRef)
	f1sAssertHandoffOutbox(t, st)
	return reference, f1sAssertHandoffEvent(t, st, reference)
}

func f1sAssertHandoffRow(t *testing.T, st *store.Store, returnRef string) string {
	t.Helper()
	var reference, gotReturn, registration, cause, state, refusal, journal string
	var attempts, revision int
	if err := st.QueryRow(t.Context(), `SELECT reference, "return", registration_reference,
		cause, state, refusal_reason, attempts, journal_reference, revision
		FROM liability_handoff`).
		Scan(&reference, &gotReturn, &registration, &cause, &state, &refusal,
			&attempts, &journal, &revision); err != nil {
		t.Fatalf("read liability_handoff: %v", err)
	}
	if !strings.HasPrefix(reference, "handoff-") || len(reference) <= len("handoff-") ||
		gotReturn != returnRef || registration != f1sRegistration ||
		cause != filing.HandoffCauseFirstPosting || state != filing.HandoffStateRequested ||
		refusal != "" || attempts != 0 || journal != "" || revision != 1 {
		t.Fatalf("liability_handoff = %s/%s/%s/%s/%s refusal=%q attempts=%d journal=%q rev=%d",
			reference, gotReturn, registration, cause, state, refusal, attempts, journal, revision)
	}
	return reference
}

func f1sAssertHandoffEntryRow(t *testing.T, st *store.Store, returnRef, handoffRef string,
	assessedMinor int64, currency string,
) {
	t.Helper()
	if got := f1sCount(t, st, `SELECT count(*) FROM liability_handoff_entry`); got != 1 {
		t.Fatalf("liability_handoff_entry rows = %d, want 1", got)
	}
	var handoff, businessRef, kind, entryCurrency, reverses string
	var sequence, versionNo int
	var amount int64
	if err := st.QueryRow(t.Context(), `SELECT handoff, sequence, kind, business_reference,
		version_no, amount, currency, reverses FROM liability_handoff_entry`).
		Scan(&handoff, &sequence, &kind, &businessRef, &versionNo, &amount,
			&entryCurrency, &reverses); err != nil {
		t.Fatalf("read liability_handoff_entry: %v", err)
	}
	wantBusinessRef := returnRef + "/v1/post/1"
	if handoff != handoffRef || sequence != 1 || kind != filing.HandoffEntryPost ||
		businessRef != wantBusinessRef || versionNo != 1 || amount != assessedMinor ||
		entryCurrency != currency || reverses != "" {
		t.Fatalf("liability_handoff_entry = handoff=%s seq=%d kind=%s business=%s v=%d amount=%d currency=%s reverses=%q",
			handoff, sequence, kind, businessRef, versionNo, amount, entryCurrency, reverses)
	}
}

func f1sAssertStandingRow(t *testing.T, st *store.Store, returnRef, handoffRef string) {
	t.Helper()
	if got := f1sCount(t, st, `SELECT count(*) FROM return_standing`); got != 1 {
		t.Fatalf("return_standing rows = %d, want 1", got)
	}
	var standingReturn, standingCause, standingHandoff string
	var standingSequence int
	var standingVersion *int
	if err := st.QueryRow(t.Context(), `SELECT "return", sequence, version_no, cause, handoff
		FROM return_standing`).
		Scan(&standingReturn, &standingSequence, &standingVersion, &standingCause, &standingHandoff); err != nil {
		t.Fatalf("read return_standing: %v", err)
	}
	if standingReturn != returnRef || standingSequence != 1 || standingVersion == nil ||
		*standingVersion != 1 || standingCause != "first" || standingHandoff != handoffRef {
		t.Fatalf("return_standing = %s/%d version=%v cause=%s handoff=%s",
			standingReturn, standingSequence, standingVersion, standingCause, standingHandoff)
	}
}

func f1sAssertReturnCounters(t *testing.T, st *store.Store, returnRef string) {
	t.Helper()
	var standingVersionNo, latestVersion, returnRevision int
	if err := st.QueryRow(t.Context(), `SELECT standing_version, latest_version_no, revision
		FROM tax_return WHERE reference = $1`, returnRef).
		Scan(&standingVersionNo, &latestVersion, &returnRevision); err != nil {
		t.Fatalf("read tax_return counters: %v", err)
	}
	if standingVersionNo != 1 || latestVersion != 1 || returnRevision != 4 {
		t.Fatalf("tax_return counters = standing %d latest %d revision %d, want 1/1/4",
			standingVersionNo, latestVersion, returnRevision)
	}
}

func f1sAssertHandoffOutbox(t *testing.T, st *store.Store) {
	t.Helper()
	if got := f1sCount(t, st, `SELECT count(*) FROM outbox`); got != 4 {
		t.Fatalf("outbox rows = %d, want 4", got)
	}
	for _, action := range []string{
		filing.ActionReturnSubmitted, filing.ActionFilingReceipt,
		filing.ActionReturnAssessed, filing.ActionLiabilityHandoffRequested,
	} {
		if got := f1sCount(t, st, `SELECT count(*) FROM outbox WHERE event_type = $1`,
			filing.EventType(action)); got != 1 {
			t.Fatalf("%s events = %d, want 1", action, got)
		}
	}
}

func f1sAssertHandoffEvent(t *testing.T, st *store.Store,
	handoffRef string,
) filing.LiabilityHandoffRequested {
	t.Helper()
	var eventID, eventType, source, subject, payloadJSON string
	var revision, sequence int
	var eventTime time.Time
	if err := st.QueryRow(t.Context(), `SELECT event_id, event_type, source, subject,
		revision, sequence, event_time, data::text FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionLiabilityHandoffRequested)).
		Scan(&eventID, &eventType, &source, &subject, &revision, &sequence,
			&eventTime, &payloadJSON); err != nil {
		t.Fatalf("read liability_handoff_requested event: %v", err)
	}
	if eventID != "liability-handoff-requested:"+handoffRef ||
		eventType != filing.EventType(filing.ActionLiabilityHandoffRequested) ||
		source != filing.Source || subject != f1sRegistration || revision != 1 ||
		sequence != 4 || !eventTime.Equal(f1iInstant.UTC()) {
		t.Fatalf("handoff event envelope = id=%s type=%s source=%s subject=%s rev=%d seq=%d at=%s",
			eventID, eventType, source, subject, revision, sequence, eventTime.Format(time.RFC3339))
	}
	payload, err := filing.ReadLiabilityHandoffRequested([]byte(payloadJSON))
	if err != nil {
		t.Fatalf("read liability_handoff_requested payload: %v; body=%s", err, payloadJSON)
	}
	return payload
}

func TestF1sHandsAssessedLiabilityToAccountingInAssessmentTransaction(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, f1sRegistration)
	if _, err := st.Exec(t.Context(), `UPDATE registration_view
		SET taxpayer_reference = $2, tax_type = $3
		WHERE registration_reference = $1`,
		f1sRegistration, "taxpayer-account-7", "custom_tax"); err != nil {
		t.Fatalf("set registration account: %v", err)
	}
	f1iSeedObligation(t, st, f1sRegistration, "ob-1", f1sPeriodStart, f1sPeriodEnd, "open")
	opened := f1iOpenReturn(t, handler, "ob-1")
	f1sSaveDraft(t, handler, opened.Reference, f1sCleanDraft42500)

	submitted := f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(),
		opened.Reference, `{}`, "f1s-first"), http.StatusCreated)
	if submitted.State != filing.ReturnStateSubmitted {
		t.Fatalf("submission response version = %+v, want submitted", submitted)
	}

	detail := f1lDecodeVersion(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(opened.Reference, 1), "", ""), http.StatusOK)
	if detail.State != filing.ReturnStateHandedOver || detail.Revision != 3 ||
		detail.Digest != submitted.Digest || len(detail.History) != 3 ||
		detail.History[0].ToState != filing.ReturnStateSubmitted ||
		detail.History[1].ToState != filing.ReturnStateAssessed ||
		detail.History[2].Sequence != 3 ||
		detail.History[2].FromState != filing.ReturnStateAssessed ||
		detail.History[2].ToState != filing.ReturnStateHandedOver ||
		detail.History[2].Cause != "handed_over" ||
		detail.History[2].Actor != "filing_assessment" ||
		!detail.History[2].RecordedAt.Equal(f1iInstant) {
		t.Fatalf("handed over version = %+v", detail)
	}

	assessment := f1pDecodeAssessment(t, f1lRequest(t, handler, f1eOwner1(),
		http.MethodGet, f1pAssessmentPath(opened.Reference, 1), "", ""))
	if assessment.AssessedTaxDue != f1sAmount42500 || assessment.DeclaredTaxDue != f1sAmount42500 ||
		assessment.Currency != f1sCurrency {
		t.Fatalf("assessment = %+v, want 42500.00 assessed", assessment)
	}

	handoffRef, payload := f1sAssertFirstHandoffRow(t, st, opened.Reference,
		4250000, f1sCurrency)
	want := filing.LiabilityHandoffRequested{
		SchemaID:              filing.SchemaLiabilityHandoffRequested,
		SchemaVersion:         1,
		HandoffReference:      handoffRef,
		RegistrationReference: f1sRegistration,
		TaxpayerReference:     "taxpayer-account-7",
		TaxType:               "custom_tax",
		ReturnReference:       opened.Reference,
		ReturnType:            "vat_monthly",
		PeriodStart:           f1sPeriodStart,
		PeriodEnd:             f1sPeriodEnd,
		Cause:                 filing.HandoffCauseFirstPosting,
		Entries: []filing.LiabilityHandoffEntry{{
			Kind:              filing.HandoffEntryPost,
			BusinessReference: opened.Reference + "/v1/post/1",
			VersionNo:         1,
			Amount:            f1sAmount42500,
			Currency:          f1sCurrency,
		}},
		DueDate:          f1sDueDate,
		StatutoryDueDate: f1sStatutoryDue,
		FiledAt:          f1iInstant.UTC(),
		FiledOn:          f1sFiledOn,
		FirstFiledOn:     f1sFiledOn,
	}
	if !reflect.DeepEqual(payload, want) {
		t.Fatalf("liability_handoff_requested payload = %+v, want %+v", payload, want)
	}
}

func TestF1sSendsAssessedZeroAndCreditAmounts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		fields      string
		submitBody  string
		wantAmount  string
		wantMinor   int64
		wantWarning bool
	}{
		{
			name: "zero",
			fields: `{"box_01_std_sales":"0.00","box_02_output_vat":"0.00",` +
				`"box_03_input_vat":"0.00","box_04_import_vat":"0.00","box_05_net_tax_due":"0.00"}`,
			submitBody: `{}`,
			wantAmount: "0.00",
			wantMinor:  0,
		},
		{
			name: "credit",
			fields: `{"box_01_std_sales":"100000.00","box_02_output_vat":"10000.00",` +
				`"box_03_input_vat":"20000.00","box_04_import_vat":"0.00",` +
				`"box_05_net_tax_due":"-10000.00"}`,
			submitBody:  `{"acknowledged_warnings":["input_output_ratio_high"]}`,
			wantAmount:  "-10000.00",
			wantMinor:   -1000000,
			wantWarning: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, st := f1iHandler(t)
			opened := f1sSeedAndOpen(t, handler, st, tc.fields)
			f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
				tc.submitBody, "f1s-"+tc.name), http.StatusCreated)
			detail := f1lDecodeVersion(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
				f1lVersionPath(opened.Reference, 1), "", ""), http.StatusOK)
			if detail.State != filing.ReturnStateHandedOver {
				t.Fatalf("version after %s handoff = %+v, want handed_over", tc.name, detail)
			}
			handoffRef, payload := f1sAssertFirstHandoffRow(t, st, opened.Reference,
				tc.wantMinor, f1sCurrency)
			if len(payload.Entries) != 1 || payload.Entries[0].Amount != tc.wantAmount ||
				payload.HandoffReference != handoffRef || payload.Cause != filing.HandoffCauseFirstPosting {
				t.Fatalf("%s handoff payload = %+v, want amount %s", tc.name, payload, tc.wantAmount)
			}
			var entryAmount int64
			var entryCurrency string
			if err := st.QueryRow(t.Context(), `SELECT amount, currency
				FROM liability_handoff_entry WHERE handoff = $1 AND sequence = 1`, handoffRef).
				Scan(&entryAmount, &entryCurrency); err != nil {
				t.Fatalf("read %s handoff entry: %v", tc.name, err)
			}
			if entryAmount != tc.wantMinor || entryCurrency != f1sCurrency {
				t.Fatalf("%s entry = %d %s, want %d example", tc.name, entryAmount,
					entryCurrency, tc.wantMinor)
			}
		})
	}
}

func TestF1sRolledBackAssessmentTransactionPublishesNoHandoffEvent(t *testing.T) {
	t.Parallel()
	base, st := f1sOpenStore(t)
	pack := f1iPack(t)
	handler := filing.NewReturnHandler(st, pack, f1iClock(), f1oTestOptions()...)
	opened := f1sSeedAndOpen(t, handler, st, f1jCleanDraft)
	f1sInstallHandoffFailure(t, base)

	submitted := f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(),
		opened.Reference, `{}`, "f1s-rollback"), http.StatusCreated)
	if submitted.State != filing.ReturnStateSubmitted {
		t.Fatalf("submission response = %+v, want submitted", submitted)
	}
	f1sAssertRolledBackOutcome(t, handler, st, opened.Reference)

	dispatcher, received := f1sDispatcher(t, st)
	result, err := dispatcher.DispatchDue(t.Context())
	f1sAssertDispatch(t, "after rollback", result, err, 0, 0, *received)

	f1sRemoveHandoffFailure(t, base)
	if err := filing.NewAssessmentService(st, pack, f1iClock()).Sweep(t.Context()); err != nil {
		t.Fatalf("assessment sweep after rollback healed: %v", err)
	}
	f1sAssertHandedOverAfterRetry(t, handler, st, opened.Reference)
	result, err = dispatcher.DispatchDue(t.Context())
	f1sAssertDispatch(t, "after retry", result, err, 1, 1, *received)
}

func f1sInstallHandoffFailure(t *testing.T, base string) {
	t.Helper()
	execAdmin(t, base, `CREATE FUNCTION filing.filing_test_fail_handoff_event() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.event_type = 'io.civiclevy.filing.liability_handoff_requested' THEN
        RAISE EXCEPTION 'simulated handoff outbox failure';
    END IF;
    RETURN NEW;
END;
$$`)
	execAdmin(t, base, `CREATE TRIGGER filing_test_fail_handoff_event_trigger
BEFORE INSERT ON filing.outbox FOR EACH ROW
EXECUTE FUNCTION filing.filing_test_fail_handoff_event()`)
}

func f1sRemoveHandoffFailure(t *testing.T, base string) {
	t.Helper()
	execAdmin(t, base, `DROP TRIGGER filing_test_fail_handoff_event_trigger ON filing.outbox`)
	execAdmin(t, base, `DROP FUNCTION filing.filing_test_fail_handoff_event()`)
}

func f1sAssertRolledBackOutcome(t *testing.T, handler http.Handler, st *store.Store, returnRef string) {
	t.Helper()
	detail := f1lDecodeVersion(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(returnRef, 1), "", ""), http.StatusOK)
	if detail.State != filing.ReturnStateSubmitted || detail.Revision != 1 ||
		len(detail.History) != 1 {
		t.Fatalf("version after rolled back assessment = %+v, want submitted revision 1", detail)
	}
	for _, query := range []string{
		`SELECT count(*) FROM assessment`,
		`SELECT count(*) FROM liability_handoff`,
		`SELECT count(*) FROM liability_handoff_entry`,
		`SELECT count(*) FROM return_standing`,
	} {
		if got := f1sCount(t, st, query); got != 0 {
			t.Fatalf("%s after rolled back assessment = %d, want 0", query, got)
		}
	}
	for _, tc := range []struct {
		action string
		want   int64
	}{
		{filing.ActionReturnAssessed, 0},
		{filing.ActionLiabilityHandoffRequested, 0},
		{filing.ActionReturnSubmitted, 1},
	} {
		got := f1sCount(t, st, `SELECT count(*) FROM outbox WHERE event_type = $1`,
			filing.EventType(tc.action))
		if got != tc.want {
			t.Fatalf("%s events after rollback = %d, want %d", tc.action, got, tc.want)
		}
	}
	var standingVersion int
	if err := st.QueryRow(t.Context(),
		`SELECT standing_version FROM tax_return WHERE reference = $1`,
		returnRef).Scan(&standingVersion); err != nil {
		t.Fatalf("read standing pointer after rollback: %v", err)
	}
	if standingVersion != 0 {
		t.Fatalf("standing version after rollback = %d, want 0", standingVersion)
	}
}

func f1sAssertHandedOverAfterRetry(t *testing.T, handler http.Handler, st *store.Store,
	returnRef string,
) {
	t.Helper()
	detail := f1lDecodeVersion(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(returnRef, 1), "", ""), http.StatusOK)
	if detail.State != filing.ReturnStateHandedOver || detail.Revision != 3 {
		t.Fatalf("version after retried assessment = %+v, want handed_over revision 3", detail)
	}
	if got := f1sCount(t, st, `SELECT count(*) FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionLiabilityHandoffRequested)); got != 1 {
		t.Fatalf("liability_handoff_requested events after retry = %d, want 1", got)
	}
}

func f1sAssertDispatch(t *testing.T, label string, result delivery.Result, err error,
	wantAcknowledged, wantReceived, received int,
) {
	t.Helper()
	if err != nil {
		t.Fatalf("dispatcher poll %s: %v", label, err)
	}
	if result.Acknowledged != wantAcknowledged || result.Failed != 0 ||
		result.DeadLettered != 0 || received != wantReceived {
		t.Fatalf("dispatcher poll %s = %+v received %d, want %d acknowledged and %d received",
			label, result, received, wantAcknowledged, wantReceived)
	}
}

func TestF1sHandoffTablesRefuseDuplicateBusinessReferenceAndMutation(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	opened := f1sSeedAndOpen(t, handler, st, f1sCleanDraft42500)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, "f1s-append-only"), http.StatusCreated)
	handoffRef, _ := f1sAssertFirstHandoffRow(t, st, opened.Reference, 4250000, f1sCurrency)
	before := f1sSnapshot(t, st)

	businessRef := opened.Reference + "/v1/post/1"
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO liability_handoff_entry
			(handoff, sequence, kind, business_reference, version_no, amount, currency, reverses)
			VALUES ($1, 2, 'post', $2, 1, 4250000, 'example', '')`,
			handoffRef, businessRef)
		return err
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("duplicate business reference error = %v, want unique violation", err)
	}
	if f1sSnapshot(t, st) != before {
		t.Fatal("duplicate business reference changed stored state")
	}

	for _, tc := range []struct {
		name string
		sql  string
	}{
		{"update handoff entry", `UPDATE liability_handoff_entry SET amount = 1 WHERE handoff = $1`},
		{"delete handoff entry", `DELETE FROM liability_handoff_entry WHERE handoff = $1`},
		{"update return standing", `UPDATE return_standing SET cause = 'supersede' WHERE handoff = $1`},
		{"delete return standing", `DELETE FROM return_standing WHERE handoff = $1`},
	} {
		if _, err := st.Exec(t.Context(), tc.sql, handoffRef); err == nil {
			t.Fatalf("%s succeeded, want database refusal", tc.name)
		}
		if f1sSnapshot(t, st) != before {
			t.Fatalf("%s changed stored state", tc.name)
		}
	}
	if got := f1sCount(t, st, `SELECT count(*) FROM liability_handoff_entry`); got != 1 {
		t.Fatalf("liability_handoff_entry rows after refusals = %d, want 1", got)
	}
	if got := f1sCount(t, st, `SELECT count(*) FROM return_standing`); got != 1 {
		t.Fatalf("return_standing rows after refusals = %d, want 1", got)
	}
}

func f1sFilingSource(st *store.Store) delivery.Source {
	return delivery.Source{
		Name:              filing.SourceName,
		CloudEventsSource: filing.Source,
		Store:             st,
		Tables: delivery.TableNames{
			Outbox:      "filing.outbox",
			Deliveries:  "filing.event_delivery",
			Attempts:    "filing.event_delivery_attempt",
			DeadLetters: "filing.event_dead_letter",
		},
		Decode: func(raw []byte) (delivery.Event, error) {
			event, err := filing.DecodeEvent(raw)
			if err != nil {
				return delivery.Event{}, err
			}
			return delivery.Event{
				SpecVersion: event.SpecVersion, ID: event.ID, Source: event.Source,
				Type: event.Type, Subject: event.Subject, Time: event.Time,
				Sequence: event.Sequence, Data: event.Data, Revision: event.Revision,
				Action: event.Action(), PayloadError: event.ValidatePayload(),
			}, nil
		},
	}
}

func f1sDispatcher(t *testing.T, st *store.Store) (*delivery.Dispatcher, *int) {
	t.Helper()
	registry := delivery.NewRegistry()
	received := 0
	if err := registry.Register(delivery.Destination{
		ID: "f1s-accounting",
		Subscriptions: []delivery.Subscription{{
			Source:    filing.SourceName,
			EventType: filing.EventType(filing.ActionLiabilityHandoffRequested),
		}},
		Grant: auth.Principal{Fields: []string{"*"}},
		EventSender: delivery.EventSenderFunc(func(context.Context, string, delivery.Event) error {
			received++
			return nil
		}),
	}); err != nil {
		t.Fatalf("register handoff destination: %v", err)
	}
	dispatcher := delivery.NewDispatcher(st, f1iClock(), delivery.DefaultConfig(), registry,
		delivery.WithSource(f1sFilingSource(st)))
	return dispatcher, &received
}
