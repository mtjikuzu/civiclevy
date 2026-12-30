package registration

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/taxpayer"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	tokenThird           = "third"
	tokenOwner           = "owner"
	tokenOther           = "other"
	tokenMakerA          = "maker-a"
	tokenMakerB          = "maker-b"
	tokenMakerCheckerA   = "maker-checker-a"
	tokenCheckerA        = "checker-a"
	tokenCheckerA2       = "checker-a2"
	tokenCheckerB        = "checker-b"
	tokenAuditorA        = "auditor-a"
	tokenCheckerFields   = "checker-fields"
	tokenCheckerContact  = "checker-contact"
	tokenCheckerIdentity = "checker-identity"
	tokenCheckerNoScope  = "checker-no-scope"
	tokenAuditorFields   = "auditor-fields"
	tokenCheckerBFields  = "checker-b-fields"
	tokenMakerUnassigned = "maker-unassigned"
	tokenMakerBadOffice  = "maker-bad-office"
	tokenService         = "service"
	tokenSupervisor      = "supervisor"
	tokenSupervisorB     = "supervisor-b"
	tokenLegalOfficer    = "legal-officer"
	tokenSeniorA1        = "senior-a1"
	tokenSeniorA2        = "senior-a2"
	tokenSeniorB         = "senior-b"
	tokenSeniorAsChecker = "senior-as-checker-a"
)

var fixedInstant = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

type testAllocator struct {
	svc *taxpayer.Service
}

func (a testAllocator) ReserveTx(ctx context.Context, tx pgx.Tx, cmd TINAllocation) (TINRecord, error) {
	rec, err := a.svc.ReserveTx(ctx, tx, taxpayer.Command{
		Party: cmd.Party, Actor: cmd.Actor, Office: cmd.Office, RequestID: cmd.RequestID,
	})
	if err != nil {
		return TINRecord{}, err
	}
	return TINRecord{
		Reference: rec.Reference, Party: rec.Party, TIN: rec.TIN.String(),
		RegisteredOn: rec.RegisteredOn, Status: rec.Status, CreatedAt: rec.CreatedAt,
	}, nil
}

type testServer struct {
	store         *store.Store
	svc           *Service
	partySvc      *party.Service
	dupSvc        *duplicate.Service
	tinSvc        *taxpayer.Service
	handler       http.Handler
	clock         clock.Clock
	pack          *countrypack.Pack
	writer        *audit.Writer
	openedPeriods OpenedPeriodsFixture
	ledger        *seededLedger
	civilMu       sync.RWMutex
	civilRecords  map[string]map[string]bool
}

func testResolver() auth.Resolver {
	return auth.NewSyntheticResolver(testPrincipals())
}

func testPrincipals() map[string]auth.Principal {
	return map[string]auth.Principal{
		tokenOwner: {
			ID:    domain.PrincipalID("principal-owner"),
			Roles: []auth.Role{auth.RoleApplicant},
		},
		tokenThird: {ID: domain.PrincipalID("principal-third"), Roles: []auth.Role{auth.RoleApplicant}},
		tokenOther: {
			ID:    domain.PrincipalID("principal-other"),
			Roles: []auth.Role{auth.RoleApplicant},
		},
		tokenMakerA: {
			ID:      domain.PrincipalID("principal-maker-a"),
			Roles:   []auth.Role{auth.RoleMaker},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
		},
		tokenMakerB: {
			ID:      domain.PrincipalID("principal-maker-b"),
			Roles:   []auth.Role{auth.RoleMaker},
			Office:  auth.Office("B"),
			Offices: []auth.Office{"B"},
		},
		tokenMakerCheckerA: {
			ID:      domain.PrincipalID("principal-maker-checker-a"),
			Roles:   []auth.Role{auth.RoleMaker, auth.RoleChecker},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
		},
		tokenCheckerA: {
			ID:      domain.PrincipalID("principal-checker-a"),
			Roles:   []auth.Role{auth.RoleChecker},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
		},
		tokenCheckerA2: {
			ID:      domain.PrincipalID("principal-checker-a2"),
			Roles:   []auth.Role{auth.RoleChecker},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
		},
		tokenCheckerB: {
			ID:      domain.PrincipalID("principal-checker-b"),
			Roles:   []auth.Role{auth.RoleChecker},
			Office:  auth.Office("B"),
			Offices: []auth.Office{"B"},
		},
		"fiu":          {ID: "investigator", Roles: []auth.Role{auth.RoleFinancialIntelligence}},
		"hnwi-auditor": {ID: "principal-hnwi-auditor", Roles: []auth.Role{auth.RoleAuditor}, Office: "A", Offices: []auth.Office{"A"}, Segments: []string{countrypack.ServiceGroupHNWI}},
		tokenAuditorA: {
			ID:      domain.PrincipalID("principal-auditor-a"),
			Roles:   []auth.Role{auth.RoleAuditor},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
		},
		tokenCheckerFields: {
			ID:      domain.PrincipalID("principal-checker-fields"),
			Roles:   []auth.Role{auth.RoleChecker},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
			Fields:  []string{"/profile"},
		},
		tokenCheckerContact: {
			ID:      domain.PrincipalID("principal-checker-contact"),
			Roles:   []auth.Role{auth.RoleChecker},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
			Fields:  []string{"/profile/contact"},
		},
		tokenCheckerIdentity: {
			ID:      domain.PrincipalID("principal-checker-identity"),
			Roles:   []auth.Role{auth.RoleChecker},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
			Fields:  []string{"/profile/identity"},
		},
		tokenCheckerNoScope: {
			ID:      domain.PrincipalID("principal-checker-no-scope"),
			Roles:   []auth.Role{auth.RoleChecker},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
		},
		tokenAuditorFields: {
			ID:      domain.PrincipalID("principal-auditor-fields"),
			Roles:   []auth.Role{auth.RoleAuditor},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
			Fields:  []string{"/profile"},
		},
		tokenCheckerBFields: {
			ID:      domain.PrincipalID("principal-checker-b-fields"),
			Roles:   []auth.Role{auth.RoleChecker},
			Office:  auth.Office("B"),
			Offices: []auth.Office{"B"},
			Fields:  []string{"/profile"},
		},
		tokenMakerUnassigned: {
			ID:      domain.PrincipalID("principal-maker-unassigned"),
			Roles:   []auth.Role{auth.RoleMaker},
			Office:  auth.Office("C"),
			Offices: []auth.Office{"A"},
		},
		tokenMakerBadOffice: {
			ID:      domain.PrincipalID("principal-maker-bad-office"),
			Roles:   []auth.Role{auth.RoleMaker},
			Office:  auth.Office("Z"),
			Offices: []auth.Office{"Z"},
		},
		tokenService: {
			ID:      domain.PrincipalID("principal-service"),
			Roles:   []auth.Role{auth.RoleService},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
		},
		"commissioner": {ID: "principal-commissioner", Roles: []auth.Role{auth.RoleCommissioner}, Office: "A", Offices: []auth.Office{"A"}},
		"dual":         {ID: "principal-supervisor-a", Roles: []auth.Role{auth.RoleSupervisor, auth.RoleCommissioner}, Office: "A", Offices: []auth.Office{"A"}},
		dualReviewer:   {ID: "principal-dual-reviewer", Roles: []auth.Role{auth.RoleChecker, auth.RoleSupervisor}, Office: "A", Offices: []auth.Office{"A"}},
		"maker-dual":   {ID: "principal-maker-a", Roles: []auth.Role{auth.RoleMaker, auth.RoleCommissioner}, Office: "A", Offices: []auth.Office{"A"}},
		tokenSupervisor: {
			ID:      domain.PrincipalID("principal-supervisor-a"),
			Roles:   []auth.Role{auth.RoleSupervisor},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
		},
		"large-supervisor-a": {ID: "principal-large-supervisor-a", Roles: []auth.Role{auth.RoleSupervisor}, Office: "A", Offices: []auth.Office{"A"}, Segments: []string{countrypack.SizeLarge}},
		"large-supervisor-b": {ID: "principal-large-supervisor-b", Roles: []auth.Role{auth.RoleSupervisor}, Office: "B", Offices: []auth.Office{"B"}, Segments: []string{countrypack.SizeLarge}},
		tokenSupervisorB: {
			ID:      domain.PrincipalID("principal-supervisor-b"),
			Roles:   []auth.Role{auth.RoleSupervisor},
			Office:  auth.Office("B"),
			Offices: []auth.Office{"B"},
		},
		tokenLegalOfficer: {
			ID:      domain.PrincipalID("principal-legal-officer"),
			Roles:   []auth.Role{auth.RoleLegalOfficer},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
		},
		tokenSeniorA1: {ID: domain.PrincipalID("principal-senior-a1"), Roles: []auth.Role{auth.RoleSeniorApprover}, Office: "A", Offices: []auth.Office{"A"}},
		tokenSeniorA2: {ID: domain.PrincipalID("principal-senior-a2"), Roles: []auth.Role{auth.RoleSeniorApprover}, Office: "A", Offices: []auth.Office{"A"}},
		tokenSeniorB:  {ID: domain.PrincipalID("principal-senior-b"), Roles: []auth.Role{auth.RoleSeniorApprover}, Office: "B", Offices: []auth.Office{"B"}},
		// Same person as tokenCheckerA now holding the senior role: a contributor must still be refused.
		tokenSeniorAsChecker: {ID: domain.PrincipalID("principal-checker-a"), Roles: []auth.Role{auth.RoleSeniorApprover}, Office: "A", Offices: []auth.Office{"A"}},
	}
}

func newTestServer(t *testing.T) *testServer {
	t.Helper()
	return newTestServerWith(t)
}

func newTestServerWith(t *testing.T, opts ...Option) *testServer {
	t.Helper()
	c := clock.NewFixedClock(fixedInstant)
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	return newTestServerWithPack(t, pack, opts...)
}

func newTestServerWithPack(t *testing.T, pack *countrypack.Pack, opts ...Option) *testServer {
	t.Helper()
	return newTestServerAt(t, pack, clock.NewFixedClock(fixedInstant), opts...)
}

func newTestServerAt(t *testing.T, pack *countrypack.Pack, c clock.Clock, opts ...Option) *testServer {
	t.Helper()
	st := storetest.NewRegistryAdmin(t)
	writer := audit.NewWriter(c)
	partySvc := party.NewService(st, pack, writer, c)
	partySvc.SetEvidenceScanner(func(context.Context, []byte) (string, error) { return "clean", nil })
	dupSvc := duplicate.NewService(st, pack, writer, c)
	signer, err := credential.NewSigner(pack)
	if err != nil {
		t.Fatal(err)
	}
	tinSvc := taxpayer.NewService(st, pack, writer, c)
	openedPeriods := newOpenedPeriodsPort()
	ledger := newSeededLedger()
	opts = append([]Option{
		WithBalancePort(ledger),
		WithPayoutAccountPort(testPayoutAccount(true)),
		WithFilingSimulation(newFilingSimulation()),
		WithSuspensionFilingPort(newSuspensionFilingAdapter()),
		WithOpenedPeriodsPort(openedPeriods),
	}, opts...)
	opts = append(opts, WithReviewers(testPrincipals()))
	svc := NewService(st, pack, dupSvc, testAllocator{svc: tinSvc}, writer, c, opts...)
	regHandler := NewHandler(svc)
	timelineHandler := audit.NewTimelineHandler(audit.NewTimelineService(st, writer, c))
	handler := server.New(
		c,
		server.ReadinessFunc(func(context.Context) error { return nil }),
		slog.New(slog.DiscardHandler),
		testResolver(),
		server.LookupPage(),
		server.RegistrationPage(pack),
		server.WithPublicRoute(taxpayer.ValidityPath, taxpayer.NewValidityHandler(tinSvc, signer)),
		server.WithRoute("/api/v1/audit/", timelineHandler),
		server.WithRoute("/api/v1/parties/", party.NewHandler(partySvc)),
		server.WithRoute("/api/v1/registrations/", regHandler),
		server.WithRoute("/api/v1/taxpayers/", regHandler),
		server.WithRoute("/api/v1/profile", regHandler),
		server.WithRoute("/api/v1/", regHandler),
	)
	s := &testServer{
		store: st, svc: svc, partySvc: partySvc, dupSvc: dupSvc,
		tinSvc: tinSvc, handler: handler, clock: c, pack: pack, writer: writer,
		openedPeriods: openedPeriods, ledger: ledger,
		civilRecords: make(map[string]map[string]bool),
	}
	civilSimulation := svc.simulations[civil]
	baseMatch := civilSimulation.match
	civilSimulation.match = func(fields map[string]string) bool {
		if baseMatch != nil && baseMatch(fields) {
			return true
		}
		s.civilMu.RLock()
		names := s.civilRecords[fields["document_number"]]
		knownName := names[fields["official_name"]]
		s.civilMu.RUnlock()
		return knownName && fields["issuer"] == "HOME" && fields["document_kind"] == "card" &&
			fields["birth_date"] == "1990-01-01"
	}
	svc.simulations[civil] = civilSimulation
	s.addCivilRecord("000000002", "Ada Lovelace")
	s.addCivilRecord("000000009", "Grace Hopper")
	s.addCivilRecord("000000011", "Grace Hopper")
	s.addCivilRecord("000000011", "Katherine Johnson")
	s.addCivilRecord("000000012", "Katherine Johnson")
	s.addCivilRecord("000000012", "Katharine Johnson")
	s.addCivilRecord("000000013", "Katherine Johnson")
	return s
}

func newFilingSimulation() FilingSimulationFixture {
	if TestNewFilingSimulation == nil {
		panic("Filing simulation test harness is not wired")
	}
	return TestNewFilingSimulation()
}

func newSuspensionFilingAdapter() SuspensionFilingFixture {
	if TestNewSuspensionFilingAdapter == nil {
		panic("suspension Filing adapter test harness is not wired")
	}
	return TestNewSuspensionFilingAdapter()
}

func newOpenedPeriodsPort() OpenedPeriodsFixture {
	if TestNewOpenedPeriodsPort == nil {
		panic("Filing opened-periods port test harness is not wired")
	}
	return TestNewOpenedPeriodsPort()
}

func defaultFilingOptions() []Option {
	return []Option{
		WithFilingSimulation(newFilingSimulation()),
		WithSuspensionFilingPort(newSuspensionFilingAdapter()),
		WithOpenedPeriodsPort(newOpenedPeriodsPort()),
	}
}

func (s *testServer) request(t *testing.T, token, method, path, body, key string) *httptest.ResponseRecorder {
	t.Helper()
	return sendRequest(t, s.handler, token, method, path, body, key)
}

func sendRequest(t *testing.T, handler http.Handler, token, method, path, body, key string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set(auth.SyntheticPrincipalHeader, token)
	}
	if key != "" {
		req.Header.Set(idempotency.HeaderKey, key)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal JSON: %v", err)
	}
	return string(data)
}

func decodeApp(t *testing.T, rec *httptest.ResponseRecorder) Application {
	t.Helper()
	var app Application
	if err := json.Unmarshal(rec.Body.Bytes(), &app); err != nil {
		t.Fatalf("decode application body %q: %v", rec.Body.String(), err)
	}
	return app
}

func decodeView(t *testing.T, rec *httptest.ResponseRecorder) ProfileView {
	t.Helper()
	var view ProfileView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode profile view body %q: %v", rec.Body.String(), err)
	}
	return view
}

func decodeQueue(t *testing.T, rec *httptest.ResponseRecorder) []Application {
	t.Helper()
	var apps []Application
	if err := json.Unmarshal(rec.Body.Bytes(), &apps); err != nil {
		t.Fatalf("decode queue body %q: %v", rec.Body.String(), err)
	}
	return apps
}

func decodeProblem(t *testing.T, rec *httptest.ResponseRecorder) api.Problem {
	t.Helper()
	var p api.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("decode problem body %q: %v", rec.Body.String(), err)
	}
	return p
}

func assertStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, want, rec.Body.String())
	}
}

func findIssue(issues []api.FieldError, pointer string) (api.FieldError, bool) {
	for _, issue := range issues {
		if issue.Pointer == pointer {
			return issue, true
		}
	}
	return api.FieldError{}, false
}

func scalarInt(t *testing.T, s *store.Store, query string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := s.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatalf("scalarInt %q: %v", query, err)
	}
	return n
}

func scalarString(t *testing.T, s *store.Store, query string, args ...any) string {
	t.Helper()
	var value string
	if err := s.QueryRow(t.Context(), query, args...).Scan(&value); err != nil {
		t.Fatalf("scalarString %q: %v", query, err)
	}
	return value
}

func requireStoredFilingInstructionCount(t *testing.T, adapter SuspensionFilingFixture, st *store.Store,
	instruction, caseRef, registration string, want int64,
) {
	t.Helper()
	got, err := adapter.StoredInstructionCount(t.Context(), st, instruction, caseRef, "", registration)
	if err != nil || got != want {
		t.Fatalf("stored %s instructions = %d, %v; want %d", instruction, got, err, want)
	}
}

func requireStoredFilingDelivery(t *testing.T, adapter SuspensionFilingFixture, st *store.Store,
	instruction, caseRef string, wantComplete bool,
) {
	t.Helper()
	count, complete, err := adapter.StoredInstructionDelivery(t.Context(), st, instruction, caseRef, "")
	if err != nil || count != 1 || complete != wantComplete {
		t.Fatalf("stored %s delivery = %d/%v, %v; want 1/%v",
			instruction, count, complete, err, wantComplete)
	}
}

func requireStoredFinalPeriodInstruction(t *testing.T, adapter SuspensionFilingFixture, st *store.Store,
	caseRef string,
) FilingFinalPeriodInstruction {
	t.Helper()
	instruction, err := adapter.StoredFinalPeriodInstruction(t.Context(), st, caseRef)
	if err != nil {
		t.Fatalf("read stored final-period instruction for %s: %v", caseRef, err)
	}
	return instruction
}

func requireStoredRestoreInstruction(t *testing.T, adapter SuspensionFilingFixture, st *store.Store,
	caseRef string,
) FilingRestoreInstruction {
	t.Helper()
	instruction, err := adapter.StoredRestoreInstruction(t.Context(), st, caseRef)
	if err != nil {
		t.Fatalf("read stored restore instruction for %s: %v", caseRef, err)
	}
	return instruction
}

// Additional synthetic subjects used by workflow tests outside the example registry.
func (s *testServer) addCivilRecord(number, name string) {
	s.civilMu.Lock()
	if s.civilRecords[number] == nil {
		s.civilRecords[number] = make(map[string]bool)
	}
	s.civilRecords[number][name] = true
	s.civilMu.Unlock()
}

func validIndividual() map[string]any {
	return map[string]any{
		"given_names":       "Ada",
		"family_name":       "Lovelace",
		"birth_date":        "1990-01-01",
		"residence_status":  "resident",
		"residence_country": "HOME",
		"identity": map[string]any{
			"document_kind":   "card",
			"issuing_country": "HOME",
			"document_number": "000000001",
		},
		"evidence": map[string]any{"reference": "PROOF12345"},
		"addresses": []any{
			map[string]any{
				"use":         "physical",
				"first_line":  "1 Main St",
				"locality":    "Town",
				"region":      "NORTH",
				"postal_code": "12345",
				"country":     "HOME",
			},
		},
		"contact": map[string]any{
			"email": "ada@example.test",
			"phone": "+12345678",
		},
		"economic_activity": true,
		"primary_sector":    "6201",
		"annual_turnover":   "100000.00",
		"employee_count":    3,
		"import_intent":     false,
		"export_intent":     true,
		"expected_refund":   "0.00",
		"bank_reference":    "BANKREF12345",
	}
}

func individualWith(number, given, family string) map[string]any {
	profile := validIndividual()
	profile["given_names"] = given
	profile["family_name"] = family
	profile["identity"] = map[string]any{
		"document_kind":   "card",
		"issuing_country": "HOME",
		"document_number": number,
	}
	if number != "000000001" {
		profile["bank_reference"] = e12bBankForNumber(number)
		profile["contact"] = map[string]any{"email": number + "@example.test"}
	}
	return profile
}

func e12bBankForNumber(number string) string {
	if len(number) > 2 {
		return "BANKU" + number[len(number)-7:]
	}
	return "BANKU0000000"
}

func validOrganisation() map[string]any {
	return map[string]any{
		"registered_name": "Example Holdings Ltd",
		"trading_name":    "Exco",
		"legal_form":      "company",
		"ownership": []map[string]any{
			{"role": "senior_managing_official", "full_name": "Example Manager", "identifier": "M01"},
			{"role": "public_officer", "full_name": "Example Officer", "identifier": "P01"},
		},
		"incorporation_country": "HOME",
		"company_number":        "00001234",
		"incorporation_date":    "2020-01-01",
		"residence_status":      "resident",
		"residence_country":     "HOME",
		"evidence":              map[string]any{"reference": "COMPANY12345"},
		"addresses": []any{
			map[string]any{
				"use":         "physical",
				"first_line":  "1 Main St",
				"locality":    "Town",
				"region":      "NORTH",
				"postal_code": "12345",
				"country":     "HOME",
			},
		},
		"contact": map[string]any{
			"email": "office@example.test",
			"phone": "+12345678",
		},
		"economic_activity": true,
		"primary_sector":    "4690",
		"annual_turnover":   "100000.00",
		"employee_count":    0,
		"import_intent":     true,
		"export_intent":     false,
		"expected_refund":   "0.00",
		"bank_reference":    "BANK00000003",
	}
}

func createBody(t *testing.T, kind, purpose string, profile map[string]any) string {
	t.Helper()
	return mustJSON(t, map[string]any{
		"kind": kind, "purpose": purpose, "profile": profile,
	})
}

func createDraft(t *testing.T, s *testServer, token, kind, purpose string, profile map[string]any) party.Draft {
	t.Helper()
	rec := s.request(t, token, http.MethodPost, "/api/v1/parties/drafts",
		createBody(t, kind, purpose, profile), "")
	assertStatus(t, rec, http.StatusCreated)
	var draft party.Draft
	if err := json.Unmarshal(rec.Body.Bytes(), &draft); err != nil {
		t.Fatalf("decode draft: %v", err)
	}
	return draft
}

func submitPath(reference string) string {
	return "/api/v1/registrations/" + reference + "/submit"
}

func submitDraft(t *testing.T, s *testServer, token, reference string, revision int, key string) *httptest.ResponseRecorder {
	t.Helper()
	return s.request(t, token, http.MethodPost, submitPath(reference),
		mustJSON(t, map[string]any{"revision": revision}), key)
}

func rejectPath(reference string) string {
	return "/api/v1/registrations/" + reference + "/reject"
}

func returnPath(reference string) string {
	return "/api/v1/registrations/" + reference + "/return"
}

func withdrawPath(reference string) string {
	return "/api/v1/registrations/" + reference + "/withdraw"
}

func revisePath(reference string) string {
	return "/api/v1/registrations/" + reference + "/revise"
}

func approvePath(reference string) string {
	return "/api/v1/registrations/" + reference + "/approve"
}

func actionBody(t *testing.T, revision int, reason string) string {
	t.Helper()
	return mustJSON(t, map[string]any{"revision": revision, "reason": reason})
}

func approveBody(t *testing.T, revision int) string {
	t.Helper()
	return mustJSON(t, map[string]any{"revision": revision})
}

func completeSubmittedIndividual(t *testing.T, s *testServer) string {
	t.Helper()
	draft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	if decodeApp(t, rec).State != StateSubmitted {
		t.Fatalf("submitted state = %q", decodeApp(t, rec).State)
	}
	return draft.Reference
}

func installTriggerFailure(t *testing.T, st *store.Store, functionName, action string) {
	t.Helper()
	ctx := t.Context()
	fn := `CREATE FUNCTION ` + functionName + `() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		IF NEW.action = '` + action + `' THEN
			RAISE EXCEPTION 'forced failure';
		END IF;
		RETURN NEW;
	END; $$`
	if _, err := st.Exec(ctx, fn); err != nil {
		t.Fatalf("create failure function: %v", err)
	}
	trig := `CREATE TRIGGER ` + functionName + ` BEFORE INSERT ON history_record
	FOR EACH ROW EXECUTE FUNCTION ` + functionName + `()`
	if _, err := st.Exec(ctx, trig); err != nil {
		t.Fatalf("create failure trigger: %v", err)
	}
}
