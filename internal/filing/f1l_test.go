package filing_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/filing/canon"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type f1lMutableClock struct {
	at time.Time
}

func (c *f1lMutableClock) Now() time.Time { return c.at }

func f1lSubmitPath(ref string) string {
	return "/api/v1/returns/" + ref + "/submission"
}

func f1lVersionsPath(ref string) string {
	return "/api/v1/returns/" + ref + "/versions"
}

func f1lVersionPath(ref string, n int) string {
	return f1lVersionsPath(ref) + "/" + jsonNumber(n)
}

func f1lRequest(t *testing.T, handler http.Handler, actor auth.Principal,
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

func f1lSubmit(t *testing.T, handler http.Handler, actor auth.Principal,
	ref, body, key string,
) *httptest.ResponseRecorder {
	t.Helper()
	return f1lRequest(t, handler, actor, http.MethodPost, f1lSubmitPath(ref), body, key)
}

func f1lDecodeVersion(t *testing.T, rec *httptest.ResponseRecorder, want int) filing.ReturnVersionView {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, want, rec.Body.String())
	}
	var view filing.ReturnVersionView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode return version: %v; body=%s", err, rec.Body.String())
	}
	return view
}

func f1lDecodeVersions(t *testing.T, rec *httptest.ResponseRecorder) []filing.ReturnVersionView {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var views []filing.ReturnVersionView
	if err := json.Unmarshal(rec.Body.Bytes(), &views); err != nil {
		t.Fatalf("decode return versions: %v; body=%s", err, rec.Body.String())
	}
	return views
}

func f1lPrepareCleanDraft(t *testing.T, handler http.Handler) filing.ReturnView {
	t.Helper()
	opened := f1iOpenReturn(t, handler, "ob-1")
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(opened.Reference), `{"revision":1,"fields":`+f1jCleanDraft+`}`),
		http.StatusOK)
	return opened
}

func f1lSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(),
		`SELECT
		   COALESCE((SELECT string_agg(to_jsonb(v)::text, ',' ORDER BY version_no)
		             FROM return_version v), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY id)
		             FROM return_version_history h), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(d)::text, ',' ORDER BY d."return")
		             FROM return_draft d), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(tr)::text, ',' ORDER BY tr.reference)
		             FROM tax_return tr), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(o)::text, ',' ORDER BY o.reference)
		             FROM obligation o), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(oh)::text, ',' ORDER BY oh.id)
		             FROM obligation_history oh), '') || '|' ||
		   COALESCE((SELECT string_agg(event_id || ':' || event_type, ',' ORDER BY event_id)
		             FROM outbox), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(r)::text, ',' ORDER BY r.reference)
		             FROM filing_receipt r), '') || '|' ||
		   COALESCE((SELECT last_value::text || ':' || is_called::text
		             FROM filing_receipt_reference_seq), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("read F1l snapshot: %v", err)
	}
	return snapshot
}

func f1lMustMoney(t *testing.T, minor int64) domain.Money {
	t.Helper()
	money, err := domain.NewMoney("example", 2, minor)
	if err != nil {
		t.Fatalf("build money %d: %v", minor, err)
	}
	return money
}

func f1lExpectedDigest(t *testing.T) string {
	t.Helper()
	digest, err := canon.Digest(map[string]any{
		"fields": map[string]any{
			"box_01_std_sales":   f1lMustMoney(t, 25000000),
			"box_02_output_vat":  f1lMustMoney(t, 2500000),
			"box_03_input_vat":   f1lMustMoney(t, 900000),
			"box_04_import_vat":  f1lMustMoney(t, 100000),
			"box_05_net_tax_due": f1lMustMoney(t, 1500000),
		},
		"nil": false,
	})
	if err != nil {
		t.Fatalf("digest expected content: %v", err)
	}
	return digest
}

func TestF1lSubmitStoresImmutableVersionMovesObligationAndPublishesEvent(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1lPrepareCleanDraft(t, handler)

	rec := f1lSubmit(t, handler, f1eOwner1(), opened.Reference, `{"acknowledged_warnings":[]}`, "key-one")
	view := f1lDecodeVersion(t, rec, http.StatusCreated)
	wantDigest := f1lExpectedDigest(t)
	f1lAssertSubmittedVersion(t, view, opened.Reference, wantDigest)
	f1lAssertStoredVersionCounts(t, st, opened.Reference)
	f1lAssertFiledObligation(t, st, opened.Reference)
	f1lAssertSubmittedEvent(t, st, opened.Reference, wantDigest)
	f1lAssertVersionRoutes(t, handler, opened.Reference, wantDigest)
}

func f1lAssertSubmittedVersion(t *testing.T, view filing.ReturnVersionView, ref, wantDigest string) {
	t.Helper()
	if view.Return != ref || view.Version != 1 || view.Kind != filing.ReturnKindOriginal ||
		view.State != filing.ReturnStateSubmitted || view.Channel != filing.ReturnChannelAPI ||
		view.DefinitionCode != "vat_monthly" || view.DefinitionVersion != 1 || view.Nil ||
		view.SubmittedBy != "principal-owner" || view.FiledAt != f1iInstant.UTC() ||
		view.FiledOn != "2027-01-05" || view.Revision != 1 || view.Digest != wantDigest {
		t.Fatalf("submitted version = %+v, want digest %s", view, wantDigest)
	}
	if len(view.Content.Fields) != 5 ||
		string(view.Content.Fields["box_01_std_sales"]) != `"250000.00"` ||
		string(view.Content.Fields["box_05_net_tax_due"]) != `"15000.00"` || view.Content.Nil {
		t.Fatalf("submitted content = %+v, want the five sent boxes", view.Content)
	}
	if view.AcknowledgedWarnings == nil || len(view.AcknowledgedWarnings) != 0 ||
		len(view.History) != 1 || view.History[0].FromState != "" ||
		view.History[0].ToState != filing.ReturnStateSubmitted ||
		view.History[0].Cause != "submitted" || view.History[0].Actor != "principal-owner" ||
		!view.History[0].RecordedAt.Equal(f1iInstant) {
		t.Fatalf("version history = %+v, want one submitted row", view.History)
	}
}

func f1lAssertStoredVersionCounts(t *testing.T, st *store.Store, ref string) {
	t.Helper()
	var versionCount, historyCount, draftCount, eventCount, assessmentCount int
	if err := st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM return_version WHERE "return" = $1 AND version_no = 1 AND state = 'handed_over'),
		(SELECT count(*) FROM return_version_history WHERE "return" = $1),
		(SELECT count(*) FROM return_draft WHERE "return" = $1),
		(SELECT count(*) FROM outbox WHERE event_type = $2),
		(SELECT count(*) FROM assessment WHERE "return" = $1 AND version_no = 1)`,
		ref, filing.EventType(filing.ActionReturnSubmitted)).
		Scan(&versionCount, &historyCount, &draftCount, &eventCount, &assessmentCount); err != nil {
		t.Fatalf("read submitted rows: %v", err)
	}
	if versionCount != 1 || historyCount != 3 || draftCount != 0 || eventCount != 1 ||
		assessmentCount != 1 {
		t.Fatalf("stored rows = version %d history %d draft %d event %d assessment %d, want 1/3/0/1/1",
			versionCount, historyCount, draftCount, eventCount, assessmentCount)
	}
	var latest, standing, returnRevision int
	if err := st.QueryRow(t.Context(),
		`SELECT latest_version_no, standing_version, revision FROM tax_return WHERE reference = $1`,
		ref).Scan(&latest, &standing, &returnRevision); err != nil {
		t.Fatalf("read return counters: %v", err)
	}
	if latest != 1 || standing != 1 || returnRevision != 4 {
		t.Fatalf("return counters = latest %d standing %d revision %d, want 1/1/4",
			latest, standing, returnRevision)
	}
}

func f1lAssertFiledObligation(t *testing.T, st *store.Store, ref string) {
	t.Helper()
	var state, filedReturn, firstFiledOn string
	var obligationRevision int
	if err := st.QueryRow(t.Context(),
		`SELECT state, filed_return, first_filed_on, revision FROM obligation WHERE reference = 'ob-1'`).
		Scan(&state, &filedReturn, &firstFiledOn, &obligationRevision); err != nil {
		t.Fatalf("read obligation: %v", err)
	}
	if state != "filed" || filedReturn != ref || firstFiledOn != "2027-01-05" || obligationRevision != 2 {
		t.Fatalf("obligation = %s/%s/%s rev %d, want filed with return and day",
			state, filedReturn, firstFiledOn, obligationRevision)
	}
	var fromState, toState, cause, actor string
	if err := st.QueryRow(t.Context(),
		`SELECT from_state, to_state, cause, actor FROM obligation_history WHERE obligation = 'ob-1'`).
		Scan(&fromState, &toState, &cause, &actor); err != nil {
		t.Fatalf("read obligation history: %v", err)
	}
	if fromState != filing.ObligationOpen || toState != "filed" ||
		cause != "filed" || actor != "principal-owner" {
		t.Fatalf("obligation history = %s->%s %s %s", fromState, toState, cause, actor)
	}
}

func f1lAssertSubmittedEvent(t *testing.T, st *store.Store, ref, wantDigest string) {
	t.Helper()
	var payloadJSON []byte
	if err := st.QueryRow(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionReturnSubmitted)).Scan(&payloadJSON); err != nil {
		t.Fatalf("read return_submitted event: %v", err)
	}
	var payload filing.ReturnSubmittedPayload
	if err := json.Unmarshal(payloadJSON, &payload); err != nil {
		t.Fatalf("decode return_submitted payload: %v", err)
	}
	if payload.Return != ref || payload.Version != 1 ||
		payload.Kind != filing.ReturnKindOriginal || payload.Channel != filing.ReturnChannelAPI ||
		payload.FiledAt != f1iInstant.UTC() || payload.FiledOn != "2027-01-05" ||
		payload.Digest != wantDigest || payload.Nil ||
		payload.TaxpayerReference != "taxpayer-000000001" ||
		payload.RegistrationReference != "typereg-1" {
		t.Fatalf("return_submitted payload = %+v", payload)
	}
	var schema struct {
		SchemaID      string `json:"schema_id"`
		SchemaVersion int    `json:"schema_version"`
	}
	if err := json.Unmarshal(payloadJSON, &schema); err != nil {
		t.Fatalf("decode payload schema marker: %v", err)
	}
	if schema.SchemaID != "ReturnSubmitted" || schema.SchemaVersion != 1 {
		t.Fatalf("payload schema = %s/%d, want ReturnSubmitted/1", schema.SchemaID, schema.SchemaVersion)
	}
}

func f1lAssertVersionRoutes(t *testing.T, handler http.Handler, ref, wantDigest string) {
	t.Helper()
	listed := f1lDecodeVersions(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionsPath(ref), "", "read-versions"))
	if len(listed) != 1 || listed[0].Version != 1 || listed[0].Digest != wantDigest ||
		listed[0].State != filing.ReturnStateHandedOver || len(listed[0].History) != 0 {
		t.Fatalf("listed versions = %+v, want one handed over version", listed)
	}
	detail := f1lDecodeVersion(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(ref, 1), "", "read-version"), http.StatusOK)
	if detail.Digest != wantDigest || detail.State != filing.ReturnStateHandedOver ||
		string(detail.Content.Fields["box_01_std_sales"]) != `"250000.00"` ||
		len(detail.History) != 3 || detail.History[0].ToState != filing.ReturnStateSubmitted ||
		detail.History[1].ToState != filing.ReturnStateAssessed ||
		detail.History[2].ToState != filing.ReturnStateHandedOver {
		t.Fatalf("version detail = %+v", detail)
	}
	staffRead := f1lDecodeVersion(t, f1lRequest(t, handler, f1eCheckerA(), http.MethodGet,
		f1lVersionPath(ref, 1), "", "staff-read-version"), http.StatusOK)
	if staffRead.Version != 1 || staffRead.Digest != wantDigest {
		t.Fatalf("staff version read = %+v", staffRead)
	}
	for _, tc := range []struct {
		name   string
		req    *httptest.ResponseRecorder
		status int
	}{
		{"other applicant list", f1lRequest(t, handler, f1eOwner2(), http.MethodGet,
			f1lVersionsPath(ref), "", "other-list"), http.StatusNotFound},
		{"other applicant detail", f1lRequest(t, handler, f1eOwner2(), http.MethodGet,
			f1lVersionPath(ref, 1), "", "other-detail"), http.StatusNotFound},
		{"missing version", f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
			f1lVersionPath(ref, 2), "", "missing-version"), http.StatusNotFound},
		{"zero version", f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
			f1lVersionsPath(ref)+"/0", "", "zero-version"), http.StatusNotFound},
		{"invalid version", f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
			f1lVersionsPath(ref)+"/x", "", "invalid-version"), http.StatusNotFound},
		{"missing return list", f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
			f1lVersionsPath("return-missing"), "", "missing-return-list"), http.StatusNotFound},
		{"missing return detail", f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
			f1lVersionPath("return-missing", 1), "", "missing-return-detail"), http.StatusNotFound},
		{"missing return submit", f1lSubmit(t, handler, f1eOwner1(),
			"return-missing", `{}`, "missing-return-submit"), http.StatusNotFound},
		{"no principal", f1iRequestNoPrincipal(t, handler, http.MethodGet,
			f1lVersionsPath(ref), ""), http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f1iAssertProblem(t, tc.req, tc.status, "", "")
		})
	}
}

func TestF1lRepeatedIdempotencyKeyReturnsStoredReplyAndOneVersion(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1lPrepareCleanDraft(t, handler)

	first := f1lSubmit(t, handler, f1eOwner1(), opened.Reference, `{}`, "same-key")
	replay := f1lSubmit(t, handler, f1eOwner1(), opened.Reference, `{}`, "same-key")
	firstView := f1lDecodeVersion(t, first, http.StatusCreated)
	replayView := f1lDecodeVersion(t, replay, http.StatusCreated)
	if first.Body.String() != replay.Body.String() ||
		firstView.Digest != replayView.Digest || firstView.Version != 1 || replayView.Version != 1 {
		t.Fatalf("idempotent replies differ: first=%s replay=%s", first.Body.String(), replay.Body.String())
	}
	conflict := f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{"acknowledged_warnings":["unexpected"]}`, "same-key")
	f1iAssertProblem(t, conflict, http.StatusConflict, "/idempotency_key", "idempotency_key_conflict")

	var versions, events, returnHistory, obligationHistory int
	if err := st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM return_version),
		(SELECT count(*) FROM outbox WHERE event_type = $1),
		(SELECT count(*) FROM return_version_history),
		(SELECT count(*) FROM obligation_history)`,
		filing.EventType(filing.ActionReturnSubmitted)).
		Scan(&versions, &events, &returnHistory, &obligationHistory); err != nil {
		t.Fatalf("read idempotent counts: %v", err)
	}
	if versions != 1 || events != 1 || returnHistory != 3 || obligationHistory != 1 {
		t.Fatalf("counts = versions %d events %d returnHistory %d obligationHistory %d, want 1/1/3/1",
			versions, events, returnHistory, obligationHistory)
	}

	before := f1lSnapshot(t, st)
	otherKey := f1lSubmit(t, handler, f1eOwner1(), opened.Reference, `{}`, "new-key")
	f1iAssertProblem(t, otherKey, http.StatusConflict, "/return", "return_already_filed")
	if f1lSnapshot(t, st) != before {
		t.Fatalf("second submission with a new key changed stored state")
	}
}

func TestF1lDeadlineSecondUsesStatutoryLocalDay(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	pack := f1iPack(t)
	pack.Timezone = "Etc/GMT-2"
	clk := &f1lMutableClock{at: time.Date(2027, 1, 20, 21, 59, 58, 0, time.UTC)}
	handler := filing.NewReturnHandler(st, pack, clk, f1oTestOptions()...)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	insertFilingView(t, st, "typereg-2", "000000002", "principal-owner2", "A", "vat")
	f1iSeedObligation(t, st, "typereg-2", "ob-2", "2026-12-01", "2027-01-01", "open")

	openedOne := f1lPrepareCleanDraft(t, handler)
	// The second taxpayer has its own return; seed through the handler clock
	// after moving both clients' drafts to the second taxpayer.
	openedTwo := f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner2(), http.MethodPost,
		"/api/v1/obligations/ob-2/returns", ""), http.StatusCreated)
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner2(), http.MethodPut,
		f1iDraftPath(openedTwo.Reference), `{"revision":1,"fields":`+f1jCleanDraft+`}`),
		http.StatusOK)

	first := f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), openedOne.Reference,
		`{}`, "deadline-first"), http.StatusCreated)
	if first.FiledAt != time.Date(2027, 1, 20, 21, 59, 58, 0, time.UTC) ||
		first.FiledOn != "2027-01-20" {
		t.Fatalf("first filing = at %s on %s, want 2027-01-20T21:59:58Z on 2027-01-20",
			first.FiledAt.Format(time.RFC3339), first.FiledOn)
	}

	clk.at = time.Date(2027, 1, 20, 22, 0, 1, 0, time.UTC)
	second := f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner2(), openedTwo.Reference,
		`{}`, "deadline-second"), http.StatusCreated)
	if second.FiledAt != time.Date(2027, 1, 20, 22, 0, 1, 0, time.UTC) ||
		second.FiledOn != "2027-01-21" {
		t.Fatalf("second filing = at %s on %s, want 2027-01-20T22:00:01Z on 2027-01-21",
			second.FiledAt.Format(time.RFC3339), second.FiledOn)
	}
	firstDay, err := time.Parse(time.DateOnly, first.FiledOn)
	if err != nil {
		t.Fatal(err)
	}
	secondDay, err := time.Parse(time.DateOnly, second.FiledOn)
	if err != nil {
		t.Fatal(err)
	}
	if got := secondDay.Sub(firstDay); got != 24*time.Hour {
		t.Fatalf("local filing day difference = %v, want 24h", got)
	}
	var state string
	if err := st.QueryRow(t.Context(),
		`SELECT state FROM obligation WHERE reference = 'ob-2'`).Scan(&state); err != nil {
		t.Fatalf("read second obligation: %v", err)
	}
	if state != "filed" {
		t.Fatalf("second obligation state = %q, want filed", state)
	}
	var historyRows int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM obligation_history WHERE obligation = 'ob-2'`).Scan(&historyRows); err != nil {
		t.Fatalf("count second obligation history: %v", err)
	}
	if historyRows != 1 {
		t.Fatalf("second obligation history rows = %d, want direct open to filed", historyRows)
	}
}

func TestF1lWarningsMustBeAcknowledgedBeforeStoringAnything(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1iOpenReturn(t, handler, "ob-1")
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(opened.Reference),
		`{"revision":1,"fields":{"box_01_std_sales":"100000.00","box_02_output_vat":"10000.00",`+
			`"box_03_input_vat":"9500.00","box_05_net_tax_due":"500.00"}}`), http.StatusOK)
	before := f1lSnapshot(t, st)

	missing := f1lSubmit(t, handler, f1eOwner1(), opened.Reference, `{}`, "warn-missing")
	f1iAssertProblem(t, missing, http.StatusUnprocessableEntity,
		"/acknowledged_warnings", "warning_not_acknowledged")
	if !strings.Contains(missing.Body.String(), "input_output_ratio_high") {
		t.Fatalf("warning refusal does not name the code: %s", missing.Body.String())
	}
	if f1lSnapshot(t, st) != before {
		t.Fatalf("unacknowledged warning changed stored state")
	}

	unknown := f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{"acknowledged_warnings":["other_code"]}`, "warn-unknown")
	f1iAssertProblem(t, unknown, http.StatusUnprocessableEntity,
		"/acknowledged_warnings/0", "unknown_code")
	if f1lSnapshot(t, st) != before {
		t.Fatalf("unknown acknowledgement changed stored state")
	}

	missingKey := f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{"acknowledged_warnings":["input_output_ratio_high"]}`, "")
	f1iAssertProblem(t, missingKey, http.StatusBadRequest,
		"/idempotency_key", "idempotency_key_required")
	if f1lSnapshot(t, st) != before {
		t.Fatalf("missing idempotency key changed stored state")
	}

	accepted := f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{"acknowledged_warnings":["input_output_ratio_high"]}`, "warn-accepted"),
		http.StatusCreated)
	if accepted.State != filing.ReturnStateSubmitted ||
		len(accepted.AcknowledgedWarnings) != 1 ||
		accepted.AcknowledgedWarnings[0] != "input_output_ratio_high" {
		t.Fatalf("accepted warned version = %+v", accepted)
	}
	var stored string
	if err := st.QueryRow(t.Context(),
		`SELECT acknowledged_warnings::text FROM return_version WHERE "return" = $1 AND version_no = 1`,
		opened.Reference).Scan(&stored); err != nil {
		t.Fatalf("read acknowledged warnings: %v", err)
	}
	if stored != `["input_output_ratio_high"]` {
		t.Fatalf("stored acknowledged warnings = %s", stored)
	}
}

func f1lAssertInvalidDraftRefusal(t *testing.T, invalid *httptest.ResponseRecorder) {
	t.Helper()
	if invalid.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid draft status = %d, want 422; body=%s", invalid.Code, invalid.Body.String())
	}
	var problem struct {
		Errors []struct {
			Pointer string `json:"pointer"`
			Reason  string `json:"reason"`
			Detail  string `json:"detail"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(invalid.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode invalid draft problem: %v", err)
	}
	foundRequired, foundTotal := false, false
	for _, issue := range problem.Errors {
		if issue.Pointer == "/fields/box_02_output_vat" && issue.Reason == "required" && issue.Detail != "" {
			foundRequired = true
		}
		if issue.Pointer == "/fields/box_05_net_tax_due" && issue.Reason == "required" && issue.Detail != "" {
			foundTotal = true
		}
	}
	if !foundRequired || !foundTotal {
		t.Fatalf("invalid draft issues = %+v, want missing required pointers", problem.Errors)
	}
}

func TestF1lRefusesInvalidDraftAndLeavesStateUnchanged(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1iOpenReturn(t, handler, "ob-1")
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(opened.Reference),
		`{"revision":1,"fields":{"box_01_std_sales":"250000.00","box_03_input_vat":"9000.00"}}`),
		http.StatusOK)
	before := f1lSnapshot(t, st)

	invalid := f1lSubmit(t, handler, f1eOwner1(), opened.Reference, `{}`, "invalid-key")
	f1lAssertInvalidDraftRefusal(t, invalid)
	if f1lSnapshot(t, st) != before {
		t.Fatalf("invalid draft submission changed stored state")
	}

	if _, err := st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
		"typereg-1", filing.ViewBootstrapping); err != nil {
		t.Fatalf("mark view bootstrapping: %v", err)
	}
	before = f1lSnapshot(t, st)
	notReady := f1lSubmit(t, handler, f1eOwner1(), opened.Reference, `{}`, "not-ready-key")
	f1iAssertProblem(t, notReady, http.StatusConflict,
		"/registration_reference", "registration_view_not_ready")
	notReadyList := f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionsPath(opened.Reference), "", "not-ready-list")
	f1iAssertProblem(t, notReadyList, http.StatusConflict,
		"/registration_reference", "registration_view_not_ready")
	notReadyDetail := f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(opened.Reference, 1), "", "not-ready-detail")
	f1iAssertProblem(t, notReadyDetail, http.StatusConflict,
		"/registration_reference", "registration_view_not_ready")
	if f1lSnapshot(t, st) != before {
		t.Fatalf("not-ready view changed stored state")
	}
	if _, err := st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
		"typereg-1", filing.ViewReady); err != nil {
		t.Fatalf("restore view ready: %v", err)
	}

	before = f1lSnapshot(t, st)
	for _, tc := range []struct {
		name   string
		actor  auth.Principal
		status int
	}{
		{"other applicant", f1eOwner2(), http.StatusNotFound},
		{"staff", f1eCheckerA(), http.StatusNotFound},
	} {
		rec := f1lSubmit(t, handler, tc.actor, opened.Reference, `{}`, "auth-"+tc.name)
		f1iAssertProblem(t, rec, tc.status, "", "")
		if f1lSnapshot(t, st) != before {
			t.Fatalf("%s changed stored state", tc.name)
		}
	}
	noPrincipal := f1iRequestNoPrincipal(t, handler, http.MethodPost,
		f1lSubmitPath(opened.Reference), `{}`)
	f1iAssertProblem(t, noPrincipal, http.StatusUnauthorized, "", "")
	if f1lSnapshot(t, st) != before {
		t.Fatalf("missing principal changed stored state")
	}
}

func TestF1lStoredVersionAndHistoryRefuseMutation(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1lPrepareCleanDraft(t, handler)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference, `{}`, "immutable-key"),
		http.StatusCreated)
	before := f1lSnapshot(t, st)

	for _, tc := range []struct {
		name string
		sql  string
	}{
		{"update content", `UPDATE return_version SET content = '{"fields":{}}'::jsonb WHERE "return" = $1`},
		{"update digest", `UPDATE return_version SET content_digest = repeat('0', 64) WHERE "return" = $1`},
		{"update filed_at", `UPDATE return_version SET filed_at = filed_at + interval '1 second' WHERE "return" = $1`},
		{"update kind", `UPDATE return_version SET kind = 'taxpayer_amendment' WHERE "return" = $1`},
		{"delete version", `DELETE FROM return_version WHERE "return" = $1`},
		{"update history", `UPDATE return_version_history SET actor = 'other' WHERE "return" = $1`},
		{"delete history", `DELETE FROM return_version_history WHERE "return" = $1`},
	} {
		if _, err := st.Exec(t.Context(), tc.sql, opened.Reference); err == nil {
			t.Fatalf("%s succeeded, want database refusal", tc.name)
		}
		if f1lSnapshot(t, st) != before {
			t.Fatalf("%s changed stored state", tc.name)
		}
	}

	if _, err := st.Exec(t.Context(),
		`UPDATE return_version SET state = 'assessed', revision = 2 WHERE "return" = $1`,
		opened.Reference); err != nil {
		t.Fatalf("move version state should be allowed: %v", err)
	}
}

func TestF1lConcurrentSubmissionsCreateOneVersion(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1lPrepareCleanDraft(t, handler)

	start := make(chan struct{})
	recs := make([]*httptest.ResponseRecorder, 2)
	var wg sync.WaitGroup
	for i := range recs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			recs[i] = f1lSubmit(t, handler, f1eOwner1(), opened.Reference, `{}`,
				"race-key-"+jsonNumber(i))
		}(i)
	}
	close(start)
	wg.Wait()
	created, refused := 0, 0
	for _, rec := range recs {
		switch rec.Code {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
			refused++
			f1iAssertProblem(t, rec, http.StatusConflict, "/return", "return_already_filed")
		default:
			t.Fatalf("unexpected concurrent submission status %d: %s", rec.Code, rec.Body.String())
		}
	}
	if created != 1 || refused != 1 {
		t.Fatalf("concurrent submissions created=%d refused=%d, want one each", created, refused)
	}
	var versions, events int
	if err := st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM return_version),
		(SELECT count(*) FROM outbox WHERE event_type = $1)`,
		filing.EventType(filing.ActionReturnSubmitted)).Scan(&versions, &events); err != nil {
		t.Fatalf("count race rows: %v", err)
	}
	if versions != 1 || events != 1 {
		t.Fatalf("race rows versions=%d events=%d, want 1 each", versions, events)
	}
}

func TestF1lRefusesUnusableDraftAndWrongObligationState(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-bad")
	f1iSeedObligation(t, st, "typereg-bad", "ob-bad", "2026-12-01", "2027-01-01", "open")
	openedBad := f1iOpenReturn(t, handler, "ob-bad")
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(openedBad.Reference), `{"revision":1,"fields":`+f1jCleanDraft+`}`),
		http.StatusOK)
	if _, err := st.Exec(t.Context(),
		`UPDATE return_draft SET content = '{"fields":[]}'::jsonb WHERE "return" = $1`,
		openedBad.Reference); err != nil {
		t.Fatalf("corrupt draft content: %v", err)
	}
	before := f1lSnapshot(t, st)
	badContent := f1lSubmit(t, handler, f1eOwner1(), openedBad.Reference, `{}`, "bad-content")
	f1iAssertProblem(t, badContent, http.StatusConflict, "/draft", "draft_not_valid")
	if f1lSnapshot(t, st) != before {
		t.Fatal("draft_not_valid content refusal changed stored state")
	}
	malformed := f1lSubmit(t, handler, f1eOwner1(), openedBad.Reference, `{`, "malformed-body")
	f1iAssertProblem(t, malformed, http.StatusBadRequest, "", "")
	wrongMethod := f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lSubmitPath(openedBad.Reference), "", "")
	f1iAssertProblem(t, wrongMethod, http.StatusMethodNotAllowed, "", "")
	if f1lSnapshot(t, st) != before {
		t.Fatal("malformed body or wrong method changed stored state")
	}

	f1iSeedRegistration(t, st, "typereg-def")
	f1iSeedObligation(t, st, "typereg-def", "ob-def", "2026-12-01", "2027-01-01", "open")
	openedDef := f1iOpenReturn(t, handler, "ob-def")
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(openedDef.Reference), `{"revision":1,"fields":`+f1jCleanDraft+`}`),
		http.StatusOK)
	if _, err := st.Exec(t.Context(),
		`UPDATE return_draft SET definition_version = 99 WHERE "return" = $1`,
		openedDef.Reference); err != nil {
		t.Fatalf("corrupt draft definition: %v", err)
	}
	before = f1lSnapshot(t, st)
	missingDef := f1lSubmit(t, handler, f1eOwner1(), openedDef.Reference, `{}`, "missing-def")
	f1iAssertProblem(t, missingDef, http.StatusConflict, "/draft", "draft_not_valid")
	if f1lSnapshot(t, st) != before {
		t.Fatal("draft_not_valid definition refusal changed stored state")
	}

	f1iSeedRegistration(t, st, "typereg-state")
	f1iSeedObligation(t, st, "typereg-state", "ob-state", "2026-12-01", "2027-01-01", "open")
	openedState := f1iOpenReturn(t, handler, "ob-state")
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(openedState.Reference), `{"revision":1,"fields":`+f1jCleanDraft+`}`),
		http.StatusOK)
	if _, err := st.Exec(t.Context(),
		`UPDATE obligation SET state = 'cancelled' WHERE reference = 'ob-state'`); err != nil {
		t.Fatalf("cancel obligation: %v", err)
	}
	before = f1lSnapshot(t, st)
	invalidState := f1lSubmit(t, handler, f1eOwner1(), openedState.Reference, `{}`, "invalid-state")
	f1iAssertProblem(t, invalidState, http.StatusConflict, "/obligation", "invalid_state")
	if f1lSnapshot(t, st) != before {
		t.Fatal("invalid_state refusal changed stored state")
	}
}

func TestSubmissionInterruptedWhileStoringResponse(t *testing.T) {
	t.Parallel()
	base, st := openFilingTestStoreWithURL(t)
	handler := filing.NewReturnHandler(st, f1iPack(t), f1iClock(), f1oTestOptions()...)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1lPrepareCleanDraft(t, handler)
	before := f1lSnapshot(t, st)
	// Abort at the last database write, after the handler accepted the draft.
	execAdmin(t, base, `ALTER TABLE core.idempotency_record ADD CONSTRAINT interrupt_completion
		CHECK (key <> 'interrupted' OR state <> 'completed')`)
	submit := func() *httptest.ResponseRecorder {
		return f1lSubmit(t, handler, f1eOwner1(), opened.Reference, "{}", "interrupted")
	}
	failed := submit()
	execAdmin(t, base, `ALTER TABLE core.idempotency_record DROP CONSTRAINT interrupt_completion;
		UPDATE core.idempotency_record SET created_at=now()-interval '2 seconds' WHERE key='interrupted'`)
	// PostgreSQL sequences advance even on rollback. Only the sequence
	// should change, proving that the attempt reached receipt issuance.
	want := strings.TrimSuffix(before, "|1:false") + "|1:true"
	if failed.Code != http.StatusInternalServerError || f1lSnapshot(t, st) != want {
		t.Fatalf("unexpected interrupted submission: %d %s, snapshot=%s", failed.Code, failed.Body, f1lSnapshot(t, st))
	}
	retry, replay := submit(), submit()
	if retry.Code != http.StatusCreated || replay.Code != retry.Code ||
		replay.Body.String() != retry.Body.String() || countF1oReceipts(t, st) != 1 {
		t.Fatalf("retry=%d %s replay=%d %s", retry.Code, retry.Body, replay.Code, replay.Body)
	}
}
