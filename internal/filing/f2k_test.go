package filing_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/simulated/accounting"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	f2kReason       = "Correct the audited figures"
	f2kV2ReverseRef = "/v2/reverse/1"
	f2kV3PostRef    = "/v3/post/1"
	f2kAmountV3     = "30000.00"
	f2kFieldsV3     = `{"box_01_std_sales":"400000.00","box_02_output_vat":"40000.00",` +
		`"box_03_input_vat":"10000.00","box_04_import_vat":"0.00",` +
		`"box_05_net_tax_due":"30000.00"}`
	f2kFieldsV4 = `{"box_01_std_sales":"350000.00","box_02_output_vat":"35000.00",` +
		`"box_03_input_vat":"10000.00","box_04_import_vat":"0.00",` +
		`"box_05_net_tax_due":"25000.00"}`
	f2kWithdrawalSuffix = "/withdrawal"
)

func f2kWithdrawalPath(ref string, version int) string {
	return f1lVersionsPath(ref) + "/" + jsonNumber(version) + f2kWithdrawalSuffix
}

func f2kAmendDraft(t *testing.T, handler http.Handler, ref, fields, reason string) {
	t.Helper()
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		f2iAmendPath(ref), `{"reason":"`+reason+`"}`), http.StatusCreated)
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(ref), `{"revision":1,"fields":`+fields+`}`), http.StatusOK)
}

func f2kSubmitAmendment(t *testing.T, handler http.Handler, ref, fields, key string) filing.ReturnVersionView {
	t.Helper()
	f2kAmendDraft(t, handler, ref, fields, f2kReason)
	return f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), ref,
		f2jV2Body, key), http.StatusCreated)
}

func f2kCount(t *testing.T, st *store.Store, query string) int64 {
	t.Helper()
	return f2jCount(t, st, query)
}

func f2kVersionState(t *testing.T, st *store.Store, ref string, version int) string {
	t.Helper()
	var state string
	if err := st.QueryRow(t.Context(),
		`SELECT state FROM return_version WHERE "return" = $1 AND version_no = $2`,
		ref, version).Scan(&state); err != nil {
		t.Fatalf("read version %s/v%d state: %v", ref, version, err)
	}
	return state
}

func f2kStanding(t *testing.T, st *store.Store, ref string) int {
	t.Helper()
	var standing int
	if err := st.QueryRow(t.Context(),
		`SELECT standing_version FROM tax_return WHERE reference = $1`, ref).
		Scan(&standing); err != nil {
		t.Fatalf("read standing version: %v", err)
	}
	return standing
}

// TestF2kWaitingVersionAssessesAndReversesNewStanding proves the waiting
// version stays out of assessment until the prior handoff is acknowledged, then
// reverses the version that stood at that moment rather than the one before it.
func TestF2kWaitingVersionAssessesAndReversesNewStanding(t *testing.T) {
	t.Parallel()
	_, accountingStore, filingStore, handler := f2jStores(t)
	opened := f1sSeedAndOpen(t, handler, filingStore, f2jFields42500)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, "f2k-v1"), http.StatusCreated)
	receiver := accounting.NewReceiver(accountingStore, f1iClock())
	inbox := filing.NewInbox(filingStore, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(f1iPack(t)).Apply))
	f2jPostFirstVersion(t, accountingStore, filingStore, receiver, inbox)
	handoffOne := f2kSingleHandoff(t, filingStore)
	versionOneBefore := f2iVersionRow(t, filingStore, opened.Reference, 1)

	f2jSubmitAmendment(t, handler, filingStore, opened.Reference, versionOneBefore)
	handoffTwo, _, rawTwo := f2jOutboxHandoff(t, filingStore)

	waiting := f2kSubmitAmendment(t, handler, opened.Reference, f2kFieldsV3,
		"f2k-v3")
	f2kAssertWaitingVersion(t, waiting, opened.Reference)
	f2kAssertNoHandoffFor(t, filingStore, opened.Reference, 3)
	f2kAssertThirdSubmissionRefused(t, handler, filingStore, opened.Reference)

	replyTwo := f2jDeliverSupersede(t, accountingStore, receiver, opened.Reference,
		handoffOne, handoffTwo, rawTwo)
	f2jAcknowledge(t, inbox, "f2k-ack-2", replyTwo)
	view := f1lDecodeVersion(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(opened.Reference, 3), "", ""), http.StatusOK)
	if view.State != filing.ReturnStateHandedOver || view.Revision != 5 ||
		len(view.History) != 5 ||
		view.History[2].FromState != filing.ReturnStateAwaitingPrior ||
		view.History[2].ToState != filing.ReturnStateSubmitted ||
		view.History[4].ToState != filing.ReturnStateHandedOver {
		t.Fatalf("released version 3 = %+v, want handed_over after awaiting_prior", view)
	}
	f2kAssertVersionThreeReversesVersionTwo(t, handler, filingStore, opened.Reference)
}

func f2kAssertWaitingVersion(t *testing.T, view filing.ReturnVersionView, ref string) {
	t.Helper()
	if view.Return != ref || view.Version != 3 || view.PriorVersion != 2 ||
		view.State != filing.ReturnStateAwaitingPrior || view.Revision != 2 ||
		view.Receipt == nil || view.Receipt.Version != 3 ||
		len(view.History) != 2 ||
		view.History[0].ToState != filing.ReturnStateSubmitted ||
		view.History[1].FromState != filing.ReturnStateSubmitted ||
		view.History[1].ToState != filing.ReturnStateAwaitingPrior {
		t.Fatalf("waiting version 3 = %+v", view)
	}
}

func f2kAssertNoHandoffFor(t *testing.T, st *store.Store, ref string, version int) {
	t.Helper()
	var handoffs, assessments, assessedEvents int64
	if err := st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM liability_handoff_entry e
		  JOIN liability_handoff h ON h.reference = e.handoff
		  WHERE h."return" = $1 AND e.version_no = $3),
		(SELECT count(*) FROM assessment WHERE "return" = $1 AND version_no = $3),
		(SELECT count(*) FROM outbox WHERE event_type = $2
		   AND data->>'version' = $4)`,
		ref, filing.EventType(filing.ActionReturnAssessed),
		version, jsonNumber(version)).Scan(&handoffs, &assessments, &assessedEvents); err != nil {
		t.Fatalf("read waiting version side effects: %v", err)
	}
	if handoffs != 0 || assessments != 0 || assessedEvents != 0 {
		t.Fatalf("waiting version side effects = handoffs %d assessments %d events %d, want none",
			handoffs, assessments, assessedEvents)
	}
}

func f2kAssertThirdSubmissionRefused(t *testing.T, handler http.Handler,
	st *store.Store, ref string,
) {
	t.Helper()
	f2kAmendDraft(t, handler, ref, f2kFieldsV4, "Another amendment")
	before := f2iSnapshot(t, st)
	rec := f1lSubmit(t, handler, f1eOwner1(), ref, f2jV2Body, "f2k-v4")
	f1iAssertProblem(t, rec, http.StatusConflict, "/return", "version_in_flight")
	if got := f2iSnapshot(t, st); got != before {
		t.Fatalf("refused third submission changed state:\nbefore=%s\nafter=%s", before, got)
	}
}

func f2kSingleHandoff(t *testing.T, st *store.Store) string {
	t.Helper()
	var ref string
	if err := st.QueryRow(t.Context(),
		`SELECT reference FROM liability_handoff ORDER BY reference LIMIT 1`).Scan(&ref); err != nil {
		t.Fatalf("read first handoff: %v", err)
	}
	return ref
}

func f2kAssertVersionThreeReversesVersionTwo(t *testing.T, handler http.Handler,
	st *store.Store, ref string,
) {
	t.Helper()
	if got := f2kVersionState(t, st, ref, 3); got != filing.ReturnStateHandedOver {
		t.Fatalf("version 3 state = %q, want handed_over", got)
	}
	if standing := f2kStanding(t, st, ref); standing != 3 {
		t.Fatalf("standing version = %d, want 3", standing)
	}
	_, payload, _ := f2jOutboxHandoff(t, st)
	if payload.Cause != filing.HandoffCauseSupersede || len(payload.Entries) != 2 {
		t.Fatalf("version 3 handoff = %+v", payload)
	}
	reverse, post := payload.Entries[0], payload.Entries[1]
	if reverse.Kind != filing.HandoffEntryReverse ||
		reverse.BusinessReference != ref+f2kV2ReverseRef ||
		reverse.VersionNo != 2 || reverse.Reverses != ref+f2jV2PostRef ||
		post.Kind != filing.HandoffEntryPost || post.BusinessReference != ref+f2kV3PostRef ||
		post.VersionNo != 3 || post.Amount != f2kAmountV3 {
		t.Fatalf("version 3 handoff entries = %+v", payload.Entries)
	}
	counts := map[string]int64{
		`SELECT count(*) FROM return_version`:                                 3,
		`SELECT count(*) FROM assessment`:                                     3,
		`SELECT count(*) FROM liability_handoff`:                              3,
		`SELECT count(*) FROM return_standing`:                                3,
		`SELECT count(*) FROM liability_handoff_entry WHERE kind = 'reverse'`: 2,
	}
	for query, want := range counts {
		if got := f2kCount(t, st, query); got != want {
			t.Fatalf("count %q = %d, want %d", query, got, want)
		}
	}
	rows := f1lDecodeVersions(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionsPath(ref), "", ""))
	if len(rows) != 3 || rows[0].State != filing.ReturnStatePosted ||
		rows[1].State != filing.ReturnStatePosted ||
		rows[2].State != filing.ReturnStateHandedOver {
		t.Fatalf("version states = %+v, want posted/posted/handed_over", rows)
	}
}

// TestF2kWithdrawWaitingVersionLeavesStandingUnchanged proves the owner can
// withdraw a version waiting behind one in flight: it ends withdrawn, the
// standing version and earlier version stay untouched, and one event is
// published.
func TestF2kWithdrawWaitingVersionLeavesStandingUnchanged(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	opened := f1sSeedAndOpen(t, handler, st, f2jFields42500)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, "f2k-withdraw-v1"), http.StatusCreated)
	f2kSubmitAmendment(t, handler, opened.Reference, f2jFields38000,
		"f2k-withdraw-v2")
	versionOne := f2iVersionRow(t, st, opened.Reference, 1)
	obligation := f2iObligationRow(t, st)

	ref := f2kWithdrawalPath(opened.Reference, 2)
	withdrawn := f1lDecodeVersion(t, f1iRequest(t, handler, f1eOwner1(),
		http.MethodPost, ref, ""), http.StatusOK)
	if withdrawn.Version != 2 || withdrawn.State != filing.ReturnStateWithdrawn ||
		withdrawn.Revision != 3 || len(withdrawn.History) != 3 ||
		withdrawn.History[2].FromState != filing.ReturnStateAwaitingPrior ||
		withdrawn.History[2].ToState != filing.ReturnStateWithdrawn ||
		withdrawn.History[2].Cause != "withdrawn" {
		t.Fatalf("withdrawn version = %+v", withdrawn)
	}
	if got := f2iVersionRow(t, st, opened.Reference, 1); got != versionOne {
		t.Fatalf("version 1 changed on withdrawal:\nbefore=%s\nafter=%s", versionOne, got)
	}
	if got := f2iObligationRow(t, st); got != obligation {
		t.Fatalf("obligation changed on withdrawal:\nbefore=%s\nafter=%s", obligation, got)
	}
	if standing := f2kStanding(t, st, opened.Reference); standing != 1 {
		t.Fatalf("standing version = %d, want 1", standing)
	}
	f2kAssertWithdrawnEvent(t, st, opened.Reference)
	f2kAssertWithdrawalCounts(t, st)
	f2kAssertWithdrawalRefusals(t, handler, st, opened.Reference)
}

func f2kAssertWithdrawnEvent(t *testing.T, st *store.Store, ref string) {
	t.Helper()
	var raw []byte
	if err := st.QueryRow(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionReturnVersionWithdrawn)).Scan(&raw); err != nil {
		t.Fatalf("read return_version_withdrawn event: %v", err)
	}
	var payload filing.ReturnVersionWithdrawnPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode return_version_withdrawn: %v; body=%s", err, raw)
	}
	want := filing.ReturnVersionWithdrawnPayload{
		SchemaID: "ReturnVersionWithdrawn", SchemaVersion: 1,
		Return: ref, Version: 2, Reason: f2kReason,
	}
	if payload != want {
		t.Fatalf("return_version_withdrawn = %+v, want %+v", payload, want)
	}
}

func f2kAssertWithdrawalCounts(t *testing.T, st *store.Store) {
	t.Helper()
	counts := map[string]int64{
		`SELECT count(*) FROM return_version`:         2,
		`SELECT count(*) FROM return_version_history`: 6,
		`SELECT count(*) FROM assessment`:             1,
		`SELECT count(*) FROM liability_handoff`:      1,
		`SELECT count(*) FROM return_standing`:        1,
		`SELECT count(*) FROM outbox WHERE event_type = '` +
			filing.EventType(filing.ActionReturnVersionWithdrawn) + `'`: 1,
	}
	for query, want := range counts {
		if got := f2kCount(t, st, query); got != want {
			t.Fatalf("count %q = %d, want %d", query, got, want)
		}
	}
}

func f2kAssertWithdrawalRefusals(t *testing.T, handler http.Handler,
	st *store.Store, ref string,
) {
	t.Helper()
	before := f2iSnapshot(t, st)
	cases := []struct {
		name    string
		actor   auth.Principal
		path    string
		method  string
		status  int
		pointer string
		reason  string
	}{
		{"assessed version", f1eOwner1(), f2kWithdrawalPath(ref, 1), http.MethodPost,
			http.StatusConflict, "/version", "version_not_withdrawable"},
		{"already withdrawn", f1eOwner1(), f2kWithdrawalPath(ref, 2), http.MethodPost,
			http.StatusConflict, "/version", "version_not_withdrawable"},
		{"unknown version", f1eOwner1(), f2kWithdrawalPath(ref, 9), http.MethodPost,
			http.StatusNotFound, "", ""},
		{"malformed version", f1eOwner1(), f1lVersionsPath(ref) + "/abc" + f2kWithdrawalSuffix,
			http.MethodPost, http.StatusNotFound, "", ""},
		{"other applicant", f1eOwner2(), f2kWithdrawalPath(ref, 2), http.MethodPost,
			http.StatusNotFound, "", ""},
		{"wrong method", f1eOwner1(), f2kWithdrawalPath(ref, 2), http.MethodGet,
			http.StatusMethodNotAllowed, "", ""},
	}
	for _, tc := range cases {
		rec := f2kWithdrawalRequest(t, handler, tc.actor, tc.method, tc.path)
		f1iAssertProblem(t, rec, tc.status, tc.pointer, tc.reason)
		if got := f2iSnapshot(t, st); got != before {
			t.Fatalf("%s changed state:\nbefore=%s\nafter=%s", tc.name, before, got)
		}
	}
	missing := f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		f2kWithdrawalPath("return-missing", 1), "")
	f1iAssertProblem(t, missing, http.StatusNotFound, "", "")
	noPrincipal := f1iRequestNoPrincipal(t, handler, http.MethodPost, f2kWithdrawalPath(ref, 2), "")
	f1iAssertProblem(t, noPrincipal, http.StatusUnauthorized, "", "")
}

func f2kWithdrawalRequest(t *testing.T, handler http.Handler,
	actor auth.Principal, method, path string,
) *httptest.ResponseRecorder {
	t.Helper()
	return f1iRequest(t, handler, actor, method, path, "")
}

// TestF2kSchemaAllowsOneInFlightAndOneWaitingVersion proves the partial unique
// index refuses a second in-flight version while accepting one waiting version
// beside the in-flight one.
func TestF2kSchemaAllowsOneInFlightAndOneWaitingVersion(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	opened := f1sSeedAndOpen(t, handler, st, f2jFields42500)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, "f2k-schema-v1"), http.StatusCreated)
	before := f2iSnapshot(t, st)

	_, err := st.Exec(t.Context(), f2kDirectVersionSQL, opened.Reference, 2,
		filing.ReturnKindTaxpayerAmendment, 1, filing.ReturnStateSubmitted)
	f1mAssertUniqueViolation(t, err, "return_version_in_flight_key")
	if got := f2iSnapshot(t, st); got != before {
		t.Fatalf("refused second in-flight row changed state:\nbefore=%s\nafter=%s", before, got)
	}
	if _, err := st.Exec(t.Context(), f2kDirectVersionSQL, opened.Reference, 2,
		filing.ReturnKindTaxpayerAmendment, 1, filing.ReturnStateAwaitingPrior); err != nil {
		t.Fatalf("insert waiting version beside in-flight one: %v", err)
	}
	if got := f2kVersionState(t, st, opened.Reference, 2); got != filing.ReturnStateAwaitingPrior {
		t.Fatalf("waiting version state = %q, want awaiting_prior", got)
	}
}

func TestF2kWithdrawalServiceUnavailable(t *testing.T) {
	t.Parallel()
	var nilService *filing.ReturnService
	if _, err := nilService.WithdrawVersion(t.Context(), f1eOwner1(), "return-1", 1); err == nil {
		t.Fatal("nil ReturnService WithdrawVersion succeeded")
	}
	withoutStore := filing.NewReturnService(nil, f1iPack(t), f1iClock())
	if _, err := withoutStore.WithdrawVersion(t.Context(), f1eOwner1(), "return-1", 1); err == nil {
		t.Fatal("ReturnService without store WithdrawVersion succeeded")
	}
}

// TestF2kWithdrawingInFlightVersionReleasesWaitingVersion proves withdrawing
// the version in flight releases the waiting version in the same transaction
// and assesses it as the new standing version.
func TestF2kWithdrawingInFlightVersionReleasesWaitingVersion(t *testing.T) {
	t.Parallel()
	base, accountingStore, filingStore, handler := f2jStores(t)
	opened := f1sSeedAndOpen(t, handler, filingStore, f2jFields42500)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, "f2k-release-v1"), http.StatusCreated)
	receiver := accounting.NewReceiver(accountingStore, f1iClock())
	inbox := filing.NewInbox(filingStore, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(f1iPack(t)).Apply))
	f2jPostFirstVersion(t, accountingStore, filingStore, receiver, inbox)

	f1sInstallHandoffFailure(t, base)
	f2kAmendDraft(t, handler, opened.Reference, f2jFields38000, f2kReason)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		f2jV2Body, "f2k-release-v2"), http.StatusCreated)
	if got := f2kVersionState(t, filingStore, opened.Reference, 2); got != filing.ReturnStateSubmitted {
		t.Fatalf("version 2 state after rolled back handoff = %q, want submitted", got)
	}
	f1sRemoveHandoffFailure(t, base)

	waiting := f2kSubmitAmendment(t, handler, opened.Reference, f2kFieldsV3,
		"f2k-release-v3")
	if waiting.Version != 3 || waiting.State != filing.ReturnStateAwaitingPrior {
		t.Fatalf("waiting version 3 = %+v", waiting)
	}
	withdrawn := f1lDecodeVersion(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		f2kWithdrawalPath(opened.Reference, 2), ""), http.StatusOK)
	if withdrawn.Version != 2 || withdrawn.State != filing.ReturnStateWithdrawn {
		t.Fatalf("withdrawn version 2 = %+v", withdrawn)
	}
	if got := f2kVersionState(t, filingStore, opened.Reference, 3); got != filing.ReturnStateHandedOver {
		t.Fatalf("released version 3 state = %q, want handed_over", got)
	}
	if standing := f2kStanding(t, filingStore, opened.Reference); standing != 3 {
		t.Fatalf("standing version after releasing withdrawal = %d, want 3", standing)
	}
	_, payload, _ := f2jOutboxHandoff(t, filingStore)
	if payload.Cause != filing.HandoffCauseSupersede || len(payload.Entries) != 2 ||
		payload.Entries[0].Reverses != opened.Reference+f2jV1PostRef ||
		payload.Entries[1].VersionNo != 3 {
		t.Fatalf("released version 3 handoff = %+v", payload)
	}
}

const f2kDirectVersionSQL = `INSERT INTO return_version
 ("return", version_no, kind, prior_version, state, channel, definition_code, definition_version,
  content, content_digest, submitted_by, filed_at, filed_on)
 VALUES ($1, $2, $3, $4, $5, 'api', 'vat_monthly', 1,
         '{"fields":{}}'::jsonb, repeat('b', 64), 'principal-owner',
         '2027-01-05T09:00:00Z', '2027-01-05')`

func TestF2kWithdrawalRollsBackWhenEventCannotBePublished(t *testing.T) {
	t.Parallel()
	base, _, filingStore, handler := f2jStores(t)
	opened := f1sSeedAndOpen(t, handler, filingStore, f2jFields42500)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, "f2k-rollback-v1"), http.StatusCreated)
	f2kSubmitAmendment(t, handler, opened.Reference, f2jFields38000,
		"f2k-rollback-v2")
	execAdmin(t, base, `CREATE FUNCTION filing.filing_test_fail_withdrawn_event() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.event_type = 'io.civiclevy.filing.return_version_withdrawn' THEN
        RAISE EXCEPTION 'simulated withdrawn event failure';
    END IF;
    RETURN NEW;
END;
$$`)
	execAdmin(t, base, `CREATE TRIGGER filing_test_fail_withdrawn_event_trigger
BEFORE INSERT ON filing.outbox FOR EACH ROW
EXECUTE FUNCTION filing.filing_test_fail_withdrawn_event()`)
	before := f2iSnapshot(t, filingStore)
	rec := f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		f2kWithdrawalPath(opened.Reference, 2), "")
	f1iAssertProblem(t, rec, http.StatusInternalServerError, "", "")
	if got := f2iSnapshot(t, filingStore); got != before {
		t.Fatalf("failed withdrawal changed state:\nbefore=%s\nafter=%s", before, got)
	}
}

func TestF2kAcknowledgementFailsWhenReleasedVersionCannotBeAssessed(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	opened := f1sSeedAndOpen(t, handler, st, f2jFields42500)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, "f2k-assess-fail-v1"), http.StatusCreated)
	if _, err := st.Exec(t.Context(), `INSERT INTO return_version
		("return", version_no, kind, prior_version, state, channel, definition_code,
		 definition_version, content, content_digest, submitted_by, filed_at, filed_on)
		VALUES ($1, 2, 'taxpayer_amendment', 1, 'awaiting_prior', 'api', 'vat_monthly', 99,
		        '{"fields":{}}'::jsonb, repeat('c', 64), 'principal-owner',
		        '2027-01-05T09:00:00Z', '2027-01-05')`, opened.Reference); err != nil {
		t.Fatalf("insert unassessable waiting version: %v", err)
	}
	var handoffRef, businessRef string
	if err := st.QueryRow(t.Context(),
		`SELECT h.reference, e.business_reference FROM liability_handoff h
		 JOIN liability_handoff_entry e ON e.handoff = h.reference
		 WHERE h."return" = $1`, opened.Reference).Scan(&handoffRef, &businessRef); err != nil {
		t.Fatalf("read first handoff: %v", err)
	}
	at := f1iInstant.Add(5 * time.Second)
	event := f2kAcknowledgementEvent(t, accounting.Reply{
		HandoffReference: handoffRef, BusinessReferences: []string{businessRef},
		JournalReference: f1uJournalReference, AcknowledgedAt: &at,
	})
	before := f2iSnapshot(t, st)
	inbox := filing.NewInbox(st, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(f1iPack(t)).Apply))
	if err := inbox.Receive(t.Context(), filing.Destination, event); err == nil {
		t.Fatal("acknowledgement with unassessable released version succeeded")
	}
	if got := f2iSnapshot(t, st); got != before {
		t.Fatalf("failed acknowledgement changed state:\nbefore=%s\nafter=%s", before, got)
	}
}

// TestF2kConcurrentVersionRowsLeaveOneInFlightAndOneWaiting proves the partial
// unique index lets one in-flight version and one waiting version commit
// together for one return.
func TestF2kConcurrentVersionRowsLeaveOneInFlightAndOneWaiting(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1iOpenReturn(t, handler, "ob-1")
	start := make(chan struct{})
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, row := range []struct {
		version int
		kind    string
		prior   int
		state   string
	}{
		{1, filing.ReturnKindOriginal, 0, filing.ReturnStateSubmitted},
		{2, filing.ReturnKindTaxpayerAmendment, 1, filing.ReturnStateAwaitingPrior},
	} {
		wg.Add(1)
		go func(i int, row struct {
			version int
			kind    string
			prior   int
			state   string
		}) {
			defer wg.Done()
			<-start
			_, errs[i] = st.Exec(t.Context(), f2kDirectVersionSQL,
				opened.Reference, row.version, row.kind, row.prior, row.state)
		}(i, row)
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent version row %d: %v", i, err)
		}
	}
	states := []string{
		f2kVersionState(t, st, opened.Reference, 1),
		f2kVersionState(t, st, opened.Reference, 2),
	}
	found := map[string]int{}
	for _, state := range states {
		found[state]++
	}
	if found[filing.ReturnStateSubmitted] != 1 ||
		found[filing.ReturnStateAwaitingPrior] != 1 {
		t.Fatalf("concurrent version states = %v, want one submitted and one awaiting_prior", states)
	}
}

// TestF2kAcknowledgementRacingAmendmentSubmissionSerialisesPerReturn proves an
// acknowledgement and an amendment submission for the same return cannot
// interleave: the submission either waits behind the in-flight version or
// starts after it posts, and the released version is assessed and handed over
// once with one standing pointer.
func TestF2kAcknowledgementRacingAmendmentSubmissionSerialisesPerReturn(t *testing.T) {
	t.Parallel()
	_, accountingStore, filingStore, handler := f2jStores(t)
	opened := f1sSeedAndOpen(t, handler, filingStore, f2jFields42500)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, "f2k-race-v1"), http.StatusCreated)
	receiver := accounting.NewReceiver(accountingStore, f1iClock())
	inbox := filing.NewInbox(filingStore, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(f1iPack(t)).Apply))
	f2jPostFirstVersion(t, accountingStore, filingStore, receiver, inbox)
	handoffOne := f2kSingleHandoff(t, filingStore)
	versionOneBefore := f2iVersionRow(t, filingStore, opened.Reference, 1)
	f2jSubmitAmendment(t, handler, filingStore, opened.Reference, versionOneBefore)
	handoffTwo, _, rawTwo := f2jOutboxHandoff(t, filingStore)
	replyTwo := f2jDeliverSupersede(t, accountingStore, receiver, opened.Reference,
		handoffOne, handoffTwo, rawTwo)
	f2kAmendDraft(t, handler, opened.Reference, f2kFieldsV3, f2kReason)
	event := f2kAcknowledgementEvent(t, replyTwo)
	const deadlocks = `SELECT deadlocks FROM pg_stat_database WHERE datname=current_database()`
	before := f2kCount(t, filingStore, deadlocks)

	start := make(chan struct{})
	var wg sync.WaitGroup
	var ackErr error
	var rec *httptest.ResponseRecorder
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		ackErr = inbox.Receive(t.Context(), filing.Destination, event)
	}()
	go func() {
		defer wg.Done()
		<-start
		rec = f1lSubmit(t, handler, f1eOwner1(), opened.Reference, f2jV2Body,
			"f2k-race-v3")
	}()
	close(start)
	wg.Wait()
	if delta := f2kCount(t, filingStore, deadlocks) - before; delta != 0 {
		t.Errorf("PostgreSQL recorded %d deadlocks during acknowledgement and assessment", delta)
	}
	if ackErr != nil {
		t.Fatalf("acknowledge racing handoff: %v", ackErr)
	}
	view := f1lDecodeVersion(t, rec, http.StatusCreated)
	if view.Version != 3 || (view.State != filing.ReturnStateAwaitingPrior &&
		view.State != filing.ReturnStateSubmitted) {
		t.Fatalf("racing version 3 reply = %+v", view)
	}
	f2kAssertVersionThreeReversesVersionTwo(t, handler, filingStore, opened.Reference)
	if got := f2kVersionState(t, filingStore, opened.Reference, 2); got != filing.ReturnStatePosted {
		t.Fatalf("version 2 state = %q, want posted", got)
	}
	if got := f2kCount(t, filingStore,
		`SELECT count(*) FROM return_version_history`); got != 11 && got != 13 {
		t.Fatalf("version history rows = %d, want 11 or 13", got)
	}
}

func f2kAcknowledgementEvent(t *testing.T, reply accounting.Reply) filing.Event {
	t.Helper()
	if reply.AcknowledgedAt == nil {
		t.Fatal("acknowledgement reply has no acknowledged_at")
	}
	ack, err := filing.BuildLiabilityHandoffAcknowledged(reply.HandoffReference,
		reply.BusinessReferences, reply.JournalReference, *reply.AcknowledgedAt)
	if err != nil {
		t.Fatalf("build acknowledgement: %v", err)
	}
	data, err := json.Marshal(ack)
	if err != nil {
		t.Fatalf("encode acknowledgement: %v", err)
	}
	return filing.Event{
		ID: "f2k-race-ack", Source: filing.AccountingSource,
		Type:    filing.EventTypeLiabilityHandoffAcknowledged,
		Subject: reply.HandoffReference, Time: *reply.AcknowledgedAt, Data: data,
	}
}
