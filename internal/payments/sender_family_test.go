package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const senderFamilyInstant = "2026-12-29T12:00:00Z"

type senderFamilyLedgerStub struct {
	items  []WorkInFlightItem
	err    error
	source string
}

func (s *senderFamilyLedgerStub) WorkInFlight(_ context.Context, source string) ([]WorkInFlightItem, error) {
	s.source = source
	if s.err != nil {
		return nil, s.err
	}
	return s.items, nil
}

func newSenderFamilyHandlerForTest(t *testing.T, ledger SenderFamilyLedger) (http.Handler, *Store, *senderFamilyLedgerStub) {
	t.Helper()
	st := openHistoryStore(t)
	stub, ok := ledger.(*senderFamilyLedgerStub)
	if !ok {
		stub = &senderFamilyLedgerStub{}
	}
	c := clock.NewFixedClock(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
	service := NewSenderFamilyService(SenderFamilyDeps{
		Store: st, Clock: c, Ledger: stub, Writer: audit.NewWriter(c),
	})
	return NewSenderFamilyHandler(service), st, stub
}

func senderFamilyRequest(t *testing.T, h http.Handler, method, path, body string,
	role auth.Role,
) *httptest.ResponseRecorder {
	t.Helper()
	ctx := t.Context()
	if role != "" {
		ctx = auth.WithPrincipal(ctx, auth.Principal{
			ID: "principal-payments", Roles: []auth.Role{role}, Office: "A",
		})
	}
	req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeSenderFamilyProblem(t *testing.T, rec *httptest.ResponseRecorder) api.Problem {
	t.Helper()
	var problem api.Problem
	if rec.Code < 400 || rec.Header().Get("Content-Type") != api.ProblemMediaType ||
		json.Unmarshal(rec.Body.Bytes(), &problem) != nil || problem.Status != rec.Code {
		t.Fatalf("problem response = %d %s", rec.Code, rec.Body)
	}
	return problem
}

func TestSenderFamilyListAndGuards(t *testing.T) {
	t.Parallel()
	handler, _, _ := newSenderFamilyHandlerForTest(t, &senderFamilyLedgerStub{})
	if rec := senderFamilyRequest(t, handler, http.MethodGet, SenderFamiliesPath, "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated list = %d %s", rec.Code, rec.Body)
	}
	denied := senderFamilyRequest(t, handler, http.MethodGet, SenderFamiliesPath, "", auth.RoleApplicant)
	if problem := decodeSenderFamilyProblem(t, denied); denied.Code != http.StatusForbidden ||
		len(problem.Errors) != 1 || problem.Errors[0].Reason != string(domain.ReasonRoleMissing) ||
		problem.Errors[0].Pointer != "/roles" {
		t.Fatalf("non-staff list = %d %s", denied.Code, denied.Body)
	}
	wrongMethod := senderFamilyRequest(t, handler, http.MethodPost, SenderFamiliesPath, "", RolePaymentsOfficer)
	if wrongMethod.Code != http.StatusMethodNotAllowed || wrongMethod.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("wrong method list = %d allow=%q", wrongMethod.Code, wrongMethod.Header().Get("Allow"))
	}
	rec := senderFamilyRequest(t, handler, http.MethodGet, SenderFamiliesPath, "", RolePaymentsOfficer)
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	var families []SenderFamily
	if err := json.Unmarshal(rec.Body.Bytes(), &families); err != nil || len(families) != 4 {
		t.Fatalf("families = %s, %v", rec.Body, err)
	}
	wantOrder := []string{"clearing", "refund", "plan", "tourist_refund"}
	for index, family := range families {
		if family.Family != wantOrder[index] || family.State != SenderFamilyStateSimulated ||
			family.Revision != 1 || family.SwitchedAt != nil {
			t.Fatalf("family %d = %+v", index, family)
		}
	}
	notFound := senderFamilyRequest(t, handler, http.MethodGet, SenderFamiliesPath+"/other", "", RolePaymentsOfficer)
	if notFound.Code != http.StatusNotFound {
		t.Fatalf("unknown family path = %d", notFound.Code)
	}
}

func TestSenderFamilyListAttachesLedgerWorkInFlight(t *testing.T) {
	t.Parallel()
	ledger := &senderFamilyLedgerStub{items: []WorkInFlightItem{
		{Source: Source, Kind: "problem", Reference: "PP-1"},
		{Source: Source, Kind: "refund", Reference: "REF-1"},
		{Source: Source, Kind: "plan", Reference: "PLAN-1"},
	}}
	handler, _, _ := newSenderFamilyHandlerForTest(t, ledger)
	rec := senderFamilyRequest(t, handler, http.MethodGet, SenderFamiliesPath, "", RolePaymentsOfficer)
	if rec.Code != http.StatusOK {
		t.Fatalf("list with work in flight = %d %s", rec.Code, rec.Body)
	}
	var families []SenderFamily
	if err := json.Unmarshal(rec.Body.Bytes(), &families); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"clearing": {"PP-1"}, "refund": {"REF-1"}, "plan": {"PLAN-1"}, "tourist_refund": nil,
	}
	for _, family := range families {
		got := make([]string, 0, len(family.WorkInFlight))
		for _, item := range family.WorkInFlight {
			got = append(got, item.Reference)
		}
		if !slices.Equal(got, want[family.Family]) {
			t.Fatalf("family %s work in flight = %v, want %v", family.Family, got, want[family.Family])
		}
	}
}

func TestSenderFamilyListPropagatesLedgerFailure(t *testing.T) {
	t.Parallel()
	ledger := &senderFamilyLedgerStub{err: errors.New("ledger unavailable")}
	handler, _, _ := newSenderFamilyHandlerForTest(t, ledger)
	rec := senderFamilyRequest(t, handler, http.MethodGet, SenderFamiliesPath, "", RolePaymentsOfficer)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("list with failed ledger = %d %s", rec.Code, rec.Body)
	}
}

func TestSenderFamilyRefundTakeoverIgnoresOpenRefundWork(t *testing.T) {
	t.Parallel()
	ledger := &senderFamilyLedgerStub{items: []WorkInFlightItem{
		{Source: Source, Kind: "plan", Reference: "PLAN-9"},
		{Source: Source, Kind: "refund", Reference: "REF-9"},
	}}
	handler, st, _ := newSenderFamilyHandlerForTest(t, ledger)
	path := "/api/v1/payment-sender-families/refund/takeover"
	rec := senderFamilyRequest(t, handler, http.MethodPost, path, "", RolePaymentsOfficer)
	if rec.Code != http.StatusOK {
		t.Fatalf("refund takeover with open work = %d %s", rec.Code, rec.Body)
	}
	if ledger.source != Source {
		t.Fatalf("ledger source = %q", ledger.source)
	}
	var state string
	if err := st.QueryRow(t.Context(), `SELECT state FROM payments.sender_family WHERE family='refund'`).Scan(&state); err != nil || state != SenderFamilyStateReal {
		t.Fatalf("family state after takeover = %q, %v", state, err)
	}
	var family SenderFamily
	if err := json.Unmarshal(rec.Body.Bytes(), &family); err != nil ||
		family.Family != "refund" || family.State != SenderFamilyStateReal ||
		family.Revision != 2 || family.SwitchedAt == nil || family.SwitchedAt.Format(time.RFC3339) != senderFamilyInstant {
		t.Fatalf("takeover family = %+v, %v", family, err)
	}
	again := senderFamilyRequest(t, handler, http.MethodPost, path, "", RolePaymentsOfficer)
	againProblem := decodeSenderFamilyProblem(t, again)
	if again.Code != http.StatusConflict || againProblem.Errors[0].Reason != string(domain.ReasonFamilyAlreadyReal) {
		t.Fatalf("second takeover = %d %s", again.Code, again.Body)
	}
	entries, err := audit.ReadHistory(t.Context(), st, "refund")
	if err != nil || len(entries) != 1 || entries[0].Action != senderFamilyTakenOverAction ||
		entries[0].PreviousState != SenderFamilyStateSimulated ||
		entries[0].NextState != SenderFamilyStateReal ||
		entries[0].TargetKind != senderFamilyTargetKind {
		t.Fatalf("takeover history = %+v, %v", entries, err)
	}
}

func TestSenderFamilyAdoptionRequiresRealFamilyAndWrapsReference(t *testing.T) {
	t.Parallel()
	handler, st, _ := newSenderFamilyHandlerForTest(t, &senderFamilyLedgerStub{})
	adoptPath := "/api/v1/payment-sender-families/clearing/adoptions"
	rec := senderFamilyRequest(t, handler, http.MethodPost, adoptPath,
		`{"reference":"REF-1"}`, RolePaymentsOfficer)
	problem := decodeSenderFamilyProblem(t, rec)
	if rec.Code != http.StatusConflict || problem.Errors[0].Reason != string(domain.ReasonFamilyNotSwitched) {
		t.Fatalf("adopt before switch = %d %s", rec.Code, rec.Body)
	}

	insertSenderFamilyJobRun(t, st, JobLiabilityBackfill, jobStateFinished)
	takeoverPath := "/api/v1/payment-sender-families/clearing/takeover"
	if rec := senderFamilyRequest(t, handler, http.MethodPost, takeoverPath, "", RolePaymentsOfficer); rec.Code != http.StatusOK {
		t.Fatalf("takeover = %d %s", rec.Code, rec.Body)
	}
	rec = senderFamilyRequest(t, handler, http.MethodPost, adoptPath,
		`{"reference":"  REF-1  "}`, RolePaymentsOfficer)
	if rec.Code != http.StatusCreated {
		t.Fatalf("adopt = %d %s", rec.Code, rec.Body)
	}
	var adoption SenderFamilyAdoption
	wantInstant, _ := time.Parse(time.RFC3339, senderFamilyInstant)
	if err := json.Unmarshal(rec.Body.Bytes(), &adoption); err != nil ||
		adoption.Family != "clearing" || adoption.Reference != "REF-1" ||
		adoption.Revision != 1 || !adoption.AdoptedAt.Equal(wantInstant) {
		t.Fatalf("adoption = %+v, %v", adoption, err)
	}
	repeat := senderFamilyRequest(t, handler, http.MethodPost, adoptPath,
		`{"reference":"REF-1"}`, RolePaymentsOfficer)
	if repeat.Code != http.StatusCreated || repeat.Body.String() != rec.Body.String() {
		t.Fatalf("repeat adoption = %d %s", repeat.Code, repeat.Body)
	}
	var count int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM payments.sender_family_adoption
		WHERE family='clearing' AND reference='REF-1'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("adoption rows = %d, %v", count, err)
	}
	entries, err := audit.ReadHistory(t.Context(), st, "clearing:REF-1")
	if err != nil || len(entries) != 1 || entries[0].Action != senderFamilyAdoptedAction ||
		entries[0].TargetKind != senderFamilyAdoptionTargetKind {
		t.Fatalf("adoption history = %+v, %v", entries, err)
	}
}

func TestSenderFamilyAdoptionValidationAndErrors(t *testing.T) {
	t.Parallel()
	handler, _, ledger := newSenderFamilyHandlerForTest(t, &senderFamilyLedgerStub{})
	adoptPath := "/api/v1/payment-sender-families/refund/adoptions"
	takeoverPath := "/api/v1/payment-sender-families/refund/takeover"
	if rec := senderFamilyRequest(t, handler, http.MethodPost, takeoverPath, "", RolePaymentsOfficer); rec.Code != http.StatusOK {
		t.Fatalf("takeover = %d %s", rec.Code, rec.Body)
	}
	blank := senderFamilyRequest(t, handler, http.MethodPost, adoptPath,
		`{"reference":" "}`, RolePaymentsOfficer)
	blankProblem := decodeSenderFamilyProblem(t, blank)
	if blank.Code != http.StatusUnprocessableEntity || len(blankProblem.Errors) != 1 ||
		blankProblem.Errors[0].Pointer != "/reference" || blankProblem.Errors[0].Reason != "required" {
		t.Fatalf("blank adoption = %d %s", blank.Code, blank.Body)
	}
	if rec := senderFamilyRequest(t, handler, http.MethodPost, adoptPath, "{", RolePaymentsOfficer); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed adoption = %d %s", rec.Code, rec.Body)
	}
	if rec := senderFamilyRequest(t, handler, http.MethodPost,
		"/api/v1/payment-sender-families/other/adoptions", `{"reference":"REF-1"}`, RolePaymentsOfficer); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown family adoption = %d %s", rec.Code, rec.Body)
	}
	wrongMethod := senderFamilyRequest(t, handler, http.MethodGet, adoptPath, "", RolePaymentsOfficer)
	if wrongMethod.Code != http.StatusMethodNotAllowed || wrongMethod.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("wrong method adoption = %d allow=%q", wrongMethod.Code, wrongMethod.Header().Get("Allow"))
	}
	if rec := senderFamilyRequest(t, handler, http.MethodGet, takeoverPath, "", RolePaymentsOfficer); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("wrong method takeover = %d", rec.Code)
	}
	if rec := senderFamilyRequest(t, handler, http.MethodPost,
		"/api/v1/payment-sender-families/other/takeover", "", RolePaymentsOfficer); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown family takeover = %d", rec.Code)
	}
	ledger.err = errors.New("ledger unavailable")
	if rec := senderFamilyRequest(t, handler, http.MethodPost,
		"/api/v1/payment-sender-families/plan/takeover", "", RolePaymentsOfficer); rec.Code != http.StatusInternalServerError {
		t.Fatalf("ledger failure takeover = %d %s", rec.Code, rec.Body)
	}
}

func TestSenderFamilyPlanTakeoverIgnoresRefundWork(t *testing.T) {
	t.Parallel()
	ledger := &senderFamilyLedgerStub{items: []WorkInFlightItem{
		{Source: Source, Kind: "refund", Reference: "REF-1"},
	}}
	handler, _, _ := newSenderFamilyHandlerForTest(t, ledger)
	rec := senderFamilyRequest(t, handler, http.MethodPost,
		"/api/v1/payment-sender-families/plan/takeover", "", RolePaymentsOfficer)
	if rec.Code != http.StatusOK {
		t.Fatalf("plan takeover with refund work = %d %s", rec.Code, rec.Body)
	}
}

func TestSenderFamilyTakeoverRequiresCompletedLiabilityBackfill(t *testing.T) {
	t.Parallel()
	handler, st, _ := newSenderFamilyHandlerForTest(t, &senderFamilyLedgerStub{})
	path := "/api/v1/payment-sender-families/clearing/takeover"
	assertTakeoverBackfillIncomplete(t, handler, path)
	insertSenderFamilyJobRun(t, st, JobReportBuild, jobStateFinished)
	assertTakeoverBackfillIncomplete(t, handler, path)
	insertSenderFamilyJobRun(t, st, JobLiabilityBackfill, jobStateStopped)
	assertTakeoverBackfillIncomplete(t, handler, path)
	insertSenderFamilyJobRun(t, st, JobLiabilityBackfill, jobStateFinished)
	rec := senderFamilyRequest(t, handler, http.MethodPost, path, "", RolePaymentsOfficer)
	if rec.Code != http.StatusOK {
		t.Fatalf("clearing takeover after backfill = %d %s", rec.Code, rec.Body)
	}
	var family SenderFamily
	if err := json.Unmarshal(rec.Body.Bytes(), &family); err != nil ||
		family.Family != "clearing" || family.State != SenderFamilyStateReal {
		t.Fatalf("taken over family = %+v, %v", family, err)
	}
}

func assertTakeoverBackfillIncomplete(t *testing.T, handler http.Handler, path string) {
	t.Helper()
	rec := senderFamilyRequest(t, handler, http.MethodPost, path, "", RolePaymentsOfficer)
	problem := decodeSenderFamilyProblem(t, rec)
	if rec.Code != http.StatusConflict || len(problem.Errors) != 1 ||
		problem.Errors[0].Reason != string(domain.ReasonBackfillIncomplete) {
		t.Fatalf("takeover without backfill = %d %s", rec.Code, rec.Body)
	}
}

func insertSenderFamilyJobRun(t *testing.T, st *Store, kind, state string) {
	t.Helper()
	at := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	var finishedAt *time.Time
	if state == jobStateFinished {
		finishedAt = &at
	}
	_, err := st.Exec(t.Context(), `INSERT INTO payments.job_run
		(kind, cutoff, state, processed, failed, checkpoint, started_at, finished_at, revision)
		VALUES ($1, $2, $3, 1, 0, 'cursor', $2, $4, 1)`,
		kind, at, state, finishedAt)
	if err != nil {
		t.Fatalf("insert %s job run: %v", kind, err)
	}
}

func TestSenderFamilyClearingTakeoverRefusesProblemWorkInFlight(t *testing.T) {
	t.Parallel()
	ledger := &senderFamilyLedgerStub{items: []WorkInFlightItem{
		{Source: Source, Kind: "problem", Reference: "PROB-9"},
	}}
	handler, st, _ := newSenderFamilyHandlerForTest(t, ledger)
	insertSenderFamilyJobRun(t, st, JobLiabilityBackfill, jobStateFinished)
	rec := senderFamilyRequest(t, handler, http.MethodPost,
		"/api/v1/payment-sender-families/clearing/takeover", "", RolePaymentsOfficer)
	problem := decodeSenderFamilyProblem(t, rec)
	if rec.Code != http.StatusConflict || len(problem.Errors) != 1 ||
		problem.Errors[0].Reason != string(domain.ReasonWorkInFlight) ||
		!strings.Contains(problem.Errors[0].Detail, "PROB-9") {
		t.Fatalf("clearing work in flight = %d %s", rec.Code, rec.Body)
	}
}

func TestSenderFamilyNilHandlerServiceIsUnavailable(t *testing.T) {
	t.Parallel()
	handler := NewSenderFamilyHandler(nil)
	rec := senderFamilyRequest(t, handler, http.MethodGet, SenderFamiliesPath, "", RolePaymentsOfficer)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil service list = %d %s", rec.Code, rec.Body)
	}
}

func TestSenderFamilyWaitsOnlyForSimulatedProblemReportsToAccounting(t *testing.T) {
	t.Parallel()
	handler, st, ledger := newSenderFamilyHandlerForTest(t, nil)
	at := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	insertSenderFamilyJobRun(t, st, JobLiabilityBackfill, jobStateFinished)
	insertHealthOutbox(t, st, "payments-unrelated-refund")
	// Both senders use the same source and problem report event type.
	report := func(eventID string) int64 {
		t.Helper()
		var id int64
		err := st.QueryRow(t.Context(), `INSERT INTO payments.outbox
			(event_id, specversion, event_type, source, subject, revision, sequence, event_time, data, envelope)
			VALUES ($1, '1.0', $2, $3, $1, 0, nextval('payments.outbox_sequence_seq'), $4, '{}', '{}')
			RETURNING id`, eventID, paymentcontract.TypePrefix+paymentcontract.ActionPaymentProblemReported, Source, at).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	report("instruction:payment_problem_reported:PAY-1")
	id := report("payments-simulated")
	insertHealthDelivery(t, st, id, "other", "acknowledged", at)
	path := SenderFamiliesPath + "/clearing/takeover"
	rec := senderFamilyRequest(t, handler, http.MethodPost, path, "", RolePaymentsOfficer)
	problem := decodeSenderFamilyProblem(t, rec)
	if rec.Code != http.StatusConflict || len(problem.Errors) != 1 ||
		problem.Errors[0].Reason != string(domain.ReasonWorkInFlight) || ledger.source != "" {
		t.Fatalf("takeover before Accounting acknowledgement = %d %s, ledger source %q", rec.Code, rec.Body, ledger.source)
	}
	// An unrelated family can switch while the problem report waits.
	rec = senderFamilyRequest(t, handler, http.MethodPost, SenderFamiliesPath+"/plan/takeover", "", RolePaymentsOfficer)
	if rec.Code != http.StatusOK {
		t.Fatalf("plan takeover = %d %s", rec.Code, rec.Body)
	}
	insertHealthDelivery(t, st, id, "accounting", "acknowledged", at)
	rec = senderFamilyRequest(t, handler, http.MethodPost, path, "", RolePaymentsOfficer)
	if rec.Code != http.StatusOK {
		t.Fatalf("clearing takeover after acknowledgement = %d %s", rec.Code, rec.Body)
	}
}
