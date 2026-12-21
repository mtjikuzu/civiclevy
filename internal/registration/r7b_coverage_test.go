package registration

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func execR7bSQL(t *testing.T, s *testServer, query string, args ...any) {
	t.Helper()
	if _, err := s.store.Exec(t.Context(), query, args...); err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

func installR7bTriggerFailure(t *testing.T, s *testServer, functionName, table, action string) {
	t.Helper()
	execR7bSQL(t, s, `CREATE FUNCTION `+functionName+`() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		IF NEW.action = '`+action+`' THEN
			RAISE EXCEPTION 'forced failure';
		END IF;
		RETURN NEW;
	END; $$`)
	execR7bSQL(t, s, `CREATE TRIGGER `+functionName+` BEFORE INSERT ON `+table+`
	FOR EACH ROW EXECUTE FUNCTION `+functionName+`()`)
}

func TestR7bStoreHelperErrorPaths(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()

	if _, err := scanTypeRegistration(failingScanner{err: errors.New("scan failed")}); err == nil {
		t.Fatal("scanTypeRegistration with failing scanner = nil, want error")
	}
	if err := insertTypeRegistration(ctx, s.store, TypeRegistration{
		Reference: "typereg-bad-start", Taxpayer: "missing-taxpayer", Type: "vat",
		State: TypeRegistrationStatePending, RequestedStart: "not-a-date",
		RequestedAt: fixedInstant, CreatedAt: fixedInstant, UpdatedAt: fixedInstant,
	}); err == nil || !strings.Contains(err.Error(), "parse requested start") {
		t.Fatalf("insertTypeRegistration with bad start = %v, want parse error", err)
	}
	if err := insertTypeRegistration(ctx, s.store, TypeRegistration{
		Reference: "typereg-missing-taxpayer", Taxpayer: "missing-taxpayer", Type: "vat",
		State: TypeRegistrationStatePending, RequestedStart: "2026-12-15",
		RequestedAt: fixedInstant, CreatedAt: fixedInstant, UpdatedAt: fixedInstant,
	}); err == nil {
		t.Fatal("insertTypeRegistration with missing taxpayer = nil, want error")
	}
	if err := addTypeRegistrationContributor(ctx, s.store, "missing-registration", "principal"); err == nil {
		t.Fatal("addTypeRegistrationContributor with missing registration = nil, want error")
	}
	locked, err := lockTaxpayer(ctx, s.store, "missing-taxpayer")
	if err != nil || locked {
		t.Fatalf("lockTaxpayer missing = %v, %v; want false, nil", locked, err)
	}
	if isUniqueViolation(errors.New("plain")) ||
		!isUniqueViolation(&pgconn.PgError{Code: "23505"}) {
		t.Fatal("isUniqueViolation classification mismatch")
	}

	execR7bSQL(t, s, `ALTER TABLE history_record RENAME TO history_record_moved`)
	if err := hydrateTypeRegistration(ctx, s.store, &TypeRegistration{Reference: "missing"}); err == nil {
		t.Fatal("hydrateTypeRegistration with renamed history table = nil, want error")
	}
	execR7bSQL(t, s, `ALTER TABLE history_record_moved RENAME TO history_record`)

	assertStatus(t, s.request(t, tokenOwner, http.MethodPut,
		laterTaxTypesPath("000000001"), "", ""), http.StatusMethodNotAllowed)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost,
		laterTaxTypesPath("000000001"), "{", ""), http.StatusBadRequest)
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, laterTaxTypesPath("000000001"), nil)
	handler{svc: s.svc}.handleTaxTypes(rec, req)
	assertStatus(t, rec, http.StatusUnauthorized)

	s.store.Close()
	if _, err := loadTypeRegistrationsByTaxpayer(ctx, s.store, "taxpayer"); err == nil {
		t.Fatal("loadTypeRegistrationsByTaxpayer on closed store = nil, want error")
	}
	if _, err := reservedTypesForTaxpayer(ctx, s.store, "taxpayer", []string{"vat"}); err == nil {
		t.Fatal("reservedTypesForTaxpayer on closed store = nil, want error")
	}
	if _, err := lockTaxpayer(ctx, s.store, "taxpayer"); err == nil {
		t.Fatal("lockTaxpayer on closed store = nil, want error")
	}
	if err := addTypeRegistrationContributor(ctx, s.store, "reg", "principal"); err == nil {
		t.Fatal("addTypeRegistrationContributor on closed store = nil, want error")
	}
	if _, err := loadTypeRegistrationContributors(ctx, s.store, "reg"); err == nil {
		t.Fatal("loadTypeRegistrationContributors on closed store = nil, want error")
	}
	if err := hydrateTypeRegistration(ctx, s.store, &TypeRegistration{Reference: "reg"}); err == nil {
		t.Fatal("hydrateTypeRegistration on closed store = nil, want error")
	}
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet,
		laterTaxTypesPath("000000001"), "", ""), http.StatusInternalServerError)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost,
		laterTaxTypesPath("000000001"), requestTaxTypesBody(t, []any{map[string]any{"type": "vat"}}), ""),
		http.StatusInternalServerError)
}

func TestR7bTableRenameHydrateAndListErrors(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := createDraftWithSelections(t, s, validIndividual(),
		[]any{map[string]any{"type": "paye"}})
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), approveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusOK)
	app := decodeApp(t, approveRec)
	if app.Taxpayer == nil || app.TaxpayerRef == "" {
		t.Fatalf("approved app = %+v", app)
	}

	assertStatus(t, s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/registrations/"+draft.Reference, "", ""), http.StatusOK)

	execR7bSQL(t, s, `ALTER TABLE type_registration RENAME TO type_registration_moved`)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/registrations/"+draft.Reference, "", ""), http.StatusInternalServerError)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet,
		laterTaxTypesPath(app.Taxpayer.TIN), "", ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `ALTER TABLE type_registration_moved RENAME TO type_registration`)

	execR7bSQL(t, s, `ALTER TABLE type_registration_contributor RENAME TO type_registration_contributor_moved`)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/registrations/"+draft.Reference, "", ""), http.StatusInternalServerError)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet,
		laterTaxTypesPath(app.Taxpayer.TIN), "", ""), http.StatusInternalServerError)
}

func TestR7bApproveCarryContributorLoadFailure(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := createDraftWithSelections(t, s, validIndividual(),
		[]any{map[string]any{"type": "paye"}})
	submitRec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, submitRec, http.StatusOK)
	app := decodeApp(t, submitRec)
	execR7bSQL(t, s, `ALTER TABLE party_application_contributor RENAME TO party_application_contributor_moved`)
	err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, completeErr := s.svc.completeApproval(ctx, tx, app, "principal-checker-a", "", fixedInstant, "req-carry-load-failure")
		return completeErr
	})
	if err == nil {
		t.Fatal("completeApproval with missing contributor table = nil, want error")
	}
}

func TestR7bCarryFallbackAndPersistBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000081", "Liam", "Lima", "500000.00", []any{})
	ctx := t.Context()

	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.svc.carryOnboardingTypeRequests(ctx, tx, onboardingTypesInput{app: Application{Reference: app.Reference, Office: app.Office, Owner: app.Owner}, taxpayer: TINRecord{Reference: app.TaxpayerRef}, requestedTypes: []countrypack.TaxChoice{{Type: "vat"}}, actor: domain.PrincipalID("principal-owner"), now: fixedInstant, requestID: "req-carry-owner"})
	})
	if err != nil {
		t.Fatalf("carryOnboardingTypeRequests with owner fallback = %v", err)
	}
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.svc.carryOnboardingTypeRequests(ctx, tx, onboardingTypesInput{app: Application{Reference: app.Reference, Office: app.Office}, taxpayer: TINRecord{Reference: app.TaxpayerRef}, requestedTypes: []countrypack.TaxChoice{{Type: "paye"}}, actor: domain.PrincipalID("principal-actor"), now: fixedInstant, requestID: "req-carry-actor"})
	})
	if err != nil {
		t.Fatalf("carryOnboardingTypeRequests with actor fallback = %v", err)
	}

	var created []TypeRegistration
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var persistErr error
		created, persistErr = s.svc.persistTypeRegistrations(ctx, tx, typePersistInput{
			taxpayer: app.TaxpayerRef, requester: "principal-requester", office: app.Office,
			packVersion: s.pack.Edition, choices: []countrypack.TaxChoice{{Type: "income_tax"}},
			actor: domain.PrincipalID("principal-requester"), channel: channelService,
			now: fixedInstant, requestID: "req-persist-default",
		})
		return persistErr
	})
	if err != nil || len(created) != 1 {
		t.Fatalf("persistTypeRegistrations default contributor = %v, %d", err, len(created))
	}

	var withDuplicates []TypeRegistration
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var persistErr error
		withDuplicates, persistErr = s.svc.persistTypeRegistrations(ctx, tx, typePersistInput{
			taxpayer: app.TaxpayerRef, requester: "principal-owner", office: app.Office,
			packVersion: s.pack.Edition, choices: []countrypack.TaxChoice{{Type: "customs_excise"}},
			contributors: []domain.PrincipalID{"", "principal-owner", "principal-owner"},
			actor:        domain.PrincipalID("principal-owner"), channel: channelService,
			now: fixedInstant, requestID: "req-persist-dupes",
		})
		return persistErr
	})
	if err != nil || len(withDuplicates) != 1 {
		t.Fatalf("persistTypeRegistrations duplicate contributors = %v, %d", err, len(withDuplicates))
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration_contributor WHERE registration = $1`,
		withDuplicates[0].Reference); got != 1 {
		t.Fatalf("contributors for %s = %d, want 1", withDuplicates[0].Reference, got)
	}

	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, persistErr := s.svc.persistTypeRegistrations(ctx, tx, typePersistInput{
			taxpayer: app.TaxpayerRef, requester: "principal-owner", office: app.Office,
			packVersion: s.pack.Edition, choices: []countrypack.TaxChoice{{Type: "vat"}},
			contributors: []domain.PrincipalID{"principal-owner"},
			actor:        domain.PrincipalID("principal-owner"), channel: channelService,
			now: fixedInstant, requestID: "req-persist-conflict",
		})
		return persistErr
	})
	if err == nil || !strings.Contains(err.Error(), "already reserved") {
		t.Fatalf("persistTypeRegistrations duplicate reserved type = %v, want conflict", err)
	}

}

func TestR7bPersistContributorHistoryAndCompleteErrors(t *testing.T) {
	t.Parallel()
	s2 := newTestServer(t)
	ctx := t.Context()
	app2 := approveBusiness(t, s2, "000000082", "Mona", "Mike", "500000.00", []any{})
	execR7bSQL(t, s2, `ALTER TABLE type_registration_contributor RENAME TO type_registration_contributor_moved`)
	err := s2.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, persistErr := s2.svc.persistTypeRegistrations(ctx, tx, typePersistInput{
			taxpayer: app2.TaxpayerRef, requester: "principal-owner", office: app2.Office,
			packVersion: s2.pack.Edition, choices: []countrypack.TaxChoice{{Type: "vat"}},
			contributors: []domain.PrincipalID{"principal-owner"},
			actor:        domain.PrincipalID("principal-owner"), channel: channelService,
			now: fixedInstant, requestID: "req-persist-contributor",
		})
		return persistErr
	})
	if err == nil {
		t.Fatal("persistTypeRegistrations with missing contributor table = nil, want error")
	}
	execR7bSQL(t, s2, `ALTER TABLE type_registration_contributor_moved RENAME TO type_registration_contributor`)

	installR7bTriggerFailure(t, s2, "fail_r7b_type_history", "history_record", ActionTypeRegistrationRequested)
	err = s2.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, persistErr := s2.svc.persistTypeRegistrations(ctx, tx, typePersistInput{
			taxpayer: app2.TaxpayerRef, requester: "principal-owner", office: app2.Office,
			packVersion: s2.pack.Edition, choices: []countrypack.TaxChoice{{Type: "vat"}},
			contributors: []domain.PrincipalID{"principal-owner"},
			actor:        domain.PrincipalID("principal-owner"), channel: channelService,
			now: fixedInstant, requestID: "req-persist-history",
		})
		return persistErr
	})
	if err == nil {
		t.Fatal("persistTypeRegistrations with failing history insert = nil, want error")
	}

	bad := app2
	bad.Purpose = purposeFull
	bad.Selections = []countrypack.TaxChoice{{Type: "unknown_type"}}
	err = s2.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, completeErr := s2.svc.completeApproval(ctx, tx, bad, "principal-checker-a", "", fixedInstant, "req-bad-complete")
		return completeErr
	})
	if err == nil {
		t.Fatal("completeApproval with invalid onboarding selections = nil, want error")
	}
}

func TestR7bLaterRequestProfileLookupFailures(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000082", "Mona", "Mike", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	body := requestTaxTypesBody(t, []any{map[string]any{"type": "vat"}})

	execR7bSQL(t, s, `DELETE FROM party_profile_version WHERE party = $1`, app.Party)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(tin), body, ""),
		http.StatusInternalServerError)

	execR7bSQL(t, s, `ALTER TABLE party_profile_version RENAME TO party_profile_version_moved`)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(tin), body, ""),
		http.StatusInternalServerError)
}

func TestR7bLaterRequestPartyAndReservedLookupFailures(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000083", "Nora", "November", "500000.00", []any{})
	body := requestTaxTypesBody(t, []any{map[string]any{"type": "vat"}})
	execR7bSQL(t, s, `ALTER TABLE party RENAME TO party_moved`)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(app.Taxpayer.TIN), body, ""),
		http.StatusInternalServerError)
}

func TestR7bLaterRequestReservedLookupFailure(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000084", "Omar", "Oscar", "500000.00", []any{})
	body := requestTaxTypesBody(t, []any{map[string]any{"type": "vat"}})
	execR7bSQL(t, s, `ALTER TABLE type_registration RENAME TO type_registration_moved`)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(app.Taxpayer.TIN), body, ""),
		http.StatusInternalServerError)
}

func TestR7bLaterRequestInactiveTaxpayerRefused(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000085", "Pia", "Papa", "500000.00", []any{})
	execR7bSQL(t, s, `ALTER TABLE taxpayer DROP CONSTRAINT taxpayer_status_check`)
	execR7bSQL(t, s, `UPDATE taxpayer SET status = 'dormant' WHERE reference = $1`, app.TaxpayerRef)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(app.Taxpayer.TIN),
		requestTaxTypesBody(t, []any{map[string]any{"type": "vat"}}), ""), http.StatusConflict)
}

func TestR7bLaterRequestPersistenceAndAuditFailures(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000086", "Quinn", "Quebec", "500000.00", []any{})
	execR7bSQL(t, s, `CREATE FUNCTION fail_r7b_type_insert() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		RAISE EXCEPTION 'forced type insert failure';
	END; $$`)
	execR7bSQL(t, s, `CREATE TRIGGER fail_r7b_type_insert BEFORE INSERT ON type_registration
	FOR EACH ROW EXECUTE FUNCTION fail_r7b_type_insert()`)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(app.Taxpayer.TIN),
		requestTaxTypesBody(t, []any{map[string]any{"type": "vat"}}), ""), http.StatusInternalServerError)
}

func TestR7bLaterRequestAuditWriteFailure(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approveBusiness(t, s, "000000087", "Rosa", "Romeo", "500000.00", []any{})
	installR7bTriggerFailure(t, s, "fail_r7b_audit_refusal", "audit_record", "refusal")
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath("123"),
		requestTaxTypesBody(t, []any{map[string]any{"type": "vat"}}), ""), http.StatusInternalServerError)
}

func TestR7bTypeRegistrationListFailures(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000088", "Sara", "Sierra", "500000.00", []any{})
	execR7bSQL(t, s, `ALTER TABLE party RENAME TO party_moved`)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, laterTaxTypesPath(app.Taxpayer.TIN), "", ""),
		http.StatusInternalServerError)
}

func TestR7bTypeRegistrationListProtectedReadFailure(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000089", "Tara", "Tango", "500000.00", []any{})
	installR7bTriggerFailure(t, s, "fail_r7b_protected_read", "audit_record", "protected_read")
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, laterTaxTypesPath(app.Taxpayer.TIN), "", ""),
		http.StatusInternalServerError)
}
