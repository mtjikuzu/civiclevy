package registration

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/outbound"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

const (
	e6aSource        = "evidenced_turnover"
	e6aEvidence      = "TURNOVER6000"
	e6aStatutoryDate = "2026-04-01"
)

func e6aCompulsory(evidence, statutory string) map[string]any {
	return map[string]any{
		"source":             e6aSource,
		"evidence_reference": evidence,
		"statutory_start":    statutory,
	}
}

func e6aBusinessProfile(number, turnover string) map[string]any {
	profile := individualWith(number, "Ada", "Lovelace")
	profile["annual_turnover"] = turnover
	return profile
}

func createCompulsoryDraft(t *testing.T, s *testServer, token string, profile map[string]any,
	selections, compulsory any) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{
		"kind": "individual", "purpose": "full", "profile": profile, "selections": selections,
	}
	if compulsory != nil {
		body["compulsory"] = compulsory
	}
	return s.request(t, token, http.MethodPost, "/api/v1/parties/drafts", mustJSON(t, body), "")
}

func decodeDraft(t *testing.T, rec *httptest.ResponseRecorder) party.Draft {
	t.Helper()
	var draft party.Draft
	if err := json.Unmarshal(rec.Body.Bytes(), &draft); err != nil {
		t.Fatalf("decode draft body %q: %v", rec.Body.String(), err)
	}
	return draft
}

func decodeTypeBatch(t *testing.T, rec *httptest.ResponseRecorder) TypeRegistrationBatch {
	t.Helper()
	var batch TypeRegistrationBatch
	if err := json.Unmarshal(rec.Body.Bytes(), &batch); err != nil {
		t.Fatalf("decode type batch body %q: %v", rec.Body.String(), err)
	}
	return batch
}

func e6aSubmittedCompulsoryApp(t *testing.T, s *testServer, token, _ string) Application {
	t.Helper()
	rec := createCompulsoryDraft(t, s, token, e6aBusinessProfile("000000002", "600000.00"),
		[]any{map[string]any{"type": "vat"}}, e6aCompulsory(e6aEvidence, e6aStatutoryDate))
	assertStatus(t, rec, http.StatusCreated)
	draft := decodeDraft(t, rec)
	if draft.Compulsory == nil || draft.Compulsory.Source != e6aSource ||
		draft.Compulsory.EvidenceReference != e6aEvidence || draft.Compulsory.StatutoryStart != e6aStatutoryDate {
		t.Fatalf("compulsory draft = %+v", draft)
	}
	assertStatus(t, submitDraft(t, s, token, draft.Reference, 1, ""), http.StatusOK)
	appRec := s.request(t, token, http.MethodGet, "/api/v1/registrations/"+draft.Reference, "", "")
	assertStatus(t, appRec, http.StatusOK)
	return decodeApp(t, appRec)
}

func e6aOutboxCount(t *testing.T, s *testServer, eventType string) int64 {
	t.Helper()
	return scalarInt(t, s.store,
		`SELECT count(*) FROM domain_events_outbox WHERE event_type = $1`,
		outbox.EventType(eventType))
}

func e6aDecodeEnvelope(t *testing.T, raw []byte) outbox.Event {
	t.Helper()
	var event outbox.Event
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatalf("decode outbox envelope: %v", err)
	}
	return event
}

func e6aLoadEvent(t *testing.T, s *testServer, action string) outbox.Event {
	t.Helper()
	var raw []byte
	err := s.store.QueryRow(t.Context(),
		`SELECT envelope FROM domain_events_outbox WHERE event_type = $1 ORDER BY id LIMIT 1`,
		outbox.EventType(action)).Scan(&raw)
	if err != nil {
		t.Fatalf("load outbox event %s: %v", action, err)
	}
	return e6aDecodeEnvelope(t, raw)
}

func e6aAssertNoCompulsoryEffects(t *testing.T, s *testServer, app Application) {
	t.Helper()
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 0 {
		t.Fatalf("taxpayer rows after denied approval = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party`); got != 0 {
		t.Fatalf("party rows after denied approval = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM type_registration`); got != 0 {
		t.Fatalf("type registration rows after denied approval = %d, want 0", got)
	}
	if got := e6aOutboxCount(t, s, outbox.ActionCompulsoryRegistrationNotice); got != 0 {
		t.Fatalf("compulsory notices after denied approval = %d, want 0", got)
	}
	if got := e6aOutboxCount(t, s, outbox.ActionFilingRegistrationStart); got != 0 {
		t.Fatalf("filing start events after denied approval = %d, want 0", got)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, app.Reference); got != StateSubmitted {
		t.Fatalf("state after denied approval = %q, want submitted", got)
	}
	if got := scalarString(t, s.store,
		`SELECT compulsory_approved_by FROM party_application WHERE reference = $1`, app.Reference); got != "" {
		t.Fatalf("compulsory approver after denied approval = %q, want empty", got)
	}
}

// Given an unregistered business with evidenced turnover of 600,000 from
// 1 April, when a supervisor approves compulsory VAT on 1 June, then exactly
// one TIN is created and VAT is linked, Filing receives 1 April and the owner
// receives exactly one formal notice.
func TestE6aCase1CompulsoryVATApprovedForUnregisteredBusiness(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	mc.Set(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	app := e6aSubmittedCompulsoryApp(t, s, tokenMakerA, "000000002")
	e6aAssertCompulsoryFields(t, app.Compulsory)

	rec := s.request(t, tokenSupervisor, http.MethodPost, approvePath(app.Reference), approveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	approved := e6aAssertApprovedVAT(t, s, app, rec)
	e6aAssertNoticeAndFilingEvent(t, s, app, approved.TaxpayerRef)
	e6aAssertFilingDelivery(t, s, mc.Now(), approved.TaxpayerRef)
	e6aAssertRepeatApprovalIdempotent(t, s, app)
}

func e6aAssertCompulsoryFields(t *testing.T, compulsory *CompulsoryRegistration) {
	t.Helper()
	if compulsory == nil || compulsory.Source != e6aSource ||
		compulsory.EvidenceReference != e6aEvidence || compulsory.StatutoryStart != e6aStatutoryDate {
		t.Fatalf("submitted compulsory application = %+v", compulsory)
	}
}

func e6aAssertApprovedVAT(t *testing.T, s *testServer, app Application, rec *httptest.ResponseRecorder) Application {
	t.Helper()
	approved := decodeApp(t, rec)
	if approved.State != StateCompleted || approved.Taxpayer == nil || approved.Taxpayer.TIN == "" {
		t.Fatalf("approved compulsory application = %+v", approved)
	}
	taxpayerRef, tin := approved.TaxpayerRef, approved.Taxpayer.TIN
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer WHERE party = $1 AND tin = $2`, approved.Party, tin); got != 1 {
		t.Fatalf("created TIN rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration WHERE taxpayer = $1 AND type = 'vat' AND state = 'active'
		 AND compulsory = true AND compulsory_source = $2 AND compulsory_evidence_reference = $3
		 AND to_char(statutory_start, 'YYYY-MM-DD') = $4
		 AND to_char(requested_start, 'YYYY-MM-DD') = $4
		 AND to_char(effective_start, 'YYYY-MM-DD') = $4
		 AND approved_by = 'principal-supervisor-a' AND approved_at IS NOT NULL`,
		taxpayerRef, e6aSource, e6aEvidence, e6aStatutoryDate); got != 1 {
		t.Fatalf("linked compulsory VAT registrations = %d, want 1", got)
	}
	if got := scalarString(t, s.store,
		`SELECT compulsory_approved_by FROM party_application WHERE reference = $1`, app.Reference); got != "principal-supervisor-a" {
		t.Fatalf("application approver = %q, want principal-supervisor-a", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2 AND actor = 'principal-supervisor-a'`,
		app.Reference, ActionApproved); got != 1 {
		t.Fatalf("approval history rows = %d, want 1", got)
	}
	return approved
}

func e6aAssertNoticeAndFilingEvent(t *testing.T, s *testServer, app Application, taxpayerRef string) {
	t.Helper()
	if got := e6aOutboxCount(t, s, outbox.ActionCompulsoryRegistrationNotice); got != 1 {
		t.Fatalf("compulsory notices = %d, want 1", got)
	}
	notice := e6aLoadEvent(t, s, outbox.ActionCompulsoryRegistrationNotice)
	if notice.Data.EffectiveDate != e6aStatutoryDate || notice.Data.Recipient == "" ||
		notice.Data.RequestReference != app.Reference || notice.Data.TaxType != "vat" ||
		notice.Data.RegistrationReference == "" {
		t.Fatalf("compulsory notice = %+v", notice)
	}
	if got := e6aOutboxCount(t, s, outbox.ActionFilingRegistrationStart); got != 1 {
		t.Fatalf("filing start events = %d, want 1", got)
	}
	startEvent := e6aLoadEvent(t, s, outbox.ActionFilingRegistrationStart)
	if startEvent.Data.EffectiveDate != e6aStatutoryDate || startEvent.Data.Destination != outbound.DestinationFiling ||
		startEvent.Data.TaxpayerReference != taxpayerRef || startEvent.Data.TaxType != "vat" {
		t.Fatalf("filing start event = %+v", startEvent)
	}
}

func e6aAssertFilingDelivery(t *testing.T, s *testServer, now time.Time, taxpayerRef string) {
	t.Helper()
	startEvent := e6aLoadEvent(t, s, outbox.ActionFilingRegistrationStart)
	consumer := NewFilingRegistrationConsumer(s.store, clock.NewFixedClock(now))
	for attempt := 0; attempt < 2; attempt++ {
		if err := consumer.Receive(t.Context(), outbound.DestinationFiling, startEvent); err != nil {
			t.Fatalf("filing start delivery %d: %v", attempt, err)
		}
	}
	instructions, err := consumer.Instructions(t.Context())
	if err != nil {
		t.Fatalf("list filing instructions: %v", err)
	}
	if len(instructions) != 1 {
		t.Fatalf("filing instructions = %+v, want exactly 1", instructions)
	}
	if instructions[0].EffectiveDate != e6aStatutoryDate || instructions[0].Registration != startEvent.Data.RegistrationReference ||
		instructions[0].Taxpayer != taxpayerRef {
		t.Fatalf("filing instruction = %+v, want start %q", instructions[0], e6aStatutoryDate)
	}
}

func e6aAssertRepeatApprovalIdempotent(t *testing.T, s *testServer, app Application) {
	t.Helper()
	repeat := s.request(t, tokenSupervisor, http.MethodPost, approvePath(app.Reference), approveBody(t, 1), "")
	assertStatus(t, repeat, http.StatusConflict)
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 1 {
		t.Fatalf("taxpayers after repeat approval = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM type_registration`); got != 1 {
		t.Fatalf("type registrations after repeat approval = %d, want 1", got)
	}
	if got := e6aOutboxCount(t, s, outbox.ActionCompulsoryRegistrationNotice); got != 1 {
		t.Fatalf("compulsory notices after repeat approval = %d, want 1", got)
	}
	if got := e6aOutboxCount(t, s, outbox.ActionFilingRegistrationStart); got != 1 {
		t.Fatalf("filing start events after repeat approval = %d, want 1", got)
	}
}

// Given an existing taxpayer, when the initiating officer attempts to approve
// a second registration type for that taxpayer, then no type activates and no
// notice is sent.
func TestE6aCase2InitiatingOfficerCannotApproveSecondType(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000081", "Kira", "Kilo", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	initial := createLaterTypeBatch(t, s, tokenOwner, tin, map[string]any{"type": "income_tax", "requested_start": today})
	approve := s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(tin, initial.Registrations[0].Reference, "approve"), approveBody(t, 1), "")
	assertStatus(t, approve, http.StatusOK)
	initialRef := initial.Registrations[0].Reference

	req := s.request(t, tokenMakerCheckerA, http.MethodPost, laterTaxTypesPath(tin),
		mustJSON(t, map[string]any{
			"selections": []any{map[string]any{"type": "vat"}},
			"compulsory": e6aCompulsory(e6aEvidence, "2026-11-01"),
		}), "")
	assertStatus(t, req, http.StatusOK)
	batch := decodeTypeBatch(t, req)
	if len(batch.Registrations) != 1 || batch.Registrations[0].Compulsory == nil {
		t.Fatalf("compulsory type request = %+v", batch)
	}
	ref := batch.Registrations[0].Reference

	self := s.request(t, tokenMakerCheckerA, http.MethodPost, typeActionPath(tin, ref, "approve"), approveBody(t, 1), "")
	assertStatus(t, self, http.StatusForbidden)

	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, ref); got != TypeRegistrationStatePending {
		t.Fatalf("requested type state after self approval = %q, want pending", got)
	}
	if got := scalarString(t, s.store,
		`SELECT string_agg(type, ',' ORDER BY type) FROM type_registration WHERE taxpayer = $1 AND state = 'active'`,
		app.TaxpayerRef); got != "income_tax" {
		t.Fatalf("active types after self approval = %q, want income_tax", got)
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM type_registration WHERE reference = $1`, initialRef); got != TypeRegistrationStateActive {
		t.Fatalf("existing active type after self approval = %q, want active", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`, ref, ActionTypeRegistrationApproved); got != 0 {
		t.Fatalf("approved history rows after self approval = %d, want 0", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration_decision WHERE target = $1 AND action = 'approved'`, ref); got != 0 {
		t.Fatalf("type approval decisions after self approval = %d, want 0", got)
	}
	if got := e6aOutboxCount(t, s, outbox.ActionCompulsoryRegistrationNotice); got != 0 {
		t.Fatalf("compulsory notices after self approval = %d, want 0", got)
	}
	if got := e6aOutboxCount(t, s, outbox.ActionFilingRegistrationStart); got != 1 {
		t.Fatalf("filing start events after self approval = %d, want only the existing income start", got)
	}
	if got := e6aLoadEvent(t, s, outbox.ActionFilingRegistrationStart); got.Data.RegistrationReference != initialRef {
		t.Fatalf("unexpected Filing start: %+v", got)
	}
}

func TestE6aIndependentApproverAddsTypeToExistingTaxpayer(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000082", "Liam", "Lima", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	req := s.request(t, tokenMakerA, http.MethodPost, laterTaxTypesPath(tin),
		mustJSON(t, map[string]any{
			"selections": []any{map[string]any{"type": "vat"}},
			"compulsory": e6aCompulsory(e6aEvidence, "2026-11-01"),
		}), "")
	assertStatus(t, req, http.StatusOK)
	batch := decodeTypeBatch(t, req)
	ref := batch.Registrations[0].Reference

	approve := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, ref, "approve"), approveBody(t, 1), "")
	assertStatus(t, approve, http.StatusOK)
	reg := decodeTypeRegistration(t, approve)
	if reg.State != TypeRegistrationStateActive || reg.EffectiveStart != "2026-11-01" ||
		reg.Compulsory == nil || reg.Compulsory.StatutoryStart != "2026-11-01" {
		t.Fatalf("approved compulsory type = %+v", reg)
	}
	if got := scalarString(t, s.store,
		`SELECT approved_by || '|' || to_char(effective_start, 'YYYY-MM-DD')
		 FROM type_registration WHERE reference = $1`, ref); got != "principal-checker-a|2026-11-01" {
		t.Fatalf("stored compulsory approval = %q", got)
	}

	if got := e6aOutboxCount(t, s, outbox.ActionCompulsoryRegistrationNotice); got != 1 {
		t.Fatalf("compulsory notices = %d, want 1", got)
	}
	notice := e6aLoadEvent(t, s, outbox.ActionCompulsoryRegistrationNotice)
	if notice.Data.Recipient != "principal-owner" || notice.Data.TaxType != "vat" ||
		notice.Data.EffectiveDate != "2026-11-01" || notice.Data.RegistrationReference != ref {
		t.Fatalf("compulsory type notice = %+v", notice)
	}
	if got := e6aOutboxCount(t, s, outbox.ActionFilingRegistrationStart); got != 1 {
		t.Fatalf("filing start events = %d, want 1", got)
	}
	start := e6aLoadEvent(t, s, outbox.ActionFilingRegistrationStart)
	if start.Data.EffectiveDate != "2026-11-01" || start.Data.TaxpayerReference != app.TaxpayerRef ||
		start.Data.RegistrationReference != ref || start.Data.TaxType != "vat" {
		t.Fatalf("filing start event = %+v", start)
	}
	consumer := NewFilingRegistrationConsumer(s.store, s.clock)
	for attempt := 0; attempt < 2; attempt++ {
		if err := consumer.Receive(t.Context(), outbound.DestinationFiling, start); err != nil {
			t.Fatalf("filing delivery %d: %v", attempt, err)
		}
	}
	instructions, err := consumer.Instructions(t.Context())
	if err != nil || len(instructions) != 1 || instructions[0].EffectiveDate != "2026-11-01" {
		t.Fatalf("filing instructions = %+v, %v; want one at 2026-11-01", instructions, err)
	}

	repeat := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, ref, "approve"), approveBody(t, 1), "")
	assertStatus(t, repeat, http.StatusConflict)
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration WHERE taxpayer = $1 AND type = 'vat'`, app.TaxpayerRef); got != 1 {
		t.Fatalf("VAT registrations after repeat approval = %d, want 1", got)
	}
	if got := e6aOutboxCount(t, s, outbox.ActionCompulsoryRegistrationNotice); got != 1 {
		t.Fatalf("compulsory notices after repeat approval = %d, want 1", got)
	}
	if got := e6aOutboxCount(t, s, outbox.ActionFilingRegistrationStart); got != 1 {
		t.Fatalf("filing start events after repeat approval = %d, want 1", got)
	}
}

func TestE6aValidationRejectsIncompleteCompulsoryRequestAndPersistsNothing(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		token      string
		compulsory map[string]any
		selections any
		pointer    string
	}{
		{
			name: "missing source", token: tokenMakerA,
			compulsory: map[string]any{"evidence_reference": e6aEvidence, "statutory_start": e6aStatutoryDate},
			selections: []any{map[string]any{"type": "vat"}}, pointer: "/compulsory/source",
		},
		{
			name: "missing evidence", token: tokenMakerA,
			compulsory: map[string]any{"source": e6aSource, "statutory_start": e6aStatutoryDate},
			selections: []any{map[string]any{"type": "vat"}}, pointer: "/compulsory/evidence_reference",
		},
		{
			name: "missing statutory start", token: tokenMakerA,
			compulsory: map[string]any{"source": e6aSource, "evidence_reference": e6aEvidence},
			selections: []any{map[string]any{"type": "vat"}}, pointer: "/compulsory/statutory_start",
		},
		{
			name: "invalid evidence format", token: tokenMakerA,
			compulsory: e6aCompulsory("bad!", e6aStatutoryDate),
			selections: []any{map[string]any{"type": "vat"}}, pointer: "/compulsory/evidence_reference",
		},
		{
			name: "invalid statutory date", token: tokenMakerA,
			compulsory: e6aCompulsory(e6aEvidence, "2026-13-01"),
			selections: []any{map[string]any{"type": "vat"}}, pointer: "/compulsory/statutory_start",
		},
		{
			name: "missing selection", token: tokenMakerA,
			compulsory: e6aCompulsory(e6aEvidence, e6aStatutoryDate),
			selections: []any{}, pointer: "/selections",
		},
		{
			name: "self-service compulsory not allowed", token: tokenOwner,
			compulsory: e6aCompulsory(e6aEvidence, e6aStatutoryDate),
			selections: []any{map[string]any{"type": "vat"}}, pointer: "/compulsory",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			rec := createCompulsoryDraft(t, s, tc.token, e6aBusinessProfile("000000002", "600000.00"),
				tc.selections, tc.compulsory)
			assertStatus(t, rec, http.StatusUnprocessableEntity)
			problem := decodeProblem(t, rec)
			if _, ok := findIssue(problem.Errors, tc.pointer); !ok {
				t.Fatalf("missing issue at %s in %+v", tc.pointer, problem.Errors)
			}
			if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application`); got != 0 {
				t.Fatalf("persisted applications after validation failure = %d, want 0", got)
			}
			if got := scalarInt(t, s.store, `SELECT count(*) FROM type_registration`); got != 0 {
				t.Fatalf("persisted type registrations after validation failure = %d, want 0", got)
			}
			if got := scalarInt(t, s.store, `SELECT count(*) FROM domain_events_outbox`); got != 0 {
				t.Fatalf("outbox events after validation failure = %d, want 0", got)
			}
		})
	}
}

func TestE6aLaterTypeRequestValidationRejectsIncompleteCompulsoryFields(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000083", "Mia", "Moon", "500000.00", []any{})
	for _, body := range []map[string]any{
		{"selections": []any{map[string]any{"type": "vat"}},
			"compulsory": map[string]any{"evidence_reference": e6aEvidence, "statutory_start": "2026-11-01"}},
		{"selections": []any{map[string]any{"type": "vat"}},
			"compulsory": map[string]any{"source": e6aSource, "statutory_start": "2026-11-01"}},
		{"selections": []any{map[string]any{"type": "vat"}},
			"compulsory": map[string]any{"source": e6aSource, "evidence_reference": e6aEvidence}},
	} {
		rec := s.request(t, tokenMakerA, http.MethodPost, laterTaxTypesPath(app.Taxpayer.TIN), mustJSON(t, body), "")
		assertStatus(t, rec, http.StatusUnprocessableEntity)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration WHERE taxpayer = $1`, app.TaxpayerRef); got != 0 {
		t.Fatalf("type registrations after validation failure = %d, want 0", got)
	}
}

func TestE6aDeniedApprovalLeavesDatabaseAndOutboxesUntouched(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := e6aSubmittedCompulsoryApp(t, s, tokenMakerCheckerA, "000000002")

	self := s.request(t, tokenMakerCheckerA, http.MethodPost, approvePath(app.Reference), approveBody(t, 1), "")
	assertStatus(t, self, http.StatusForbidden)
	e6aAssertNoCompulsoryEffects(t, s, app)

	other := s.request(t, tokenCheckerB, http.MethodPost, approvePath(app.Reference), approveBody(t, 1), "")
	assertStatus(t, other, http.StatusNotFound)
	e6aAssertNoCompulsoryEffects(t, s, app)

	nonIndependent := s.request(t, tokenMakerA, http.MethodPost, approvePath(app.Reference), approveBody(t, 1), "")
	assertStatus(t, nonIndependent, http.StatusForbidden)
	e6aAssertNoCompulsoryEffects(t, s, app)
}

func TestE6aRejectedCompulsoryRequestQueuesNothing(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := e6aSubmittedCompulsoryApp(t, s, tokenMakerA, "000000002")
	rec := s.request(t, tokenCheckerA, http.MethodPost, rejectPath(app.Reference), actionBody(t, 1, "evidence insufficient"), "")
	assertStatus(t, rec, http.StatusOK)
	if decodeApp(t, rec).State != StateRejected {
		t.Fatalf("rejected compulsory application state = %q, want rejected", decodeApp(t, rec).State)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 0 {
		t.Fatalf("taxpayers after rejection = %d, want 0", got)
	}
	if got := e6aOutboxCount(t, s, outbox.ActionCompulsoryRegistrationNotice); got != 0 {
		t.Fatalf("compulsory notices after rejection = %d, want 0", got)
	}
	if got := e6aOutboxCount(t, s, outbox.ActionFilingRegistrationStart); got != 0 {
		t.Fatalf("filing start events after rejection = %d, want 0", got)
	}
}

func TestE6aConcurrentApprovalCreatesOneSetOfEffects(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := e6aSubmittedCompulsoryApp(t, s, tokenMakerA, "000000002")
	start := make(chan struct{})
	statuses := make(chan int, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, approvePath(app.Reference),
				bytes.NewBufferString(approveBody(t, 1)))
			req.Header.Set("X-Synthetic-Principal", tokenSupervisor)
			rec := httptest.NewRecorder()
			s.handler.ServeHTTP(rec, req)
			statuses <- rec.Code
		}()
	}
	close(start)
	wg.Wait()
	close(statuses)
	codes := make([]int, 0, 2)
	for code := range statuses {
		codes = append(codes, code)
	}
	sort.Ints(codes)
	if codes[0] != http.StatusOK || codes[1] != http.StatusConflict {
		t.Fatalf("concurrent approval statuses = %v, want [200 409]", codes)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 1 {
		t.Fatalf("taxpayers after concurrent approval = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM type_registration`); got != 1 {
		t.Fatalf("type registrations after concurrent approval = %d, want 1", got)
	}
	if got := e6aOutboxCount(t, s, outbox.ActionCompulsoryRegistrationNotice); got != 1 {
		t.Fatalf("compulsory notices after concurrent approval = %d, want 1", got)
	}
	if got := e6aOutboxCount(t, s, outbox.ActionFilingRegistrationStart); got != 1 {
		t.Fatalf("filing start events after concurrent approval = %d, want 1", got)
	}
}

func TestE6aFilingConsumerRejectsInvalidDeliveryAndHandlesNilStore(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	event, err := outbox.AppendFilingRegistrationStart(t.Context(), s.store, outbox.FilingRegistrationStartNotice{
		Application: "app-e6a", Registration: "typereg-e6a", Taxpayer: "taxpayer-e6a",
		TaxType: "vat", EffectiveDate: e6aStatutoryDate, Source: e6aSource,
		Actor: "principal-supervisor-a", Office: "A", RequestID: "req-e6a", Time: fixedInstant,
	})
	if err != nil {
		t.Fatalf("append filing registration start: %v", err)
	}
	consumer := NewFilingRegistrationConsumer(s.store, s.clock)
	if err := consumer.Receive(t.Context(), "accounting", event); err == nil {
		t.Fatal("wrong destination error = nil, want error")
	}
	broken := event
	broken.Data.EffectiveDate = "bad-date"
	if err := consumer.Receive(t.Context(), outbound.DestinationFiling, broken); err == nil {
		t.Fatal("broken event error = nil, want error")
	}
	nilConsumer := NewFilingRegistrationConsumer(nil, nil)
	if _, err := nilConsumer.Instructions(context.Background()); err == nil {
		t.Fatal("nil store instructions error = nil, want error")
	}
	if err := nilConsumer.Receive(context.Background(), outbound.DestinationFiling, event); err == nil {
		t.Fatal("nil store receive error = nil, want error")
	}
}

func TestE6aCompulsoryApprovalHelpersValidateInputs(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()
	if err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordCompulsoryApplicationApproval(ctx, tx, "missing-application", "principal-checker-a", fixedInstant); err == nil {
			t.Fatal("record approval for missing application = nil, want error")
		}
		if err := setTypeRegistrationApproval(ctx, tx, "missing-type", "principal-checker-a", &fixedInstant); err == nil {
			t.Fatal("record type approval for missing type = nil, want error")
		}
		if err := s.svc.applyCompulsoryTypeApprovalEffects(ctx, tx, typeActionContext{}, "principal-checker-a", "req", e6aStatutoryDate, fixedInstant); err != nil {
			t.Fatalf("non-compulsory type effects = %v, want nil", err)
		}
		if err := s.svc.applyCompulsoryTypeApprovalEffects(ctx, tx,
			typeActionContext{
				taxpayer: TaxpayerSummary{Reference: "taxpayer-e6a"},
				reg: TypeRegistration{Reference: "typereg-e6a", Type: "vat", State: TypeRegistrationStateActive,
					Compulsory: &CompulsoryRegistration{
						Source: e6aSource, EvidenceReference: e6aEvidence, StatutoryStart: e6aStatutoryDate,
					}},
			}, "principal-checker-a", "req", e6aStatutoryDate, fixedInstant); err != nil {
			t.Fatalf("compulsory type effects with fallback recipient = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("helper validation transaction: %v", err)
	}
	if got := mergeHistoryMetadata(map[string]any{"a": 1}, map[string]any{"b": 2}); len(got) != 2 {
		t.Fatalf("merged metadata = %v", got)
	}
	if got := mergeHistoryMetadata(nil, nil); got != nil {
		t.Fatalf("empty merged metadata = %v, want nil", got)
	}
}
