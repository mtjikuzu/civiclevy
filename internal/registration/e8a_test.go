package registration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func e8aPath(tin string) string {
	return "/api/v1/taxpayers/" + tin + "/representative-agents"
}

func e8aDecodeAgent(t *testing.T, body []byte) RepresentativeAgent {
	t.Helper()
	var agent RepresentativeAgent
	if err := json.Unmarshal(body, &agent); err != nil {
		t.Fatalf("decode representative agent %q: %v", string(body), err)
	}
	return agent
}

func e8aApprove(t *testing.T, s *testServer, profile map[string]any) Application {
	t.Helper()
	draft := createDraft(t, s, tokenOwner, "individual", "full", profile)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.Taxpayer == nil {
		t.Fatalf("approved application has no taxpayer: %+v", app)
	}
	return app
}

// e8aTestPack returns the reference pack with the five representative kinds
// configured, including the licence format on accounting officer.
func e8aTestPack(t *testing.T) *countrypack.Pack {
	t.Helper()
	if _, ok := e8aReferencePack(t).MandateKind("accounting_officer"); ok {
		return e8aReferencePack(t)
	}
	data, err := os.ReadFile("../countrypack/packs/republic-of-example.json")
	if err != nil {
		t.Fatalf("read reference pack: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("decode reference pack: %v", err)
	}
	mandates := raw["mandates"].(map[string]any)
	kinds := mandates["kinds"].([]any)
	kinds = append(kinds,
		map[string]any{"code": "public_officer", "label": "Public officer", "actions": []any{"read_profile"}, "licenceFormat": "", "organisationOnly": true, "representativeIndividual": true},
		map[string]any{"code": "accounting_officer", "label": "Accounting officer", "actions": []any{"read_profile"}, "licenceFormat": "AO-######", "organisationOnly": true, "representativeIndividual": true},
		map[string]any{"code": "bookkeeper", "label": "Bookkeeper", "actions": []any{"read_profile"}, "licenceFormat": "", "organisationOnly": false, "representativeIndividual": false},
		map[string]any{"code": "trustee", "label": "Trustee", "actions": []any{"read_profile"}, "licenceFormat": "", "organisationOnly": true, "representativeIndividual": true},
	)
	mandates["kinds"] = kinds
	mutated, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("encode mutated pack: %v", err)
	}
	pack, err := countrypack.Load(mutated, clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatalf("load representative pack: %v", err)
	}
	return pack
}

func e8aReferencePack(t *testing.T) *countrypack.Pack {
	t.Helper()
	pack, err := testpack.Default(clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatalf("load default pack: %v", err)
	}
	return pack
}

func e8aSeedPractice(t *testing.T, s *testServer, kind, number string, verified bool) {
	t.Helper()
	adapter, ok := s.svc.practiceCheck.(*LocalPracticeCheckAdapter)
	if !ok {
		t.Fatalf("practice check adapter = %T, want local simulator", s.svc.practiceCheck)
	}
	if verified {
		adapter.SeedVerified(kind, number)
	} else {
		adapter.SeedFailed(kind, number)
	}
}

func TestE8aCase1ActivePractitionerReplayLeavesOneAgentWithZeroClients(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e8aTestPack(t))
	app := e8aApprove(t, s, e12eProfile("000000002", "Ada", "Lovelace"))
	tin := app.Taxpayer.TIN
	const key = "e8a-practitioner-key"
	e8aSeedPractice(t, s, "tax_practitioner", "PR-000001", true)
	body := mustJSON(t, map[string]any{"kind": "tax_practitioner", "practice_number": "PR-000001"})

	first := s.request(t, tokenOwner, http.MethodPost, e8aPath(tin), body, key)
	assertStatus(t, first, http.StatusOK)
	agent := e8aDecodeAgent(t, first.Body.Bytes())
	if agent.Kind != "tax_practitioner" || agent.PracticeNumber != "PR-000001" ||
		agent.State != RepresentativeStateVerified || agent.ClientCount != 0 ||
		agent.TIN != tin || agent.Taxpayer != app.TaxpayerRef || agent.PackVersion != s.pack.Edition ||
		agent.Revision != 1 || agent.Reference == "" || !agent.CreatedAt.Equal(fixedInstant) {
		t.Fatalf("registered agent = %+v", agent)
	}
	replay := s.request(t, tokenOwner, http.MethodPost, e8aPath(tin), body, key)
	assertStatus(t, replay, http.StatusOK)
	replayed := e8aDecodeAgent(t, replay.Body.Bytes())
	if replayed.Reference != agent.Reference {
		t.Fatalf("replayed reference = %q, want %q", replayed.Reference, agent.Reference)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM representative_agent WHERE taxpayer = $1`, app.TaxpayerRef); got != 1 {
		t.Fatalf("persisted agent records = %d, want 1", got)
	}
	if got := scalarString(t, s.store,
		`SELECT kind || ':' || practice_number || ':' || state || ':' || revision
		 FROM representative_agent WHERE taxpayer = $1`, app.TaxpayerRef); got != "tax_practitioner:PR-000001:verified:1" {
		t.Fatalf("fresh agent row = %q", got)
	}
	if found, err := representativeAgentExists(t.Context(), s.store, app.TaxpayerRef, "tax_practitioner"); err != nil || !found {
		t.Fatalf("fresh read agent found=%v err=%v", found, err)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'representative_registered'`,
		agent.Reference); got != 1 {
		t.Fatalf("representative history rows = %d, want 1", got)
	}
}

func TestE8aCase2FailedPracticeCheckCreatesNoVerifiedRole(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e8aTestPack(t))
	app := e8aApprove(t, s, e12eProfile("000000002", "Ada", "Lovelace"))
	tin := app.Taxpayer.TIN
	e8aSeedPractice(t, s, "accounting_officer", "AO-000001", false)
	rec := s.request(t, tokenOwner, http.MethodPost, e8aPath(tin),
		mustJSON(t, map[string]any{"kind": "accounting_officer", "practice_number": "AO-000001"}), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, rec).Errors, practiceNumberPointer); !ok ||
		issue.Reason != reasonPracticeCheckFailed {
		t.Fatalf("failed practice check errors = %+v", decodeProblem(t, rec).Errors)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM representative_agent`); got != 0 {
		t.Fatalf("agent records after failed check = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE purpose = 'representative-agent' AND outcome = 'failed'`); got != 1 {
		t.Fatalf("refusal audit rows = %d, want 1", got)
	}
}

func TestE8aRolesValidationAndEdges(t *testing.T) {
	t.Parallel()
	t.Run("roles_without_licence_and_unknown_kind", e8aTestRolesWithoutLicenceAndUnknownKind)
	t.Run("practice_number_validation", e8aTestPracticeNumberValidation)
	t.Run("taxpayer_must_exist_be_active_and_be_full", e8aTestTaxpayerExistenceActiveAndFull)
	t.Run("adapter_errors_and_seed_helpers", e8aTestPracticeAdapterErrorsAndSeeds)
}

func e8aTestRolesWithoutLicenceAndUnknownKind(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e8aTestPack(t))
	app := e8aApprove(t, s, e12eProfile("000000002", "Ada", "Lovelace"))
	tin := app.Taxpayer.TIN
	for _, kind := range []string{"public_officer", "bookkeeper", "trustee"} {
		rec := s.request(t, tokenOwner, http.MethodPost, e8aPath(tin),
			mustJSON(t, map[string]any{"kind": kind}), "")
		assertStatus(t, rec, http.StatusOK)
		if got := e8aDecodeAgent(t, rec.Body.Bytes()); got.Kind != kind || got.State != RepresentativeStateVerified {
			t.Fatalf("%s agent = %+v", kind, got)
		}
	}
	unknown := s.request(t, tokenOwner, http.MethodPost, e8aPath(tin),
		mustJSON(t, map[string]any{"kind": "not_a_kind"}), "")
	assertStatus(t, unknown, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, unknown).Errors, kindPointer); !ok ||
		issue.Reason != reasonUnknownRepresentative {
		t.Fatalf("unknown kind errors = %+v", decodeProblem(t, unknown).Errors)
	}
	duplicate := s.request(t, tokenOwner, http.MethodPost, e8aPath(tin),
		mustJSON(t, map[string]any{"kind": "trustee"}), "")
	assertStatus(t, duplicate, http.StatusConflict)
	if got := scalarInt(t, s.store, `SELECT count(*) FROM representative_agent WHERE taxpayer = $1`, app.TaxpayerRef); got != 3 {
		t.Fatalf("agent records = %d, want 3", got)
	}
}

func e8aTestPracticeNumberValidation(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e8aTestPack(t))
	app := e8aApprove(t, s, e12eProfile("000000009", "Grace", "Hopper"))
	tin := app.Taxpayer.TIN
	for _, tc := range []struct {
		name   string
		body   map[string]any
		reason string
	}{
		{"missing", map[string]any{"kind": "accounting_officer"}, reasonMissing},
		{"invalid_format", map[string]any{"kind": "accounting_officer", "practice_number": "BAD"}, reasonInvalidFormat},
	} {
		rec := s.request(t, tokenOwner, http.MethodPost, e8aPath(tin), mustJSON(t, tc.body), "")
		assertStatus(t, rec, http.StatusUnprocessableEntity)
		if issue, ok := findIssue(decodeProblem(t, rec).Errors, practiceNumberPointer); !ok || issue.Reason != tc.reason {
			t.Fatalf("%s errors = %+v", tc.name, decodeProblem(t, rec).Errors)
		}
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM representative_agent`); got != 0 {
		t.Fatalf("agent records after validation errors = %d, want 0", got)
	}
}

func e8aTestTaxpayerExistenceActiveAndFull(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e8aTestPack(t))
	missing := s.request(t, tokenOwner, http.MethodPost, e8aPath("000000024"),
		mustJSON(t, map[string]any{"kind": "trustee"}), "")
	assertStatus(t, missing, http.StatusNotFound)
	app := e8aApprove(t, s, e12eProfile("000000002", "Ada", "Lovelace"))
	if _, err := s.store.Exec(t.Context(), `UPDATE taxpayer SET status = 'dormant' WHERE reference = $1`, app.TaxpayerRef); err != nil {
		t.Fatalf("set dormant: %v", err)
	}
	dormant := s.request(t, tokenOwner, http.MethodPost, e8aPath(app.Taxpayer.TIN),
		mustJSON(t, map[string]any{"kind": "trustee"}), "")
	assertStatus(t, dormant, http.StatusConflict)

	if got := scalarString(t, s.store, `SELECT status FROM taxpayer WHERE reference = $1`, app.TaxpayerRef); got != TaxpayerStatusDormant {
		t.Fatalf("taxpayer status = %q, want dormant", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM representative_agent`); got != 0 {
		t.Fatalf("agent records after refused edges = %d, want 0", got)
	}
}

func e8aTestPracticeAdapterErrorsAndSeeds(t *testing.T) {
	t.Parallel()
	adapter := NewLocalPracticeCheckAdapter()
	adapter.SeedVerified("tax_practitioner", "PR000002")
	adapter.SeedFailed("tax_practitioner", "PR000003")
	if ok, err := adapter.CheckPractice(t.Context(), "tax_practitioner", "PR000002"); err != nil || !ok {
		t.Fatalf("seeded verified = %v, %v", ok, err)
	}
	if ok, err := adapter.CheckPractice(t.Context(), "tax_practitioner", "PR000003"); err != nil || ok {
		t.Fatalf("seeded failed = %v, %v", ok, err)
	}
	if ok, err := adapter.CheckPractice(t.Context(), "tax_practitioner", "PR000099"); err != nil || ok {
		t.Fatalf("unknown = %v, %v", ok, err)
	}
	s := newTestServerWithPack(t, e8aTestPack(t))
	app := e8aApprove(t, s, e12eProfile("000000002", "Ada", "Lovelace"))
	failing := failingPracticeAdapter{}
	svc := NewService(s.store, s.pack, s.dupSvc, s.svc.tins, s.writer, clock.NewFixedClock(fixedInstant),
		append(defaultFilingOptions(), WithPracticeCheckAdapter(failing))...)
	_, err := svc.RegisterRepresentative(t.Context(), auth.Principal{
		ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant},
	}, "req-e8a", app.Taxpayer.TIN,
		RepresentativeRegistrationRequest{Kind: "accounting_officer", PracticeNumber: "AO-000001"})
	if err == nil || !errors.Is(err, errPracticeAdapterBoom) {
		t.Fatalf("adapter error = %v, want wire error", err)
	}
}

func TestE8aErrorAndEdgeBranches(t *testing.T) {
	t.Parallel()
	t.Run("handler_rejects_bad_body", e8aTestHandlerRejectsBadBody)
	t.Run("empty_actor_forbidden", e8aTestEmptyActorForbidden)
	t.Run("taxpayer_not_full", e8aTestTaxpayerNotFull)
	t.Run("history_and_refusal_audit_failures", e8aTestHistoryAndRefusalAuditFailures)
	t.Run("scripted_transaction_branches", e8aTestScriptedTransactionBranches)
}

func e8aTestHandlerRejectsBadBody(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e8aTestPack(t))
	rec := s.request(t, tokenOwner, http.MethodPost, e8aPath("000000002"), "{", "")
	assertStatus(t, rec, http.StatusBadRequest)
}

func e8aTestEmptyActorForbidden(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e8aTestPack(t))
	if _, err := s.svc.RegisterRepresentative(t.Context(), auth.Principal{}, "req-empty", "000000002",
		RepresentativeRegistrationRequest{Kind: "trustee"}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("empty actor = %v, want forbidden", err)
	}
}

func e8aTestTaxpayerNotFull(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e8aTestPack(t))
	app := e8aApprove(t, s, e12eProfile("000000002", "Ada", "Lovelace"))
	execR7bSQL(t, s, `UPDATE party_application SET purpose = 'light' WHERE reference = $1`, app.Reference)
	rec := s.request(t, tokenOwner, http.MethodPost, e8aPath(app.Taxpayer.TIN),
		mustJSON(t, map[string]any{"kind": "trustee"}), "")
	assertStatus(t, rec, http.StatusConflict)
	if got := scalarInt(t, s.store, `SELECT count(*) FROM representative_agent`); got != 0 {
		t.Fatalf("agent records for light taxpayer = %d, want 0", got)
	}
}

func e8aTestHistoryAndRefusalAuditFailures(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e8aTestPack(t))
	app := e8aApprove(t, s, e12eProfile("000000002", "Ada", "Lovelace"))
	installTriggerFailure(t, s.store, "e8a_fail_representative_history", ActionRepresentativeRegistered)
	if _, err := s.svc.RegisterRepresentative(t.Context(), ownerPrincipal, "req-history", app.Taxpayer.TIN,
		RepresentativeRegistrationRequest{Kind: "trustee"}); err == nil {
		t.Fatal("history insert failure = nil, want error")
	}
	cleanup := failRelation(t, s, "e8a_fail_refusal_audit", "audit_record", "INSERT")
	defer cleanup()
	if _, err := s.svc.RegisterRepresentative(t.Context(), ownerPrincipal, "req-audit", app.Taxpayer.TIN,
		RepresentativeRegistrationRequest{Kind: "unknown_kind"}); err == nil {
		t.Fatal("refusal audit failure = nil, want error")
	}
}

func e8aTestScriptedTransactionBranches(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e8aTestPack(t))
	boom := errors.New("boom")
	rowErr := e12eRow(func(_ ...any) error { return boom })
	noRows := e12eRow(func(_ ...any) error { return pgx.ErrNoRows })
	tin, _, err := s.pack.TINRule().Issue(2)
	if err != nil {
		t.Fatalf("issue TIN: %v", err)
	}
	authorized := func(extra e12eRow, execErr error) *e12eScriptedTx {
		return &e12eScriptedTx{
			rows:    []e12eRow{e12ePartyRow(tin), e12eStringRow("tax-1"), e12eStringRow(purposeFull), extra},
			execErr: execErr,
		}
	}
	e8aAssertAuthorizeRoleErrors(t, s, tin, rowErr, noRows)
	e8aAssertLoadFullTaxpayerBranches(t, noRows)
	e8aAssertRegisterRepresentativeCoreBranches(t, s, tin, rowErr, noRows, authorized)
	e8aAssertStoreHelperErrors(t, s, tin, boom)
}

func e8aAssertAuthorizeRoleErrors(t *testing.T, s *testServer, tin string,
	rowErr, noRows e12eRow) {
	t.Helper()
	ctx := t.Context()
	if _, _, err := s.svc.authorizeRepresentativeRole(ctx, &e12eScriptedTx{rows: []e12eRow{rowErr}},
		ownerPrincipal, tin); err == nil {
		t.Fatal("load party error = nil, want error")
	}
	if _, _, err := s.svc.authorizeRepresentativeRole(ctx, &e12eScriptedTx{rows: []e12eRow{e12ePartyRow(tin)}},
		auth.Principal{ID: "other", Roles: []auth.Role{auth.RoleChecker}}, tin); err == nil {
		t.Fatal("unauthorized actor = nil, want error")
	}
	if _, _, err := s.svc.authorizeRepresentativeRole(ctx, &e12eScriptedTx{rows: []e12eRow{e12ePartyRow(tin), rowErr}},
		ownerPrincipal, tin); err == nil {
		t.Fatal("lock taxpayer error = nil, want error")
	}
	if _, _, err := s.svc.authorizeRepresentativeRole(ctx, &e12eScriptedTx{rows: []e12eRow{e12ePartyRow(tin), noRows}},
		ownerPrincipal, tin); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unlocked taxpayer = %v, want not found", err)
	}
	if _, _, err := s.svc.authorizeRepresentativeRole(ctx,
		&e12eScriptedTx{rows: []e12eRow{e12ePartyRow(tin), e12eStringRow("tax-1"), rowErr}},
		ownerPrincipal, tin); err == nil {
		t.Fatal("load purpose error = nil, want error")
	}
	if _, _, err := s.svc.authorizeRepresentativeRole(ctx,
		&e12eScriptedTx{rows: []e12eRow{e12ePartyRow(tin), e12eStringRow("tax-1"), e12eStringRow(purposeLight)}},
		ownerPrincipal, tin); err == nil {
		t.Fatal("light taxpayer = nil, want conflict")
	}
}

func e8aAssertLoadFullTaxpayerBranches(t *testing.T, noRows e12eRow) {
	t.Helper()
	ctx := t.Context()
	if ok, err := loadFullTaxpayer(ctx, &e12eScriptedTx{rows: []e12eRow{e12eStringRow("conversion")}}, "app"); err != nil || !ok {
		t.Fatalf("conversion purpose = %v, %v, want full", ok, err)
	}
	if ok, err := loadFullTaxpayer(ctx, &e12eScriptedTx{rows: []e12eRow{noRows}}, "app"); err != nil || ok {
		t.Fatalf("missing purpose = %v, %v, want not full", ok, err)
	}
}

func e8aAssertRegisterRepresentativeCoreBranches(t *testing.T, s *testServer, tin string,
	rowErr, noRows e12eRow, authorized func(e12eRow, error) *e12eScriptedTx) {
	t.Helper()
	ctx := t.Context()
	req := RepresentativeRegistrationRequest{Kind: "trustee"}
	if _, err := s.svc.registerRepresentativeCore(ctx, authorized(rowErr, nil), ownerPrincipal,
		"req-exists", tin, req, fixedInstant); err == nil {
		t.Fatal("exists query error = nil, want error")
	}
	if _, err := s.svc.registerRepresentativeCore(ctx, authorized(noRows, errors.New("insert failed")),
		ownerPrincipal, "req-insert", tin, req, fixedInstant); err == nil {
		t.Fatal("insert error = nil, want error")
	}
	if _, err := s.svc.registerRepresentativeCore(ctx,
		authorized(noRows, &pgconn.PgError{Code: "23505", Message: "forced unique"}),
		ownerPrincipal, "req-unique", tin, req, fixedInstant); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("unique violation = %v, want conflict", err)
	}
}

func e8aAssertStoreHelperErrors(t *testing.T, s *testServer, tin string, boom error) {
	t.Helper()
	ctx := t.Context()
	if err := insertRepresentativeAgent(ctx, errDBTX{err: boom}, RepresentativeAgent{}); err == nil {
		t.Fatal("insert helper on failing DB = nil, want error")
	}
	if _, err := representativeAgentExists(ctx, errDBTX{err: boom}, "taxpayer-1", "trustee"); err == nil {
		t.Fatal("exists helper on failing DB = nil, want error")
	}
	if _, err := loadFullTaxpayer(ctx, errDBTX{err: boom}, "app"); err == nil {
		t.Fatal("purpose helper on failing DB = nil, want error")
	}
	if err := executeE8aAgentFailure(ctx, s, tin, RepresentativeRegistrationRequest{Kind: "trustee"}); err == nil {
		t.Fatal("register core generic insert error = nil, want error")
	}
}

func executeE8aAgentFailure(ctx context.Context, s *testServer, tin string, req RepresentativeRegistrationRequest) error {
	_, err := s.svc.RegisterRepresentative(ctx, ownerPrincipal, "req-core-error", tin,
		RepresentativeRegistrationRequest{Kind: req.Kind, PracticeNumber: ""})
	return err
}

var errPracticeAdapterBoom = errors.New("practice simulator unavailable")

type failingPracticeAdapter struct{}

func (failingPracticeAdapter) CheckPractice(context.Context, string, string) (bool, error) {
	return false, errPracticeAdapterBoom
}
