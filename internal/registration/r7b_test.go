package registration

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func laterTaxTypesPath(tin string) string {
	return "/api/v1/taxpayers/" + tin + "/tax-types"
}

func requestTaxTypesBody(t *testing.T, selections any) string {
	t.Helper()
	return mustJSON(t, map[string]any{"selections": selections})
}

func decodeJSONBody(t *testing.T, rec *httptest.ResponseRecorder, out any) error {
	t.Helper()
	return json.Unmarshal(rec.Body.Bytes(), out)
}

func r7bAssertPendingRows(t *testing.T, s *testServer, taxpayerRef, draftRef string) {
	t.Helper()
	if got := scalarInt(t, s.store, `SELECT count(*) FROM type_registration`); got != 4 {
		t.Fatalf("type registration rows = %d, want 4", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration WHERE taxpayer = $1 AND state = 'pending' AND requester = 'principal-owner' AND requested_at = $2 AND pack_version = 'EXAMPLE-1' AND source_application = $3`,
		taxpayerRef, fixedInstant, draftRef); got != 4 {
		t.Fatalf("shared pending taxpayer rows = %d, want 4", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(DISTINCT taxpayer) FROM type_registration`); got != 1 {
		t.Fatalf("distinct taxpayer rows = %d, want 1", got)
	}
}

func r7bAssertRequestedStarts(t *testing.T, s *testServer, label, taxpayerRef string, expectedStarts map[string]string) {
	t.Helper()
	for code, start := range expectedStarts {
		if got := scalarString(t, s.store,
			`SELECT to_char(requested_start, 'YYYY-MM-DD') FROM type_registration WHERE taxpayer = $1 AND type = $2`,
			taxpayerRef, code); got != start {
			t.Fatalf("%s%s requested_start = %q, want %q", label, code, got, start)
		}
	}
}

func r7bAssertVoluntaryContributorsHistory(t *testing.T, s *testServer, taxpayerRef string) {
	t.Helper()
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration WHERE taxpayer = $1 AND type = 'vat' AND voluntary`,
		taxpayerRef); got != 1 {
		t.Fatalf("voluntary VAT rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration_contributor c JOIN type_registration r ON r.reference = c.registration
		 WHERE r.taxpayer = $1 AND c.principal = 'principal-owner'`,
		taxpayerRef); got != 4 {
		t.Fatalf("type registration contributor rows = %d, want 4", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record h JOIN type_registration r ON r.reference = h.target
		 WHERE r.taxpayer = $1 AND h.action = 'type_registration_requested' AND h.next_state = 'pending'`,
		taxpayerRef); got != 4 {
		t.Fatalf("type registration history rows = %d, want 4", got)
	}
}

func r7bAssertListedRegistrations(t *testing.T, s *testServer, app Application) {
	t.Helper()
	listRec := s.request(t, tokenOwner, http.MethodGet, laterTaxTypesPath(app.Taxpayer.TIN), "", "")
	assertStatus(t, listRec, http.StatusOK)
	var listed []TypeRegistration
	if err := decodeJSONBody(t, listRec, &listed); err != nil {
		t.Fatalf("decode listed type registrations: %v", err)
	}
	if len(listed) != 4 {
		t.Fatalf("listed type registrations = %d, want 4", len(listed))
	}
	for _, reg := range listed {
		if reg.Taxpayer != app.TaxpayerRef || reg.State != TypeRegistrationStatePending ||
			len(reg.Contributors) != 1 || reg.Contributors[0] != "principal-owner" ||
			len(reg.History) != 1 || reg.History[0].Action != ActionTypeRegistrationRequested {
			t.Fatalf("listed registration = %+v", reg)
		}
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'protected_read' AND actor = 'principal-owner' AND target = $1 AND reason = 'type_registration_read'`,
		app.Party); got != 1 {
		t.Fatalf("type registration protected read audit rows = %d, want 1", got)
	}
}

func TestR7bFullCompletionPersistsFourPendingRequests(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	today := fixedInstant.Format("2006-01-02")
	day30 := fixedInstant.AddDate(0, 0, 30).Format("2006-01-02")
	day90 := fixedInstant.AddDate(0, 0, 90).Format("2006-01-02")
	selections := []any{
		map[string]any{"type": "income_tax", "requested_start": "on_completion"},
		map[string]any{"type": "vat", "voluntary": true, "requested_start": "on_completion"},
		map[string]any{"type": "paye", "requested_start": day30},
		map[string]any{"type": "customs_excise", "requested_start": day90},
	}
	draft := createDraftWithSelections(t, s, validIndividual(), selections)
	verifiedProof(t, s, draft.Reference, turnoverProof)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), approveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusOK)
	app := decodeApp(t, approveRec)
	if app.State != StateCompleted || app.Taxpayer == nil || app.TaxpayerRef == "" || app.Party == "" {
		t.Fatalf("completed application = %+v", app)
	}
	if len(app.TypeRegistrations) != 4 {
		t.Fatalf("application type registrations = %+v, want 4", app.TypeRegistrations)
	}
	r7bAssertPendingRows(t, s, app.TaxpayerRef, draft.Reference)
	r7bAssertRequestedStarts(t, s, "", app.TaxpayerRef, map[string]string{
		"income_tax": today, "vat": today, "paye": day30, "customs_excise": day90,
	})
	r7bAssertVoluntaryContributorsHistory(t, s, app.TaxpayerRef)
	r7bAssertListedRegistrations(t, s, app)
}

func TestR7bInvalidSelectionBlocksEntireOnboardingBatch(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	selections := []any{
		map[string]any{"type": "income_tax"},
		map[string]any{"type": "vat", "voluntary": true},
		map[string]any{"type": "paye"},
		map[string]any{"type": "customs_excise"},
	}
	draft := createDraftWithSelections(t, s, validIndividual(), selections)
	verifiedProof(t, s, draft.Reference, turnoverProof)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	tampered := mustJSON(t, []any{
		map[string]any{"type": "income_tax", "requested_start": "on_completion"},
		map[string]any{"type": "vat", "voluntary": true, "requested_start": "on_completion"},
		map[string]any{"type": "paye", "requested_start": "on_completion"},
		map[string]any{"type": "stamp_duty", "requested_start": "on_completion"},
	})
	if _, err := s.store.Exec(t.Context(),
		`UPDATE party_application SET selections = $2::jsonb WHERE reference = $1`, draft.Reference, tampered); err != nil {
		t.Fatalf("tamper selections: %v", err)
	}
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), approveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, approveRec).Errors, "/selections/3/type"); !ok || issue.Reason != "unknown_code" {
		t.Fatalf("invalid batch errors = %+v", decodeProblem(t, approveRec).Errors)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM type_registration`); got != 0 {
		t.Fatalf("type registration rows after invalid batch = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM type_registration_contributor`); got != 0 {
		t.Fatalf("type registration contributor rows after invalid batch = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 0 {
		t.Fatalf("taxpayer rows after invalid batch = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party`); got != 0 {
		t.Fatalf("party rows after invalid batch = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT next_serial FROM tin_sequence WHERE id = 1`); got != 1 {
		t.Fatalf("tin sequence after invalid batch = %d, want 1", got)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, draft.Reference); got != StateSubmitted {
		t.Fatalf("application state after invalid batch = %q, want submitted", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND actor = 'principal-checker-a' AND target = $1 AND reason = 'validation_failed'`,
		draft.Reference); got != 1 {
		t.Fatalf("invalid batch refusal audit rows = %d, want 1", got)
	}
}

func r7bAssertLaterBatchPersisted(t *testing.T, s *testServer, app Application, today, day90 string) {
	t.Helper()
	tin := app.Taxpayer.TIN
	selections := []any{
		map[string]any{"type": "vat", "requested_start": today},
		map[string]any{"type": "paye", "requested_start": "2026-12-20"},
		map[string]any{"type": "income_tax", "requested_start": day90},
	}
	rec := s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(tin),
		requestTaxTypesBody(t, selections), "")
	assertStatus(t, rec, http.StatusOK)
	var batch TypeRegistrationBatch
	if err := decodeJSONBody(t, rec, &batch); err != nil {
		t.Fatalf("decode batch: %v", err)
	}
	if batch.TIN != tin || batch.Taxpayer != app.TaxpayerRef || len(batch.Registrations) != 3 {
		t.Fatalf("later type batch = %+v", batch)
	}
	for _, reg := range batch.Registrations {
		if reg.Taxpayer != app.TaxpayerRef || reg.State != TypeRegistrationStatePending ||
			reg.Requester != "principal-owner" || reg.SourceApplication != "" ||
			len(reg.Contributors) != 1 || reg.Contributors[0] != "principal-owner" {
			t.Fatalf("persisted later registration = %+v", reg)
		}
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration WHERE taxpayer = $1 AND state = 'pending' AND requester = 'principal-owner'`,
		app.TaxpayerRef); got != 3 {
		t.Fatalf("later type registration rows = %d, want 3", got)
	}
	r7bAssertRequestedStarts(t, s, "later ", app.TaxpayerRef,
		map[string]string{"vat": today, "paye": "2026-12-20", "income_tax": day90})
}

func r7bAssertConflictingBatchRejected(t *testing.T, s *testServer, app Application) {
	t.Helper()
	// A batch containing one already reserved type must reject every selection.
	conflicting := s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(app.Taxpayer.TIN),
		requestTaxTypesBody(t, []any{
			map[string]any{"type": "vat"},
			map[string]any{"type": "customs_excise"},
		}), "")
	assertStatus(t, conflicting, http.StatusConflict)
	if got := scalarInt(t, s.store, `SELECT count(*) FROM type_registration WHERE taxpayer = $1`, app.TaxpayerRef); got != 3 {
		t.Fatalf("type registration rows after conflicting batch = %d, want 3", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration WHERE taxpayer = $1 AND type = 'customs_excise'`, app.TaxpayerRef); got != 0 {
		t.Fatalf("partial conflicting batch rows = %d, want 0", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND actor = 'principal-owner' AND target = $1 AND reason = 'conflict'`,
		app.Party); got != 1 {
		t.Fatalf("conflict refusal audit rows = %d, want 1", got)
	}
}

func r7bAssertDuplicateInBatchRejected(t *testing.T, s *testServer, app Application) {
	t.Helper()
	duplicateInBatch := s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(app.Taxpayer.TIN),
		requestTaxTypesBody(t, []any{
			map[string]any{"type": "customs_excise"},
			map[string]any{"type": "customs_excise", "requested_start": "2026-12-20"},
		}), "")
	assertStatus(t, duplicateInBatch, http.StatusUnprocessableEntity)
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration WHERE taxpayer = $1 AND type = 'customs_excise'`, app.TaxpayerRef); got != 0 {
		t.Fatalf("duplicate batch rows = %d, want 0", got)
	}
}

func r7bAssertMakerRequestAccepted(t *testing.T, s *testServer, app Application) {
	t.Helper()
	makerRec := s.request(t, tokenMakerA, http.MethodPost, laterTaxTypesPath(app.Taxpayer.TIN),
		requestTaxTypesBody(t, []any{map[string]any{"type": "customs_excise"}}), "")
	assertStatus(t, makerRec, http.StatusOK)
	var makerBatch TypeRegistrationBatch
	if err := decodeJSONBody(t, makerRec, &makerBatch); err != nil {
		t.Fatalf("decode maker batch: %v", err)
	}
	if len(makerBatch.Registrations) != 1 ||
		makerBatch.Registrations[0].Requester != "principal-maker-a" ||
		len(makerBatch.Registrations[0].Contributors) != 1 ||
		makerBatch.Registrations[0].Contributors[0] != "principal-maker-a" {
		t.Fatalf("maker type registration = %+v", makerBatch.Registrations)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record h JOIN type_registration r ON r.reference = h.target
		 WHERE r.taxpayer = $1 AND r.type = 'customs_excise' AND h.actor = 'principal-maker-a' AND h.channel = 'staff'`,
		app.TaxpayerRef); got != 1 {
		t.Fatalf("maker type registration history rows = %d, want 1", got)
	}
}

func TestR7bLaterAuthorisedRequestPersistsBatchAndEnforcesExclusivity(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000071", "Grace", "Golf", "500000.00", []any{})
	today := fixedInstant.Format("2006-01-02")
	day90 := fixedInstant.AddDate(0, 0, 90).Format("2006-01-02")
	r7bAssertLaterBatchPersisted(t, s, app, today, day90)
	r7bAssertConflictingBatchRejected(t, s, app)
	r7bAssertDuplicateInBatchRejected(t, s, app)
	r7bAssertMakerRequestAccepted(t, s, app)
}

func TestR7bLaterRequestRefusesOutsideStartWindowAndUnauthorisedCallers(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000072", "Heidi", "Hotel", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	yesterday := fixedInstant.AddDate(0, 0, -1).Format("2006-01-02")
	day91 := fixedInstant.AddDate(0, 0, 91).Format("2006-01-02")
	invalidDates := []struct {
		name   string
		start  string
		reason string
	}{
		{name: "yesterday", start: yesterday, reason: "backdated_start"},
		{name: "day 91", start: day91, reason: "beyond_start_horizon"},
	}
	for _, tc := range invalidDates {
		rec := s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(tin),
			requestTaxTypesBody(t, []any{map[string]any{"type": "vat", "requested_start": tc.start}}), "")
		assertStatus(t, rec, http.StatusUnprocessableEntity)
		issue, ok := findIssue(decodeProblem(t, rec).Errors, "/selections/0")
		if !ok || issue.Reason != "refused" || !strings.Contains(issue.Detail, tc.reason) {
			t.Fatalf("%s request errors = %+v", tc.name, decodeProblem(t, rec).Errors)
		}
		if got := scalarInt(t, s.store, `SELECT count(*) FROM type_registration`); got != 0 {
			t.Fatalf("%s persisted type registrations = %d, want 0", tc.name, got)
		}
	}

	unauthorised := []struct {
		token string
		path  string
		want  int
	}{
		{token: tokenOther, path: laterTaxTypesPath(tin), want: http.StatusForbidden},
		{token: tokenCheckerA, path: laterTaxTypesPath(tin), want: http.StatusForbidden},
		{token: tokenMakerBadOffice, path: laterTaxTypesPath(tin), want: http.StatusForbidden},
		{token: tokenMakerB, path: laterTaxTypesPath(tin), want: http.StatusNotFound},
	}
	for _, tc := range unauthorised {
		rec := s.request(t, tc.token, http.MethodPost, tc.path,
			requestTaxTypesBody(t, []any{map[string]any{"type": "vat"}}), "")
		assertStatus(t, rec, tc.want)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM type_registration`); got != 0 {
		t.Fatalf("unauthorised persisted type registrations = %d, want 0", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND actor = 'principal-other' AND target = $1 AND reason = 'forbidden'`,
		app.Party); got != 1 {
		t.Fatalf("unauthorised refusal audit rows = %d, want 1", got)
	}
	if _, err := s.svc.RequestTaxTypes(t.Context(), auth.Principal{}, "req-empty-type-request", tin,
		RequestTaxTypesRequest{}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("empty actor later request error = %v, want forbidden", err)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND request_id = 'req-empty-type-request' AND target = 'type-registration' AND reason = 'forbidden'`); got != 1 {
		t.Fatalf("empty actor refusal audit rows = %d, want 1", got)
	}

	day90 := fixedInstant.AddDate(0, 0, 90).Format("2006-01-02")
	validRec := s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(tin),
		requestTaxTypesBody(t, []any{map[string]any{"type": "vat", "requested_start": day90}}), "")
	assertStatus(t, validRec, http.StatusOK)
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration WHERE taxpayer = $1 AND type = 'vat' AND state = 'pending'`,
		app.TaxpayerRef); got != 1 {
		t.Fatalf("day 90 type registration rows = %d, want 1", got)
	}
}

func TestR7bConcurrentLaterRequestsReserveAtMostOnePendingType(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000073", "Ivan", "India", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	owner := auth.Principal{ID: domain.PrincipalID("principal-owner"), Roles: []auth.Role{auth.RoleApplicant}}
	ctx := t.Context()

	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			choices := []countrypack.TaxChoice{{Type: "vat"}}
			_, err := s.svc.RequestTaxTypes(ctx, owner, fmt.Sprintf("req-concurrent-type-%d", index), tin,
				RequestTaxTypesRequest{Selections: &choices})
			results <- err
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)

	successes := 0
	conflicts := 0
	for err := range results {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, domain.ErrConflict):
			conflicts++
		default:
			t.Fatalf("concurrent type request error = %v", err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("concurrent type request results = %d success, %d conflict; want 1/1", successes, conflicts)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration WHERE taxpayer = $1 AND type = 'vat' AND state = 'pending'`,
		app.TaxpayerRef); got != 1 {
		t.Fatalf("concurrent pending reservations = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM type_registration`); got != 1 {
		t.Fatalf("concurrent type registration rows = %d, want 1", got)
	}

	_, err := s.store.Exec(ctx,
		`INSERT INTO type_registration
		 (reference, taxpayer, type, state, requested_start, requester, requested_at,
		  voluntary, pack_version, revision, created_at, updated_at)
		 VALUES ('typereg-direct-duplicate', $1, 'vat', 'pending', '2026-12-15',
		         'principal-owner', $2, false, 'EXAMPLE-1', 1, $2, $2)`,
		app.TaxpayerRef, fixedInstant)
	if err == nil {
		t.Fatal("direct duplicate pending reservation unexpectedly succeeded")
	}
	if !strings.Contains(err.Error(), "type_registration_one_reserved_per_taxpayer_type") {
		t.Fatalf("direct duplicate error = %v, want unique index violation", err)
	}
}

func TestR7bTypeRegistrationReadsAndRequestValidation(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000074", "Jules", "Juliet", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	created := s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(tin),
		requestTaxTypesBody(t, []any{map[string]any{"type": "vat"}}), "")
	assertStatus(t, created, http.StatusOK)

	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, laterTaxTypesPath(tin), "", ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodGet, laterTaxTypesPath(tin), "", ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenMakerB, http.MethodGet, laterTaxTypesPath(tin), "", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenOther, http.MethodGet, laterTaxTypesPath(tin), "", ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, laterTaxTypesPath("123"), "", ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, laterTaxTypesPath("000000024"), "", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, "/api/v1/taxpayers/"+tin+"/tax-types/evaluate", "", ""), http.StatusMethodNotAllowed)

	before := scalarInt(t, s.store, `SELECT count(*) FROM type_registration`)
	for _, body := range []string{"{}", `{"selections":[]}`} {
		rec := s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(tin), body, "")
		assertStatus(t, rec, http.StatusUnprocessableEntity)
		if issue, ok := findIssue(decodeProblem(t, rec).Errors, "/selections"); !ok || issue.Reason != "missing" {
			t.Fatalf("empty selection body %q errors = %+v", body, decodeProblem(t, rec).Errors)
		}
	}
	invalidTIN := s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath("123"),
		requestTaxTypesBody(t, []any{map[string]any{"type": "vat"}}), "")
	assertStatus(t, invalidTIN, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, invalidTIN).Errors, "/tin"); !ok || issue.Reason != "invalid_format" {
		t.Fatalf("invalid TIN request errors = %+v", decodeProblem(t, invalidTIN).Errors)
	}
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath("000000024"),
		requestTaxTypesBody(t, []any{map[string]any{"type": "vat"}}), ""), http.StatusNotFound)
	if got := scalarInt(t, s.store, `SELECT count(*) FROM type_registration`); got != before {
		t.Fatalf("type registration rows after rejected requests = %d, want %d", got, before)
	}
	if _, err := s.svc.ListTypeRegistrations(t.Context(), auth.Principal{}, "req-empty-type-list", tin); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("empty actor list error = %v, want forbidden", err)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND request_id = 'req-empty-type-list' AND target = 'type-registration' AND reason = 'forbidden'`); got != 1 {
		t.Fatalf("empty actor list refusal audit rows = %d, want 1", got)
	}
}

func TestR7bOnboardingPreservesContributorHistory(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := createDraftWithSelections(t, s, validIndividual(),
		[]any{map[string]any{"type": "paye"}})
	reviseRec := s.request(t, tokenMakerA, http.MethodPost, revisePath(draft.Reference),
		mustJSON(t, map[string]any{
			"revision": 1, "reason": "confirm profile",
			"profile": individualWith("000000001", "Ada", "Lovelace"),
		}), "")
	assertStatus(t, reviseRec, http.StatusOK)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 2, ""), http.StatusOK)
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), approveBody(t, 2), "")
	assertStatus(t, approveRec, http.StatusOK)
	app := decodeApp(t, approveRec)
	if app.TaxpayerRef == "" || len(app.TypeRegistrations) != 1 {
		t.Fatalf("approved application with contributors = %+v", app)
	}
	reg := app.TypeRegistrations[0]
	if reg.Type != "paye" || reg.Requester != "principal-owner" || len(reg.Contributors) != 2 {
		t.Fatalf("onboarding registration with contributors = %+v", reg)
	}
	for _, want := range []string{"principal-maker-a", "principal-owner"} {
		if got := scalarInt(t, s.store,
			`SELECT count(*) FROM type_registration_contributor WHERE registration = $1 AND principal = $2`,
			reg.Reference, want); got != 1 {
			t.Fatalf("contributor %s rows = %d, want 1", want, got)
		}
	}
}
