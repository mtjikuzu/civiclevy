package filing_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const f5hExpectedLine = "/fields/box_05_net_tax_due: original 14999.50, corrected 15000.00, difference -0.50"

func f5hCorrectionsPath(ref string, version int) string {
	return "/api/v1/returns/" + ref + "/versions/" + jsonNumber(version) + "/corrections"
}

func f5hDecodeCorrections(t *testing.T, rec *httptest.ResponseRecorder) []filing.CorrectionItemView {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	var items []filing.CorrectionItemView
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode corrections: %v; body=%s", err, rec.Body.String())
	}
	return items
}

func f5hAutoCorrectedHandedOver(t *testing.T) (http.Handler, *store.Store, filing.ReturnView) {
	t.Helper()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, f1sRegistration)
	f1iSeedObligation(t, st, f1sRegistration, "ob-1", f1sPeriodStart, f1sPeriodEnd, "open")
	opened := f1iOpenReturn(t, handler, "ob-1")
	f5gSaveDraft(t, handler, opened.Reference, f5gFieldsWithinTolerance)
	submitted := f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, "f5h-auto"), http.StatusCreated)
	if submitted.Version != 1 || submitted.State != filing.ReturnStateSubmitted {
		t.Fatalf("submitted version = %+v, want version 1 submitted", submitted)
	}
	return handler, st, opened
}

func f5hReceiveAcknowledgement(t *testing.T, st *store.Store, handoffRef string,
	references []string, eventID string, at time.Time,
) error {
	t.Helper()
	pack := f1iPack(t)
	ack := f1uAcknowledgement(t, handoffRef, references, f1uJournalReference, at)
	event := f1uAcknowledgementEvent(t, eventID, ack, at)
	inbox := filing.NewInbox(st, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(pack).Apply))
	return inbox.Receive(t.Context(), filing.Destination, event)
}

func f5hHandoffFor(t *testing.T, st *store.Store, returnRef string) (string, string) {
	t.Helper()
	var handoffRef, businessRef string
	if err := st.QueryRow(t.Context(),
		`SELECT h.reference, e.business_reference
		 FROM liability_handoff h
		 JOIN liability_handoff_entry e ON e.handoff = h.reference
		 WHERE h."return" = $1
		 ORDER BY e.sequence LIMIT 1`, returnRef).Scan(&handoffRef, &businessRef); err != nil {
		t.Fatalf("read handoff for %s: %v", returnRef, err)
	}
	return handoffRef, businessRef
}

func TestF5hGetCorrectionsServesItemsAndEmptyListUnderReturnReadAccess(t *testing.T) {
	t.Parallel()
	handler, st, opened := f5hAutoCorrectedHandedOver(t)
	ref := opened.Reference

	items := f5hDecodeCorrections(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f5hCorrectionsPath(ref, 2), "", ""))
	want := filing.CorrectionItemView{
		Pointer: f5gAutoRulePointer, Original: "14999.50",
		Corrected: "15000.00", Difference: "-0.50",
	}
	if len(items) != 1 || items[0] != want {
		t.Fatalf("version 2 corrections = %+v, want [%+v]", items, want)
	}
	clean := f5hDecodeCorrections(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f5hCorrectionsPath(ref, 1), "", ""))
	if clean == nil || len(clean) != 0 {
		t.Fatalf("version 1 corrections = %+v, want empty list", clean)
	}
	if got := strings.TrimSpace(f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f5hCorrectionsPath(ref, 1), "", "").Body.String()); got != "[]" {
		t.Fatalf("empty corrections body = %s, want []", got)
	}
	staff := f5hDecodeCorrections(t, f1lRequest(t, handler, f1eCheckerA(), http.MethodGet,
		f5hCorrectionsPath(ref, 2), "", ""))
	if len(staff) != 1 || staff[0] != want {
		t.Fatalf("staff corrections = %+v, want [%+v]", staff, want)
	}

	before := f5gSnapshot(t, st)
	for _, tc := range []struct {
		name    string
		actor   auth.Principal
		method  string
		target  string
		status  int
		pointer string
		reason  string
	}{
		{"other applicant", f1eOwner2(), http.MethodGet,
			f5hCorrectionsPath(ref, 2), http.StatusNotFound, "", ""},
		{"out of scope staff", f1iCheckerB(), http.MethodGet,
			f5hCorrectionsPath(ref, 2), http.StatusNotFound, "", ""},
		{"caller without role", auth.Principal{ID: "principal-norole"}, http.MethodGet,
			f5hCorrectionsPath(ref, 2), http.StatusForbidden, "/roles", "role_missing"},
		{"staff without office", auth.Principal{
			ID: "principal-staff", Roles: []auth.Role{auth.RoleChecker},
		}, http.MethodGet, f5hCorrectionsPath(ref, 2),
			http.StatusForbidden, "/office", "office_scope"},
		{"missing return", f1eOwner1(), http.MethodGet,
			f5hCorrectionsPath("return-missing", 2), http.StatusNotFound, "", ""},
		{"missing version", f1eOwner1(), http.MethodGet,
			f5hCorrectionsPath(ref, 3), http.StatusNotFound, "", ""},
		{"zero version", f1eOwner1(), http.MethodGet,
			"/api/v1/returns/" + ref + "/versions/0/corrections",
			http.StatusNotFound, "", ""},
		{"invalid version", f1eOwner1(), http.MethodGet,
			"/api/v1/returns/" + ref + "/versions/x/corrections",
			http.StatusNotFound, "", ""},
		{"wrong method", f1eOwner1(), http.MethodPost,
			f5hCorrectionsPath(ref, 2), http.StatusMethodNotAllowed, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := f1lRequest(t, handler, tc.actor, tc.method, tc.target, "", "")
			f1iAssertProblem(t, rec, tc.status, tc.pointer, tc.reason)
			if f5gSnapshot(t, st) != before {
				t.Fatalf("%s changed stored state", tc.name)
			}
		})
	}
	noPrincipal := f1iRequestNoPrincipal(t, handler, http.MethodGet,
		f5hCorrectionsPath(ref, 2), "")
	f1iAssertProblem(t, noPrincipal, http.StatusUnauthorized, "", "")
	if f5gSnapshot(t, st) != before {
		t.Fatal("missing principal changed stored state")
	}

	if _, err := st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
		f1sRegistration, filing.ViewBootstrapping); err != nil {
		t.Fatalf("mark view bootstrapping: %v", err)
	}
	staleSnapshot := f5gSnapshot(t, st)
	rec := f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f5hCorrectionsPath(ref, 2), "", "")
	f1iAssertProblem(t, rec, http.StatusConflict, "/registration_reference",
		"registration_view_not_ready")
	if f5gSnapshot(t, st) != staleSnapshot {
		t.Fatal("bootstrapping refusal changed stored state")
	}
	if _, err := st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
		f1sRegistration, filing.ViewReady); err != nil {
		t.Fatalf("restore view ready: %v", err)
	}
	if f5gSnapshot(t, st) != before {
		t.Fatal("restoring view ready changed snapshot")
	}
}

func TestF5hAcknowledgementReleasesCorrectionAppendixWithAssessmentNotice(t *testing.T) {
	t.Parallel()
	_, st, opened := f5hAutoCorrectedHandedOver(t)
	ref := opened.Reference
	handoffRef, businessRef := f5hHandoffFor(t, st, ref)
	if handoffRef == "" || businessRef != ref+"/v2/post/1" {
		t.Fatalf("handoff = %q business %q, want version 2 posting", handoffRef, businessRef)
	}
	f5hAssertNoticeEvents(t, st, 0, 0)

	ackAt := f1iInstant.Add(5 * time.Second)
	if err := f5hReceiveAcknowledgement(t, st, handoffRef,
		[]string{businessRef}, f1uAckEventID, ackAt); err != nil {
		t.Fatalf("receive acknowledgement: %v", err)
	}
	f5hAssertNoticeEvents(t, st, 1, 1)
	f5hAssertCorrectionAppendix(t, st, ref, ackAt, "notice-000002", "notice-000003", 3)

	before := f5gSnapshot(t, st)
	if err := f5hReceiveAcknowledgement(t, st, handoffRef,
		[]string{businessRef}, "ack-evt-f5h-repeat", ackAt); err != nil {
		t.Fatalf("receive repeated acknowledgement: %v", err)
	}
	if after := f5gSnapshot(t, st); after != before {
		t.Fatalf("repeated acknowledgement changed stored state: before=%s after=%s", before, after)
	}
	f5hAssertNoticeEvents(t, st, 1, 1)
}

func TestF5hAcknowledgementWithoutCorrectionsSendsNoAppendix(t *testing.T) {
	t.Parallel()
	st, opened, handoffRef, businessRef := f1uPrepareHandedOver(t)
	handler := filing.NewReturnHandler(st, f1iPack(t), f1iClock(), f1oTestOptions()...)
	items := f5hDecodeCorrections(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f5hCorrectionsPath(opened.Reference, 1), "", ""))
	if len(items) != 0 {
		t.Fatalf("uncorrected version corrections = %+v, want empty list", items)
	}
	f5hAssertNoticeEvents(t, st, 0, 0)
	ackAt := f1iInstant.Add(5 * time.Second)
	if err := f5hReceiveAcknowledgement(t, st, handoffRef,
		[]string{businessRef}, f1uAckEventID, ackAt); err != nil {
		t.Fatalf("receive acknowledgement: %v", err)
	}
	f5hAssertNoticeEvents(t, st, 1, 0)
}

func TestF5hCorrectionAppendixRollsBackWithAcknowledgementAndRetries(t *testing.T) {
	t.Parallel()
	_, st, opened := f5hAutoCorrectedHandedOver(t)
	ref := opened.Reference
	handoffRef, businessRef := f5hHandoffFor(t, st, ref)
	pack := f1iPack(t)
	ackAt := f1iInstant.Add(5 * time.Second)
	ack := f1uAcknowledgement(t, handoffRef, []string{businessRef}, f1uJournalReference, ackAt)
	event := f1uAcknowledgementEvent(t, "ack-f5h-rollback", ack, ackAt)
	before := f5gSnapshot(t, st)
	if err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		applier := filing.NewHandoffAcknowledgements(pack)
		if err := applier.Apply(ctx, tx, event); err != nil {
			return err
		}
		return context.Canceled
	}); err == nil {
		t.Fatal("cancelled transaction succeeded")
	}
	if after := f5gSnapshot(t, st); after != before {
		t.Fatalf("rolled back acknowledgement changed stored state: before=%s after=%s",
			before, after)
	}
	f5hAssertNoticeEvents(t, st, 0, 0)
	inbox := filing.NewInbox(st, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(pack).Apply))
	if err := inbox.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("receive acknowledgement after rollback: %v", err)
	}
	f5hAssertNoticeEvents(t, st, 1, 1)
	f5hAssertCorrectionAppendix(t, st, ref, ackAt, "notice-000004", "notice-000005", 5)
}

func f5hNoticeEventCount(t *testing.T, st *store.Store, action string) int64 {
	t.Helper()
	return f5gCount(t, st, `SELECT count(*) FROM outbox WHERE event_type = $1`,
		filing.EventType(action))
}

func f5hAssertNoticeEvents(t *testing.T, st *store.Store, assessments, appendices int64) {
	t.Helper()
	if got := f5hNoticeEventCount(t, st, filing.ActionFilingAssessmentNotice); got != assessments {
		t.Fatalf("filing_assessment_notice events = %d, want %d", got, assessments)
	}
	if got := f5hNoticeEventCount(t, st, filing.ActionFilingCorrectionAppendix); got != appendices {
		t.Fatalf("filing_correction_appendix events = %d, want %d", got, appendices)
	}
}

func f5hAssertCorrectionAppendix(t *testing.T, st *store.Store, ref string, at time.Time,
	assessmentNotice, appendixNotice string, noticeSequence int64,
) {
	t.Helper()
	var assessmentSequence int
	if err := st.QueryRow(t.Context(),
		`SELECT sequence FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionFilingAssessmentNotice)).Scan(&assessmentSequence); err != nil {
		t.Fatalf("read assessment notice sequence: %v", err)
	}
	var eventID, eventType, source, subject string
	var revision, sequence int
	var eventTime time.Time
	var raw []byte
	if err := st.QueryRow(t.Context(),
		`SELECT event_id, event_type, source, subject, revision, sequence, event_time, data
		 FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionFilingCorrectionAppendix)).
		Scan(&eventID, &eventType, &source, &subject, &revision, &sequence,
			&eventTime, &raw); err != nil {
		t.Fatalf("read correction appendix event: %v", err)
	}
	wantID := "filing-correction-appendix:" + ref + ":v2"
	if eventID != wantID ||
		eventType != filing.EventType(filing.ActionFilingCorrectionAppendix) ||
		source != filing.Source || subject != f1sRegistration || revision != 1 ||
		sequence != assessmentSequence+1 || !eventTime.Equal(at) {
		t.Fatalf("correction appendix envelope = id=%s type=%s source=%s subject=%s rev=%d seq=%d at=%s",
			eventID, eventType, source, subject, revision, sequence,
			eventTime.Format(time.RFC3339))
	}
	var payload filing.CorrectionAppendixPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode correction appendix payload: %v", err)
	}
	want := filing.CorrectionAppendixPayload{
		NoticeNumber:           appendixNotice,
		AssessmentNoticeNumber: assessmentNotice,
		TaxpayerReference:      "taxpayer-000000001",
		RegistrationReference:  f1sRegistration,
		Obligation:             "ob-1",
		ReturnType:             "vat_monthly",
		PeriodStart:            f1sPeriodStart,
		PeriodEnd:              f1sPeriodEnd,
		Return:                 ref,
		Version:                2,
		Corrections:            f5hExpectedLine,
	}
	if payload != want {
		t.Fatalf("correction appendix payload = %+v, want %+v", payload, want)
	}
	f5hAssertAppendixSchemaAndPrivacy(t, raw)
	var sequenceLast int64
	var called bool
	if err := st.QueryRow(t.Context(),
		`SELECT last_value, is_called FROM filing_notice_number_seq`).Scan(&sequenceLast, &called); err != nil {
		t.Fatalf("read notice number sequence: %v", err)
	}
	if !called || sequenceLast != noticeSequence {
		t.Fatalf("notice number sequence = %d called=%v, want %d called",
			sequenceLast, called, noticeSequence)
	}
}

func f5hAssertAppendixSchemaAndPrivacy(t *testing.T, raw []byte) {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatalf("decode correction appendix object: %v", err)
	}
	if object["schema_id"] != "FilingCorrectionAppendix" || object["schema_version"] != float64(1) {
		t.Fatalf("correction appendix schema = %v/%v, want FilingCorrectionAppendix/1",
			object["schema_id"], object["schema_version"])
	}
	for _, forbidden := range []string{"email", "phone", "tin", "address", "addresses", "contact"} {
		if _, found := object[forbidden]; found {
			t.Errorf("filing_correction_appendix payload carries contact field %q", forbidden)
		}
	}
}

func TestF5hCorrectionsServiceRefusesUnavailableInputs(t *testing.T) {
	t.Parallel()
	var nilService *filing.ReturnService
	if _, err := nilService.GetCorrections(t.Context(), f1eOwner1(), "return-1", 1); err == nil {
		t.Fatal("nil GetCorrections succeeded")
	}
	if _, err := filing.NewReturnService(nil, nil, nil).GetCorrections(
		t.Context(), f1eOwner1(), "return-1", 1); err == nil {
		t.Fatal("GetCorrections without store succeeded")
	}
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, f1sRegistration)
	f1iSeedObligation(t, st, f1sRegistration, "ob-1", f1sPeriodStart, f1sPeriodEnd, "open")
	opened := f1iOpenReturn(t, handler, "ob-1")
	before := f5gSnapshot(t, st)
	rec := f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f5hCorrectionsPath(opened.Reference, 1), "", "")
	f1iAssertProblem(t, rec, http.StatusNotFound, "", "")
	if f5gSnapshot(t, st) != before {
		t.Fatal("missing version refusal changed stored state")
	}
}
