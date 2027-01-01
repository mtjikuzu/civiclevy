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
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	simaccounting "github.com/mtjikuzu/civiclevy/internal/simulated/accounting"
	simaudit "github.com/mtjikuzu/civiclevy/internal/simulated/audit"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

const (
	accountingFixtureDir        = "CIVICLEVY_ACCOUNTING_DIR"
	testTokenApplicant1         = "applicant-1"
	testTokenApplicant2         = "applicant-2"
	testTokenApplicant3         = "applicant-3"
	testTokenApplicant4         = "applicant-4"
	testTokenMakerA             = "maker-a"
	testTokenMakerA2            = "maker-a2"
	testTokenMakerB             = "maker-b"
	testTokenCheckerA           = "checker-a"
	testTokenCheckerA2          = "checker-a2"
	testTokenCheckerB           = "checker-b"
	testTokenSupervisorB        = "supervisor-b"
	testTokenCheckerSupervisorA = "checker-supervisor-a"
	testTokenLegalOfficer       = "legal-officer"
	testTokenAuditorA           = "auditor-a"
	testTokenService            = "service"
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
	if label == "reset" {
		// The reset regression drops and recreates this database, so it owns
		// a private clone rather than a reusable slot.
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
	dbURL := storetest.MigratedURL(t)
	name, err := databaseNameFromURL(dbURL)
	if err != nil {
		t.Fatalf("read pooled database name: %v", err)
	}
	return &testDatabase{t: t, baseURL: base, name: name, url: dbURL}
}

func databaseNameFromURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	return strings.TrimPrefix(u.Path, "/"), nil
}

// dbStatementTimeout bounds each administrative database statement. Creation
// and drop wait for a server-wide storetest administrative slot before this
// bound applies, so concurrently running packages queue instead of starving
// each other.
const dbStatementTimeout = 10 * time.Second

// create clones the shared migrated template so a new test database starts
// with every migration already applied. The template build and its roles are
// guarded by storetest's advisory lock, and cloning carries the per-database
// schema and grants.
func (d *testDatabase) create() error {
	return storetest.CreateMigratedDatabase(d.t.Context(), d.baseURL, d.name, dbStatementTimeout)
}

// createBlank creates an empty database without applying migrations.
func (d *testDatabase) createBlank() error {
	return storetest.CreateDatabase(d.t.Context(), d.baseURL, d.name, "", dbStatementTimeout)
}

func (d *testDatabase) drop() error {
	if !d.owned {
		return nil
	}
	if !strings.HasPrefix(d.name, "civiclevy_test_") {
		return fmt.Errorf("refusing to drop database %q not created by the test harness", d.name)
	}
	return storetest.DropDatabase(context.Background(), d.baseURL, d.name, true, dbStatementTimeout)
}

// reset leaves a genuinely blank database for the reset regression checks.
func (d *testDatabase) reset() error {
	return d.recreate(d.createBlank)
}

// cloneAfterReset restores the schema from the same sealed template as a
// first start. Ordinary restarts keep their existing database and data.
func (d *testDatabase) cloneAfterReset() string {
	d.t.Helper()
	if err := d.recreate(d.create); err != nil {
		d.t.Fatalf("restore test database from template: %v", err)
	}
	return d.url
}

func (d *testDatabase) recreate(create func() error) error {
	if !d.owned || !strings.HasPrefix(d.name, "civiclevy_test_") {
		return fmt.Errorf("refusing to reset database %q not created by the test harness", d.name)
	}
	if err := storetest.DropDatabase(context.Background(), d.baseURL, d.name, true, dbStatementTimeout); err != nil {
		return fmt.Errorf("drop database: %w", err)
	}
	if err := create(); err != nil {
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
		`SELECT count(*) FROM pg_tables
		 WHERE schemaname !~ '^pg_' AND schemaname <> 'information_schema'`,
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

// mutableClock is the clock every production service in one app shares, so a
// journey can move the day forward without restarting the service.
// toggleFilingFacts wraps the production Filing facts port so a journey can
// hold it unavailable for one attempt and restore it for the next.
type toggleFilingFacts struct {
	mu   sync.RWMutex
	base paymentsmodule.FilingFacts
	fail bool
}

func (f *toggleFilingFacts) SetFailure(fail bool) {
	f.mu.Lock()
	f.fail = fail
	f.mu.Unlock()
}

func (f *toggleFilingFacts) failure() (paymentsmodule.FilingFacts, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	if f.fail {
		return nil, errors.New("filing facts unavailable")
	}
	if f.base == nil {
		return nil, errors.New("filing facts unavailable")
	}
	return f.base, nil
}

func (f *toggleFilingFacts) OutstandingReturns(ctx context.Context,
	query paymentsmodule.FilingQuery,
) ([]paymentsmodule.OutstandingReturn, error) {
	base, err := f.failure()
	if err != nil {
		return nil, err
	}
	return base.OutstandingReturns(ctx, query)
}

func (f *toggleFilingFacts) ReturnFacts(ctx context.Context,
	query paymentsmodule.FilingReturnQuery,
) (paymentsmodule.FilingReturnFacts, error) {
	f.mu.RLock()
	base, fail := f.base, f.fail
	f.mu.RUnlock()
	if base == nil {
		return paymentsmodule.FilingReturnFacts{}, errors.New("filing facts unavailable")
	}
	if fail && len(query.Returns) > 0 {
		return paymentsmodule.FilingReturnFacts{}, errors.New("filing facts unavailable")
	}
	return base.ReturnFacts(ctx, query)
}

type mutableClock struct {
	mu sync.RWMutex
	at time.Time
}

func newMutableClock(at time.Time) *mutableClock {
	return &mutableClock{at: at}
}

func (c *mutableClock) Now() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.at
}

func (c *mutableClock) Set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = at
}

// deliveryMode selects how an app runs production event delivery.
type deliveryMode int

const (
	// deliveryOff leaves the dispatcher stopped.
	deliveryOff deliveryMode = iota
	// deliveryBackground runs the production dispatcher loop in the background.
	deliveryBackground
	// deliveryStepped leaves the dispatcher stopped and lets a test run one
	// production delivery pass at a time.
	deliveryStepped
)

// app is one running CivicLevy instance: real router, middleware, handlers,
// service layer and PostgreSQL pool behind a loopback listener.
type app struct {
	t                *testing.T
	dbURL            string
	store            *store.Store
	services         *wiring.Services
	delivery         deliveryMode
	filingStore      *store.Store
	accountingStore  *store.Store
	enforcementStore *store.Store
	pack             *countrypack.Pack
	packAdjust       func(*countrypack.Pack)
	filingFacts      *toggleFilingFacts
	ledgerFacts      *toggleLedgerFacts
	environment      map[string]string
	server           *http.Server
	listener         net.Listener
	client           *http.Client
	baseURL          string
	resolver         *toggleResolver
	clock            *mutableClock
	errc             chan error
	stopOnce         sync.Once
	cancelRuntime    context.CancelFunc
	runtimeDone      chan struct{}
}

func startApp(t *testing.T, dbURL string) *app {
	t.Helper()
	return startAppWithOptions(t, dbURL, nil, false)
}

// startAppWithPack starts the production wiring with a test-only adjustment to
// the loaded country pack. Existing journeys pass nil and run on the shipped
// pack unchanged.
func startAppWithPack(t *testing.T, dbURL string, adjust func(*countrypack.Pack)) *app {
	t.Helper()
	return startAppWithOptions(t, dbURL, adjust, false)
}

// startAppWithEventDelivery starts the same application with the production
// event dispatcher loop running in the background as the binary does. The
// dispatcher signs and stores credentials and closure documents from the
// outbox events that routes commit.
func startAppWithEventDelivery(t *testing.T, dbURL string) *app {
	t.Helper()
	return startAppWithOptions(t, dbURL, nil, true)
}

func startAppWithOptions(t *testing.T, dbURL string, adjust func(*countrypack.Pack), events bool) *app {
	t.Helper()
	mode := deliveryOff
	if events {
		mode = deliveryBackground
	}
	return startAppWithDelivery(t, dbURL, adjust, mode, nil)
}

// startAppWithSteppedDelivery starts the same production build with event
// delivery wired but no background dispatcher loop. A test runs one production
// delivery pass at a time through dispatchPass.
func startAppWithSteppedDelivery(t *testing.T, dbURL string) *app {
	t.Helper()
	return startAppWithDelivery(t, dbURL, nil, deliveryStepped, nil)
}

// startAppWithEnvironment is the same production build with extra environment
// values, such as a fixture directory the binary itself reads.
func startAppWithEnvironment(t *testing.T, dbURL string, adjust func(*countrypack.Pack), events bool, environment map[string]string) *app {
	t.Helper()
	mode := deliveryOff
	if events {
		mode = deliveryBackground
	}
	return startAppWithDelivery(t, dbURL, adjust, mode, environment)
}

func startAppWithDelivery(t *testing.T, dbURL string, adjust func(*countrypack.Pack), mode deliveryMode, environment map[string]string) *app {
	t.Helper()
	return startAppWithClock(t, dbURL, adjust, mode, environment, newMutableClock(testInstant))
}

// startAppWithClock is startAppWithDelivery with an existing mutable clock, so
// a restart can continue at the instant the stopped app had reached.
func startAppWithClock(t *testing.T, dbURL string, adjust func(*countrypack.Pack), mode deliveryMode, environment map[string]string, c *mutableClock) *app {
	t.Helper()
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatalf("load country pack: %v", err)
	}
	if adjust != nil {
		adjust(pack)
	}
	var auditStore *store.Store
	if environment[simaudit.ModeEnv] == simaudit.ModeSimulated {
		auditStore, err = simaudit.OpenStore(t.Context(), dbURL)
		if err != nil {
			t.Fatalf("configure Audit store: %v", err)
		}
		t.Cleanup(auditStore.Close)
	}
	// Clearance reads Payments even when the simulated sender is disabled.
	paymentsStore, err := wiring.OpenPaymentsStore(t.Context(), dbURL)
	if err != nil {
		t.Fatalf("configure Payments store: %v", err)
	}
	t.Cleanup(paymentsStore.Close)
	if err := paymentsStore.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatalf("apply Payments runtime grants: %v", err)
	}
	st, err := store.New(t.Context(), dbURL)
	if err != nil {
		t.Fatalf("configure store: %v", err)
	}
	filingStore, err := wiring.OpenFilingStore(t.Context(), dbURL)
	if err != nil {
		st.Close()
		t.Fatalf("configure Filing store: %v", err)
	}
	accountingStore, err := wiring.OpenAccountingStore(t.Context(), dbURL)
	if err != nil {
		st.Close()
		filingStore.Close()
		t.Fatalf("configure Accounting store: %v", err)
	}
	if err := accountingStore.ApplyRuntimeGrants(t.Context()); err != nil {
		st.Close()
		filingStore.Close()
		accountingStore.Close()
		t.Fatalf("apply Accounting runtime grants: %v", err)
	}
	enforcementStore, err := wiring.OpenEnforcementStore(t.Context(), dbURL)
	if err != nil {
		st.Close()
		filingStore.Close()
		accountingStore.Close()
		t.Fatalf("configure Enforcement store: %v", err)
	}

	// Only Filing journeys explicitly requesting the test double can script
	// Accounting responses. All other journeys use the production receiver.
	getenv := func(key string) string {
		if value, ok := environment[key]; ok {
			return value
		}
		if key == wiring.SyntheticPrincipalsEnv {
			return "enabled"
		}
		if mode == deliveryBackground && key == "CIVICLEVY_DELIVERY_POLL_INTERVAL" {
			return "50ms"
		}
		return ""
	}
	logger := slog.New(slog.DiscardHandler)
	filingFacts := &toggleFilingFacts{base: wiring.NewFilingFacts(filingStore)}
	ledgerFacts := &toggleLedgerFacts{LedgerFacts: wiring.NewLedgerFacts(accountingStore, pack)}
	opts := []wiring.BuildOption{
		wiring.WithFilingStore(filingStore), wiring.WithAccountingStore(accountingStore),
		wiring.WithEnforcementStore(enforcementStore), wiring.WithPaymentsStore(paymentsStore), wiring.WithAuditStore(auditStore),
		wiring.WithFilingFactsForTest(filingFacts), wiring.WithRefundLedgerFactsForTest(ledgerFacts),
	}
	if dir, ok := environment[accountingFixtureDir]; ok {
		if err := storetest.EnableAccountingSimulation(t.Context(), accountingStore); err != nil {
			t.Fatal(err)
		}
		double := simaccounting.NewReceiver(accountingStore, c, simaccounting.WithFixtureDirectory(dir))
		opts = append(opts, wiring.WithHandoffDoubleForTest(double))
	}
	services, err := wiring.Build(st, pack, c, getenv, logger, opts...)
	if err != nil {
		st.Close()
		filingStore.Close()
		accountingStore.Close()
		enforcementStore.Close()
		t.Fatalf("build production services: %v", err)
	}
	services.Party.SetEvidenceScanner(func(context.Context, []byte) (string, error) { return "clean", nil })
	resolver := &toggleResolver{base: auth.NewSyntheticResolver(journeyPrincipals())}
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		st.Close()
		filingStore.Close()
		accountingStore.Close()
		enforcementStore.Close()
		t.Fatalf("listen on loopback: %v", err)
	}
	stores := &wiring.Stores{
		Registry: st, Filing: filingStore, Accounting: accountingStore,
		Enforcement: enforcementStore, Payments: paymentsStore, Audit: auditStore,
	}
	stores.SetAccountingMode(services.AccountingMode)
	srv := wiring.NewHTTPServer(c, stores, logger, resolver, wiring.Routes(pack, services))
	a := &app{
		t:                t,
		dbURL:            dbURL,
		store:            st,
		services:         services,
		delivery:         mode,
		filingStore:      filingStore,
		accountingStore:  accountingStore,
		enforcementStore: enforcementStore,
		pack:             pack,
		packAdjust:       adjust,
		filingFacts:      filingFacts,
		ledgerFacts:      ledgerFacts,
		environment:      environment,
		server:           srv,
		listener:         listener,
		client:           &http.Client{Timeout: 5 * time.Second},
		baseURL:          "http://" + listener.Addr().String(),
		resolver:         resolver,
		clock:            c,
		errc:             make(chan error, 1),
	}
	if mode == deliveryBackground {
		runtimeCtx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		a.cancelRuntime = cancel
		a.runtimeDone = done
		hooks := services.AfterPollHooks()
		go func() {
			defer close(done)
			services.Dispatcher.Run(runtimeCtx, hooks...)
		}()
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

// journeyPrincipals is the production synthetic principal table plus the
// test-only principals these journeys need: a second office A maker for an
// independent reactivation after suspension, and the dual-role
// checker-supervisor that high-risk approval requires. The production table
// has separate checker and supervisor principals; the package suite likewise
// uses a dedicated dual-role principal for this decision.
func journeyPrincipals() map[string]auth.Principal {
	principals := wiring.DemoPrincipals()
	for _, token := range []string{testTokenApplicant3, testTokenApplicant4} {
		principals[token] = auth.Principal{
			ID:    domain.PrincipalID("principal-" + token),
			Roles: []auth.Role{auth.RoleApplicant},
		}
	}
	for token, principal := range paymentsCastPrincipals() {
		principals[token] = principal
	}
	principals["maker-a2"] = auth.Principal{
		ID:      "principal-maker-a2",
		Roles:   []auth.Role{auth.RoleMaker},
		Office:  "A",
		Offices: []auth.Office{"A"},
	}
	principals[testTokenCheckerSupervisorA] = auth.Principal{
		ID:      "principal-checker-supervisor-a",
		Roles:   []auth.Role{auth.RoleChecker, auth.RoleSupervisor},
		Office:  auth.Office("A"),
		Offices: []auth.Office{"A"},
	}
	return principals
}

// syncFiling delivers pending registry events through one production pass
// when the app runs stepped delivery, so real Filing projects a registration
// view before a registry check asks it to prepare returns. Apps that run
// without a dispatcher have no pending deliveries to apply.
func (a *app) syncFiling(t *testing.T) {
	t.Helper()
	if a.delivery == deliveryStepped {
		a.dispatchPass(t)
	}
}

func (a *app) dispatchPass(t *testing.T) {
	t.Helper()
	result := a.runDispatchPass(t)
	if result.Failed != 0 || result.DeadLettered != 0 {
		t.Fatalf("delivery result = %+v", result)
	}
}

func (a *app) dispatchWhileAccountingUnavailable(t *testing.T) {
	t.Helper()
	result := a.runDispatchPass(t)
	if result.Failed == 1 && result.DeadLettered == 0 {
		for _, d := range result.Deliveries {
			if d.Outcome == delivery.OutcomeFailed && d.Destination == "accounting" && d.Error == simaccounting.ErrUnavailable.Error() {
				return
			}
		}
	}
	t.Fatalf("expected only the unavailable Accounting handoff to fail, got %+v", result)
}

// runDispatchPass runs exactly one production delivery pass, including the
// after-poll hooks. Each caller must check the expected delivery outcomes.
func (a *app) runDispatchPass(t *testing.T) delivery.Result {
	t.Helper()
	if a.delivery != deliveryStepped {
		t.Fatal("dispatchPass requires stepped delivery mode")
	}
	result, err := a.services.DispatchPass(t.Context())
	if err != nil {
		t.Fatalf("delivery pass: %v", err)
	}
	return result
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
		if a.cancelRuntime != nil {
			a.cancelRuntime()
			<-a.runtimeDone
		}
		a.store.Close()
		if a.filingStore != nil {
			a.filingStore.Close()
		}
		if a.accountingStore != nil {
			a.accountingStore.Close()
		}
		if a.enforcementStore != nil {
			a.enforcementStore.Close()
		}
	})
}

type httpResult struct {
	Status int
	Header http.Header
	Body   []byte
}

func (a *app) do(ctx context.Context, method, path, token, body, idempotencyKey string) (httpResult, error) {
	return a.doWithHeaders(ctx, method, path, token, body, idempotencyKey, nil)
}

// doWithHeaders is do with extra request headers, such as a session reference.
func (a *app) doWithHeaders(ctx context.Context, method, path, token, body, idempotencyKey string,
	headers map[string]string,
) (httpResult, error) {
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
	for name, value := range headers {
		req.Header.Set(name, value)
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

func readJSONString(t *testing.T, st *store.Store, query string, args ...any) string {
	t.Helper()
	var value string
	if err := st.QueryRow(t.Context(), query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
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
	Holds             []string           `json:"holds"`
	Owner             string             `json:"owner"`
	Maker             string             `json:"maker"`
	Office            string             `json:"office"`
	Claimant          string             `json:"claimant"`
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
