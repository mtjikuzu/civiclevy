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

	apidocs "github.com/mtjikuzu/civiclevy/api"
	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clearance"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/protected"
	"github.com/mtjikuzu/civiclevy/internal/server"
	simaudit "github.com/mtjikuzu/civiclevy/internal/simulated/audit"
	"github.com/mtjikuzu/civiclevy/internal/statistics"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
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

	if len(args) == 1 && args[0] == "accounting-import" {
		if err := importAccounting(ctx, getenv, stdout); err != nil {
			_, _ = io.WriteString(os.Stderr, "accounting import failed, check DATABASE_URL and import progress\n")
			return 1
		}
		return 0
	}
	if len(args) == 1 && args[0] == "upgrade-preflight" {
		return runUpgradePreflight(ctx, getenv, stdout)
	}
	if len(args) > 0 {
		if len(args) != 1 || (args[0] != "register-statistics" && args[0] != "register-quality") {
			_, _ = io.WriteString(os.Stderr, "usage: civiclevy [register-statistics|register-quality|accounting-import|upgrade-preflight]\n")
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

// runUpgradePreflight prints what would block the pending migrations. It exits
// 1 when the upgrade is blocked or cannot be checked and 0 when nothing blocks.
func runUpgradePreflight(ctx context.Context, getenv func(string) string, stdout io.Writer) int {
	err := upgradePreflight(ctx, getenv, stdout)
	var blocked *payments.DuplicateCardReceiptsError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &blocked):
		// The report on stdout already names every blocker.
		return 1
	default:
		_, _ = io.WriteString(os.Stderr, "upgrade preflight unavailable, check DATABASE_URL\n")
		return 1
	}
}

// run builds the CivicLevy server and serves it until ctx is cancelled, then
// shuts down gracefully. It returns nil after a clean shutdown.
func run(ctx context.Context, getenv func(string) string, stdout io.Writer) error {
	return runWithListener(ctx, getenv, stdout, nil)
}

// packLoader loads the country pack at startup. It is a parameter so tests
// can inject a failing loader and prove a bad pack refuses to start.
type packLoader = wiring.PackLoader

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
	c, err := serviceClock(getenv)
	if err != nil {
		return err
	}
	pack, err := loadPack(c)
	if err != nil {
		return fmt.Errorf("load country pack: %w", err)
	}

	if err := wiring.ValidateAccountingMode(getenv); err != nil {
		return err
	}
	stores, ready, closeStore, err := buildReadiness(ctx, getenv, logger)
	if err != nil {
		return err
	}
	defer closeStore()

	l, err = ensureListener(ctx, getenv, l)
	if err != nil {
		return err
	}

	opts := wiring.Routes(pack, nil)
	if stores != nil {
		opts, err = wireStoreServices(ctx, stores, pack, c, getenv, logger)
		if err != nil {
			return err
		}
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

	srv := wiring.NewHTTPServer(c, ready, logger, resolver, opts)
	return serveHTTP(ctx, logger, l, srv)
}

// wireStoreServices builds the database-backed slice services, returns the
// complete route set (the pack routes, Filing and the slices) and starts the
// background work that depends on them: the daily scheduler and the event
// dispatcher with its after-poll hooks.
func wireStoreServices(ctx context.Context, stores *wiring.Stores, pack *countrypack.Pack, c clock.Clock,
	getenv func(string) string, logger *slog.Logger) ([]server.Option, error) {
	services, err := wiring.BuildContext(ctx, stores.Registry, pack, c, getenv, logger,
		wiring.WithFilingStore(stores.Filing), wiring.WithAccountingStore(stores.Accounting),
		wiring.WithEnforcementStore(stores.Enforcement), wiring.WithPaymentsStore(stores.Payments), wiring.WithAuditStore(stores.Audit))
	if err != nil {
		return nil, err
	}
	stores.SetAccountingMode(services.AccountingMode)
	regSvc := services.Registration
	// Two item workers plus an independent lease heartbeat.
	workers, err := stores.Registry.WorkerPool(ctx, clearance.EscalationWorkers+1)
	if err != nil {
		return nil, err
	}
	dailyJobs := []dailyJob{clearanceDailyJob{svc: wiring.BuildClearance(workers, pack, c, logger)}}
	if jobs := services.PaymentsJobs; jobs != nil && jobs.BankLines != nil {
		dailyJobs = append(dailyJobs, jobs.BankLines)
	}
	dailyJobs = append(dailyJobs, paymentsDailyJobs(stores.Payments, pack, c)...)
	if services.FilingPaperBatches != nil {
		dailyJobs = append(dailyJobs, services.FilingPaperBatches)
	}
	if services.FilingViewRepairer != nil {
		dailyJobs = append(dailyJobs, services.FilingViewRepairer)
	}
	if stores.Accounting != nil {
		totals, err := accounting.NewJobWorker(ctx, stores.Accounting, c)
		if err != nil {
			return nil, err
		}
		dailyJobs = append(dailyJobs,
			accounting.SuspenseAgeing{Store: stores.Accounting, Pack: pack, Clock: c},
			accounting.ProjectionReconciliation{Store: stores.Accounting, Pack: pack, Clock: c},
			accounting.ChainVerification{Store: stores.Accounting, Pack: pack, Clock: c},
			accounting.FourStreamReconciliation{Store: stores.Accounting, Pack: pack, Clock: c},
			accounting.Charges{Store: stores.Accounting, Pack: pack, Clock: c},
			accounting.HoldExpiry{Store: stores.Accounting, Pack: pack, Clock: c},
			accounting.ArrearsEscalation{Store: stores.Accounting, Pack: pack, Clock: c},
			accounting.ReportSnapshots{Store: stores.Accounting, Pack: pack, Clock: c})
		go totals.RunPeriodTotals(ctx, pack, logger)
		go accounting.RunPeriodOpenings(ctx, stores.Accounting, pack, c, logger)
		go accounting.RunAccountSnapshots(ctx, stores.Accounting, pack, c, logger)
		go accounting.RunImpairment(ctx, stores.Accounting, pack, c, logger)
		go accounting.RunRecalculations(ctx, stores.Accounting, pack, c, logger)
	}
	if stores.Payments != nil {
		reportBuild := payments.ReportBuild{Store: stores.Payments, Pack: pack, Clock: c}
		if stores.Accounting != nil {
			reportBuild.Ledger = wiring.NewLedgerFacts(stores.Accounting, pack)
		}
		dailyJobs = append(dailyJobs,
			reportBuild,
			payments.TouristExpiry{Store: stores.Payments, Pack: pack, Clock: c},
			services.AssessmentRefunds, services.RefundRiskScoring, services.ClosureRefundReadback)
		dailyJobs = append(dailyJobs,
			paymentsBackfillDailyJobs(stores.Payments, stores.Accounting, pack, c)...)
		if services.Registration != nil {
			dailyJobs = append(dailyJobs, payments.BulkTouristClaims{
				Store: stores.Payments, Pack: pack, Clock: c,
				Registry: wiring.NewRegistryFacts(services.Registration),
			})
		}
	}
	startDailyScheduler(ctx, regSvc, pack, c, logger, dailyJobs...)
	startHourlyScheduler(ctx, c, logger, paymentsHourlyJobs(services.PaymentsJobs)...)
	startEventDelivery(ctx, services.Dispatcher, services.AfterPollHooks()...)
	go wiring.RunAccountingRegistrationFill(ctx, stores, pack, c, logger)
	return wiring.Routes(pack, services), nil
}

// startEventDelivery runs the dispatcher loop; afterPoll hooks run after each
// poll.
func startEventDelivery(ctx context.Context, dispatcher *delivery.Dispatcher, afterPoll ...func(context.Context) error) {
	if dispatcher == nil {
		return
	}
	go dispatcher.Run(ctx, afterPoll...)
}

// demoClockFileEnv names a file holding an RFC 3339 instant that replaces the
// system clock, for the local demonstration only. It is honoured only when the
// synthetic principals are enabled, so it cannot move time on a service that
// accepts real credentials.
const demoClockFileEnv = "CIVICLEVY_DEMO_CLOCK_FILE"

// serviceClock returns the system clock, or the demonstration clock when
// demoClockFileEnv is set. Setting it without the synthetic principals is a
// startup error, never a silent fallback to either clock.
func serviceClock(getenv func(string) string) (clock.Clock, error) {
	path := envOr(getenv, demoClockFileEnv, "")
	if path == "" {
		return clock.RealClock{}, nil
	}
	if !wiring.SyntheticPrincipalsEnabled(getenv) {
		return nil, fmt.Errorf("%s needs %s=enabled: the demonstration clock is for local evaluation only",
			demoClockFileEnv, wiring.SyntheticPrincipalsEnv)
	}
	c, err := clock.NewFileClock(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", demoClockFileEnv, err)
	}
	return c, nil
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

// buildReadiness opens each module store from DATABASE_URL, applies migrations
// in order and reports readiness only when every schema matches its
// expected version. When the database is absent readiness stays unavailable;
// the returned cleanup closes all stores.
func buildReadiness(ctx context.Context, getenv func(string) string, logger *slog.Logger) (*wiring.Stores, server.ReadinessChecker, func(), error) {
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
	stores, err := openConfiguredStores(ctx, dbURL, getenv)
	if err != nil {
		return nil, nil, noop, err
	}
	if initModuleStores(ctx, stores, logger) {
		if err := party.BackfillContacts(ctx, stores.Registry); err != nil {
			stores.Close()
			return nil, nil, noop, fmt.Errorf("protect existing contacts: %w", err)
		}
	}
	return stores, stores, stores.Close, nil
}

func openConfiguredStores(ctx context.Context, dbURL string,
	getenv func(string) string,
) (*wiring.Stores, error) {
	stores := &wiring.Stores{}
	profile := store.WithProfileKey(protected.ProfileKey([]byte(envOr(getenv, "CIVICLEVY_PROTECTED_KEY", ""))))
	for _, module := range []struct {
		dest    **store.Store
		open    func(context.Context, string, ...store.Option) (*store.Store, error)
		options []store.Option
	}{
		{&stores.Registry, store.New, []store.Option{profile}},
		{&stores.Filing, wiring.OpenFilingStore, nil},
		{&stores.Accounting, wiring.OpenAccountingStore, nil},
		{&stores.Enforcement, wiring.OpenEnforcementStore, nil},
		{&stores.Payments, wiring.OpenPaymentsStore, []store.Option{profile}},
		{&stores.Audit, simaudit.OpenStore, nil},
	} {
		st, err := module.open(ctx, dbURL, module.options...)
		if err != nil {
			stores.Close()
			return nil, fmt.Errorf("configure database: %w", err)
		}
		*module.dest = st
	}
	return stores, nil
}

func initModuleStores(ctx context.Context, stores *wiring.Stores, logger *slog.Logger) bool {
	const initFailure = "database initialisation failed; readiness will stay unavailable"
	modules := []struct {
		name  string
		store *store.Store
	}{
		{"registry", stores.Registry},
		{"filing", stores.Filing},
		{"accounting", stores.Accounting},
		{"enforcement", stores.Enforcement},
		{"payments", stores.Payments},
		{"audit", stores.Audit},
	}
	for _, module := range modules {
		if err := module.store.Init(ctx); err != nil {
			logger.ErrorContext(ctx, initFailure,
				slog.String("module", module.name), slog.Any("error", err))
			return false
		}
	}
	return true
}

func resolverFor(ctx context.Context, getenv func(string) string, logger *slog.Logger) auth.Resolver {
	if wiring.SyntheticPrincipalsEnabled(getenv) {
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

// demoResolver maps opaque synthetic journey tokens to the trusted principals
// in the synthetic table. Health and readiness stay public.
func demoResolver() auth.Resolver {
	return auth.NewSyntheticResolver(wiring.DemoPrincipals())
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
