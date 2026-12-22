package registration

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func typeActionPath(tin, reference, action string) string {
	return "/api/v1/taxpayers/" + tin + "/tax-types/" + reference + "/" + action
}

func decodeTypeRegistration(t *testing.T, rec *httptest.ResponseRecorder) TypeRegistration {
	t.Helper()
	var reg TypeRegistration
	if err := json.Unmarshal(rec.Body.Bytes(), &reg); err != nil {
		t.Fatalf("decode type registration body %q: %v", rec.Body.String(), err)
	}
	return reg
}

func decodeTypeRegistrations(t *testing.T, rec *httptest.ResponseRecorder) []TypeRegistration {
	t.Helper()
	var regs []TypeRegistration
	if err := json.Unmarshal(rec.Body.Bytes(), &regs); err != nil {
		t.Fatalf("decode type registrations body %q: %v", rec.Body.String(), err)
	}
	return regs
}

func decodeDueWork(t *testing.T, rec *httptest.ResponseRecorder) DueWorkResult {
	t.Helper()
	var result DueWorkResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode due work body %q: %v", rec.Body.String(), err)
	}
	return result
}

func createLaterTypeBatch(t *testing.T, s *testServer, token, tin string, selections ...map[string]any) TypeRegistrationBatch {
	t.Helper()
	items := make([]any, 0, len(selections))
	for _, selection := range selections {
		items = append(items, selection)
	}
	rec := s.request(t, token, http.MethodPost, laterTaxTypesPath(tin), requestTaxTypesBody(t, items), "")
	assertStatus(t, rec, http.StatusOK)
	var batch TypeRegistrationBatch
	if err := decodeJSONBody(t, rec, &batch); err != nil {
		t.Fatalf("decode later type batch: %v", err)
	}
	return batch
}

func r7cApproveTodayVAT(t *testing.T, s *testServer, tin, vatRef, today string) {
	t.Helper()
	approveVAT := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, vatRef, "approve"),
		approveBody(t, 1), "")
	assertStatus(t, approveVAT, http.StatusOK)
	vat := decodeTypeRegistration(t, approveVAT)
	if vat.State != TypeRegistrationStateActive || vat.EffectiveStart != today ||
		vat.EffectiveEnd != "" || vat.Frequency != "monthly" || vat.FirstPeriodStart != today {
		t.Fatalf("approved today VAT = %+v", vat)
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM type_registration WHERE reference = $1`, vatRef); got != TypeRegistrationStateActive {
		t.Fatalf("today VAT database state = %q, want active", got)
	}
	if got := scalarString(t, s.store,
		`SELECT COALESCE(to_char(first_period_start, 'YYYY-MM-DD'), '') FROM type_registration WHERE reference = $1`,
		vatRef); got != today {
		t.Fatalf("VAT first_period_start = %q, want %q", got, today)
	}
}

func r7cApproveFuturePAYE(t *testing.T, s *testServer, tin, payeRef, future string) {
	t.Helper()
	approvePAYE := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, payeRef, "approve"),
		approveBody(t, 1), "")
	assertStatus(t, approvePAYE, http.StatusOK)
	paye := decodeTypeRegistration(t, approvePAYE)
	if paye.State != TypeRegistrationStateApproved || paye.EffectiveStart != future ||
		paye.Frequency != "" || paye.FirstPeriodStart != "" {
		t.Fatalf("future PAYE approval = %+v", paye)
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM type_registration WHERE reference = $1`, payeRef); got != TypeRegistrationStateApproved {
		t.Fatalf("future PAYE database state = %q, want approved", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'type_registration_activated'`,
		payeRef); got != 0 {
		t.Fatalf("future PAYE activation history rows = %d, want 0", got)
	}
}

func r7cRunDueWork(t *testing.T, s *testServer, date string) DueWorkResult {
	t.Helper()
	rec := s.request(t, tokenService, http.MethodPost, "/api/v1/due-work",
		mustJSON(t, map[string]any{"date": date}), "")
	assertStatus(t, rec, http.StatusOK)
	return decodeDueWork(t, rec)
}

func r7cAssertDueWorkActivatesOnce(t *testing.T, s *testServer, payeRef, future string) {
	t.Helper()
	if res := r7cRunDueWork(t, s, fixedInstant.AddDate(0, 0, 29).Format("2006-01-02")); res.ActivatedCount != 0 {
		t.Fatalf("due work before start = %+v", res)
	}
	result := r7cRunDueWork(t, s, future)
	if result.ActivatedCount != 1 || len(result.Activated) != 1 ||
		result.Activated[0].Reference != payeRef || result.Activated[0].State != TypeRegistrationStateActive {
		t.Fatalf("future day due work = %+v", result)
	}
	if got := scalarString(t, s.store,
		`SELECT state || ':' || to_char(effective_start, 'YYYY-MM-DD') FROM type_registration WHERE reference = $1`,
		payeRef); got != "active:"+future {
		t.Fatalf("activated PAYE state and date = %q", got)
	}
	if res := r7cRunDueWork(t, s, future); res.ActivatedCount != 0 {
		t.Fatalf("repeated due work = %+v", res)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'type_registration_activated'`,
		payeRef); got != 1 {
		t.Fatalf("PAYE activation history rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM type_registration`); got != 2 {
		t.Fatalf("type registration rows after due work = %d, want 2", got)
	}
}

func TestR7cApproveTodayAndFutureStartsAndDueWorkIdempotent(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000081", "Kira", "Kilo", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	future := fixedInstant.AddDate(0, 0, 30).Format("2006-01-02")
	batch := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "vat", "requested_start": today},
		map[string]any{"type": "paye", "requested_start": future},
	)
	if len(batch.Registrations) != 2 {
		t.Fatalf("created type batch = %+v", batch)
	}
	byType := map[string]TypeRegistration{}
	for _, reg := range batch.Registrations {
		byType[reg.Type] = reg
	}
	vatRef := byType["vat"].Reference
	payeRef := byType["paye"].Reference

	r7cApproveTodayVAT(t, s, tin, vatRef, today)
	r7cApproveFuturePAYE(t, s, tin, payeRef, future)

	todayMemberships := decodeTypeRegistrations(t, s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/taxpayers/"+tin+"/membership?date="+today, "", ""))
	if len(todayMemberships) != 1 || todayMemberships[0].Type != "vat" ||
		todayMemberships[0].Reference != vatRef {
		t.Fatalf("today memberships = %+v", todayMemberships)
	}

	r7cAssertDueWorkActivatesOnce(t, s, payeRef, future)

	futureMemberships := decodeTypeRegistrations(t, s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/taxpayers/"+tin+"/membership?date="+future, "", ""))
	if len(futureMemberships) != 2 {
		t.Fatalf("future memberships = %+v, want 2", futureMemberships)
	}
}

func TestR7cPilotTableDrivenDueWork(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000081", "Kira", "Kilo", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format(isoDateLayout)
	early := fixedInstant.AddDate(0, 0, 29).Format(isoDateLayout)
	due := fixedInstant.AddDate(0, 0, 30).Format(isoDateLayout)
	batch := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "vat", "requested_start": today},
		map[string]any{"type": "paye", "requested_start": due},
	)
	requireEqual(t, "batch size", len(batch.Registrations), 2)
	refs := map[string]string{}
	for _, reg := range batch.Registrations {
		refs[reg.Type] = reg.Reference
	}
	vat, paye := refs["vat"], refs["paye"]
	requireTrue(t, "expected distinct VAT and PAYE references", vat != "" && paye != "" && vat != paye)
	r7cApproveTodayVAT(t, s, tin, vat, today)
	r7cApproveFuturePAYE(t, s, tin, paye, due)
	members := r7dMembershipAt(t, s, tin, today)
	requireEqual(t, "today's membership count", len(members), 1)
	requireEqual(t, "today's type", members[0].Type, "vat")
	requireEqual(t, "today's reference", members[0].Reference, vat)

	steps := []struct {
		name, day, state string
		activated        int
		history          int64
	}{
		{"early", early, TypeRegistrationStateApproved, 0, 0},
		{"due", due, TypeRegistrationStateActive, 1, 1},
		{"replay", due, TypeRegistrationStateActive, 0, 1},
	}
	for _, step := range steps {
		t.Logf("%s due work on %s", step.name, step.day)
		result := r7cRunDueWork(t, s, step.day)
		requireEqual(t, "activation count", result.ActivatedCount, step.activated)
		requireEqual(t, "activation list length", len(result.Activated), step.activated)
		for _, reg := range result.Activated {
			requireEqual(t, "activated reference", reg.Reference, paye)
			requireEqual(t, "activated state", reg.State, TypeRegistrationStateActive)
		}
		requireEqual(t, "stored PAYE state and start", scalarString(t, s.store,
			`SELECT state || ':' || to_char(effective_start, 'YYYY-MM-DD') FROM type_registration WHERE reference = $1`,
			paye), step.state+":"+due)
		requireEqual(t, "PAYE activation history", scalarInt(t, s.store,
			`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
			paye, ActionTypeRegistrationActivated), step.history)
	}
	requireEqual(t, "registration rows", scalarInt(t, s.store, `SELECT count(*) FROM type_registration`), 2)
	requireEqual(t, "due day membership count", len(r7dMembershipAt(t, s, tin, due)), 2)
}

func TestR7cPendingActivationRejectedAndFreshRequestAfterRejection(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000082", "Liam", "Lima", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	batch := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "vat", "requested_start": today})
	ref := batch.Registrations[0].Reference

	activatePending := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, ref, "activate"), "", "")
	assertStatus(t, activatePending, http.StatusConflict)
	servicePrincipal := auth.Principal{
		ID: domain.PrincipalID("principal-service"), Roles: []auth.Role{auth.RoleService},
		Office: auth.Office("A"), Offices: []auth.Office{"A"},
	}
	if _, err := s.svc.ActivateTypeRegistration(t.Context(), servicePrincipal, "req-activate-pending", tin, ref,
		ApproveRequest{}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("service pending activation error = %v, want conflict", err)
	}
	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, ref); got != TypeRegistrationStatePending {
		t.Fatalf("pending state after activation attempt = %q", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration WHERE taxpayer = $1 AND state = 'active'`, app.TaxpayerRef); got != 0 {
		t.Fatalf("active memberships after pending activation = %d, want 0", got)
	}

	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, typeActionPath(tin, ref, "reject"),
		actionBody(t, 1, "not eligible"), ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, ref, "reject"),
		actionBody(t, 1, ""), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, ref, "reject"),
		actionBody(t, 1, "  "), ""), http.StatusUnprocessableEntity)

	reject := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, ref, "reject"),
		actionBody(t, 1, "missing evidence"), "")
	assertStatus(t, reject, http.StatusOK)
	rejected := decodeTypeRegistration(t, reject)
	if rejected.State != TypeRegistrationStateRejected || len(rejected.Decisions) != 1 ||
		rejected.Decisions[0].Action != DecisionRejected || rejected.Decisions[0].Reason != "missing evidence" {
		t.Fatalf("rejected registration = %+v", rejected)
	}
	if len(rejected.History) < 2 || rejected.History[len(rejected.History)-1].Action != ActionTypeRegistrationRejected {
		t.Fatalf("rejected history = %+v", rejected.History)
	}
	memberships := decodeTypeRegistrations(t, s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/taxpayers/"+tin+"/membership?date="+today, "", ""))
	if len(memberships) != 0 {
		t.Fatalf("memberships after rejection = %+v, want none", memberships)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, ref, "activate"), "", ""),
		http.StatusConflict)

	fresh := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "vat", "requested_start": today})
	if len(fresh.Registrations) != 1 || fresh.Registrations[0].Reference == ref ||
		fresh.Registrations[0].State != TypeRegistrationStatePending {
		t.Fatalf("fresh request after rejection = %+v", fresh)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration WHERE taxpayer = $1 AND type = 'vat'`, app.TaxpayerRef); got != 2 {
		t.Fatalf("type registration rows after fresh request = %d, want 2", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration_decision WHERE target = $1 AND action = 'rejected'`, ref); got != 1 {
		t.Fatalf("preserved rejection decision rows = %d, want 1", got)
	}
	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, ref); got != TypeRegistrationStateRejected {
		t.Fatalf("old rejected row state = %q, want rejected", got)
	}
}

func TestR7cIndependentDecisionsAndWithdrawalPreserveHistory(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000083", "Mona", "Mike", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	future := fixedInstant.AddDate(0, 0, 10).Format("2006-01-02")

	batch := createLaterTypeBatch(t, s, tokenMakerA, tin,
		map[string]any{"type": "customs_excise", "requested_start": future})
	ref := batch.Registrations[0].Reference
	contributorBatch := createLaterTypeBatch(t, s, tokenMakerCheckerA, tin,
		map[string]any{"type": "income_tax", "requested_start": future})
	contributorRef := contributorBatch.Registrations[0].Reference

	// A checker must be independent of the maker and in the same office.
	assertStatus(t, s.request(t, tokenMakerCheckerA, http.MethodPost, typeActionPath(tin, contributorRef, "approve"),
		approveBody(t, 1), ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenCheckerB, http.MethodPost, typeActionPath(tin, ref, "approve"),
		approveBody(t, 1), ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, typeActionPath(tin, ref, "approve"),
		approveBody(t, 1), ""), http.StatusForbidden)

	// Withdrawal requires a reason and the requester or owning party.
	assertStatus(t, s.request(t, tokenOther, http.MethodPost, typeActionPath(tin, ref, "withdraw"),
		actionBody(t, 1, "changed mind"), ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, typeActionPath(tin, ref, "withdraw"),
		actionBody(t, 1, ""), ""), http.StatusUnprocessableEntity)
	withdraw := s.request(t, tokenMakerA, http.MethodPost, typeActionPath(tin, ref, "withdraw"),
		actionBody(t, 1, "client changed mind"), "")
	assertStatus(t, withdraw, http.StatusOK)
	cancelled := decodeTypeRegistration(t, withdraw)
	if cancelled.State != TypeRegistrationStateCancelled || len(cancelled.Decisions) != 1 ||
		cancelled.Decisions[0].Action != DecisionWithdrawn ||
		cancelled.Decisions[0].Actor != "principal-maker-a" {
		t.Fatalf("withdrawn registration = %+v", cancelled)
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM type_registration WHERE reference = $1`, ref); got != TypeRegistrationStateCancelled {
		t.Fatalf("withdrawn row state = %q, want cancelled", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'type_registration_withdrawn'`, ref); got != 1 {
		t.Fatalf("withdrawal history rows = %d, want 1", got)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, ref, "approve"),
		approveBody(t, 1), ""), http.StatusConflict)

	// A fresh request after withdrawal is permitted; an independent same-office
	// checker can approve it without erasing the prior withdrawal record.
	fresh := createLaterTypeBatch(t, s, tokenMakerA, tin,
		map[string]any{"type": "customs_excise", "requested_start": future})
	freshRef := fresh.Registrations[0].Reference
	approve := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, freshRef, "approve"),
		approveBody(t, 1), "")
	assertStatus(t, approve, http.StatusOK)
	if reg := decodeTypeRegistration(t, approve); reg.State != TypeRegistrationStateApproved || reg.EffectiveStart != future {
		t.Fatalf("approved fresh registration = %+v", reg)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration_decision WHERE target = $1 AND action = 'withdrawn'`, ref); got != 1 {
		t.Fatalf("preserved withdrawal decision rows = %d, want 1", got)
	}
	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, ref); got != TypeRegistrationStateCancelled {
		t.Fatalf("old withdrawn row state = %q, want cancelled", got)
	}
}

func TestR7cDatedMembershipReadAndAccess(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000084", "Nora", "November", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	future := fixedInstant.AddDate(0, 0, 5).Format("2006-01-02")
	yesterday := fixedInstant.AddDate(0, 0, -1).Format("2006-01-02")

	pending := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "vat", "requested_start": today},
		map[string]any{"type": "paye", "requested_start": future})
	vatRef := pending.Registrations[0].Reference
	payeRef := pending.Registrations[1].Reference
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, vatRef, "approve"),
		approveBody(t, 1), ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, payeRef, "approve"),
		approveBody(t, 1), ""), http.StatusOK)

	// Pending and approved future rows are never implied by a date alone.
	empty := decodeTypeRegistrations(t, s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/taxpayers/"+tin+"/membership?date="+yesterday, "", ""))
	if len(empty) != 0 {
		t.Fatalf("membership before activation = %+v, want none", empty)
	}
	if got := decodeTypeRegistrations(t, s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/taxpayers/"+tin+"/membership?date="+future, "", "")); len(got) != 1 || got[0].Reference != vatRef {
		t.Fatalf("membership before future due = %+v, want only VAT", got)
	}
	if got := decodeTypeRegistrations(t, s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/taxpayers/"+tin+"/tax-types?date="+today, "", "")); len(got) != 1 || got[0].Reference != vatRef {
		t.Fatalf("dated tax types read = %+v, want only VAT", got)
	}
	all := decodeTypeRegistrations(t, s.request(t, tokenOwner, http.MethodGet, laterTaxTypesPath(tin), "", ""))
	if len(all) != 2 {
		t.Fatalf("undated tax types read = %+v, want 2", all)
	}
	if got := decodeTypeRegistrations(t, s.request(t, tokenCheckerA, http.MethodGet,
		"/api/v1/taxpayers/"+tin+"/memberships/"+today, "", "")); len(got) != 1 {
		t.Fatalf("path dated membership = %+v, want 1", got)
	}

	assertStatus(t, s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/taxpayers/"+tin+"/membership?date=not-a-day", "", ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/taxpayers/123/membership?date="+today, "", ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/taxpayers/000000024/membership?date="+today, "", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenOther, http.MethodGet,
		"/api/v1/taxpayers/"+tin+"/membership?date="+today, "", ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenMakerB, http.MethodGet,
		"/api/v1/taxpayers/"+tin+"/membership?date="+today, "", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost,
		"/api/v1/taxpayers/"+tin+"/membership?date="+today, "", ""), http.StatusMethodNotAllowed)
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'protected_read' AND actor = 'principal-owner' AND target = $1 AND reason = 'type_membership_read'`,
		app.Party); got < 1 {
		t.Fatalf("membership protected read audit rows = %d, want at least 1", got)
	}
	if _, err := s.svc.MembershipAsOf(t.Context(), auth.Principal{}, "req-empty-membership", tin, today); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("empty actor membership error = %v, want forbidden", err)
	}
}

func TestR7cConcurrentDueWorkActivatesOnce(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000085", "Omar", "Oscar", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	day := fixedInstant.AddDate(0, 0, 12).Format("2006-01-02")
	batch := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "vat", "requested_start": day},
		map[string]any{"type": "paye", "requested_start": day})
	for _, reg := range batch.Registrations {
		assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, reg.Reference, "approve"),
			approveBody(t, 1), ""), http.StatusOK)
	}

	servicePrincipal := auth.Principal{
		ID: domain.PrincipalID("principal-service"), Roles: []auth.Role{auth.RoleService},
		Office: auth.Office("A"), Offices: []auth.Office{"A"},
	}
	ctx := t.Context()
	start := make(chan struct{})
	results := make(chan DueWorkResult, 2)
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			res, err := s.svc.RunDueWork(ctx, servicePrincipal, fmt.Sprintf("req-due-race-%d", index),
				DueWorkRequest{Date: day})
			results <- res
			errs <- err
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent due work error = %v", err)
		}
	}
	activated := 0
	for res := range results {
		activated += res.ActivatedCount
	}
	if activated != 2 {
		t.Fatalf("concurrent due work activated = %d, want 2", activated)
	}
	again, err := s.svc.RunDueWork(ctx, servicePrincipal, "req-due-repeat", DueWorkRequest{Date: day})
	if err != nil {
		t.Fatalf("repeat due work error = %v", err)
	}
	if again.ActivatedCount != 0 {
		t.Fatalf("repeat due work = %+v, want no activations", again)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration WHERE taxpayer = $1 AND state = 'active'`, app.TaxpayerRef); got != 2 {
		t.Fatalf("active type rows = %d, want 2", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM type_registration`); got != 2 {
		t.Fatalf("type registration rows = %d, want 2", got)
	}
	for _, reg := range batch.Registrations {
		if got := scalarInt(t, s.store,
			`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'type_registration_activated'`,
			reg.Reference); got != 1 {
			t.Fatalf("%s activation history rows = %d, want 1", reg.Type, got)
		}
	}
}

func TestR7cDueWorkBlockedUntilEligibilityRestoredAndIdempotentBlockNotice(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000086", "Pia", "Papa", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	day := fixedInstant.AddDate(0, 0, 20).Format("2006-01-02")
	batch := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "paye", "requested_start": day})
	ref := batch.Registrations[0].Reference
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, ref, "approve"),
		approveBody(t, 1), ""), http.StatusOK)

	if _, err := s.store.Exec(t.Context(),
		`UPDATE party_profile_version
		 SET profile = jsonb_set(profile, '{employee_count}', '0'::jsonb)
		 WHERE party = $1 AND revision = 1`, app.Party); err != nil {
		t.Fatalf("remove employees from profile: %v", err)
	}

	first := s.request(t, tokenService, http.MethodPost, "/api/v1/registrations/due-work",
		mustJSON(t, map[string]any{"date": day}), "")
	assertStatus(t, first, http.StatusOK)
	if res := decodeDueWork(t, first); res.ActivatedCount != 0 || res.BlockedCount != 1 {
		t.Fatalf("blocked due work = %+v", res)
	}
	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, ref); got != TypeRegistrationStateApproved {
		t.Fatalf("blocked registration state = %q, want approved", got)
	}
	second := s.request(t, tokenService, http.MethodPost, "/api/v1/registrations/due-work",
		mustJSON(t, map[string]any{"date": day}), "")
	assertStatus(t, second, http.StatusOK)
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'type_registration_activation_blocked'`, ref); got != 1 {
		t.Fatalf("blocked history rows after repeat = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration_decision WHERE target = $1 AND action = 'activation_blocked'`, ref); got != 1 {
		t.Fatalf("blocked decision rows after repeat = %d, want 1", got)
	}

	if _, err := s.store.Exec(t.Context(),
		`UPDATE party_profile_version
		 SET profile = jsonb_set(profile, '{employee_count}', '3'::jsonb)
		 WHERE party = $1 AND revision = 1`, app.Party); err != nil {
		t.Fatalf("restore employees to profile: %v", err)
	}
	restored := s.request(t, tokenService, http.MethodPost, "/api/v1/due-work",
		mustJSON(t, map[string]any{"date": day}), "")
	assertStatus(t, restored, http.StatusOK)
	if res := decodeDueWork(t, restored); res.ActivatedCount != 1 || res.Activated[0].Reference != ref {
		t.Fatalf("restored due work = %+v", res)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration_decision WHERE target = $1 AND action = 'activation_blocked'`, ref); got != 1 {
		t.Fatalf("prior blocked decision rows after activation = %d, want 1", got)
	}
}

func TestR7cTypeActionErrorsAndExplicitActivation(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000088", "Rita", "Romeo", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	future := fixedInstant.AddDate(0, 0, 10).Format("2006-01-02")
	batch := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "vat", "requested_start": future},
		map[string]any{"type": "paye", "requested_start": future})
	vatRef := batch.Registrations[0].Reference
	payeRef := batch.Registrations[1].Reference

	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, vatRef, "approve"),
		actionBody(t, 0, ""), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, vatRef, "approve"),
		actionBody(t, 99, ""), ""), http.StatusConflict)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, payeRef, "reject"),
		actionBody(t, 99, "stale"), ""), http.StatusConflict)

	approve := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, vatRef, "approve"),
		approveBody(t, 1), "")
	assertStatus(t, approve, http.StatusOK)
	if reg := decodeTypeRegistration(t, approve); reg.State != TypeRegistrationStateApproved {
		t.Fatalf("future VAT approval = %+v", reg)
	}
	if _, err := s.store.Exec(t.Context(),
		`UPDATE type_registration SET effective_start = $2::date WHERE reference = $1`, vatRef, today); err != nil {
		t.Fatalf("make approved type due: %v", err)
	}
	activate := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, vatRef, "activate"), "", "")
	assertStatus(t, activate, http.StatusOK)
	if reg := decodeTypeRegistration(t, activate); reg.State != TypeRegistrationStateActive ||
		reg.Frequency != "monthly" || reg.FirstPeriodStart != today {
		t.Fatalf("explicit due activation = %+v", reg)
	}

	// Approval rechecks eligibility against the current profile snapshot.
	if _, err := s.store.Exec(t.Context(),
		`UPDATE party_profile_version
		 SET profile = jsonb_set(profile, '{employee_count}', '0'::jsonb)
		 WHERE party = $1 AND revision = 1`, app.Party); err != nil {
		t.Fatalf("remove employees for approval check: %v", err)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, payeRef, "approve"),
		approveBody(t, 1), ""), http.StatusUnprocessableEntity)
	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, payeRef); got != TypeRegistrationStatePending {
		t.Fatalf("ineligible approval state = %q, want pending", got)
	}

	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, typeActionPath("123", vatRef, "approve"),
		approveBody(t, 1), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, typeActionPath("000000024", vatRef, "approve"),
		approveBody(t, 1), ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		"/api/v1/type-registrations/typereg-missing/approve", approveBody(t, 1), ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodGet, typeActionPath(tin, vatRef, "activate"), "", ""),
		http.StatusMethodNotAllowed)
	assertStatus(t, s.request(t, tokenService, http.MethodPost, "/api/v1/due-work", "not-json", ""),
		http.StatusBadRequest)

	badService := auth.Principal{
		ID: domain.PrincipalID("principal-service"), Roles: []auth.Role{auth.RoleService},
		Office: auth.Office("Z"), Offices: []auth.Office{"A"},
	}
	if _, err := s.svc.RunDueWork(t.Context(), badService, "req-bad-service-office", DueWorkRequest{}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("out-of-scope service due work error = %v, want forbidden", err)
	}

	ref := refuse("target", "A", domain.ErrConflict)
	if ref.Error() == "" || !errors.Is(errors.Unwrap(ref), domain.ErrConflict) {
		t.Fatalf("refusal wrapping mismatch: %v", ref)
	}
	if _, ok := TypeRegistrationTransition("unknown", TypeRegistrationStatePending); ok {
		t.Fatal("unknown type registration transition unexpectedly allowed")
	}
}

func TestR7cDueWorkValidationAuthorizationAndAliases(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000087", "Quin", "Quebec", "500000.00", []any{})
	today := fixedInstant.Format("2006-01-02")

	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, "/api/v1/due-work", "{}", ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenService, http.MethodPost, "/api/v1/due-work",
		mustJSON(t, map[string]any{"date": "bad-day"}), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenService, http.MethodPost, "/api/v1/due-work", "{}", ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenService, http.MethodPost, "/api/v1/registrations/due-work/run", "{}", ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenService, http.MethodPost, "/api/v1/taxpayers/due-work?date="+today,
		"", ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenService, http.MethodGet, "/api/v1/due-work", "", ""), http.StatusMethodNotAllowed)

	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND actor = 'principal-owner' AND target = 'due-work' AND reason = 'forbidden'`); got != 1 {
		t.Fatalf("due work refusal audit rows = %d, want 1", got)
	}
	if _, err := s.svc.RunDueWork(t.Context(), auth.Principal{}, "req-empty-due", DueWorkRequest{}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("empty actor due work error = %v, want forbidden", err)
	}
	tooOld := s.request(t, tokenService, http.MethodPost, "/api/v1/due-work",
		mustJSON(t, map[string]any{"day": today}), "")
	assertStatus(t, tooOld, http.StatusOK)

	// The alias routes under type-registrations support reference-only actions.
	batch := createLaterTypeBatch(t, s, tokenOwner, app.Taxpayer.TIN,
		map[string]any{"type": "income_tax", "requested_start": today})
	ref := batch.Registrations[0].Reference
	approve := s.request(t, tokenCheckerA, http.MethodPost,
		"/api/v1/type-registrations/"+ref+"/approve", `{"reason":"verified"}`, "")
	assertStatus(t, approve, http.StatusOK)
	if reg := decodeTypeRegistration(t, approve); reg.State != TypeRegistrationStateActive ||
		len(reg.Decisions) != 1 || reg.Decisions[0].Reason != "verified" {
		t.Fatalf("reference-only approved registration = %+v", reg)
	}

	servicePrincipal := auth.Principal{
		ID: domain.PrincipalID("principal-service"), Roles: []auth.Role{auth.RoleService},
		Office: auth.Office("A"), Offices: []auth.Office{"A"},
	}
	if _, err := s.svc.DueWork(t.Context(), servicePrincipal, "req-due-alias", DueWorkRequest{}); err != nil {
		t.Fatalf("DueWork alias error = %v", err)
	}
	if _, err := s.svc.CompleteDueWork(t.Context(), servicePrincipal, "req-due-alias-2", DueWorkRequest{}); err != nil {
		t.Fatalf("CompleteDueWork alias error = %v", err)
	}
	owner := auth.Principal{ID: domain.PrincipalID("principal-owner"), Roles: []auth.Role{auth.RoleApplicant}}
	members, err := s.svc.ListDatedMemberships(t.Context(), owner, "req-membership-alias", app.Taxpayer.TIN, today)
	if err != nil || len(members) != 1 {
		t.Fatalf("ListDatedMemberships alias = %+v/%v", members, err)
	}
}
