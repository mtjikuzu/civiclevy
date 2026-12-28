package migration

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	tokenMakerA             = "maker-a"
	tokenCheckerA           = "checker-a"
	tokenService            = "service"
	tokenOwner              = "owner"
	tokenAuditor            = "auditor-a"
	tokenMakerUnknownOffice = "maker-z"
)

var fixedInstant = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

type testEnv struct {
	store   *store.Store
	svc     *Service
	handler http.Handler
	pack    *countrypack.Pack
	clock   clock.FixedClock
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	c := clock.NewFixedClock(fixedInstant)
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	st := storetest.NewRegistryAdmin(t)
	writer := audit.NewWriter(c)
	svc := NewService(st, pack, writer, c)
	handler := server.New(
		c,
		server.ReadinessFunc(func(context.Context) error { return nil }),
		slog.New(slog.DiscardHandler),
		testResolver(),
		server.WithRoute("/api/v1/migrations/", NewHandler(svc)),
		server.WithRoute("/api/v1/parties/", party.NewHandler(svc.party)),
	)
	return &testEnv{store: st, svc: svc, handler: handler, pack: pack, clock: c}
}

func testResolver() auth.Resolver {
	return auth.NewSyntheticResolver(map[string]auth.Principal{
		tokenMakerA: {
			ID:      domain.PrincipalID("principal-maker-a"),
			Roles:   []auth.Role{auth.RoleMaker},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
		},
		tokenCheckerA: {
			ID:      domain.PrincipalID("principal-checker-a"),
			Roles:   []auth.Role{auth.RoleChecker},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
		},
		tokenService: {
			ID:      domain.PrincipalID("principal-service"),
			Roles:   []auth.Role{auth.RoleService},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
		},
		tokenOwner: {
			ID:    domain.PrincipalID("principal-owner"),
			Roles: []auth.Role{auth.RoleApplicant},
		},
		tokenAuditor: {
			ID:      domain.PrincipalID("principal-auditor-a"),
			Roles:   []auth.Role{auth.RoleAuditor},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
		},
		tokenMakerUnknownOffice: {
			ID:      domain.PrincipalID("principal-maker-z"),
			Roles:   []auth.Role{auth.RoleMaker},
			Office:  auth.Office("Z"),
			Offices: []auth.Office{"Z"},
		},
	})
}

func (e *testEnv) preview(t *testing.T, token, contentType, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, pathPreview, strings.NewReader(body))
	if token != "" {
		req.Header.Set(auth.SyntheticPrincipalHeader, token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

func decodePreview(t *testing.T, rec *httptest.ResponseRecorder) PreviewResult {
	t.Helper()
	var result PreviewResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode preview body %q: %v", rec.Body.String(), err)
	}
	return result
}

func assertStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, want, rec.Body.String())
	}
}

func testTIN(t *testing.T, pack *countrypack.Pack, serial int64) string {
	t.Helper()
	for s := serial; s < serial+100; s++ {
		issued, skipped, err := pack.TINRule().Issue(s)
		if err != nil {
			t.Fatalf("issue TIN serial %d: %v", s, err)
		}
		if !skipped {
			return issued
		}
	}
	t.Fatalf("no valid TIN issued near serial %d", serial)
	return ""
}

func strPtr(value string) *string { return &value }

func validInput(tin, number, name string) RowInput {
	return RowInput{
		TIN:            strPtr(tin),
		Kind:           strPtr("individual"),
		Issuer:         strPtr("HOME"),
		DocumentKind:   strPtr("card"),
		DocumentNumber: strPtr(number),
		OfficialName:   strPtr(name),
	}
}

func jsonBatch(t *testing.T, rows []RowInput) string {
	t.Helper()
	data, err := json.Marshal(PreviewRequest{Rows: rows})
	if err != nil {
		t.Fatalf("marshal batch: %v", err)
	}
	return string(data)
}

func csvLine(values ...string) string {
	return strings.Join(values, ",") + "\n"
}

func csvBatch(lines ...string) string {
	var b strings.Builder
	b.WriteString(csvLine("row", "tin", "kind", "issuer", "document_kind", "document_number", "official_name"))
	for _, line := range lines {
		b.WriteString(line)
	}
	return b.String()
}

func businessCounts(t *testing.T, st *store.Store) map[string]int64 {
	t.Helper()
	tables := []string{"party_application", "party", "taxpayer", "identity_record", "type_registration", "trading_pass"}
	out := make(map[string]int64, len(tables))
	for _, table := range tables {
		var count int64
		if err := st.QueryRow(t.Context(), "SELECT count(*) FROM "+table).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		out[table] = count
	}
	return out
}

func seedRegisteredIdentity(t *testing.T, st *store.Store, pack *countrypack.Pack, number string) {
	t.Helper()
	_, err := st.Exec(t.Context(),
		`INSERT INTO identity_record
		 (reference, kind, issuer, document_kind, number, official_name, alias, birth_date,
		  locality, application, revision, lineage, party, office, state, pack_version,
		  created_at, updated_at)
		 VALUES ('identity-secret-ref', 'individual', 'HOME', 'card', $1,
		         'Hidden Holder Name', '', '', '', 'secret-application', 1, 'secret-lineage',
		         'secret-party', 'A', 'active', $2, $3, $3)`,
		number, pack.Edition, fixedInstant,
	)
	if err != nil {
		t.Fatalf("seed identity record: %v", err)
	}
}

func seedRegisteredTIN(t *testing.T, st *store.Store, tin string) {
	t.Helper()
	_, err := st.Exec(t.Context(),
		`INSERT INTO taxpayer (reference, party, tin, registered_on, status, created_at)
		 VALUES ('taxpayer-secret-ref', 'secret-party', $1, '2026-12-15', 'active', $2)`,
		tin, fixedInstant,
	)
	if err != nil {
		t.Fatalf("seed taxpayer: %v", err)
	}
}
