// Command civiclevy runs the CivicLevy HTTP service.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	apidocs "github.com/mtjikuzu/civiclevy/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clearance"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/external"
	"github.com/mtjikuzu/civiclevy/internal/migration"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/protected"
	"github.com/mtjikuzu/civiclevy/internal/quality"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/statistics"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/taxpayer"
)

// Keep the embedded OpenAPI description and readable guide linked into the
// service binary without adding a business endpoint.
var _, _ = apidocs.OpenAPI, apidocs.Guide

func main() {
	os.Exit(start(context.Background(), os.Getenv, os.Stdout, os.Args[1:]...))
}

// start wires the service and returns the process exit code. It derives the
// signal-handling context from parent; main passes context.Background, while
// tests pass a cancellable context to exercise both outcomes.
func start(parent context.Context, getenv func(string) string, stdout io.Writer, args ...string) int {
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()

	if len(args) > 0 {
		if len(args) != 1 || (args[0] != "register-statistics" && args[0] != "register-quality") {
			_, _ = io.WriteString(os.Stderr, "usage: civiclevy [register-statistics|register-quality]\n")
			return 1
		}
		if err := exportRegister(ctx, getenv, stdout, args[0]); err != nil {
			_, _ = io.WriteString(os.Stderr, "register report unavailable, check DATABASE_URL and the migrated schema\n")
			return 1
		}
		return 0
	}
	if err := run(ctx, getenv, stdout); err != nil {
		logger := slog.New(slog.NewTextHandler(stdout, nil))
		logger.ErrorContext(ctx, "civiclevy startup failed", slog.Any("error", err))
		return 1
	}
	return 0
}

// run builds the CivicLevy server and serves it until ctx is cancelled, then
// shuts down gracefully. It returns nil after a clean shutdown.
func run(ctx context.Context, getenv func(string) string, stdout io.Writer) error {
	return runWithListener(ctx, getenv, stdout, nil)
}

// packLoader loads the country pack at startup. It is a parameter so tests
// can inject a failing loader and prove a bad pack refuses to start.
type packLoader func(clock.Clock) (*countrypack.Pack, error)

// runWithListener is run with an injectable listener so tests can bind an
// ephemeral port. A nil listener makes runWithListener bind CIVICLEVY_ADDR.
func runWithListener(ctx context.Context, getenv func(string) string, stdout io.Writer, l net.Listener, loaders ...packLoader) error {
	if stdout == nil {
		stdout = io.Discard
	}
	logger := slog.New(slog.NewTextHandler(stdout, nil))

	loadPack := countrypack.Default
	if len(loaders) > 0 && loaders[0] != nil {
		loadPack = loaders[0]
	}
	c := clock.RealClock{}
	pack, err := loadPack(c)
	if err != nil {
		return fmt.Errorf("load country pack: %w", err)
	}

	st, ready, closeStore, err := buildReadiness(ctx, getenv, logger)
	if err != nil {
		return err
	}
	defer closeStore()

	l, err = ensureListener(ctx, getenv, l)
	if err != nil {
		return err
	}

	opts := []server.Option{
		server.WithRoute("/api/v1/pack", countrypack.NewHandler(pack)),
	}
	if st != nil {
		storeOpts, err := wireStoreServices(ctx, st, pack, c, getenv, logger)
		if err != nil {
			return err
		}
		opts = append(opts, storeOpts...)
		reporting, err := store.New(ctx, envOr(getenv, "DATABASE_URL", ""), store.ReportingPool())
		if err != nil {
			return err
		}
		defer reporting.Close()
		workerCtx, stop := context.WithCancel(ctx)
		defer stop()
		go refreshStatistics(workerCtx, statistics.NewService(reporting, pack, c), logger)
	}

	resolver := resolverFor(ctx, getenv, logger)

	srv := newHTTPServer(c, ready, logger, resolver, opts)
	return serveHTTP(ctx, logger, l, srv)
}

// wireStoreServices builds the database-backed slice services, registers their
// routes and starts the background schedulers that depend on them.
func wireStoreServices(ctx context.Context, st *store.Store, pack *countrypack.Pack, c clock.RealClock,
	getenv func(string) string, logger *slog.Logger) ([]server.Option, error) {
	signer, err := credential.NewSigner(pack)
	if err != nil {
		return nil, err
	}
	writer := audit.NewWriter(c)
	svc := party.NewService(st, pack, writer, c)
	if err := svc.SetFieldKeys(getenv("CIVICLEVY_FIELD_KEYS")); err != nil {
		return nil, err
	}
	svc.SetBindingSMS(external.LocalSMS{Directory: getenv("CIVICLEVY_SMS_DIR")})
	if dir := getenv("CIVICLEVY_EID_DIR"); dir != "" {
		svc.SetEID(external.LocalEID{Files: os.DirFS(dir)})
	}
	if dir := getenv("CIVICLEVY_COMPANY_DIR"); dir != "" {
		svc.SetCompanyRegistry(os.DirFS(dir))
	}
	if dir := getenv("CIVICLEVY_GLEIF_DIR"); dir != "" {
		svc.SetDirectory(external.LocalGLEIF{Files: os.DirFS(dir)})
	}
	svc.SetOwnershipKey(protected.ProfileKey([]byte(envOr(getenv, "CIVICLEVY_PROTECTED_KEY", ""))))
	migrationSvc := migration.NewService(st, pack, writer, c)
	opts := []server.Option{
		server.WithStatusList(signer.StatusHandler(st, c)),
		server.WithVerification(signer.VerificationHandler(st, c)),
		server.RegistrationPage(pack),
		server.WithRoute("/api/v1/parties/", party.NewHandler(svc)),
		server.WithRoute(statistics.Path, statistics.NewHandler(statistics.NewService(st, pack, c))),
		server.WithRoute(quality.Path, quality.NewHandler(quality.NewService(st, pack, writer))),
		server.WithRoute("/api/v1/migrations/", migration.NewHandler(migrationSvc)),
	}
	dupSvc := duplicate.NewService(st, pack, writer, c)
	tinSvc := taxpayer.NewService(st, pack, writer, c)
	regOpts := protectedRegistrationOptions(getenv)
	if dir := getenv("CIVICLEVY_CIVIL_DEATH_DIR"); dir != "" {
		regOpts = append(regOpts, registration.WithCivilDeaths(os.DirFS(dir)))
	}
	if envOr(getenv, "CIVICLEVY_SYNTHETIC_PRINCIPALS", "") == "enabled" {
		regOpts = append(regOpts, registration.WithReviewers(demoPrincipals()))
	}
	regSvc := registration.NewService(st, pack, dupSvc, taxpayerAllocator{svc: tinSvc}, writer, c,
		regOpts...)
	regHandler := registration.NewHandler(regSvc)
	timelineSvc := audit.NewTimelineService(st, writer, c)
	taskSvc := buildClearance(st, pack, c, logger)
	opts = append(opts,
		server.LookupPage(),
		server.WithPublicRoute(taxpayer.ValidityPath, taxpayer.NewValidityHandler(tinSvc, signer)),
		server.WithRoute("/api/v1/audit/", audit.NewTimelineHandler(timelineSvc)),
		server.WithRoute("/api/v1/task-notices/", clearance.NewHandler(taskSvc)),
		server.WithRoute("/api/v1/registrations/", regHandler),
		server.WithRoute("/api/v1/taxpayers/", regHandler),
		server.WithRoute("/api/v1/profile", regHandler),
		server.WithRoute("/api/v1/", regHandler),
	)
	// Two item workers plus an independent lease heartbeat.
	workers, err := st.WorkerPool(ctx, clearance.EscalationWorkers+1)
	if err != nil {
		return nil, err
	}
	startDailyScheduler(ctx, regSvc, pack, c, logger, clearanceDailyJob{svc: buildClearance(workers, pack, c, logger)})
	dispatcher, err := buildEventDelivery(st, c, getenv, logger, func(clock.Clock) (*countrypack.Pack, error) { return pack, nil })
	if err != nil {
		return nil, err
	}
	deliveryHandler := delivery.NewHandler(dispatcher)
	opts = append(opts, server.WithRoute(delivery.Path, deliveryHandler), server.WithRoute(delivery.Path+"/", deliveryHandler))
	startEventDelivery(ctx, dispatcher, regSvc.DispatchCustomsHolds, regSvc.DispatchNotices, svc.RetryCompanyEntry, regSvc.DispatchDeregistrationFiling,
		regSvc.DispatchDueChecks, regSvc.DispatchDueRiskDeliveries)
	return opts, nil
}

func newHTTPServer(c clock.RealClock, ready server.ReadinessChecker, logger *slog.Logger,
	resolver auth.Resolver, opts []server.Option) *http.Server {
	return &http.Server{
		Handler:           server.New(c, ready, logger, resolver, opts...),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
}

func serveHTTP(ctx context.Context, logger *slog.Logger, l net.Listener, srv *http.Server) error {
	errc := make(chan error, 1)
	go func() {
		logger.InfoContext(ctx, "civiclevy listening", slog.String("addr", l.Addr().String()))
		err := srv.Serve(l)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		errc <- err
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("shutdown: %w", err)
		}
		if err := <-errc; err != nil {
			return fmt.Errorf("serve: %w", err)
		}
		return nil
	case err := <-errc:
		if err != nil {
			return fmt.Errorf("serve: %w", err)
		}
		return nil
	}
}

func ensureListener(ctx context.Context, getenv func(string) string, l net.Listener) (net.Listener, error) {
	if l != nil {
		return l, nil
	}
	addr := envOr(getenv, "CIVICLEVY_ADDR", ":8080")
	bound, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}
	return bound, nil
}

// buildReadiness wires the store and readiness checker from DATABASE_URL.
// When the database is absent readiness stays unavailable; when present it
// reports store readiness. The returned cleanup closes the store.
func buildReadiness(ctx context.Context, getenv func(string) string, logger *slog.Logger) (*store.Store, server.ReadinessChecker, func(), error) {
	noop := func() {
		// No store was opened, so there is nothing to clean up.
	}
	ready := server.ReadinessChecker(server.ReadinessFunc(func(context.Context) error {
		return errors.New("DATABASE_URL is not set")
	}))

	dbURL := envOr(getenv, "DATABASE_URL", "")
	if dbURL == "" {
		return nil, ready, noop, nil
	}

	st, err := store.New(ctx, dbURL, store.WithProfileKey(protected.ProfileKey([]byte(envOr(getenv, "CIVICLEVY_PROTECTED_KEY", "")))))
	if err != nil {
		return nil, nil, noop, fmt.Errorf("configure database: %w", err)
	}
	if err := st.Init(ctx); err != nil {
		logger.ErrorContext(ctx, "database initialisation failed; readiness will stay unavailable", slog.Any("error", err))
	} else if err := party.BackfillContacts(ctx, st); err != nil {
		st.Close()
		return nil, nil, noop, fmt.Errorf("protect existing contacts: %w", err)
	}
	return st, st, st.Close, nil
}

func resolverFor(ctx context.Context, getenv func(string) string, logger *slog.Logger) auth.Resolver {
	if envOr(getenv, "CIVICLEVY_SYNTHETIC_PRINCIPALS", "") == "enabled" {
		logger.InfoContext(ctx, "synthetic principals enabled", slog.Bool("enabled", true))
		return demoResolver()
	}
	return unauthorizedResolver()
}

func unauthorizedResolver() auth.Resolver {
	return auth.ResolverFunc(func(context.Context, *http.Request) (auth.Principal, error) {
		return auth.Principal{}, domain.ErrUnauthorized
	})
}

// demoResolver maps opaque synthetic journey tokens to trusted principals.
// Callers supply only a token; roles, ownership identity and office scope come
// from this table. Health and readiness stay public.
func demoResolver() auth.Resolver {
	return auth.NewSyntheticResolver(demoPrincipals())
}

func demoPrincipals() map[string]auth.Principal {
	const profileScope = "/profile"
	return map[string]auth.Principal{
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
		"supervisor-a":   {ID: "principal-supervisor-a", Roles: []auth.Role{auth.RoleSupervisor}, Office: "A", Offices: []auth.Office{"A"}},
		"commissioner-a": {ID: "principal-commissioner-a", Roles: []auth.Role{auth.RoleCommissioner}, Office: "A", Offices: []auth.Office{"A"}},
		"senior-a1":      {ID: "principal-senior-a1", Roles: []auth.Role{auth.RoleSeniorApprover}, Office: "A", Offices: []auth.Office{"A"}},
		"senior-a2":      {ID: "principal-senior-a2", Roles: []auth.Role{auth.RoleSeniorApprover}, Office: "A", Offices: []auth.Office{"A"}},
		"checker-a2":     {ID: "principal-checker-a2", Roles: []auth.Role{auth.RoleChecker}, Office: "A", Offices: []auth.Office{"A"}, Fields: []string{profileScope}},
		"checker-a": {
			ID:      domain.PrincipalID("principal-checker-a"),
			Roles:   []auth.Role{auth.RoleChecker},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
			Fields:  []string{profileScope},
		},
		"fiu": {ID: "investigator", Roles: []auth.Role{auth.RoleFinancialIntelligence}},
		"auditor-a": {
			ID:      domain.PrincipalID("principal-auditor-a"),
			Roles:   []auth.Role{auth.RoleAuditor},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
			Fields:  []string{profileScope},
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
	}
}

type taxpayerAllocator struct {
	svc *taxpayer.Service
}

func (a taxpayerAllocator) ReserveTx(ctx context.Context, tx pgx.Tx, cmd registration.TINAllocation) (registration.TINRecord, error) {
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

func protectedRegistrationOptions(getenv func(string) string) []registration.Option {
	material := envOr(getenv, "CIVICLEVY_PROTECTED_KEY", "")
	if material == "" {
		return nil
	}
	return []registration.Option{registration.WithProtectedKey([]byte(material))}
}

func envOr(getenv func(string) string, key, fallback string) string {
	if getenv == nil {
		return fallback
	}
	if v := getenv(key); v != "" {
		return v
	}
	return fallback
}
