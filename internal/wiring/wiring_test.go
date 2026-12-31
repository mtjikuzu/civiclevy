package wiring

import (
	"crypto/ed25519"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func wiringPack(t *testing.T) (clock.Clock, *countrypack.Pack) {
	t.Helper()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	return c, pack
}

// fullEnvironment sets every optional setting Build reads, with valid values.
func fullEnvironment(t *testing.T) map[string]string {
	t.Helper()
	keys, err := json.Marshal(map[string][]byte{"principal-field-a": make([]byte, ed25519.PublicKeySize)})
	if err != nil {
		t.Fatalf("encode field keys: %v", err)
	}
	return map[string]string{
		SyntheticPrincipalsEnv:         "enabled",
		"CIVICLEVY_FIELD_KEYS":         string(keys),
		"CIVICLEVY_PROTECTED_KEY":      "wiring-test-protected-key",
		"CIVICLEVY_SMS_DIR":            t.TempDir(),
		"CIVICLEVY_EID_DIR":            t.TempDir(),
		"CIVICLEVY_COMPANY_DIR":        t.TempDir(),
		"CIVICLEVY_GLEIF_DIR":          t.TempDir(),
		"CIVICLEVY_CIVIL_DEATH_DIR":    t.TempDir(),
		"CIVICLEVY_PRACTICE_DIR":       t.TempDir(),
		PaymentProviderCallbackKeysEnv: `{"example_bank":"wiring-callback-key","example_open_banking":"wiring-callback-key"}`,
		PayoutChannelDirEnv:            t.TempDir(),
	}
}

func serve(t *testing.T, h http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set(auth.SyntheticPrincipalHeader, token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestBuildServesTheProductionHandlerSet builds the services from a full
// environment and serves Routes through NewHTTPServer, as cmd/civiclevy does,
// then drives requests through the router, auth and slice handlers.
func TestBuildServesTheProductionHandlerSet(t *testing.T) {
	t.Parallel()
	_, st, filingStore, accountingStore := openAccountingModuleStores(t)
	c, pack := wiringPack(t)
	env := fullEnvironment(t)
	services, err := Build(st, pack, c, func(key string) string { return env[key] }, slog.New(slog.DiscardHandler),
		WithFilingStore(filingStore), WithAccountingStore(accountingStore))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if services.Registration == nil || services.Party == nil || services.Dispatcher == nil || len(services.Routes) == 0 {
		t.Fatalf("Build services = %+v, want every service and routes", services)
	}
	resolver := auth.NewSyntheticResolver(DemoPrincipals())
	full := NewHTTPServer(c, st, slog.New(slog.DiscardHandler), resolver, Routes(pack, services)).Handler
	packOnly := NewHTTPServer(c, st, slog.New(slog.DiscardHandler), resolver, Routes(pack, nil)).Handler
	const draft = `{"kind":"individual","purpose":"full","profile":{}}`
	cases := []struct {
		name               string
		handler            http.Handler
		method, path, body string
		token              string
		want               int
	}{
		{"job requires accounting role", full, http.MethodGet, "/api/v1/accounting-jobs/1", "", "applicant-1", http.StatusForbidden},
		{"list accounting runs", full, http.MethodGet, "/api/v1/accounting-jobs", "", "accounting-a", http.StatusOK},
		{"pack route needs a principal", full, http.MethodGet, "/api/v1/pack", "", "", http.StatusUnauthorized},
		{"pack route serves the pack", full, http.MethodGet, "/api/v1/pack", "", "applicant-1", http.StatusOK},
		{"party route creates a draft", full, http.MethodPost, "/api/v1/parties/drafts", draft, "applicant-1", http.StatusCreated},
		{"pack-only handler set has no party route", packOnly, http.MethodPost, "/api/v1/parties/drafts", draft, "applicant-1", http.StatusNotFound},
		{"pack-only handler set still serves the pack", packOnly, http.MethodGet, "/api/v1/pack", "", "applicant-1", http.StatusOK},
	}
	for _, tc := range cases {
		rec := serve(t, tc.handler, tc.method, tc.path, tc.token, tc.body)
		if rec.Code != tc.want {
			t.Fatalf("%s: %s %s = %d, want %d; body=%s", tc.name, tc.method, tc.path, rec.Code, tc.want, rec.Body)
		}
	}
	var drafts int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM party_application WHERE owner = 'principal-applicant-1'`).Scan(&drafts); err != nil {
		t.Fatalf("count drafts: %v", err)
	}
	if drafts != 1 {
		t.Fatalf("stored drafts = %d, want 1 (only the full handler set has the party route)", drafts)
	}
}

func TestBuildRefusesInvalidConfiguration(t *testing.T) {
	t.Parallel()
	_, st, filingStore := openModuleStores(t)
	c, pack := wiringPack(t)
	cases := []struct {
		name, key, value, wantErr string
	}{
		{"malformed field keys", "CIVICLEVY_FIELD_KEYS", "not json", "invalid field key configuration"},
		{"short officer key", "CIVICLEVY_FIELD_KEYS", `{"principal-field-a":"AAAA"}`, "invalid officer public key"},
		{"invalid delivery attempts", "CIVICLEVY_DELIVERY_MAX_ATTEMPTS", "0", "configure event delivery"},
		{"invalid bank statement upload limit", BankStatementUploadLimitEnv, "0", "configure accounting bank statements"},
		{"malformed provider secrets", PaymentProviderCallbackKeysEnv, "not json", "configure Payments provider callbacks"},
		{"invalid payout signing seed", PayoutSigningSeedEnv, "not-hex", "configure Payments payout signer"},
	}
	for _, tc := range cases {
		services, err := Build(st, pack, c, func(key string) string {
			if key == tc.key {
				return tc.value
			}
			return ""
		}, slog.New(slog.DiscardHandler), WithFilingStore(filingStore))
		if err == nil || services != nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Fatalf("%s: Build = %v, %v; want error containing %q", tc.name, services, err, tc.wantErr)
		}
	}
}

func TestSyntheticPrincipalsEnabledOnlyForEnabled(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]bool{"": false, "disabled": false, "true": false, "enabled": true} {
		if got := SyntheticPrincipalsEnabled(func(string) string { return value }); got != want {
			t.Fatalf("SyntheticPrincipalsEnabled(%q) = %v, want %v", value, got, want)
		}
	}
	if SyntheticPrincipalsEnabled(nil) {
		t.Fatal("SyntheticPrincipalsEnabled(nil getenv) = true, want false")
	}
}

func TestDemoPrincipalsResolveTrustedRolesAndOffices(t *testing.T) {
	t.Parallel()
	principals := DemoPrincipals()
	cases := []struct {
		token  string
		id     string
		role   auth.Role
		office auth.Office
	}{
		{"applicant-1", "principal-applicant-1", auth.RoleApplicant, ""},
		{"maker-a", "principal-maker-a", auth.RoleMaker, "A"},
		{"maker-b", "principal-maker-b", auth.RoleMaker, "B"},
		{"checker-a", "principal-checker-a", auth.RoleChecker, "A"},
		{"checker-b", "principal-checker-b", auth.RoleChecker, "B"},
		{"supervisor-a", "principal-supervisor-a", auth.RoleSupervisor, "A"},
		{"supervisor-b", "principal-supervisor-b", auth.RoleSupervisor, "B"},
		{"legal-officer", "principal-legal-officer", auth.RoleLegalOfficer, "A"},
		{"senior-a1", "principal-senior-a1", auth.RoleSeniorApprover, "A"},
		{"service", "principal-service", auth.RoleService, "A"},
	}
	for _, tc := range cases {
		p, ok := principals[tc.token]
		if !ok || string(p.ID) != tc.id || !p.HasRole(tc.role) || p.Office != tc.office {
			t.Fatalf("principal %q = %+v, want %s with role %s in office %q", tc.token, p, tc.id, tc.role, tc.office)
		}
	}
	if p := principals["maker-a"]; p.HasRole(auth.RoleChecker) {
		t.Fatal("maker-a also holds the checker role; maker and checker must stay separate")
	}
	if !principals["checker-b"].FieldScoped("/profile/contact") {
		t.Fatal("checker-b lacks the profile reviewer field scope")
	}
}

func TestProtectedRegistrationOptionsFollowTheKey(t *testing.T) {
	t.Parallel()
	if opts := protectedRegistrationOptions(func(string) string { return "" }); opts != nil {
		t.Fatalf("options without a key = %d, want none", len(opts))
	}
	if opts := protectedRegistrationOptions(func(string) string { return "material" }); len(opts) != 1 {
		t.Fatalf("options with a key = %d, want 1", len(opts))
	}
	if got := envOr(nil, "KEY", "fallback"); got != "fallback" {
		t.Fatalf("envOr(nil) = %q, want fallback", got)
	}
}

func TestNewHTTPServerSetsTimeouts(t *testing.T) {
	t.Parallel()
	srv := NewHTTPServer(clock.RealClock{}, nil, slog.Default(), nil, nil)
	if srv.ReadHeaderTimeout != 5*time.Second || srv.ReadTimeout != 15*time.Second ||
		srv.WriteTimeout != 15*time.Second || srv.IdleTimeout != 60*time.Second || srv.Handler == nil {
		t.Fatalf("NewHTTPServer timeouts = %v %v %v %v, want 5s 15s 15s 60s",
			srv.ReadHeaderTimeout, srv.ReadTimeout, srv.WriteTimeout, srv.IdleTimeout)
	}
}
