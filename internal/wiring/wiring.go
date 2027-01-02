// Package wiring composes the CivicLevy HTTP surface from its database-backed
// services. The service binary and the end-to-end journeys both build their
// handler set here, so the journeys exercise the routes production serves.
// Starting background work (the daily scheduler and the event dispatcher
// loop) stays with the binary, which owns the process lifetime; the after-poll
// hook list lives here so the binary and the harness run the same hooks.
package wiring

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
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
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/filing/paper"
	"github.com/mtjikuzu/civiclevy/internal/migration"
	"github.com/mtjikuzu/civiclevy/internal/party"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/protected"
	"github.com/mtjikuzu/civiclevy/internal/quality"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/server"
	simaudit "github.com/mtjikuzu/civiclevy/internal/simulated/audit"
	"github.com/mtjikuzu/civiclevy/internal/simulated/payments"
	"github.com/mtjikuzu/civiclevy/internal/statistics"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/taxpayer"
)

// PackLoader loads the country pack. It is a parameter so tests can inject a
// failing loader.
type PackLoader func(clock.Clock) (*countrypack.Pack, error)

// SyntheticPrincipalsEnv names the setting that enables the synthetic
// principal table. Any value other than "enabled" leaves it off.
const SyntheticPrincipalsEnv = "CIVICLEVY_SYNTHETIC_PRINCIPALS"

// Services is the database-backed composition: the routes it serves and the
// services whose background work the binary starts.
type Services struct {
	// Routes are the database-backed routes, in registration order.
	Routes []server.Option
	// Registration runs the daily work and the notice, customs hold and
	// Filing instruction dispatch hooks.
	Registration *registration.Service
	// Party runs the company entry retry hook.
	Party *party.Service
	// Dispatcher delivers committed outbox events.
	Dispatcher *delivery.Dispatcher
	// FilingStore is the Filing module's schema store when supplied.
	FilingStore *store.Store
	// FilingPaperBatches assembles counter paper batches daily and on request.
	FilingPaperBatches *paper.Service
	// FilingPaperOfficers are the capture officers eligible for paper batch allocation.
	FilingPaperOfficers []auth.Principal
	// FilingViewRepairer rebuilds stale registration views from snapshots.
	FilingViewRepairer *filing.ViewRepairer
	// Clock is the injected clock shared by the wired services.
	Clock clock.Clock
	// Signer is the shared credential signer built from the pack.
	Signer *credential.Signer
	// AccountingMode names who answers Filing's handoffs.
	AccountingMode AccountingMode
	// PaymentsJobs runs the registered Payments background jobs.
	PaymentsJobs *paymentsmodule.JobService
	// AssessmentRefunds runs the daily assessment intake against the ledger.
	AssessmentRefunds paymentsmodule.AssessmentRefunds
	// RefundRiskScoring retries scoring for reserved claims whose filing facts
	// were unavailable at reservation.
	RefundRiskScoring paymentsmodule.RefundRiskScoring
	// ClosureRefundReadback opens claims for registry closure refund requests
	// whose task was acknowledged before the refund clearance split.
	ClosureRefundReadback paymentsmodule.ClosureRefundReadback
	// PaymentsStore is the Payments module's schema store when supplied.
	PaymentsStore *store.Store
}

// BuildOption configures Build.
type BuildOption func(*buildOptions)

type buildOptions struct {
	filingStore      *store.Store
	accountingStore  *store.Store
	enforcementStore *store.Store
	paymentsStore    *store.Store
	auditStore       *store.Store
	filingMode       FilingMode
	accountingMode   AccountingMode
	handoffDouble    delivery.EventSender
	filingFacts      paymentsmodule.FilingFacts
	// refundLedgerFacts replaces the refund claim routes' ledger port in tests.
	refundLedgerFacts paymentsmodule.LedgerFacts
}

// An unavailable database leaves readiness down. Once the stores are ready,
// a rejected pack must stop startup before any workers run.
func prepareModuleStores(ctx context.Context, config buildOptions, pack *countrypack.Pack, c clock.Clock) error {
	if config.filingStore.Ready(ctx) == nil {
		if err := filing.RequireFactAuthority(ctx, config.filingStore); err != nil {
			return err
		}
	}
	if st := config.accountingStore; st != nil && st.Ready(ctx) == nil {
		return prepareAccounting(ctx, config, pack, c)
	}
	return nil
}

func prepareBuild(ctx context.Context, config buildOptions, pack *countrypack.Pack,
	c clock.Clock, getenv func(string) string,
) (*paymentsmodule.JobService, *paymentsmodule.PayoutBatchService, error) {
	if err := prepareModuleStores(ctx, config, pack, c); err != nil {
		return nil, nil, err
	}
	jobs, err := buildPaymentsJobs(ctx, config.paymentsStore, c)
	if err != nil {
		return nil, nil, err
	}
	if jobs != nil {
		jobs.SetPack(pack)
		facts := NewLedgerFacts(config.accountingStore, pack)
		jobs.SetRefundLedger(facts)
		if config.accountingStore != nil && len(pack.Payments.Matching.Patterns) > 0 {
			if err := jobs.ConfigureBankLines(pack, facts); err != nil {
				return nil, nil, err
			}
		}
	}
	payoutSigner, payoutChannel, err := resolvePayoutAdapters(pack, getenv)
	if err != nil {
		return nil, nil, err
	}
	batches := payoutBatchService(config.paymentsStore, pack, c, payoutSigner, payoutChannel)
	if jobs != nil && batches != nil {
		jobs.PayoutHandoffs = batches
	}
	return jobs, batches, nil
}

func prepareAccounting(ctx context.Context, config buildOptions, pack *countrypack.Pack, c clock.Clock) error {
	st := config.accountingStore
	if err := accounting.CheckImportMismatch(ctx, st); err != nil {
		return fmt.Errorf("configure Accounting mode: %w", err)
	}
	if err := accounting.LoadChart(ctx, st, pack.Accounting.Chart); err != nil {
		return fmt.Errorf("load accounting chart: %w", err)
	}
	stores := &Stores{Accounting: st, Filing: config.filingStore}
	if err := finishAccountingCutover(ctx, stores, pack, c); err != nil {
		return fmt.Errorf("finish accounting import: %w", err)
	}
	return nil
}

// WithFilingStore supplies the Filing schema store to the services Build
// constructs.
func WithFilingStore(st *store.Store) BuildOption {
	return func(o *buildOptions) { o.filingStore = st }
}

// WithAccountingStore supplies the Accounting schema store to the
// services Build constructs.
func WithAccountingStore(st *store.Store) BuildOption {
	return func(o *buildOptions) { o.accountingStore = st }
}

// WithEnforcementStore supplies the simulated Enforcement schema store to the
// services Build constructs.
func WithEnforcementStore(st *store.Store) BuildOption {
	return func(o *buildOptions) { o.enforcementStore = st }
}

// Build constructs every database-backed slice service from the environment
// and registers its routes. It starts nothing.
func Build(st *store.Store, pack *countrypack.Pack, c clock.Clock, getenv func(string) string,
	logger *slog.Logger, buildOpts ...BuildOption) (*Services, error) {
	return BuildContext(context.Background(), st, pack, c, getenv, logger, buildOpts...)
}

func applyBuildOptions(buildOpts []BuildOption) buildOptions {
	config := buildOptions{}
	for _, opt := range buildOpts {
		opt(&config)
	}
	return config
}

// BuildContext is Build with ctx used for database-backed startup checks
// and chart loading.
func BuildContext(ctx context.Context, st *store.Store, pack *countrypack.Pack, c clock.Clock, getenv func(string) string,
	logger *slog.Logger, buildOpts ...BuildOption) (*Services, error) {
	if err := validateFilingFinalReturn(pack); err != nil {
		return nil, err
	}
	config := applyBuildOptions(buildOpts)
	accountingMode, statementLimit, providerSecrets, err := resolveBuildSettings(config, getenv)
	if err != nil {
		return nil, err
	}
	if config.filingStore == nil {
		return nil, fmt.Errorf("configure Filing: Filing store is required")
	}
	paymentsJobs, payoutBatches, err := prepareBuild(ctx, config, pack, c, getenv)
	if err != nil {
		return nil, err
	}
	signer, err := credential.NewSigner(pack)
	if err != nil {
		return nil, err
	}
	writer := audit.NewWriter(c)
	requests := accounting.NewRequests(config.accountingStore, pack, c)
	requests.SetProblemClosedPublisher(publishProblemClosed)
	accountingRequests, err := requests.OfficerHandler()
	if err != nil {
		return nil, err
	}
	chart := accounting.NewChartHandler(config.accountingStore, pack, writer)
	periods := accounting.NewPeriodHandler(config.accountingStore, pack, writer)
	bankStatements := accounting.NewBankStatementHandler(config.accountingStore, pack, c,
		accounting.WithBankStatementUploadLimit(statementLimit))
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
		server.WithRoute(accounting.RequestsPath, accountingRequests),
		server.WithRoute(accounting.AdjustmentsPath, accountingRequests),
		server.WithRoute(accounting.PaymentExtensionsPath, accountingRequests),
		server.WithRoute(accounting.PenaltiesPath, accountingRequests),
		server.WithRoute(accounting.WaiversPath, accountingRequests),
		server.WithRoute(accounting.WriteOffsPath, accountingRequests),
		server.WithRoute(accounting.ReinstatementsPath, accountingRequests),
		server.WithRoute(accounting.ProblemReportsPath, accountingRequests),
		server.WithRoute(accounting.ProblemPaymentsPath, accountingRequests),
		server.WithRoute(accounting.WorkPath, accountingRequests),
		server.WithRoute(accounting.RevenueBudgetsPath, accountingRequests),
		server.WithRoute(accounting.RevenueBudgetPath, accountingRequests),
		server.WithRoute(accounting.BudgetExecutionPath, accountingRequests),
		server.WithRoute(accounting.LedgerVouchersPath, accountingRequests),
		server.WithRoute(accounting.LedgerAccountsPath, chart),
		server.WithRoute(accounting.LedgerAccountPath, chart),
		server.WithRoute(accounting.LedgerInquiryPath, chart),
		server.WithRoute(accounting.SuspenseItemsPath, chart),
		server.WithRoute(accounting.SuspenseItemPath, chart),
		server.WithRoute(accounting.SuspenseClearancesPath, accountingRequests),
		server.WithRoute(accounting.ReversalsPath, accountingRequests),
		server.WithRoute(accounting.CashJournalPath, chart),
		server.WithRoute(accounting.CashLineBankReferencePath, chart),
		server.WithRoute(accounting.BankReconciliationsPath, accountingRequests),
		server.WithRoute(accounting.BankReconciliationPath, accountingRequests),
		server.WithRoute(accounting.BankStatementsPath, bankStatements),
		server.WithRoute(accounting.BankStatementPath, bankStatements),
		server.WithRoute(accounting.BankStatementLineMatchPath, bankStatements),
		server.WithRoute(accounting.BankStatementLineExplanationPath, bankStatements),
		server.WithRoute(accounting.FiscalYearPath, periods),
		server.WithRoute(accounting.FinancialStatementsPath, periods),
		server.WithRoute(accounting.FiscalYearClosesPath, accountingRequests),
		server.WithRoute(accounting.PeriodClosesPath, accountingRequests),
		server.WithRoute(accounting.PeriodPath, periods),
		server.WithRoute(accounting.TrialBalancePath, periods),
		server.WithStatusList(signer.StatusHandler(st, c)),
		server.WithVerification(signer.VerificationHandler(st, c)),
		server.RegistrationPage(pack),
		server.WithRoute("/api/v1/parties/", party.NewHandler(svc)),
		server.WithRoute(simaudit.Path, simaudit.NewHandler(config.auditStore, c, pack.Currency, pack.FractionalDigits, getenv(simaudit.ModeEnv))),
		server.WithRoute(payments.Path, payments.NewHandler(config.paymentsStore, c, pack.FractionalDigits, getenv(payments.ModeEnv), EnqueueSimulatedPayment)),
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
	if dir := getenv("CIVICLEVY_PRACTICE_DIR"); dir != "" {
		regOpts = append(regOpts, registration.WithPracticeCheckAdapter(external.LocalPracticeRegister{Files: os.DirFS(dir)}))
	}
	if SyntheticPrincipalsEnabled(getenv) {
		regOpts = append(regOpts, registration.WithReviewers(DemoPrincipals()))
	}
	knownTINs := newFilingKnownTINs(registration.NewKnownTINsQuery(st))
	filingDaily := filing.NewDaily(config.filingStore, pack, c,
		filing.WithDailyKnownTINs(knownTINs),
		filing.WithDailyReceiptSigner(FilingReceiptSigner(signer)))
	comparison := filing.NewInstructionReceiver(config.filingStore, c, pack)
	instructions := newFilingInstructionBridge(registryFilingInstructions{}, comparison)
	regOpts = append(regOpts,
		registration.WithDailyWorkHook(filingDaily.RunScheduledDaily),
		registration.WithPayoutAccountPort(paymentsmodule.PayoutAccountQuery{Store: config.paymentsStore}),
		registration.WithOpenedPeriodsPort(newFilingOpenedPeriods(config.filingStore, pack)),
		registration.WithFilingInstructionPort(instructions),
	)
	regOpts = withFilingReadPorts(regOpts, config.filingStore, pack, c)
	regOpts = withFilingPreparePort(regOpts, config.filingStore, pack, c)
	regOpts = withBalancePort(regOpts, config.accountingStore, pack)
	regSvc := registration.NewService(st, pack, dupSvc, taxpayerAllocator{svc: tinSvc}, writer, c,
		regOpts...)
	requests.SetExtensionAuthority(regSvc)
	regHandler := registration.NewHandler(regSvc)
	accountScope := AccountScope(regSvc.AccountScopeForService)
	accountOffice := AccountOffice(regSvc, logger)
	accounts := accounting.NewAccountHandler(config.accountingStore, pack, c, accountScope, accountOffice)
	statementIssues := accounting.NewStatementIssueHandler(config.accountingStore, pack, c, accountScope, accountOffice, signer)
	timelineSvc := audit.NewTimelineService(st, writer, c)
	taskSvc := BuildClearance(st, pack, c, logger)
	opts = append(opts,
		server.LookupPage(),
		server.WithPublicRoute(taxpayer.ValidityPath, taxpayer.NewValidityHandler(tinSvc, signer)),
		server.WithRoute("/api/v1/audit/", audit.NewTimelineHandler(timelineSvc)),
		server.WithRoute("/api/v1/task-notices/", clearance.NewHandler(taskSvc)),
		server.WithRoute(accounting.RegistrationAccountsPath, accounts),
		server.WithRoute(accounting.TaxpayerAccountPath, accounts),
		server.WithRoute(accounting.AccountLiabilitiesPath, accounts),
		server.WithRoute(accounting.LiabilityPath, accounts),
		server.WithRoute(accounting.TaxpayerAccountStatementPath, accounts),
		server.WithRoute(accounting.AccountBalancePath, accounts),
		server.WithRoute(accounting.RefundableBalancesPath, accounts),
		server.WithRoute(accounting.AccountReceiptsPath, accounts),
		server.WithRoute(accounting.ReceiptPath, accounts),
		server.WithRoute(accounting.AccountCreditsPath, accounts),
		server.WithRoute(accounting.ConsolidatedStatementPath, accounts),
		server.WithRoute(accounting.StatementIssuesPath, statementIssues),
		server.WithRoute(accounting.StatementIssuePath, statementIssues),
		server.WithPublicRoute(accounting.StatementVerificationPath, statementIssues),
		server.WithRoute(accounting.JournalPath, accounts),
		server.WithRoute(accounting.ChainVerificationPath, accounts),
		server.WithRoute("/api/v1/registrations/", regHandler),
		server.WithRoute("/api/v1/taxpayers/", regHandler),
		server.WithRoute("/api/v1/profile", regHandler),
		server.WithRoute("/api/v1/", regHandler),
	)
	opts = append(opts, withFilingReceiptVerification(config.filingStore, pack, c)...)
	registryFacts := NewRegistryFacts(regSvc)
	opts = append(opts, refundClaimRoutes(config.paymentsStore, pack, c, registryFacts, config.paymentsRefundLedgerFacts(pack))...)
	opts = append(opts, circuitBreakerRoutes(config.paymentsStore, pack, c)...)
	opts = append(opts, payoutBatchRoutes(payoutBatches)...)
	opts = append(opts, payoutStatusFileRoutes(config.paymentsStore, pack, c)...)
	opts = append(opts, payoutOutcomeRoutes(config.paymentsStore, pack, c)...)
	opts = append(opts, touristClaimRoutes(config.paymentsStore, pack, c, registryFacts)...)
	opts = append(opts, operatorReimbursementRoutes(config.paymentsStore, pack, c)...)
	opts = append(opts, payoutAccountRoutes(config.paymentsStore, pack, c,
		registryFacts, registration.NewOneTimeStepUpVerifier(regSvc), localPayeeVerifier())...)
	opts = append(opts, paymentOrderRoutes(config.paymentsStore, config.accountingStore, pack, c, registryFacts)...)
	opts = append(opts, paymentReferenceRoutes(config.paymentsStore, pack, c, registryFacts)...)
	opts = append(opts, paymentHealthRoutes(config.paymentsStore, pack, c,
		NewLedgerFacts(config.accountingStore, pack))...)
	opts = append(opts, paymentRoutes(config.paymentsStore, pack, c, signer,
		PaymentReceiptTaxpayers(registryFacts))...)
	opts = append(opts, unmatchedBankLinesRoutes(config.paymentsStore, pack, c, registryFacts)...)
	opts = append(opts, planSimulationRoutes(config.accountingStore, config.filingStore,
		registryFacts, pack, c)...)
	opts = append(opts, tillRoutes(config.paymentsStore, pack, c)...)
	opts = append(opts, refundOperatorRoutes(config.paymentsStore, pack, c)...)
	opts = append(opts, planRoutes(config.paymentsStore, config.accountingStore, config.filingStore,
		registryFacts, pack, c)...)
	snapshotReader := newFilingSnapshotReader(regSvc, pack)
	paymentsFilingFacts := config.paymentsFilingFacts()
	dispatcher, err := buildEventDeliveryWithModules(st,
		deliveryModuleStores{
			filing: config.filingStore, accounting: config.accountingStore,
			enforcement: config.enforcementStore, payments: config.paymentsStore, audit: config.auditStore,
			registrations: regSvc, paymentsRegistry: registryFacts,
			handoffDouble: config.handoffDouble, paymentsJobs: paymentsJobs,
			enrichment: localEnrichment(), filingFacts: paymentsFilingFacts,
		}, c, getenv, logger,
		snapshotReader,
		func(clock.Clock) (*countrypack.Pack, error) { return pack, nil })
	if err != nil {
		return nil, err
	}
	opts = append(opts, accountingJobRoutes(config.accountingStore, c)...)
	opts = append(opts, paymentsJobRoutes(config.paymentsStore, c)...)
	opts = append(opts, paymentsReportRoutes(config.paymentsStore, pack, c)...)
	opts = append(opts, paymentsInstructionRoutes(config.paymentsStore, c)...)
	opts = append(opts, senderFamilyRoutes(config.paymentsStore, config.accountingStore, pack, c)...)
	opts = append(opts, paymentsProviderCallbackRoutes(config.paymentsStore, pack, c, providerSecrets)...)
	opts = append(opts, accountingImportRoutes(config.accountingStore, c)...)
	opts = append(opts, accountingReconciliationRoutes(config.accountingStore, pack, c)...)
	opts = append(opts, accountingCreditSweepRoutes(config.accountingStore, c, pack)...)
	opts = append(opts, accountingReportRoutes(config.accountingStore, pack, c)...)
	opts = append(opts, accountingChargeRunRoutes(config.accountingStore, c)...)
	deliveryHandler := delivery.NewHandler(dispatcher)
	opts = append(opts,
		server.WithRoute(delivery.Path, deliveryHandler),
		server.WithRoute(delivery.Path+"/", deliveryHandler),
	)
	paperOfficers := filingPaperCaptureOfficers(getenv)
	return &Services{
		Routes: opts, Registration: regSvc, Party: svc, Dispatcher: dispatcher,
		FilingStore:         config.filingStore,
		FilingPaperBatches:  newFilingPaperBatches(config.filingStore, pack, c, paperOfficers),
		FilingPaperOfficers: paperOfficers,
		FilingViewRepairer:  newFilingViewRepairer(config.filingStore, snapshotReader, c),
		Clock:               c,
		Signer:              signer,
		AccountingMode:      accountingMode,
		PaymentsJobs:        paymentsJobs,
		PaymentsStore:       config.paymentsStore,
		AssessmentRefunds: paymentsmodule.AssessmentRefunds{
			Store: config.paymentsStore, Pack: pack, Clock: c, Ledger: NewLedgerFacts(config.accountingStore, pack),
		},
		RefundRiskScoring: paymentsmodule.RefundRiskScoring{
			Store: config.paymentsStore, Pack: pack, Clock: c,
			Ledger: NewLedgerFacts(config.accountingStore, pack), Registry: registryFacts,
			Filing: paymentsFilingFacts,
		},
		ClosureRefundReadback: paymentsmodule.ClosureRefundReadback{
			Store: config.paymentsStore, Pack: pack, Clock: c,
			Ledger: NewLedgerFacts(config.accountingStore, pack), Registry: registryFacts,
		},
	}, nil
}

func refundClaimRoutes(st *store.Store, pack *countrypack.Pack, c clock.Clock, facts paymentsmodule.RegistryFacts, ledger paymentsmodule.LedgerFacts) []server.Option {
	if st == nil {
		return nil
	}
	refunds := paymentsmodule.NewRefundClaimHandler(st, pack, c, facts, ledger)
	fundings := paymentsmodule.NewRefundFundingHandler(paymentsmodule.NewRefundFundingService(
		paymentsmodule.RefundFundingDeps{Store: st, Pack: pack, Clock: c}))
	return []server.Option{
		server.WithRoute(paymentsmodule.RefundClaimsPath, refunds),
		server.WithRoute(paymentsmodule.RefundClaimPath, refunds),
		server.WithRoute(paymentsmodule.RefundFundingsPath, fundings),
		server.WithRoute(paymentsmodule.RefundRiskScorePath, refunds),
		server.WithRoute(paymentsmodule.TaxpayerRefundClaimsPath, refunds),
		server.WithRoute(paymentsmodule.RefundInterestStatementsPath, refunds),
		server.WithRoute(paymentsmodule.RefundClaimWithdrawalPath, refunds),
		server.WithRoute(paymentsmodule.RefundClaimRecommendationPath, refunds),
		server.WithRoute(paymentsmodule.RefundClaimDecisionPath, refunds),
		server.WithRoute(paymentsmodule.RefundClaimInformationRequestsPath, refunds),
		server.WithRoute(paymentsmodule.RefundClaimInformationRequestResponsePath, refunds),
		server.WithRoute(paymentsmodule.RefundVerificationPath, refunds),
		server.WithRoute(paymentsmodule.RefundVerificationDecisionPath, refunds),
		server.WithRoute(paymentsmodule.RefundClaimVerificationOutcomePath, refunds),
		server.WithRoute(paymentsmodule.RefundClaimLaneOverridePath, refunds),
		server.WithRoute(paymentsmodule.EnrichmentAnswersPath, refunds),
	}
}

func payoutBatchService(st *store.Store, pack *countrypack.Pack, c clock.Clock,
	signer paymentsmodule.PayoutSigner, channel paymentsmodule.PayoutChannel,
) *paymentsmodule.PayoutBatchService {
	if st == nil || pack == nil || c == nil {
		return nil
	}
	return paymentsmodule.NewPayoutBatchService(paymentsmodule.PayoutBatchDeps{
		Store: st, Pack: pack, Clock: c, Signer: signer, Channel: channel,
	})
}

func payoutBatchRoutes(svc *paymentsmodule.PayoutBatchService) []server.Option {
	if svc == nil {
		return nil
	}
	handler := paymentsmodule.NewPayoutBatchHandler(svc)
	return []server.Option{
		server.WithRoute(paymentsmodule.PayoutBatchesPath, handler),
		server.WithRoute(paymentsmodule.PayoutBatchPath, handler),
		server.WithRoute(paymentsmodule.PayoutBatchWithdrawalPath, handler),
		server.WithRoute(paymentsmodule.PayoutBatchFilePath, handler),
		server.WithRoute(paymentsmodule.PayoutBatchSignaturePath, handler),
		server.WithRoute(paymentsmodule.PayoutBatchCancellationPath, handler),
	}
}

func payoutStatusFileRoutes(st *store.Store, pack *countrypack.Pack, c clock.Clock) []server.Option {
	if st == nil || pack == nil || c == nil {
		return nil
	}
	handler := paymentsmodule.NewPayoutStatusFileHandler(paymentsmodule.NewPayoutStatusService(
		paymentsmodule.PayoutStatusDeps{Store: st, Pack: pack, Clock: c}))
	return []server.Option{
		server.WithRoute(paymentsmodule.PayoutStatusFilesPath, handler),
	}
}

func payoutOutcomeRoutes(st *store.Store, pack *countrypack.Pack, c clock.Clock) []server.Option {
	if st == nil || pack == nil || c == nil {
		return nil
	}
	handler := paymentsmodule.NewPayoutOutcomeHandler(paymentsmodule.NewPayoutOutcomeService(
		paymentsmodule.PayoutStatusDeps{Store: st, Pack: pack, Clock: c}))
	return []server.Option{
		server.WithRoute(paymentsmodule.PayoutInstructionOutcomePath, handler),
	}
}

func circuitBreakerRoutes(st *store.Store, pack *countrypack.Pack, c clock.Clock) []server.Option {
	if st == nil {
		return nil
	}
	svc := paymentsmodule.NewCircuitBreakerService(paymentsmodule.CircuitBreakerDeps{
		Store: st, Pack: pack, Clock: c,
	})
	handler := paymentsmodule.NewCircuitBreakerHandler(svc)
	return []server.Option{
		server.WithRoute(paymentsmodule.RefundCircuitBreakersPath, handler),
		server.WithRoute(paymentsmodule.RefundCircuitBreakerLiftPath, handler),
		server.WithRoute(paymentsmodule.RefundCircuitBreakerLiftDecisionPath, handler),
	}
}

func touristClaimRoutes(st *store.Store, pack *countrypack.Pack, c clock.Clock, facts paymentsmodule.RegistryFacts) []server.Option {
	if st == nil {
		return nil
	}
	claims := paymentsmodule.NewTouristClaimHandler(st, pack, c, facts)
	border := paymentsmodule.NewBorderCheckHandler(st, pack, c)
	batches := paymentsmodule.NewTouristClaimBatchHandler(st, pack, c, facts)
	payouts := paymentsmodule.NewTouristPayoutHandler(st, pack, c)
	return []server.Option{
		server.WithRoute(paymentsmodule.TouristClaimsPath, claims),
		server.WithRoute(paymentsmodule.TouristClaimPath, claims),
		server.WithRoute(paymentsmodule.TouristClaimExitChecksPath, border),
		server.WithRoute(paymentsmodule.TouristClaimInspectionPath, border),
		server.WithRoute(paymentsmodule.TouristClaimPayoutPath, payouts),
		server.WithRoute(paymentsmodule.TouristClaimBatchesPath, batches),
		server.WithRoute(paymentsmodule.TouristClaimBatchPath, batches),
	}
}

func operatorReimbursementRoutes(st *store.Store, pack *countrypack.Pack, c clock.Clock) []server.Option {
	if st == nil || pack == nil || c == nil {
		return nil
	}
	handler := paymentsmodule.NewOperatorReimbursementHandler(st, pack, c)
	return []server.Option{
		server.WithRoute(paymentsmodule.OperatorReimbursementsPath, handler),
		server.WithRoute(paymentsmodule.OperatorReimbursementPath, handler),
		server.WithRoute(paymentsmodule.OperatorReimbursementClosurePath, handler),
	}
}

func withFilingReceiptVerification(st *store.Store, pack *countrypack.Pack, c clock.Clock) []server.Option {
	if st == nil {
		return nil
	}
	return []server.Option{server.WithPublicRoute(filing.ReceiptVerificationPath,
		filing.NewReceiptVerificationHandler(st, pack, c))}
}

// Routes is the complete handler set the service mounts: the country pack
// route, which needs no database, followed by the database-backed routes
// when services is not nil.
func Routes(pack *countrypack.Pack, services *Services) []server.Option {
	definitionsClock := clock.Clock(clock.RealClock{})
	if services != nil && services.Clock != nil {
		definitionsClock = services.Clock
	}
	definitions := filing.NewHandler(pack, definitionsClock)
	opts := []server.Option{
		server.WithRoute("/api/v1/pack", countrypack.NewHandler(pack)),
		server.WithRoute(filing.ReturnDefinitionsPath, definitions),
		server.WithRoute(filing.ReturnDefinitionsPath+"/", definitions),
	}
	opts = append(opts, cashOfficeRoutes(pack, services)...)
	opts = append(opts, counterPaymentRoutes(pack, services)...)
	opts = append(opts, depositSlipRoutes(pack, services)...)
	opts = append(opts, agencyClaimRoutes(pack, services)...)
	if services != nil {
		opts = append(opts,
			server.WithRoute(filing.DerivationComparisonsPath, filing.NewComparisonHandler(services.FilingStore)))
		if services.FilingStore != nil {
			c := services.Clock
			if c == nil {
				c = clock.RealClock{}
			}
			obligations := filing.NewObligationHandler(services.FilingStore, pack, c)
			receiptSigner := services.Signer
			if receiptSigner == nil {
				receiptSigner, _ = credential.NewSigner(pack)
			}
			filingSigner := FilingReceiptSigner(receiptSigner)
			requests := filing.NewRequestHandler(services.FilingStore, pack, c,
				filing.WithIntakeCorrectionApplier(
					paper.NewIntakeCorrectionApplier(pack, filingSigner)))
			returns := filing.NewReturnHandler(services.FilingStore, pack, c,
				filing.WithReceiptSigner(filingSigner),
				filing.WithReceiptDocumentRenderer(FilingReceiptDocumentRenderer(receiptSigner)))
			batches := filing.NewSubmissionBatchHandler(services.FilingStore, pack, c,
				filing.WithReceiptSigner(filingSigner))
			paperOptions := []paper.ServiceOption{
				paper.WithCaptureReviewAudit(captureReviewAudit(audit.NewWriter(c))),
				paper.WithReceiptSigner(filingSigner),
			}
			if len(services.FilingPaperOfficers) > 0 {
				paperOptions = append(paperOptions,
					paper.WithCaptureOfficers(services.FilingPaperOfficers))
			}
			paperReceipts := paper.NewHandler(services.FilingStore, pack, c, paperOptions...)
			deemed := filing.NewDeemedAssessmentHandler(services.FilingStore, pack, c)
			handoffs := filing.NewHandoffHandler(services.FilingStore, pack, c)
			clearances := filing.NewReviewClearanceHandler(services.FilingStore, pack, c)
			opts = append(opts,
				server.WithRoute(filing.DeemedAssessmentsPath, deemed),
				server.WithRoute(filing.DeemedAssessmentPath, deemed),
				server.WithRoute(filing.DeemedAssessmentSubmissionPath, deemed),
				server.WithRoute(filing.DeemedBaselinePath, deemed),
				server.WithRoute(filing.CancellationRequestsPath, requests),
				server.WithRoute(filing.DraftImportPath, returns),
				server.WithRoute(filing.ElectronicFilingWaiverRequestsPath, requests),
				server.WithRoute(filing.ExtensionRequestsPath, requests),
				server.WithRoute(filing.FilingPerformanceReportPath,
					filing.NewPerformanceReportHandler(services.FilingStore, pack, c)),
				server.WithRoute(filing.FilingRequestDecisionPath, requests),
				server.WithRoute(filing.FilingRequestMembersPath, requests),
				server.WithRoute(filing.FilingRequestsPath, requests),
				server.WithRoute(filing.FilingRequestWithdrawalPath, requests),
				server.WithRoute(filing.FilingWorkPath, requests),
				server.WithRoute(filing.GroupExtensionRequestsPath, requests),
				server.WithRoute(filing.LiabilityHandoffRetryPath, handoffs),
				server.WithRoute(filing.LiabilityHandoffsPath, handoffs),
				server.WithRoute(filing.NilReturnPath, returns),
				server.WithRoute(filing.ObligationReviewClearancesPath, clearances),
				server.WithRoute(filing.ObligationReturnsPath, returns),
				server.WithRoute(filing.ObligationsPath, obligations),
				server.WithRoute(paper.BarcodeDecodingPath, paperReceipts),
				server.WithRoute(paper.CaptureAttemptsPath, paperReceipts),
				server.WithRoute(paper.CaptureDiscrepanciesPath, paperReceipts),
				server.WithRoute(paper.CaptureResolutionPath, paperReceipts),
				server.WithRoute(paper.FilingReceiptPrintsPath, paperReceipts),
				server.WithRoute(paper.IntakeCorrectionsPath, paperReceipts),
				server.WithRoute(paper.PaperBatchAllocationRejectionsPath, paperReceipts),
				server.WithRoute(paper.PaperBatchConfirmationPath, paperReceipts),
				server.WithRoute(paper.PaperBatchDispatchPath, paperReceipts),
				server.WithRoute(paper.PaperBatchesPath, paperReceipts),
				server.WithRoute(paper.PaperBatchPath, paperReceipts),
				server.WithRoute(paper.PaperBatchReceiptPath, paperReceipts),
				server.WithRoute(paper.PaperDocumentDiscardPath, paperReceipts),
				server.WithRoute(paper.PaperDocumentsPath, paperReceipts),
				server.WithRoute(paper.PaperReceiptsPath, paperReceipts),
				server.WithRoute(paper.PrepopulatedReturnPrintsPath, paperReceipts),
				server.WithRoute(paper.PrepopulatedReturnsForObligationPath, paperReceipts),
				server.WithRoute(filing.ReattributionRequestsPath, requests),
				server.WithRoute(filing.RegistrationObligationsPath, obligations),
				server.WithRoute(filing.ReturnAmendmentsPath, returns),
				server.WithRoute(filing.ReturnAssessmentPath, returns),
				server.WithRoute(filing.ReturnComparisonPath, returns),
				server.WithRoute(filing.ReturnCorrectionsPath, returns),
				server.WithRoute(filing.ReturnDraftPath, returns),
				server.WithRoute(filing.ReturnPath, returns),
				server.WithRoute(filing.ReturnReceiptPath, returns),
				server.WithRoute(filing.ReturnReviewClearancesPath, clearances),
				server.WithRoute(filing.ReturnSubmissionBatchItemsPath, batches),
				server.WithRoute(filing.ReturnSubmissionBatchPath, batches),
				server.WithRoute(filing.ReturnSubmissionBatchesPath, batches),
				server.WithRoute(filing.ReturnSubmissionPath, returns),
				server.WithRoute(filing.ReturnValidationPath, returns),
				server.WithRoute(filing.ReturnVersionPath, returns),
				server.WithRoute(filing.ReturnVersionsPath, returns),
				server.WithRoute(filing.ReturnVersionWithdrawalPath, returns),
				server.WithRoute(filing.RevisionRequestsPath, requests),
				server.WithRoute(filing.ScheduleUploadPath, returns),
				server.WithRoute(filing.ScheduleUploadsPath, returns),
				server.WithRoute(filing.TaxpayerObligationsPath, obligations),
				server.WithRoute(filing.WaiverRequestsPath, requests),
			)
		}
		opts = append(opts, services.Routes...)
	}
	return opts
}

// NewHTTPServer wraps the router in the service's HTTP timeouts.
func NewHTTPServer(c clock.Clock, ready server.ReadinessChecker, logger *slog.Logger,
	resolver auth.Resolver, opts []server.Option) *http.Server {
	return &http.Server{
		Handler:           server.New(c, ready, logger, resolver, opts...),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
}

// BuildClearance configures the task-notice service used by the HTTP surface
// and the daily escalation job.
func BuildClearance(st *store.Store, pack *countrypack.Pack, c clock.Clock,
	logger *slog.Logger) *clearance.Service {
	return clearance.NewService(st, pack, c, clearance.WithLogger(logger))
}

// SyntheticPrincipalsEnabled reports whether the environment enables the
// synthetic principal table.
func SyntheticPrincipalsEnabled(getenv func(string) string) bool {
	return envOr(getenv, SyntheticPrincipalsEnv, "") == "enabled"
}

// DemoPrincipals maps opaque synthetic journey tokens to trusted principals.
// Callers supply only a token; roles, ownership identity and office scope come
// from this table.
func DemoPrincipals() map[string]auth.Principal {
	const profileScope = "/profile"
	principals := map[string]auth.Principal{
		"applicant-1": {
			ID:    domain.PrincipalID("principal-applicant-1"),
			Roles: []auth.Role{auth.RoleApplicant},
		},
		"applicant-2": {
			ID:    domain.PrincipalID("principal-applicant-2"),
			Roles: []auth.Role{auth.RoleApplicant},
		},
		"payments-maker": {
			ID:      "principal-payments-maker",
			Roles:   []auth.Role{paymentsmodule.RolePaymentsOfficer},
			Office:  "A",
			Offices: []auth.Office{"A"},
		},
		"payments-checker": {
			ID:      "principal-payments-checker",
			Roles:   []auth.Role{paymentsmodule.RolePaymentsOfficer},
			Office:  "A",
			Offices: []auth.Office{"A"},
		},
		"accounting-a": {
			ID:      "principal-accounting-a",
			Roles:   []auth.Role{"accounting_officer"},
			Office:  "A",
			Offices: []auth.Office{"A"},
		},
		"chief-accountant-a": {
			ID:      "principal-chief-accountant-a",
			Roles:   []auth.Role{"chief_accountant"},
			Office:  "A",
			Offices: []auth.Office{"A"},
		},
		"accounting-supervisor-a": {
			ID:      "principal-accounting-supervisor-a",
			Roles:   []auth.Role{"accounting_supervisor"},
			Office:  "A",
			Offices: []auth.Office{"A"},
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
		"capture-a": {
			ID:      domain.PrincipalID("principal-capture-a"),
			Roles:   []auth.Role{auth.Role(paper.RoleCaptureOfficer)},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
		},
		"capture-b": {
			ID:      domain.PrincipalID("principal-capture-b"),
			Roles:   []auth.Role{auth.Role(paper.RoleCaptureOfficer)},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
		},
		"capture-supervisor-a": {
			ID:     "principal-capture-supervisor-a",
			Roles:  []auth.Role{auth.Role(paper.RoleCaptureSupervisor)},
			Office: "A", Offices: []auth.Office{"A"},
		},
		"dispatch-a": {
			ID:      domain.PrincipalID("principal-dispatch-a"),
			Roles:   []auth.Role{auth.Role(paper.RoleDispatchOfficer)},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
		},
		"dispatch-b": {
			ID:      domain.PrincipalID("principal-dispatch-b"),
			Roles:   []auth.Role{auth.Role(paper.RoleDispatchOfficer)},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
		},
		"intake-a": {
			ID:      domain.PrincipalID("principal-intake-a"),
			Roles:   []auth.Role{auth.Role(paper.RoleIntakeOfficer)},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
		},
		"supervisor-a":   {ID: "principal-supervisor-a", Roles: []auth.Role{auth.RoleSupervisor}, Office: "A", Offices: []auth.Office{"A"}},
		"supervisor-b":   {ID: "principal-supervisor-b", Roles: []auth.Role{auth.RoleSupervisor}, Office: "B", Offices: []auth.Office{"B"}},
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
		"checker-b": {
			ID:      domain.PrincipalID("principal-checker-b"),
			Roles:   []auth.Role{auth.RoleChecker},
			Office:  auth.Office("B"),
			Offices: []auth.Office{"B"},
			Fields:  []string{profileScope},
		},
		"legal-officer": {
			ID:      domain.PrincipalID("principal-legal-officer"),
			Roles:   []auth.Role{auth.RoleLegalOfficer},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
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
	add := func(token string, office auth.Office, roles ...auth.Role) {
		p := auth.Principal{ID: domain.PrincipalID("principal-" + token), Roles: roles, Office: office}
		if office != "" {
			p.Offices = []auth.Office{office}
		}
		principals[token] = p
	}
	add("applicant-3", "", auth.RoleApplicant)
	add("applicant-4", "", auth.RoleApplicant)
	add("maker-a2", "A", auth.RoleMaker)
	add("checker-supervisor-a", "A", auth.RoleChecker, auth.RoleSupervisor)
	for _, suffix := range []string{"-a", "-b"} {
		add("payments-officer"+suffix, "A", paymentsmodule.RolePaymentsOfficer)
		add("refund-officer"+suffix, "A", paymentsmodule.RoleRefundOfficer)
		add("treasury-officer"+suffix, "A", "treasury_officer")
		add("till-supervisor"+suffix, "A", paymentsmodule.RoleTillSupervisor)
		add("refund-operator"+suffix, "A", paymentsmodule.RoleRefundOperator)
	}
	add("refund-officer-other-office", "B", paymentsmodule.RoleRefundOfficer)
	add("refund-approver-a", "A", paymentsmodule.RoleRefundApprover, "treasury_officer", paymentsmodule.RoleRefundOfficer)
	add("refund-approver-b", "A", paymentsmodule.RoleRefundApprover)
	add("cashier-a", "A", paymentsmodule.RoleCashier)
	add("customs-officer-a", "A", paymentsmodule.RoleCustomsOfficer)
	add("accounting-officer-b", "B", "accounting_officer")
	return principals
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

func validateFilingFinalReturn(pack *countrypack.Pack) error {
	if pack == nil {
		return nil
	}
	if pack.Filing.FinalReturn.DueIntervalDays != pack.DeregistrationDueInterval() {
		return fmt.Errorf("filing.finalReturn.dueIntervalDays disagrees with taxes.vat.finalReturnDueDays")
	}
	return nil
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
