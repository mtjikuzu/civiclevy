package api

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/textproto"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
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
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/filing/paper"
	"github.com/mtjikuzu/civiclevy/internal/migration"
	"github.com/mtjikuzu/civiclevy/internal/party"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/quality"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/server"
	simaudit "github.com/mtjikuzu/civiclevy/internal/simulated/audit"
	simulatedfiling "github.com/mtjikuzu/civiclevy/internal/simulated/filing"
	"github.com/mtjikuzu/civiclevy/internal/simulated/payments"
	"github.com/mtjikuzu/civiclevy/internal/statistics"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/taxpayer"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

type testAllocator struct {
	svc *taxpayer.Service
}

func (a testAllocator) ReserveTx(ctx context.Context, tx pgx.Tx, cmd registration.TINAllocation) (registration.TINRecord, error) {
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

type testEnv struct {
	databaseURL      string
	ledger, payments *store.Store
	db               *store.Store
	server           *server.Server
	pack             *countrypack.Pack
	clock            clock.Clock
}

// newTestEnv builds the real service wiring used by cmd/civiclevy over the
// real router, middleware chain and a fresh test database. The only injected
// credential source is the synthetic token table parsed from the readable page.
func newTestEnv(t *testing.T, tokens map[string]auth.Principal) *testEnv {
	t.Helper()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(now)
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	return newTestEnvWithPack(t, tokens, pack)
}

func newTestEnvWithPack(t *testing.T, tokens map[string]auth.Principal, pack *countrypack.Pack) *testEnv {
	t.Helper()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(now)
	base, st, accountingStore := apiStores(t)
	paymentsStore, err := wiring.OpenPaymentsStore(t.Context(), base)
	if err != nil {
		t.Fatalf("open Payments store: %v", err)
	}
	t.Cleanup(paymentsStore.Close)
	if err := paymentsStore.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatalf("apply Payments grants: %v", err)
	}
	filingStore, err := wiring.OpenFilingStore(t.Context(), base)
	if err != nil {
		t.Fatalf("open Filing store: %v", err)
	}
	t.Cleanup(filingStore.Close)
	jobHandler := accounting.NewJobHandler(accountingStore, c)
	paymentJobHandler := paymentsmodule.NewJobHandler(paymentsStore, c)
	paymentReportHandler := paymentsmodule.NewReportHandler(paymentsStore, pack, c)
	paymentInstructionHandler := paymentsmodule.NewInstructionHandler(paymentsStore, c)
	senderFamilyLedger := wiring.NewLedgerFacts(accountingStore, pack)
	senderFamilyHandler := paymentsmodule.NewSenderFamilyHandler(paymentsmodule.NewSenderFamilyService(
		paymentsmodule.SenderFamilyDeps{
			Store: paymentsStore, Clock: c, Ledger: senderFamilyLedger,
			PlanLedger: senderFamilyLedger, RefundLedger: senderFamilyLedger, Pack: pack,
		}))
	providerCallbackHandler := paymentsmodule.NewProviderCallbackHandler(paymentsStore, pack, c,
		map[string]string{"example_bank": "example-callback-key"})
	creditSweeps := accounting.NewCreditSweepHandler(accountingStore, pack, c)
	reports := accounting.NewReportHandler(accountingStore, pack, c)
	chargeRuns := accounting.NewChargeRunHandler(accountingStore, c)
	writer := audit.NewWriter(c)
	accountingService := accounting.NewRequests(accountingStore, pack, c)
	accountingRequests, err := accountingService.OfficerHandler()
	if err != nil {
		t.Fatal(err)
	}
	chart := accounting.NewChartHandler(accountingStore, pack, writer)
	periods := accounting.NewPeriodHandler(accountingStore, pack, writer)
	reconciliationRuns := accounting.NewReconciliationHandler(accountingStore, pack, c)
	bankStatements := accounting.NewBankStatementHandler(accountingStore, pack, c)
	partySvc := party.NewService(st, pack, writer, c)
	dupSvc := duplicate.NewService(st, pack, writer, c)
	migrationSvc := migration.NewService(st, pack, writer, c)
	signer, err := credential.NewSigner(pack)
	if err != nil {
		t.Fatal(err)
	}
	tinSvc := taxpayer.NewService(st, pack, writer, c)
	regSvc := registration.NewService(st, pack, dupSvc, testAllocator{svc: tinSvc}, writer, c,
		registration.WithFilingSimulation(simulatedfiling.NewLocalFilingSimulation()),
		registration.WithSuspensionFilingPort(simulatedfiling.NewLocalSuspensionFilingAdapter()))
	accountingService.SetExtensionAuthority(regSvc)
	registryFacts := wiring.NewRegistryFacts(regSvc)
	payoutAccounts := paymentsmodule.NewPayoutAccountService(paymentsmodule.PayoutAccountDeps{
		Store: paymentsStore, Pack: pack, Clock: c, Registry: registryFacts,
		StepUp: registration.NewOneTimeStepUpVerifier(regSvc), Writer: writer,
	})
	refundClaims := paymentsmodule.NewRefundClaimHandler(paymentsStore, pack, c, wiring.NewRegistryFacts(regSvc), wiring.NewLedgerFacts(accountingStore, pack))
	refundFundings := paymentsmodule.NewRefundFundingHandler(paymentsmodule.NewRefundFundingService(
		paymentsmodule.RefundFundingDeps{Store: paymentsStore, Pack: pack, Clock: c}))
	circuitBreakers := paymentsmodule.NewCircuitBreakerHandler(paymentsmodule.NewCircuitBreakerService(
		paymentsmodule.CircuitBreakerDeps{Store: paymentsStore, Pack: pack, Clock: c}))
	payoutSigner, err := wiring.NewSoftwarePayoutSigner("payout-test-key",
		make([]byte, ed25519.SeedSize))
	if err != nil {
		t.Fatal(err)
	}
	payoutChannel, err := wiring.NewFilePayoutChannel(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	payoutBatches := paymentsmodule.NewPayoutBatchHandler(paymentsmodule.NewPayoutBatchService(
		paymentsmodule.PayoutBatchDeps{
			Store: paymentsStore, Pack: pack, Clock: c,
			Signer: payoutSigner, Channel: payoutChannel,
		}))
	payoutStatusFiles := paymentsmodule.NewPayoutStatusFileHandler(
		paymentsmodule.NewPayoutStatusService(paymentsmodule.PayoutStatusDeps{
			Store: paymentsStore, Pack: pack, Clock: c,
		}))
	payoutOutcomes := paymentsmodule.NewPayoutOutcomeHandler(
		paymentsmodule.NewPayoutOutcomeService(paymentsmodule.PayoutStatusDeps{
			Store: paymentsStore, Pack: pack, Clock: c,
		}))
	touristClaims := paymentsmodule.NewTouristClaimHandler(paymentsStore, pack, c, wiring.NewRegistryFacts(regSvc))
	touristBatches := paymentsmodule.NewTouristClaimBatchHandler(paymentsStore, pack, c, wiring.NewRegistryFacts(regSvc))
	borderChecks := paymentsmodule.NewBorderCheckHandler(paymentsStore, pack, c)
	touristPayouts := paymentsmodule.NewTouristPayoutHandler(paymentsStore, pack, c)
	operatorReimbursements := paymentsmodule.NewOperatorReimbursementHandler(paymentsStore, pack, c)
	payoutAccountHandler := paymentsmodule.NewPayoutAccountHandler(payoutAccounts)
	paymentOrderHandler := paymentsmodule.NewPaymentOrderHandler(paymentsStore, pack, c,
		wiring.NewRegistryFacts(regSvc), paymentsmodule.WithPaymentInitiator(paymentsmodule.LocalPaymentInitiator{}))
	paymentReferenceHandler := paymentsmodule.NewPaymentReferenceHandler(paymentsStore, pack, c,
		wiring.NewRegistryFacts(regSvc))
	paymentHealthHandler := paymentsmodule.NewPaymentHealthHandler(paymentsStore, pack, c,
		wiring.NewLedgerFacts(accountingStore, pack))
	paymentHandler := paymentsmodule.NewPaymentHandler(paymentsmodule.NewPaymentService(
		paymentsmodule.PaymentDeps{Store: paymentsStore, Pack: pack, Clock: c}))
	paymentReceiptHandler := paymentsmodule.NewPaymentReceiptHandler(
		paymentsmodule.NewPaymentReceiptService(paymentsmodule.PaymentReceiptDeps{
			Store: paymentsStore, Pack: pack, Clock: c,
			Signer:    wiring.PaymentReceiptSigner(signer),
			Renderer:  wiring.PaymentReceiptDocumentRenderer(signer),
			Taxpayers: wiring.PaymentReceiptTaxpayers(registryFacts),
		}))
	unmatchedBankLinesHandler := paymentsmodule.NewUnmatchedBankLinesHandler(paymentsStore, pack, c,
		registryFacts)
	chequeHandler := paymentsmodule.NewChequeHandler(paymentsmodule.NewChequeService(
		paymentsmodule.ChequeDeps{Store: paymentsStore, Pack: pack, Clock: c}))
	planSimulations := paymentsmodule.NewPlanSimulationService(paymentsmodule.PlanSimulationDeps{
		Pack: pack, Clock: c, Ledger: wiring.NewLedgerFacts(accountingStore, pack),
		Filing: wiring.NewFilingFacts(filingStore), Registry: registryFacts,
	})
	planSimulationHandler := paymentsmodule.NewPlanSimulationHandler(planSimulations)
	refundOperators := paymentsmodule.NewRefundOperatorService(paymentsmodule.RefundOperatorDeps{
		Store: paymentsStore, Pack: pack, Clock: c, Writer: writer,
	})
	refundOperatorHandler := paymentsmodule.NewRefundOperatorHandler(refundOperators)
	planService := paymentsmodule.NewPlanService(paymentsmodule.PlanDeps{
		Store: paymentsStore, Pack: pack, Clock: c,
		Ledger: wiring.NewLedgerFacts(accountingStore, pack),
		Filing: wiring.NewFilingFacts(filingStore), Registry: registryFacts,
	})
	planHandler := paymentsmodule.NewPlanHandler(planService)
	regHandler := registration.NewHandler(regSvc)
	accountScope := wiring.AccountScope(regSvc.AccountScopeForService)
	accountOffice := wiring.AccountOffice(regSvc, nil)
	accounts := accounting.NewAccountHandler(accountingStore, pack, c, accountScope, accountOffice)
	statementIssues := accounting.NewStatementIssueHandler(accountingStore, pack, c, accountScope, accountOffice, signer)
	timelineSvc := audit.NewTimelineService(st, writer, c)
	deliveryHandler := delivery.NewHandler(delivery.NewDispatcher(st, c, delivery.DefaultConfig(), nil))
	resolver := auth.NewSyntheticResolver(tokens)
	definitions := filing.NewHandler(pack, c)
	obligations := filing.NewObligationHandler(st, pack, c)
	returns := filing.NewReturnHandler(st, pack, c,
		filing.WithReceiptSigner(wiring.FilingReceiptSigner(signer)),
		filing.WithReceiptDocumentRenderer(wiring.FilingReceiptDocumentRenderer(signer)))
	batches := filing.NewSubmissionBatchHandler(st, pack, c,
		filing.WithReceiptSigner(wiring.FilingReceiptSigner(signer)))
	filingSigner := wiring.FilingReceiptSigner(signer)
	requests := filing.NewRequestHandler(st, pack, c,
		filing.WithIntakeCorrectionApplier(
			paper.NewIntakeCorrectionApplier(pack, filingSigner)))
	paperReceipts := paper.NewHandler(st, pack, c,
		paper.WithReceiptSigner(filingSigner))
	deemed := filing.NewDeemedAssessmentHandler(st, pack, c)
	handoffs := filing.NewHandoffHandler(st, pack, c)
	clearances := filing.NewReviewClearanceHandler(st, pack, c)
	options := []server.Option{
		server.WithRoute(accounting.RequestsPath, accountingRequests),
		server.WithRoute(accounting.AdjustmentsPath, accountingRequests),
		server.WithRoute(accounting.PaymentExtensionsPath, accountingRequests),
		server.WithRoute(accounting.PenaltiesPath, accountingRequests),
		server.WithRoute(accounting.WaiversPath, accountingRequests),
		server.WithRoute(accounting.WriteOffsPath, accountingRequests),
		server.WithRoute(accounting.ReinstatementsPath, accountingRequests),
		server.WithRoute(accounting.WorkPath, accountingRequests),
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
		server.WithRoute(accounting.RevenueBudgetsPath, accountingRequests),
		server.WithRoute(accounting.RevenueBudgetPath, accountingRequests),
		server.WithRoute(accounting.BudgetExecutionPath, accountingRequests),
		server.WithRoute(accounting.ReportsPath, reports),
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
		server.WithRoute(accounting.PeriodPath, periods),
		server.WithRoute(accounting.TrialBalancePath, periods),
		server.WithRoute(accounting.ReconciliationRunsPath, reconciliationRuns),
		server.WithRoute(accounting.ImportPath, accounting.NewImportHandler(accountingStore, c)),
		server.WithRoute(accounting.JobsPath, jobHandler),
		server.WithRoute(accounting.JobsPath+"/", jobHandler),
		server.WithRoute(paymentsmodule.JobsPath, paymentJobHandler),
		server.WithRoute(paymentsmodule.JobsPath+"/", paymentJobHandler),
		server.WithRoute(paymentsmodule.RefundClaimsPath, refundClaims),
		server.WithRoute(paymentsmodule.RefundClaimPath, refundClaims),
		server.WithRoute(paymentsmodule.RefundFundingsPath, refundFundings),
		server.WithRoute(paymentsmodule.RefundRiskScorePath, refundClaims),
		server.WithRoute(paymentsmodule.TaxpayerRefundClaimsPath, refundClaims),
		server.WithRoute(paymentsmodule.RefundClaimWithdrawalPath, refundClaims),
		server.WithRoute(paymentsmodule.RefundClaimRecommendationPath, refundClaims),
		server.WithRoute(paymentsmodule.RefundClaimDecisionPath, refundClaims),
		server.WithRoute(paymentsmodule.RefundClaimInformationRequestsPath, refundClaims),
		server.WithRoute(paymentsmodule.RefundClaimInformationRequestResponsePath, refundClaims),
		server.WithRoute(paymentsmodule.RefundVerificationPath, refundClaims),
		server.WithRoute(paymentsmodule.RefundVerificationDecisionPath, refundClaims),
		server.WithRoute(paymentsmodule.RefundClaimVerificationOutcomePath, refundClaims),
		server.WithRoute(paymentsmodule.RefundClaimLaneOverridePath, refundClaims),
		server.WithRoute(paymentsmodule.RefundCircuitBreakersPath, circuitBreakers),
		server.WithRoute(paymentsmodule.RefundCircuitBreakerLiftPath, circuitBreakers),
		server.WithRoute(paymentsmodule.RefundCircuitBreakerLiftDecisionPath, circuitBreakers),
		server.WithRoute(paymentsmodule.EnrichmentAnswersPath, refundClaims),
		server.WithRoute(paymentsmodule.PayoutBatchesPath, payoutBatches),
		server.WithRoute(paymentsmodule.PayoutBatchPath, payoutBatches),
		server.WithRoute(paymentsmodule.PayoutBatchWithdrawalPath, payoutBatches),
		server.WithRoute(paymentsmodule.PayoutBatchFilePath, payoutBatches),
		server.WithRoute(paymentsmodule.PayoutBatchSignaturePath, payoutBatches),
		server.WithRoute(paymentsmodule.PayoutBatchCancellationPath, payoutBatches),
		server.WithRoute(paymentsmodule.PayoutStatusFilesPath, payoutStatusFiles),
		server.WithRoute(paymentsmodule.PayoutInstructionOutcomePath, payoutOutcomes),
		server.WithRoute(paymentsmodule.TouristClaimsPath, touristClaims),
		server.WithRoute(paymentsmodule.TouristClaimPath, touristClaims),
		server.WithRoute(paymentsmodule.TouristClaimBatchesPath, touristBatches),
		server.WithRoute(paymentsmodule.TouristClaimBatchPath, touristBatches),
		server.WithRoute(paymentsmodule.TouristClaimExitChecksPath, borderChecks),
		server.WithRoute(paymentsmodule.TouristClaimInspectionPath, borderChecks),
		server.WithRoute(paymentsmodule.TouristClaimPayoutPath, touristPayouts),
		server.WithRoute(paymentsmodule.OperatorReimbursementsPath, operatorReimbursements),
		server.WithRoute(paymentsmodule.OperatorReimbursementPath, operatorReimbursements),
		server.WithRoute(paymentsmodule.OperatorReimbursementClosurePath, operatorReimbursements),
		server.WithRoute(paymentsmodule.PayoutAccountsPath, payoutAccountHandler),
		server.WithRoute(paymentsmodule.PayoutAccountPath, payoutAccountHandler),
		server.WithRoute(paymentsmodule.PayoutAccountDisputePath, payoutAccountHandler),
		server.WithRoute(paymentsmodule.PayoutAccountSuspensionLiftPath, payoutAccountHandler),
		server.WithRoute(paymentsmodule.PayoutAccountVerificationPath, payoutAccountHandler),
		server.WithRoute(paymentsmodule.PayoutAccountThirdPartyApprovalPath, payoutAccountHandler),
		server.WithRoute(paymentsmodule.PayoutAccountLinksPath, payoutAccountHandler),
		server.WithRoute(paymentsmodule.PayoutAccountLinkApprovalPath, payoutAccountHandler),
		server.WithRoute(paymentsmodule.TaxpayerPayoutAccountsPath, payoutAccountHandler),
		server.WithRoute(paymentsmodule.PaymentOrdersPath, paymentOrderHandler),
		server.WithRoute(paymentsmodule.PaymentOrderPaymentPath, paymentOrderHandler),
		server.WithRoute(paymentsmodule.PaymentOrderInitiationsPath, paymentOrderHandler),
		server.WithRoute(paymentsmodule.PaymentOrderCancellationPath, paymentOrderHandler),
		server.WithRoute(paymentsmodule.PaymentPath, paymentHandler),
		server.WithRoute(paymentsmodule.PaymentCancellationPath, paymentHandler),
		server.WithRoute(paymentsmodule.PaymentProblemReportPath, paymentHandler),
		server.WithRoute(paymentsmodule.PaymentChannelsPath,
			paymentsmodule.NewPaymentChannelHandler(pack, c)),
		server.WithRoute(paymentsmodule.PaymentReceiptPath, paymentReceiptHandler),
		server.WithRoute(paymentsmodule.PaymentReceiptCopiesPath, paymentReceiptHandler),
		server.WithPublicRoute(paymentsmodule.PaymentReceiptVerificationPath, paymentReceiptHandler),
		server.WithRoute(paymentsmodule.UnmatchedBankLinesPath, unmatchedBankLinesHandler),
		server.WithRoute(paymentsmodule.ChequesPath, chequeHandler),
		server.WithRoute(paymentsmodule.ChequePath, chequeHandler),
		server.WithRoute(paymentsmodule.ChequeDishonourPath, chequeHandler),
		server.WithRoute(paymentsmodule.PaymentOrderPath, paymentOrderHandler),
		server.WithRoute(paymentsmodule.AccountPaymentOrdersPath, paymentOrderHandler),
		server.WithPublicRoute(paymentsmodule.PaymentReferencePath, paymentReferenceHandler),
		server.WithRoute(paymentsmodule.PaymentHealthPath, paymentHealthHandler),
		server.WithRoute(paymentsmodule.PlanSimulationsPath, planSimulationHandler),
		server.WithRoute(paymentsmodule.RefundOperatorsPath, refundOperatorHandler),
		server.WithRoute(paymentsmodule.RefundOperatorPath, refundOperatorHandler),
		server.WithRoute(paymentsmodule.PlansPath, planHandler),
		server.WithRoute(paymentsmodule.TaxpayerPlansPath, planHandler),
		server.WithRoute(paymentsmodule.PlanPath, planHandler),
		server.WithRoute(paymentsmodule.PlanSubmissionPath, planHandler),
		server.WithRoute(paymentsmodule.PlanDecisionPath, planHandler),
		server.WithRoute(paymentsmodule.PlanWithdrawalPath, planHandler),
		server.WithRoute(paymentsmodule.PlanTerminationsPath, planHandler),
		server.WithRoute(paymentsmodule.PlanTerminationDecisionPath, planHandler),
		server.WithRoute(paymentsmodule.ReportsPath, paymentReportHandler),
		server.WithRoute(paymentsmodule.InstructionsPath, paymentInstructionHandler),
		server.WithRoute(paymentsmodule.SenderFamiliesPath, senderFamilyHandler),
		server.WithRoute(paymentsmodule.SenderFamilyAdoptionsPath, senderFamilyHandler),
		server.WithRoute(paymentsmodule.SenderFamilyTakeoverPath, senderFamilyHandler),
		server.WithPublicRoute(paymentsmodule.ProviderCallbacksPath, providerCallbackHandler),
		server.WithRoute(accounting.CreditSweepsPath, creditSweeps),
		server.WithRoute(accounting.CreditSweepsPath+"/", creditSweeps),
		server.WithRoute(accounting.ChargeRunsPath, chargeRuns),
		server.WithRoute(accounting.ChargeRunsPath+"/", chargeRuns),
		server.WithRoute(delivery.Path, deliveryHandler),
		server.WithRoute(simaudit.Path, simaudit.NewHandler(nil, c, pack.Currency, pack.FractionalDigits, "")),
		server.WithRoute(payments.Path, payments.NewHandler(nil, c, pack.FractionalDigits, "", wiring.EnqueueSimulatedPayment)),
		server.WithRoute(delivery.Path+"/", deliveryHandler),
		server.WithRoute(filing.ReturnDefinitionsPath, definitions),
		server.WithRoute(filing.ReturnDefinitionsPath+"/", definitions),
		server.WithRoute(filing.ObligationsPath, obligations),
		server.WithRoute(filing.RegistrationObligationsPath, obligations),
		server.WithRoute(filing.TaxpayerObligationsPath, obligations),
		server.WithRoute(filing.CancellationRequestsPath, requests),
		server.WithRoute(filing.ReattributionRequestsPath, requests),
		server.WithRoute(filing.RevisionRequestsPath, requests),
		server.WithRoute(filing.DraftImportPath, returns),
		server.WithRoute(filing.ElectronicFilingWaiverRequestsPath, requests),
		server.WithRoute(filing.ScheduleUploadPath, returns),
		server.WithRoute(filing.ScheduleUploadsPath, returns),
		server.WithRoute(filing.WaiverRequestsPath, requests),
		server.WithRoute(filing.ExtensionRequestsPath, requests),
		server.WithRoute(filing.FilingPerformanceReportPath,
			filing.NewPerformanceReportHandler(st, pack, c)),
		server.WithRoute(filing.FilingRequestDecisionPath, requests),
		server.WithRoute(filing.FilingRequestMembersPath, requests),
		server.WithRoute(filing.FilingRequestsPath, requests),
		server.WithRoute(filing.FilingRequestWithdrawalPath, requests),
		server.WithRoute(filing.FilingWorkPath, requests),
		server.WithRoute(filing.GroupExtensionRequestsPath, requests),
		server.WithRoute(filing.LiabilityHandoffRetryPath, handoffs),
		server.WithRoute(filing.LiabilityHandoffsPath, handoffs),
		server.WithRoute(filing.ObligationReviewClearancesPath, clearances),
		server.WithRoute(filing.ObligationReturnsPath, returns),
		server.WithRoute(paper.BarcodeDecodingPath, paperReceipts),
		server.WithRoute(paper.FilingReceiptPrintsPath, paperReceipts),
		server.WithRoute(paper.IntakeCorrectionsPath, paperReceipts),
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
		server.WithRoute(filing.ReturnAssessmentPath, returns),
		server.WithRoute(filing.ReturnAmendmentsPath, returns),
		server.WithRoute(filing.ReturnDraftPath, returns),
		server.WithRoute(filing.ReturnPath, returns),
		server.WithRoute(filing.ReturnSubmissionBatchItemsPath, batches),
		server.WithRoute(filing.ReturnSubmissionBatchPath, batches),
		server.WithRoute(filing.ReturnSubmissionBatchesPath, batches),
		server.WithRoute(filing.ReturnSubmissionPath, returns),
		server.WithRoute(filing.ReturnValidationPath, returns),
		server.WithRoute(filing.ReturnVersionPath, returns),
		server.WithRoute(filing.ReturnReceiptPath, returns),
		server.WithRoute(filing.ReturnReviewClearancesPath, clearances),
		server.WithRoute(filing.ReturnVersionWithdrawalPath, returns),
		server.WithRoute(filing.ReturnVersionsPath, returns),
		server.WithRoute(filing.DerivationComparisonsPath, filing.NewComparisonHandler(nil)),
		server.WithRoute(filing.DeemedAssessmentsPath, deemed),
		server.WithRoute(filing.DeemedAssessmentPath, deemed),
		server.WithRoute(filing.DeemedAssessmentSubmissionPath, deemed),
		server.WithRoute(filing.DeemedBaselinePath, deemed),
		server.WithRoute("/api/v1/pack", countrypack.NewHandler(pack)),
		server.WithPublicRoute(taxpayer.ValidityPath, taxpayer.NewValidityHandler(tinSvc, signer)),
		server.WithPublicRoute(filing.ReceiptVerificationPath,
			filing.NewReceiptVerificationHandler(st, pack, c)),
		server.WithRoute("/api/v1/audit/", audit.NewTimelineHandler(timelineSvc)),
		server.WithRoute("/api/v1/task-notices/", clearance.NewHandler(clearance.NewService(st, pack, c))),
		server.WithRoute("/api/v1/parties/", party.NewHandler(partySvc)),
		server.WithRoute(statistics.Path, statistics.NewHandler(statistics.NewService(st, pack, c))),
		server.WithRoute(quality.Path, quality.NewHandler(quality.NewService(st, pack, writer))),
		server.WithRoute("/api/v1/migrations/", migration.NewHandler(migrationSvc)),
		server.WithRoute("/api/v1/registrations/", regHandler),
		server.WithRoute("/api/v1/taxpayers/", regHandler),
		server.WithRoute("/api/v1/profile", regHandler),
		server.WithRoute("/api/v1/", regHandler),
	}
	if pack.CashOfficeEnabled() {
		depositSlips := paymentsmodule.NewDepositSlipHandler(
			paymentsmodule.NewDepositSlipService(paymentsmodule.DepositSlipDeps{
				Store: paymentsStore, Pack: pack, Clock: c,
			}))
		tillHandler := paymentsmodule.NewTillHandler(paymentsmodule.NewTillService(
			paymentsmodule.TillDeps{Store: paymentsStore, Pack: pack, Clock: c}))
		options = append(options,
			server.WithRoute(paymentsmodule.TillsPath, tillHandler),
			server.WithRoute(paymentsmodule.TillSessionsPath, tillHandler),
			server.WithRoute(paymentsmodule.TillSessionOpeningPath, tillHandler),
			server.WithRoute(paymentsmodule.TillSessionSuspensionPath, tillHandler),
			server.WithRoute(paymentsmodule.TillSessionResumptionPath, tillHandler),
			server.WithRoute(paymentsmodule.TillSessionClosePath, tillHandler),
			server.WithRoute(paymentsmodule.TillSessionReconciliationPath, tillHandler),
			server.WithRoute(paymentsmodule.TillSessionPath, tillHandler),
			server.WithRoute(paymentsmodule.CashOfficePaymentsPath,
				paymentsmodule.NewCashOfficeHandler(paymentsStore, pack, c)),
			server.WithRoute(paymentsmodule.CounterPaymentsPath,
				paymentsmodule.NewCounterPaymentHandler(
					paymentsmodule.NewCounterPaymentService(paymentsmodule.CounterPaymentDeps{
						Store: paymentsStore, Pack: pack, Clock: c,
					}))),
			server.WithRoute(paymentsmodule.DepositSlipsPath, depositSlips),
			server.WithRoute(paymentsmodule.DepositSlipDecisionPath, depositSlips),
			server.WithRoute(paymentsmodule.DepositSlipBankReceiptPath, depositSlips),
			server.WithRoute(paymentsmodule.CashOfficeDayClosePath, depositSlips))
	}
	if pack.AgencyOffsetsEnabled() {
		agencyClaims := paymentsmodule.NewAgencyClaimHandler(
			paymentsmodule.NewAgencyClaimService(paymentsmodule.AgencyClaimDeps{
				Store: paymentsStore, Pack: pack, Clock: c,
			}))
		options = append(options,
			server.WithRoute(paymentsmodule.AgencyClaimsPath, agencyClaims),
			server.WithRoute(paymentsmodule.AgencyClaimPath, agencyClaims),
			server.WithRoute(paymentsmodule.AgencyClaimDecisionPath, agencyClaims))
	}
	srv := server.New(
		c,
		server.ReadinessFunc(func(context.Context) error { return nil }),
		slog.New(slog.DiscardHandler),
		resolver,
		options...,
	)
	return &testEnv{databaseURL: base, db: st, ledger: accountingStore, payments: paymentsStore, server: srv, pack: pack, clock: c}
}

func asMap(t *testing.T, value any) map[string]any {
	t.Helper()
	switch typed := value.(type) {
	case map[string]any:
		return typed
	case map[any]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			text, ok := key.(string)
			if !ok {
				t.Fatalf("map key %T is not a string", key)
			}
			out[text] = item
		}
		return out
	default:
		t.Fatalf("value %T is not a map", value)
		return nil
	}
}

func asSlice(t *testing.T, value any) []any {
	t.Helper()
	items, ok := value.([]any)
	if !ok {
		t.Fatalf("value %T is not a slice", value)
	}
	return items
}

func asString(t *testing.T, value any) string {
	t.Helper()
	text, ok := value.(string)
	if !ok {
		t.Fatalf("value %T is not a string", value)
	}
	return text
}

func asBool(t *testing.T, value any) bool {
	t.Helper()
	flag, ok := value.(bool)
	if !ok {
		t.Fatalf("value %T is not a bool", value)
	}
	return flag
}

func stringList(t *testing.T, value any) []string {
	t.Helper()
	if value == nil {
		return nil
	}
	items := asSlice(t, value)
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, asString(t, item))
	}
	return out
}

func sortedCopy(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	left, right := sortedCopy(a), sortedCopy(b)
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

var pathParamPattern = regexp.MustCompile(`\{[^}]+\}`)

func normalizePath(path string) string {
	return pathParamPattern.ReplaceAllString(path, "{}")
}

func pathParams(path string) []string {
	matches := pathParamPattern.FindAllString(path, -1)
	out := make([]string, 0, len(matches))
	for _, match := range matches {
		out = append(out, strings.TrimSuffix(strings.TrimPrefix(match, "{"), "}"))
	}
	return out
}

type specOperation struct {
	Method   string
	Path     string
	OpID     string
	PathItem map[string]any
	Op       map[string]any
	Spec     map[string]any
}

func extractSpecOperations(t *testing.T, spec map[string]any) map[string]specOperation {
	t.Helper()
	paths := asMap(t, spec["paths"])
	out := make(map[string]specOperation)
	for path, rawItem := range paths {
		item := asMap(t, rawItem)
		for _, method := range []string{"get", "post", "put", "head", "delete", "patch"} {
			rawOp, exists := item[method]
			if !exists {
				continue
			}
			op := asMap(t, rawOp)
			key := strings.ToUpper(method) + " " + normalizePath(path)
			if _, duplicate := out[key]; duplicate {
				t.Fatalf("duplicate operation path/method %s", key)
			}
			opID := asString(t, op["operationId"])
			out[key] = specOperation{
				Method: strings.ToUpper(method), Path: path, OpID: opID,
				PathItem: item, Op: op, Spec: spec,
			}
		}
	}
	return out
}

func resolveLocalRef(t *testing.T, spec map[string]any, ref string) any {
	t.Helper()
	if !strings.HasPrefix(ref, "#/") {
		t.Fatalf("unsupported non-local ref %q", ref)
	}
	var current any = spec
	for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		node, ok := asMap(t, current)[part]
		if !ok {
			t.Fatalf("unresolved local ref %q at segment %q", ref, part)
		}
		current = node
	}
	return current
}

func checkLocalRefs(t *testing.T, spec map[string]any, value any, trail string) {
	t.Helper()
	switch typed := value.(type) {
	case map[string]any:
		if ref, ok := typed["$ref"].(string); ok {
			_ = resolveLocalRef(t, spec, ref)
		}
		for key, item := range typed {
			checkLocalRefs(t, spec, item, trail+"/"+key)
		}
	case []any:
		for index, item := range typed {
			checkLocalRefs(t, spec, item, fmt.Sprintf("%s/%d", trail, index))
		}
	}
}

func operationParameters(t *testing.T, spec map[string]any, op specOperation) []map[string]any {
	t.Helper()
	var out []map[string]any
	appendList := func(raw any) {
		if raw == nil {
			return
		}
		for _, item := range asSlice(t, raw) {
			param := resolveParameter(t, spec, asMap(t, item))
			out = append(out, param)
		}
	}
	appendList(op.PathItem["parameters"])
	appendList(op.Op["parameters"])
	return out
}

func resolveParameter(t *testing.T, spec, param map[string]any) map[string]any {
	t.Helper()
	if ref, ok := param["$ref"].(string); ok {
		return asMap(t, resolveLocalRef(t, spec, ref))
	}
	return param
}

func operationHasExample(t *testing.T, spec map[string]any, value any) bool {
	t.Helper()
	switch typed := value.(type) {
	case map[string]any:
		return mapHasExample(t, spec, typed)
	case []any:
		return anyHasExample(t, spec, typed)
	}
	return false
}

func mapHasExample(t *testing.T, spec, typed map[string]any) bool {
	t.Helper()
	if ref, ok := typed["$ref"].(string); ok {
		_ = resolveLocalRef(t, spec, ref)
	}
	if _, ok := typed["example"]; ok {
		return true
	}
	if examples, ok := typed["examples"]; ok && examplesNonEmpty(examples) {
		return true
	}
	for _, item := range typed {
		if operationHasExample(t, spec, item) {
			return true
		}
	}
	return false
}

func examplesNonEmpty(examples any) bool {
	if list, ok := examples.([]any); ok {
		return len(list) > 0
	}
	if entries, ok := examples.(map[string]any); ok {
		return len(entries) > 0
	}
	return false
}

func anyHasExample(t *testing.T, spec map[string]any, typed []any) bool {
	t.Helper()
	for _, item := range typed {
		if operationHasExample(t, spec, item) {
			return true
		}
	}
	return false
}

func requestExampleValues(t *testing.T, spec map[string]any, op specOperation) []any {
	t.Helper()
	body, ok := op.Op["requestBody"]
	if !ok {
		return nil
	}
	bodyMap := asMap(t, body)
	if ref, ok := bodyMap["$ref"].(string); ok {
		bodyMap = asMap(t, resolveLocalRef(t, spec, ref))
	}
	content, ok := bodyMap["content"]
	if !ok {
		return nil
	}
	media := asMap(t, asMap(t, content)["application/json"])
	return exampleValuesFromMedia(t, spec, media)
}

func exampleValuesFromMedia(t *testing.T, spec, media map[string]any) []any {
	t.Helper()
	var out []any
	if example, ok := media["example"]; ok {
		out = append(out, example)
	}
	if rawExamples, ok := media["examples"]; ok {
		examples := asMap(t, rawExamples)
		keys := make([]string, 0, len(examples))
		for key := range examples {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			entry := asMap(t, examples[key])
			if ref, ok := entry["$ref"].(string); ok {
				entry = asMap(t, resolveLocalRef(t, spec, ref))
			}
			if value, ok := entry["value"]; ok {
				out = append(out, value)
			}
		}
	}
	return out
}

func normalizeJSON(t *testing.T, value any) any {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal JSON: %v", err)
	}
	var out any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("unmarshal JSON: %v", err)
	}
	return out
}

func jsonEqual(t *testing.T, left, right any) bool {
	t.Helper()
	return reflect.DeepEqual(normalizeJSON(t, left), normalizeJSON(t, right))
}

func collectJSONFields(typ reflect.Type, out map[string]reflect.StructField) {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct {
		return
	}
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if field.Anonymous {
			collectJSONFields(field.Type, out)
			continue
		}
		tag := field.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if name == "" {
			name = field.Name
		}
		out[name] = field
	}
}

func jsonFieldNames(typ reflect.Type) []string {
	fields := make(map[string]reflect.StructField)
	collectJSONFields(typ, fields)
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func requiredJSONFields(typ reflect.Type) []string {
	fields := make(map[string]reflect.StructField)
	collectJSONFields(typ, fields)
	var required []string
	for name, field := range fields {
		tag := field.Tag.Get("json")
		options := ""
		if parts := strings.Split(tag, ","); len(parts) > 1 {
			options = parts[1]
		}
		if strings.Contains(","+options+",", ",omitempty,") {
			continue
		}
		required = append(required, name)
	}
	sort.Strings(required)
	return required
}

func methodParamType(ptrType reflect.Type, method string, index int) reflect.Type {
	m, ok := ptrType.MethodByName(method)
	if !ok {
		panic("missing method " + method)
	}
	return m.Type.In(index)
}

var guideTokenRowPattern = regexp.MustCompile(`^\|\s*([^|]+)\s*\|\s*([^|]+)\s*\|\s*([^|]+)\s*\|\s*([^|]+)\s*\|\s*([^|]+)\s*\|$`)

func parseGuideTokens(t *testing.T, guide string) (map[string]auth.Principal, map[string]bool) {
	t.Helper()
	tokens := make(map[string]auth.Principal)
	tableTokens := make(map[string]bool)
	for _, line := range strings.Split(guide, "\n") {
		match := guideTokenRowPattern.FindStringSubmatch(strings.TrimSpace(line))
		if match == nil {
			continue
		}
		token := strings.TrimSpace(match[1])
		if token == "Token" || strings.HasPrefix(token, "---") {
			continue
		}
		principalID := strings.TrimSpace(match[2])
		if !strings.HasPrefix(principalID, "principal-") {
			continue
		}
		roles := parseRoleList(t, match[3])
		office := parseOptionalCell(match[4])
		offices := parseOfficeList(match[5])
		tokens[token] = auth.Principal{
			ID:      domain.PrincipalID(principalID),
			Roles:   roles,
			Office:  auth.Office(office),
			Offices: offices,
		}
		tableTokens[token] = true
	}
	if len(tokens) == 0 {
		t.Fatal("guide contains no synthetic token table rows")
	}
	return tokens, tableTokens
}

func parseRoleList(t *testing.T, raw string) []auth.Role {
	t.Helper()
	cell := parseOptionalCell(raw)
	if cell == "" {
		return nil
	}
	parts := strings.Split(cell, ",")
	out := make([]auth.Role, 0, len(parts))
	for _, part := range parts {
		role := strings.TrimSpace(part)
		if role != "" {
			out = append(out, auth.Role(role))
		}
	}
	return out
}

func parseOptionalCell(raw string) string {
	value := strings.TrimSpace(raw)
	if value == "-" {
		return ""
	}
	return value
}

func parseOfficeList(raw string) []auth.Office {
	cell := parseOptionalCell(raw)
	if cell == "" {
		return nil
	}
	parts := strings.Split(cell, ",")
	out := make([]auth.Office, 0, len(parts))
	for _, part := range parts {
		office := strings.TrimSpace(part)
		if office != "" {
			out = append(out, auth.Office(office))
		}
	}
	return out
}

type guideOperation struct {
	Method string
	Path   string
	OpID   string
}

var guideOperationRow = regexp.MustCompile("^\\|\\s*(GET|POST|PUT|DELETE|HEAD)\\s*\\|\\s*`([^`]+)`\\s*\\|\\s*`([^`]+)`\\s*\\|$")

func parseGuideOperations(t *testing.T, guide string) []guideOperation {
	t.Helper()
	var out []guideOperation
	for _, line := range strings.Split(guide, "\n") {
		match := guideOperationRow.FindStringSubmatch(strings.TrimSpace(line))
		if match == nil {
			continue
		}
		out = append(out, guideOperation{Method: match[1], Path: match[2], OpID: match[3]})
	}
	if len(out) == 0 {
		t.Fatal("guide operation table is empty")
	}
	return out
}

type guideStep struct {
	Number  int
	Method  string
	Path    string
	Headers map[string]string
	Body    string
	BodyObj any
}

var stepPlaceholderPattern = regexp.MustCompile(`\{step(\d+)_([a-z_]+)\}`)
var guideEmailPattern = regexp.MustCompile(`[A-Za-z0-9._%+-]+@([A-Za-z0-9.-]+)`)

func parseGuideWalkthrough(t *testing.T, guide string) []guideStep {
	t.Helper()
	start := strings.Index(guide, "## Walkthrough")
	if start < 0 {
		t.Fatal("guide has no Walkthrough section")
	}
	section := guide[start:]
	if next := strings.Index(section[len("## Walkthrough"):], "\n## "); next >= 0 {
		section = section[:len("## Walkthrough")+next]
	}
	lines := strings.Split(section, "\n")
	var steps []guideStep
	inFence := false
	lang := ""
	var block []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			if !inFence {
				inFence = true
				lang = strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
				block = nil
				continue
			}
			inFence = false
			if lang == "http" {
				steps = append(steps, parseHTTPBlock(t, len(steps)+1, block))
			}
			block = nil
			lang = ""
			continue
		}
		if inFence {
			block = append(block, line)
		}
	}
	if len(steps) == 0 {
		t.Fatal("guide walkthrough contains no HTTP steps")
	}
	return steps
}

func parseHTTPBlock(t *testing.T, number int, lines []string) guideStep {
	t.Helper()
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		t.Fatalf("step %d HTTP block is empty", number)
	}
	requestLine := strings.Fields(strings.TrimSpace(lines[0]))
	if len(requestLine) != 2 {
		t.Fatalf("step %d invalid request line %q", number, lines[0])
	}
	step := guideStep{
		Number: number, Method: requestLine[0], Path: requestLine[1],
		Headers: make(map[string]string),
	}
	index := 1
	for ; index < len(lines); index++ {
		line := strings.TrimSpace(lines[index])
		if line == "" {
			index++
			break
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			t.Fatalf("step %d invalid header line %q", number, line)
		}
		step.Headers[textproto.CanonicalMIMEHeaderKey(strings.TrimSpace(name))] = strings.TrimSpace(value)
	}
	if index < len(lines) {
		step.Body = strings.TrimSpace(strings.Join(lines[index:], "\n"))
	}
	if step.Body != "" {
		var body any
		if err := json.Unmarshal([]byte(step.Body), &body); err != nil {
			t.Fatalf("step %d body is not JSON: %v", number, err)
		}
		step.BodyObj = body
	}
	return step
}

var forbiddenSecretPattern = regexp.MustCompile(`(?i)bearer\s|password|secret|api[_-]?key|private key|-----BEGIN|AKIA[0-9A-Z]{16}|sk-[A-Za-z0-9]{20,}|eyJ[A-Za-z0-9_-]{10,}\.`)
var longTokenPattern = regexp.MustCompile(`^[A-Za-z0-9+/=_-]{32,}$`)

func assertNoRealLookingSecret(t *testing.T, where, value string) {
	t.Helper()
	if forbiddenSecretPattern.MatchString(value) {
		t.Fatalf("%s contains a real-looking secret pattern: %q", where, value)
	}
	if longTokenPattern.MatchString(strings.TrimSpace(value)) && strings.ContainsAny(value, "0123456789") {
		t.Fatalf("%s contains a long opaque token: %q", where, value)
	}
	for _, match := range guideEmailPattern.FindAllStringSubmatch(value, -1) {
		domain := strings.ToLower(match[1])
		if domain != "example.com" && domain != "example.test" {
			t.Fatalf("%s contains a non-synthetic email domain: %q", where, match[0])
		}
	}
}

func scanExampleValue(t *testing.T, where string, value any) {
	t.Helper()
	switch typed := value.(type) {
	case string:
		assertNoRealLookingSecret(t, where, typed)
	case map[string]any:
		for key, item := range typed {
			assertNoRealLookingSecret(t, where+" key", key)
			scanExampleValue(t, where+"/"+key, item)
		}
	case map[any]any:
		for key, item := range typed {
			text, ok := key.(string)
			if !ok {
				t.Fatalf("%s has non-string map key %T", where, key)
			}
			assertNoRealLookingSecret(t, where+" key", text)
			scanExampleValue(t, where+"/"+text, item)
		}
	case []any:
		for index, item := range typed {
			scanExampleValue(t, fmt.Sprintf("%s/%d", where, index), item)
		}
	}
}

func validateDocument(t *testing.T) (map[string]any, map[string]specOperation) {
	t.Helper()
	spec := parseOpenAPISpec(t)
	checkLocalRefs(t, spec, spec, "#")
	ops := extractSpecOperations(t, spec)
	if len(ops) == 0 {
		t.Fatal("OpenAPI document has no operations")
	}
	return spec, ops
}

func apiStores(t *testing.T) (string, *store.Store, *store.Store) {
	t.Helper()
	base := storetest.MigratedURL(t)
	st, err := store.New(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	db, err := accounting.OpenStore(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := db.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}
	return base, st, db
}
