package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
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
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
	"github.com/mtjikuzu/civiclevy/internal/migration"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/taxpayer"
)

const (
	testTokenApplicant1 = "applicant-1"
	testTokenApplicant2 = "applicant-2"
	testTokenMakerA     = "maker-a"
	testTokenMakerB     = "maker-b"
	testTokenCheckerA   = "checker-a"
	testTokenAuditorA   = "auditor-a"
	testTokenService    = "service"
)

var testInstant = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

// testDatabase is a uniquely named PostgreSQL database created for one test.
// It is always dropped in cleanup and only resets databases it created itself.
type testDatabase struct {
	t       *testing.T
	baseURL string
	name    string
	url     string
	owned   bool
}

func newTestDatabase(t *testing.T, label string) *testDatabase {
	t.Helper()
	base := os.Getenv("CIVICLEVY_TEST_DATABASE_URL")
	if base == "" {
		t.Fatal("CIVICLEVY_TEST_DATABASE_URL is required; the registry journey suite fails loudly instead of skipping")
	}
	name := storetest.DatabaseName("r14b_" + label)
	url, err := storetest.DatabaseURL(base, name)
	if err != nil {
		t.Fatalf("build test database URL: %v", err)
	}
	db := &testDatabase{t: t, baseURL: base, name: name, url: url}
	if err := db.create(); err != nil {
		t.Fatalf("create test database %s: %v", name, err)
	}
	db.owned = true
	t.Cleanup(func() {
		db.t = t
		if err := db.drop(); err != nil {
			t.Errorf("drop test database %s: %v", name, err)
		}
	})
	return db
}

// dbStatementTimeout bounds each administrative database statement. Creation
// waits for a server-wide storetest creation slot before this bound applies,
// so concurrently running packages queue instead of starving each other.
const dbStatementTimeout = 10 * time.Second

func (d *testDatabase) create() error {
	return storetest.CreateDatabase(d.t.Context(), d.baseURL, d.name, "", dbStatementTimeout)
}

func (d *testDatabase) drop() error {
	if !d.owned {
		return nil
	}
	if !strings.HasPrefix(d.name, "civiclevy_test_") {
		return fmt.Errorf("refusing to drop database %q not created by the test harness", d.name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), dbStatementTimeout)
	defer cancel()
	admin, err := pgx.Connect(ctx, d.baseURL)
	if err != nil {
		return err
	}
	defer func() { _ = admin.Close(ctx) }()
	_, err = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{d.name}.Sanitize()+" WITH (FORCE)")
	return err
}

// reset drops and recreates only a database this harness created for the run.
func (d *testDatabase) reset() error {
	if !d.owned || !strings.HasPrefix(d.name, "civiclevy_test_") {
		return fmt.Errorf("refusing to reset database %q not created by the test harness", d.name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), dbStatementTimeout)
	defer cancel()
	admin, err := pgx.Connect(ctx, d.baseURL)
	if err != nil {
		return err
	}
	defer func() { _ = admin.Close(ctx) }()
	if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{d.name}.Sanitize()+" WITH (FORCE)"); err != nil {
		return fmt.Errorf("drop database: %w", err)
	}
	if err := d.create(); err != nil {
		return fmt.Errorf("recreate database: %w", err)
	}
	return nil
}

func (d *testDatabase) tableCount(t *testing.T) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, d.url)
	if err != nil {
		t.Fatalf("connect to test database %s: %v", d.name, err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var count int
	if err := conn.QueryRow(ctx,
		`SELECT count(*) FROM pg_tables WHERE schemaname = 'public'`,
	).Scan(&count); err != nil {
		t.Fatalf("count tables in %s: %v", d.name, err)
	}
	return count
}

// toggleResolver is the existing auth.Resolver injection seam, wrapped so a
// focused test can induce and clear a recoverable dependency failure.
type toggleResolver struct {
	base auth.Resolver
	mu   sync.RWMutex
	fail error
}

func (r *toggleResolver) Resolve(ctx context.Context, req *http.Request) (auth.Principal, error) {
	r.mu.RLock()
	failure := r.fail
	r.mu.RUnlock()
	if failure != nil {
		return auth.Principal{}, failure
	}
	return r.base.Resolve(ctx, req)
}

func (r *toggleResolver) SetFailure(err error) {
	r.mu.Lock()
	r.fail = err
	r.mu.Unlock()
}

// testSyntheticResolver mirrors the production demo resolver table.
func testSyntheticResolver() auth.Resolver {
	return auth.NewSyntheticResolver(map[string]auth.Principal{
		"applicant-1": {
			ID:    domain.PrincipalID("principal-applicant-1"),
			Roles: []auth.Role{auth.RoleApplicant},
		},
		"applicant-2": {
			ID:    domain.PrincipalID("principal-applicant-2"),
			Roles: []auth.Role{auth.RoleApplicant},
		},
		"maker-a": {
			ID:      domain.PrincipalID("principal-maker-a"),
			Roles:   []auth.Role{auth.RoleMaker},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
		},
		"maker-b": {
			ID:      domain.PrincipalID("principal-maker-b"),
			Roles:   []auth.Role{auth.RoleMaker},
			Office:  auth.Office("B"),
			Offices: []auth.Office{"B"},
		},
		"checker-a": {
			ID:      domain.PrincipalID("principal-checker-a"),
			Roles:   []auth.Role{auth.RoleChecker},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
			Fields:  []string{"/profile"},
		},
		"auditor-a": {
			ID:      domain.PrincipalID("principal-auditor-a"),
			Roles:   []auth.Role{auth.RoleAuditor},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
			Fields:  []string{"/profile"},
		},
		"service": {
			ID:      domain.PrincipalID("principal-service"),
			Roles:   []auth.Role{auth.RoleService},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
		},
		"maker-unassigned": {
			ID:      domain.PrincipalID("principal-maker-unassigned"),
			Roles:   []auth.Role{auth.RoleMaker},
			Office:  auth.Office("C"),
			Offices: []auth.Office{"A"},
		},
	})
}

type taxpayerCommandAllocator struct {
	svc *taxpayer.Service
}

func (a taxpayerCommandAllocator) ReserveTx(ctx context.Context, tx pgx.Tx, cmd registration.TINAllocation) (registration.TINRecord, error) {
	rec, err := a.svc.ReserveTx(ctx, tx, taxpayer.Command{
		Party: cmd.Party, Actor: cmd.Actor, Office: cmd.Office, RequestID: cmd.RequestID,
	})
	if err != nil {
		return registration.TINRecord{}, err
	}
	return registration.TINRecord{
		Reference: rec.Reference, Party: rec.Party, TIN: rec.TIN.String(),
		RegisteredOn: rec.RegisteredOn, Status: rec.Status, CreatedAt: rec.CreatedAt,
	}, nil
}

// app is one running CivicLevy instance: real router, middleware, handlers,
// service layer, migration path and PostgreSQL pool behind a loopback listener.
type app struct {
	t        *testing.T
	dbURL    string
	store    *store.Store
	server   *http.Server
	listener net.Listener
	client   *http.Client
	baseURL  string
	resolver *toggleResolver
	errc     chan error
	stopOnce sync.Once
}

func startApp(t *testing.T, dbURL string) *app {
	t.Helper()
	c := clock.NewFixedClock(testInstant)
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatalf("load country pack: %v", err)
	}
	st, err := store.New(t.Context(), dbURL)
	if err != nil {
		t.Fatalf("configure store: %v", err)
	}
	if err := st.Init(t.Context()); err != nil {
		st.Close()
		t.Fatalf("apply migrations: %v", err)
	}

	writer := audit.NewWriter(c)
	partySvc := party.NewService(st, pack, writer, c)
	partySvc.SetEvidenceScanner(func(context.Context, []byte) (string, error) { return "clean", nil })
	dupSvc := duplicate.NewService(st, pack, writer, c)
	migrationSvc := migration.NewService(st, pack, writer, c)
	tinSvc := taxpayer.NewService(st, pack, writer, c)
	regSvc := registration.NewService(st, pack, dupSvc, taxpayerCommandAllocator{svc: tinSvc}, writer, c)
	regHandler := registration.NewHandler(regSvc)
	timelineHandler := audit.NewTimelineHandler(audit.NewTimelineService(st, writer, c))
	resolver := &toggleResolver{base: testSyntheticResolver()}

	handler := server.New(
		c,
		st,
		slog.New(slog.DiscardHandler),
		resolver,
		server.WithRoute("/api/v1/pack", countrypack.NewHandler(pack)),
		server.RegistrationPage(pack),
		server.WithRoute("/api/v1/parties/", party.NewHandler(partySvc)),
		server.WithRoute("/api/v1/migrations/", migration.NewHandler(migrationSvc)),
		server.WithRoute("/api/v1/audit/", timelineHandler),
		server.WithRoute("/api/v1/registrations/", regHandler),
		server.WithRoute("/api/v1/taxpayers/", regHandler),
		server.WithRoute("/api/v1/profile", regHandler),
		server.WithRoute("/api/v1/", regHandler),
	)
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		st.Close()
		t.Fatalf("listen on loopback: %v", err)
	}
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	a := &app{
		t:        t,
		dbURL:    dbURL,
		store:    st,
		server:   srv,
		listener: listener,
		client:   &http.Client{Timeout: 5 * time.Second},
		baseURL:  "http://" + listener.Addr().String(),
		resolver: resolver,
		errc:     make(chan error, 1),
	}
	go func() {
		err := srv.Serve(listener)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		a.errc <- err
	}()
	t.Cleanup(func() { a.stop(t) })
	a.waitReady(t)
	return a
}

func (a *app) waitReady(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var last string
	for ctx.Err() == nil {
		resp, err := a.do(ctx, http.MethodGet, "/readyz", "", "", "")
		if err == nil {
			if resp.Status == http.StatusOK {
				return
			}
			last = fmt.Sprintf("status %d: %s", resp.Status, string(resp.Body))
		} else {
			last = err.Error()
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("application did not become ready: %s", last)
}

func (a *app) stop(t *testing.T) {
	t.Helper()
	a.stopOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := a.server.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("shutdown application: %v", err)
		}
		select {
		case err := <-a.errc:
			if err != nil {
				t.Errorf("serve application: %v", err)
			}
		case <-ctx.Done():
			t.Errorf("wait for application shutdown: %v", ctx.Err())
		}
		a.store.Close()
	})
}

type httpResult struct {
	Status int
	Header http.Header
	Body   []byte
}

func (a *app) do(ctx context.Context, method, path, token, body, idempotencyKey string) (httpResult, error) {
	var reader io.Reader = http.NoBody
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.baseURL+path, reader)
	if err != nil {
		return httpResult{}, fmt.Errorf("build %s %s request: %w", method, path, err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set(auth.SyntheticPrincipalHeader, token)
	}
	if idempotencyKey != "" {
		req.Header.Set(idempotency.HeaderKey, idempotencyKey)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return httpResult{}, fmt.Errorf("%s %s: %w", method, path, err)
	}
	data, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		return httpResult{}, fmt.Errorf("read %s %s response: %w", method, path, readErr)
	}
	if closeErr != nil {
		return httpResult{}, fmt.Errorf("close %s %s response: %w", method, path, closeErr)
	}
	return httpResult{Status: resp.StatusCode, Header: resp.Header.Clone(), Body: data}, nil
}

func expectStatus(step string, resp httpResult, want int) error {
	if resp.Status != want {
		return fmt.Errorf("%s: status = %d, want %d; body=%s", step, resp.Status, want, string(resp.Body))
	}
	return nil
}

func checkProblem(step string, resp httpResult, wantStatus int) error {
	if err := expectStatus(step, resp, wantStatus); err != nil {
		return err
	}
	contentType := resp.Header.Get("Content-Type")
	if !strings.HasPrefix(contentType, api.ProblemMediaType) {
		return fmt.Errorf("%s: content-type = %q, want %s", step, contentType, api.ProblemMediaType)
	}
	var problem api.Problem
	if err := json.Unmarshal(resp.Body, &problem); err != nil {
		return fmt.Errorf("%s: decode problem body %q: %w", step, string(resp.Body), err)
	}
	if problem.Status != wantStatus {
		return fmt.Errorf("%s: problem status = %d, want %d", step, problem.Status, wantStatus)
	}
	if problem.Type == "" || problem.Title == "" {
		return fmt.Errorf("%s: problem missing type/title: %+v", step, problem)
	}
	if problem.Instance == "" {
		return fmt.Errorf("%s: problem missing instance request id: %+v", step, problem)
	}
	return nil
}

func decodeBody(step string, resp httpResult, out any) error {
	if err := json.Unmarshal(resp.Body, out); err != nil {
		return fmt.Errorf("%s: decode body %q: %w", step, string(resp.Body), err)
	}
	return nil
}

func encodeBody(v any) (string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func validIndividualProfile() map[string]any {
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
		"addresses": []any{map[string]any{
			"use": "physical", "first_line": "1 Main St", "locality": "Town",
			"region": "NORTH", "postal_code": "12345", "country": "HOME",
		}},
		"contact":           map[string]any{"email": "ada@example.test", "phone": "+12345678"},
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

func validOrganisationProfile() map[string]any {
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
		"addresses": []any{map[string]any{
			"use": "physical", "first_line": "1 Main St", "locality": "Town",
			"region": "NORTH", "postal_code": "12345", "country": "HOME",
		}},
		"contact":            map[string]any{"email": "office@example.test", "phone": "+12345678"},
		"economic_activity":  true,
		"primary_sector":     "4690",
		"annual_turnover":    "500000.00",
		"employee_count":     0,
		"import_intent":      true,
		"export_intent":      false,
		"expected_refund":    "0.00",
		"bank_reference":     "BANK00000003",
		"financial_year_end": "02-28",
	}
}

func draftBody(kind, purpose string, profile map[string]any) (string, error) {
	return encodeBody(map[string]any{"kind": kind, "purpose": purpose, "profile": profile})
}

func actionBody(reason string) (string, error) {
	return encodeBody(map[string]any{"revision": 1, "reason": reason})
}

func approveBody(revision int) (string, error) {
	return encodeBody(map[string]any{"revision": revision})
}

func readJSONCount(t *testing.T, st *store.Store, query string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := st.QueryRow(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return count
}

type draftResponse struct {
	Reference          string `json:"reference"`
	Kind               string `json:"kind"`
	Purpose            string `json:"purpose"`
	State              string `json:"state"`
	Revision           int    `json:"revision"`
	Owner              string `json:"owner"`
	Maker              string `json:"maker"`
	Office             string `json:"office"`
	SubjectParty       string `json:"subject_party"`
	PriorPartyRevision int    `json:"prior_party_revision"`
}

type taxpayerSummary struct {
	Reference    string `json:"reference"`
	Party        string `json:"party"`
	TIN          string `json:"tin"`
	RegisteredOn string `json:"registered_on"`
	Status       string `json:"status"`
}

type tradingPass struct {
	Party      string `json:"party"`
	Identifier string `json:"identifier"`
	Reason     string `json:"reason"`
	Starts     string `json:"starts"`
	Ends       string `json:"ends"`
	State      string `json:"state"`
	Revision   int    `json:"revision"`
}

type riskAssessment struct {
	Band   string `json:"band"`
	RuleID string `json:"rule_id"`
}

type typeRegistration struct {
	Reference      string `json:"reference"`
	Taxpayer       string `json:"taxpayer"`
	Type           string `json:"type"`
	State          string `json:"state"`
	EffectiveStart string `json:"effective_start"`
	Revision       int    `json:"revision"`
}

type typeRegistrationBatch struct {
	Taxpayer      string             `json:"taxpayer"`
	TIN           string             `json:"tin"`
	Registrations []typeRegistration `json:"registrations"`
}

type applicationResponse struct {
	Reference         string             `json:"reference"`
	Kind              string             `json:"kind"`
	Purpose           string             `json:"purpose"`
	State             string             `json:"state"`
	Revision          int                `json:"revision"`
	Party             string             `json:"party"`
	TaxpayerRef       string             `json:"taxpayer_reference"`
	Taxpayer          *taxpayerSummary   `json:"taxpayer"`
	Pass              *tradingPass       `json:"pass"`
	RiskPreview       *riskAssessment    `json:"risk_preview"`
	TypeRegistrations []typeRegistration `json:"type_registrations"`
}

type profileView struct {
	Party       string          `json:"party"`
	Application string          `json:"application"`
	Kind        string          `json:"kind"`
	DisplayName string          `json:"display_name"`
	Revision    int             `json:"revision"`
	Taxpayer    taxpayerSummary `json:"taxpayer"`
}

type segmentationRecord struct {
	Party           string `json:"party"`
	ProfileRevision int    `json:"profile_revision"`
	Application     string `json:"application"`
	Outcome         string `json:"outcome"`
	Size            string `json:"size"`
	ServiceGroup    string `json:"service_group"`
}

type segmentationView struct {
	Party           string               `json:"party"`
	ProfileRevision int                  `json:"profile_revision"`
	Current         segmentationRecord   `json:"current"`
	History         []segmentationRecord `json:"history"`
}

type statusRequestResponse struct {
	Reference     string `json:"reference"`
	DecisionState string `json:"decision_state"`
	PreviousState string `json:"previous_state"`
	ProposedState string `json:"proposed_state"`
}

type statusView struct {
	Taxpayer string `json:"taxpayer"`
	TIN      string `json:"tin"`
	Status   string `json:"status"`
	Revision int    `json:"revision"`
}

type timelineEntry struct {
	Action  string `json:"action"`
	Target  string `json:"target"`
	Version int    `json:"version"`
}

type timelinePage struct {
	Entries []timelineEntry `json:"entries"`
	HasMore bool            `json:"has_more"`
}

type progressEntry struct {
	Action  string `json:"action"`
	Version int    `json:"version"`
}

type progressView struct {
	Target     string          `json:"target"`
	TargetType string          `json:"target_type"`
	Progress   []progressEntry `json:"progress"`
}

// snapshotBody returns a compact comparable representation of a response.
func snapshotBody(resp httpResult) string {
	return string(bytes.TrimSpace(resp.Body))
}
