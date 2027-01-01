package api

import (
	"log/slog"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clearance"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/filing/paper"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	paymentsrisk "github.com/mtjikuzu/civiclevy/internal/payments/risk"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

func TestDocumentMatchesRunningService(t *testing.T) {
	t.Parallel()
	spec, ops := validateDocument(t)
	guide := string(Guide())
	tokens, _ := parseGuideTokens(t, guide)
	env := newTestEnv(t, tokens)

	t.Run("routes and access policy match the running router", func(t *testing.T) {
		t.Parallel()
		assertRoutesMatchInventory(t, ops, env.server.Inventory(), false, env.pack)
	})

	t.Run("production wiring mounts every documented operation", func(t *testing.T) {
		t.Parallel()
		inventory, pack := productionWiringInventory(t)
		assertRoutesMatchInventory(t, ops, inventory, true, pack)
	})

	t.Run("pack-gated operations appear when the pack enables the feature", func(t *testing.T) {
		t.Parallel()
		assertPackGatedOperationsMatchInventory(t, ops)
	})

	t.Run("schemas match Go DTOs", func(t *testing.T) {
		t.Parallel()
		assertSchemasMatchDTOs(t, spec)
	})

	t.Run("enums and error codes match Go constants", func(t *testing.T) {
		t.Parallel()
		assertEnumsAndErrorsMatchConstants(t, spec)
	})

	t.Run("conflict reasons match Go constants and docs", func(t *testing.T) {
		t.Parallel()
		assertConflictReasonsMatchConstants(t, spec, guide)
	})

	t.Run("forbidden reasons match Go constants and docs", func(t *testing.T) {
		t.Parallel()
		assertForbiddenReasonsMatchConstants(t, spec, guide)
	})

	t.Run("operations have examples and synthetic values", func(t *testing.T) {
		t.Parallel()
		assertExamplesPresentAndSynthetic(t, spec, ops)
	})

	t.Run("guide operations match OpenAPI", func(t *testing.T) {
		t.Parallel()
		assertGuideOperationsMatchSpec(t, guide, ops)
	})
}

func assertRoutesMatchInventory(t *testing.T, ops map[string]specOperation,
	inventory []httproute.Route, allowUndocumented bool, pack *countrypack.Pack,
) {
	t.Helper()
	if len(inventory) == 0 {
		t.Fatal("running router exposed no business routes")
	}
	enabled := enabledOperations(t, ops, pack)
	index := indexInventory(t, ops, enabled, inventory, allowUndocumented, pack)
	assertInventoryComplete(t, enabled, index)
	opIDs := make(map[string]bool)
	for key, item := range enabled {
		assertOperationIdentity(t, key, item, index[key], opIDs)
		assertOperationMetadata(t, key, item)
		assertAccessPolicy(t, key, item, index[key].route)
		assertPathParams(t, item)
		assertResponsesDocumented(t, item)
	}
}

func enabledOperations(t *testing.T, ops map[string]specOperation,
	pack *countrypack.Pack,
) map[string]specOperation {
	t.Helper()
	enabled := make(map[string]specOperation, len(ops))
	for key, item := range ops {
		if packOperationEnabled(t, item, pack) {
			enabled[key] = item
		}
	}
	return enabled
}

func packOperationEnabled(t *testing.T, item specOperation, pack *countrypack.Pack) bool {
	t.Helper()
	raw, ok := item.Op["x-pack-feature"]
	if !ok {
		return true
	}
	feature := asString(t, raw)
	switch feature {
	case "payments.cashOffice":
		return pack != nil && pack.CashOfficeEnabled()
	case "payments.refunds.agencyOffsets":
		return pack != nil && pack.AgencyOffsetsEnabled()
	default:
		t.Fatalf("%s declares unknown pack feature %q", item.OpID, feature)
		return false
	}
}

func assertPackGatedOperationsMatchInventory(t *testing.T, ops map[string]specOperation) {
	t.Helper()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	pack.Payments.CashOffice.Enabled = true
	pack.Payments.Refunds.AgencyOffsets.Enabled = true
	gated := make(map[string]specOperation)
	for key, item := range ops {
		if _, ok := item.Op["x-pack-feature"]; ok {
			gated[key] = item
		}
	}
	if len(enabledOperations(t, gated, pack)) == 0 {
		t.Fatal("no pack-gated operation is documented")
	}
	cashOffice := paymentsmodule.NewCashOfficeHandler(nil, pack, c)
	counterPayments := paymentsmodule.NewCounterPaymentHandler(
		paymentsmodule.NewCounterPaymentService(paymentsmodule.CounterPaymentDeps{
			Pack: pack, Clock: c,
		}))
	agencyClaims := paymentsmodule.NewAgencyClaimHandler(
		paymentsmodule.NewAgencyClaimService(paymentsmodule.AgencyClaimDeps{Pack: pack, Clock: c}))
	depositSlips := paymentsmodule.NewDepositSlipHandler(
		paymentsmodule.NewDepositSlipService(paymentsmodule.DepositSlipDeps{Pack: pack, Clock: c}))
	tills := paymentsmodule.NewTillHandler(paymentsmodule.NewTillService(
		paymentsmodule.TillDeps{Pack: pack, Clock: c}))
	logger := slog.New(slog.DiscardHandler)
	resolver := auth.NewSyntheticResolver(wiring.DemoPrincipals())
	inventory := server.New(c, nil, logger, resolver,
		server.WithRoute(paymentsmodule.TillsPath, tills),
		server.WithRoute(paymentsmodule.TillSessionsPath, tills),
		server.WithRoute(paymentsmodule.TillSessionOpeningPath, tills),
		server.WithRoute(paymentsmodule.TillSessionSuspensionPath, tills),
		server.WithRoute(paymentsmodule.TillSessionResumptionPath, tills),
		server.WithRoute(paymentsmodule.TillSessionClosePath, tills),
		server.WithRoute(paymentsmodule.TillSessionReconciliationPath, tills),
		server.WithRoute(paymentsmodule.TillSessionPath, tills),
		server.WithRoute(paymentsmodule.CashOfficePaymentsPath, cashOffice),
		server.WithRoute(paymentsmodule.CounterPaymentsPath, counterPayments),
		server.WithRoute(paymentsmodule.DepositSlipsPath, depositSlips),
		server.WithRoute(paymentsmodule.DepositSlipDecisionPath, depositSlips),
		server.WithRoute(paymentsmodule.DepositSlipBankReceiptPath, depositSlips),
		server.WithRoute(paymentsmodule.CashOfficeDayClosePath, depositSlips),
		server.WithRoute(paymentsmodule.AgencyClaimsPath, agencyClaims),
		server.WithRoute(paymentsmodule.AgencyClaimPath, agencyClaims),
		server.WithRoute(paymentsmodule.AgencyClaimDecisionPath, agencyClaims)).Inventory()
	assertRoutesMatchInventory(t, gated, inventory, true, pack)
}

type inventoryEntry struct {
	route httproute.Route
	path  string
}

func indexInventory(t *testing.T, ops, enabled map[string]specOperation,
	inventory []httproute.Route, allowUndocumented bool, pack *countrypack.Pack,
) map[string]inventoryEntry {
	t.Helper()
	byKey := make(map[string]inventoryEntry)
	seen := make(map[string]bool)
	for _, route := range inventory {
		key := route.Method + " " + normalizePath(route.Path)
		if seen[key] {
			t.Fatalf("running router exposed duplicate operation %s", key)
		}
		seen[key] = true
		item := ops[key]
		if item.OpID == "" {
			if allowUndocumented {
				continue
			}
			t.Fatalf("exposed operation %s (%s) is not documented", key, route.Path)
		}
		if !packOperationEnabled(t, item, pack) {
			t.Fatalf("operation %s is mounted while pack feature is disabled", key)
		}
		if _, ok := enabled[key]; ok {
			byKey[key] = inventoryEntry{route: route, path: route.Path}
		}
	}
	return byKey
}

// productionWiringInventory builds the handler set with wiring.Build and mounts
// it through wiring.Routes, as cmd/civiclevy does, and returns the exposed route
// inventory. Extra mounted routes that are not part of the documented API (the
// internal task-notice delivery surface) are allowed; every documented operation
// must be present with matching access policy.
func productionWiringInventory(t *testing.T) ([]httproute.Route, *countrypack.Pack) {
	t.Helper()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	base, st, accountingStore := apiStores(t)
	filingStore, err := wiring.OpenFilingStore(t.Context(), base)
	if err != nil {
		t.Fatalf("open Filing store: %v", err)
	}
	t.Cleanup(filingStore.Close)
	paymentsStore, err := wiring.OpenPaymentsStore(t.Context(), base)
	if err != nil {
		t.Fatalf("open Payments store: %v", err)
	}
	t.Cleanup(paymentsStore.Close)
	if err := paymentsStore.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatalf("apply Payments grants: %v", err)
	}
	logger := slog.New(slog.DiscardHandler)
	services, err := wiring.Build(st, pack, c, func(string) string { return "" }, logger,
		wiring.WithFilingStore(filingStore), wiring.WithAccountingStore(accountingStore),
		wiring.WithPaymentsStore(paymentsStore))
	if err != nil {
		t.Fatalf("build production services: %v", err)
	}
	resolver := auth.NewSyntheticResolver(wiring.DemoPrincipals())
	return server.New(c, st, logger, resolver, wiring.Routes(pack, services)...).Inventory(), pack
}

func assertInventoryComplete(t *testing.T, ops map[string]specOperation, byKey map[string]inventoryEntry) {
	t.Helper()
	if len(byKey) == len(ops) {
		return
	}
	var missing []string
	for key, item := range ops {
		if _, ok := byKey[key]; !ok {
			missing = append(missing, item.Method+" "+item.Path)
		}
	}
	sort.Strings(missing)
	t.Fatalf("documented operations not exposed by router: %v", missing)
}

func assertOperationIdentity(t *testing.T, key string, item specOperation, entry inventoryEntry, opIDs map[string]bool) {
	t.Helper()
	// Route path parameter count must match the documented template even
	// though parameter names are normalized for matching.
	if len(pathParams(entry.route.Path)) != len(pathParams(item.Path)) {
		t.Fatalf("%s parameter count differs: inventory %q vs doc %q", key, entry.route.Path, item.Path)
	}
	if item.OpID == "" {
		t.Fatalf("%s has empty operationId", key)
	}
	if opIDs[item.OpID] {
		t.Fatalf("duplicate operationId %q", item.OpID)
	}
	opIDs[item.OpID] = true
}

func assertOperationMetadata(t *testing.T, key string, item specOperation) {
	t.Helper()
	if tags, ok := item.Op["tags"]; !ok || len(asSlice(t, tags)) == 0 {
		t.Fatalf("%s has no tags", key)
	}
	if strings.TrimSpace(asString(t, item.Op["summary"])) == "" {
		t.Fatalf("%s has no summary", key)
	}
	if strings.TrimSpace(asString(t, item.Op["description"])) == "" {
		t.Fatalf("%s has no description", key)
	}
}

func assertAccessPolicy(t *testing.T, key string, item specOperation, route httproute.Route) {
	t.Helper()
	policy, ok := item.Op["x-access-policy"]
	if !ok {
		t.Fatalf("%s has no x-access-policy", key)
	}
	policyMap := asMap(t, policy)
	access := route.Access
	docRoles := stringList(t, policyMap["roles"])
	if !sameStrings(docRoles, access.Roles) {
		t.Errorf("%s documented roles %v, enforced roles %v", key, docRoles, access.Roles)
	}
	compareField := func(docKey, want string) {
		got := asString(t, policyMap[docKey])
		if got != want {
			t.Errorf("%s documented %s %q, enforced %q", key, docKey, got, want)
		}
	}
	compareField("ownership", access.Ownership)
	compareField("office", access.Office)
	compareField("description", access.Description)
	if got := asBool(t, policyMap["separation_of_duties"]); got != access.SeparationOfDuty {
		t.Errorf("%s documented separation_of_duties %v, enforced %v", key, got, access.SeparationOfDuty)
	}
	if got := asBool(t, policyMap["requires_principal"]); got != access.RequiresPrincipal {
		t.Errorf("%s documented requires_principal %v, enforced %v", key, got, access.RequiresPrincipal)
	}
}

func assertPathParams(t *testing.T, item specOperation) {
	t.Helper()
	declared := make(map[string]bool)
	for _, param := range operationParameters(t, item.Spec, item) {
		if asString(t, param["in"]) == "path" {
			declared[asString(t, param["name"])] = true
			if !asBool(t, param["required"]) {
				t.Errorf("%s path parameter %q is not required", item.OpID, param["name"])
			}
		}
	}
	want := pathParams(item.Path)
	for _, name := range want {
		if !declared[name] {
			t.Errorf("%s path parameter %q is not declared", item.OpID, name)
		}
	}
	if len(declared) != len(want) {
		t.Errorf("%s declares %d path parameters, template has %d", item.OpID, len(declared), len(want))
	}
}

var allowedStatusCodes = map[string]bool{
	"200": true, "201": true, "202": true, "400": true, "401": true, "403": true,
	"404": true, "409": true, "413": true, "422": true, "429": true, "500": true, "503": true,
}

func assertResponsesDocumented(t *testing.T, item specOperation) {
	t.Helper()
	statuses := documentedStatuses(t, item)
	assertCommonErrorStatuses(t, item, statuses)
	expectedSuccess := expectedSuccessStatus(item)
	assertSuccessStatus(t, item, statuses, expectedSuccess)
	assertRequestBodyStatuses(t, item, statuses)
	assertUnavailableStatus(t, item, statuses)
}

func documentedStatuses(t *testing.T, item specOperation) map[string]bool {
	t.Helper()
	responses := asMap(t, item.Op["responses"])
	statuses := make(map[string]bool)
	for code := range responses {
		if !allowedStatusCodes[code] {
			t.Errorf("%s documents unexpected status %s", item.OpID, code)
			continue
		}
		statuses[code] = true
	}
	return statuses
}

func assertCommonErrorStatuses(t *testing.T, item specOperation, statuses map[string]bool) {
	t.Helper()
	requiredCodes := commonErrorStatuses(item)
	assertCommonAccessStatuses(t, item, statuses)
	for _, required := range requiredCodes {
		if !statuses[required] {
			t.Errorf("%s is missing common error status %s", item.OpID, required)
		}
	}
}

func commonErrorStatuses(item specOperation) []string {
	switch item.OpID {
	case "getPublicValidity":
		return []string{"422", "429", "500", "503"}
	case "get_api_v1_filing_receipts_reference_verification", statementVerificationOperation,
		paymentReceiptVerificationOperation:
		return []string{"404", "429", "500", "503"}
	case providerCallbackOperation:
		return []string{"403", "404", "409", "422", "500"}
	case paymentReferenceOperation:
		return []string{"404", "409", "422", "429", "500", "503"}
	default:
		return []string{"401", "403", "500"}
	}
}

func assertCommonAccessStatuses(t *testing.T, item specOperation, statuses map[string]bool) {
	t.Helper()
	switch item.OpID {
	case "getPublicValidity":
		assertAnonymousAccess(t, item, statuses, false, "public validity must allow anonymous access")
	case "get_api_v1_filing_receipts_reference_verification", statementVerificationOperation,
		paymentReceiptVerificationOperation:
		assertAnonymousAccess(t, item, statuses, true, "public verification must allow anonymous access")
	case providerCallbackOperation:
		assertAnonymousAccess(t, item, statuses, false, "provider callbacks must allow anonymous signed access")
	case paymentReferenceOperation:
		assertAnonymousAccess(t, item, statuses, true, "public payment reference lookup must allow anonymous access")
	}
}

func assertAnonymousAccess(t *testing.T, item specOperation, statuses map[string]bool,
	forbidForbidden bool, message string,
) {
	t.Helper()
	security, ok := item.Op["security"]
	if !ok || len(asSlice(t, security)) != 0 || statuses["401"] || (forbidForbidden && statuses["403"]) {
		t.Error(message)
	}
}

func expectedSuccessStatus(item specOperation) string {
	if item.Method == "POST" && (item.Path == "/api/v1/return-submission-batches" ||
		item.Path == paymentsmodule.TouristClaimBatchesPath) {
		return "202"
	}
	if item.Method == "POST" && (item.Path == "/api/v1/simulated-audit/messages" ||
		item.Path == "/api/v1/simulated-payments/messages" ||
		item.Path == "/api/v1/cash-office/payments" ||
		item.Path == paymentsmodule.CounterPaymentsPath ||
		item.Path == paymentsmodule.DepositSlipsPath ||
		item.Path == "/api/v1/agency-claims" ||
		item.Path == "/api/v1/tills" ||
		item.Path == "/api/v1/tills/{till}/sessions" ||
		item.Path == "/api/v1/parties/drafts" ||
		item.Path == "/api/v1/parties/drafts/{id}/evidence" ||
		item.Path == paymentsmodule.PlansPath ||
		item.Path == paymentsmodule.PlanTerminationsPath ||
		item.Path == paymentsmodule.TouristClaimsPath ||
		item.Path == paymentsmodule.RefundClaimsPath ||
		item.Path == paymentsmodule.RefundFundingsPath ||
		item.Path == paymentsmodule.PayoutBatchesPath ||
		item.Path == paymentsmodule.PayoutStatusFilesPath ||
		item.Path == paymentsmodule.OperatorReimbursementsPath ||
		item.Path == paymentsmodule.RefundCircuitBreakersPath ||
		item.Path == paymentsmodule.RefundClaimInformationRequestsPath ||
		item.Path == paymentsmodule.PaymentOrdersPath ||
		item.Path == paymentsmodule.PayoutAccountLinksPath ||
		item.Path == "/api/v1/payout-accounts" ||
		item.Path == "/api/v1/refund-operators" ||
		item.Path == "/api/v1/payment-sender-families/{family}/adoptions" ||
		item.Path == "/api/v1/obligations/{obligation}/returns" ||
		item.Path == "/api/v1/obligations/{obligation}/nil-return" ||
		item.Path == "/api/v1/obligations/{obligation}/prepopulated-returns" ||
		item.Path == "/api/v1/obligations/{obligation}/extension-requests" ||
		item.Path == "/api/v1/returns/{return}/amendments" ||
		item.Path == "/api/v1/returns/{return}/cancellation-requests" ||
		item.Path == "/api/v1/returns/{return}/reattribution-requests" ||
		item.Path == "/api/v1/returns/{return}/revision-requests" ||
		item.Path == "/api/v1/obligations/{obligation}/waiver-requests" ||
		item.Path == "/api/v1/electronic-filing-waiver-requests" ||
		item.Path == "/api/v1/group-extension-requests" ||
		item.Path == "/api/v1/paper-documents/{document}/intake-corrections" ||
		item.Path == "/api/v1/paper-batches" ||
		item.Path == "/api/v1/paper-receipts" ||
		item.Path == "/api/v1/returns/{return}/submission" ||
		item.Path == "/api/v1/deemed-assessments") {
		return "201"
	}
	if item.Method == "POST" && (item.Path == "/api/v1/returns/{return}/schedule-uploads" ||
		item.Path == "/api/v1/credit-sweeps") {
		return "202"
	}
	return "200"
}

func assertSuccessStatus(t *testing.T, item specOperation, statuses map[string]bool, expectedSuccess string) {
	t.Helper()
	if !statuses[expectedSuccess] {
		t.Errorf("%s is missing success status %s", item.OpID, expectedSuccess)
	}
	otherSuccess := "200"
	if expectedSuccess == "200" {
		otherSuccess = "201"
	}
	if statuses[otherSuccess] {
		t.Errorf("%s documents both 200 and 201", item.OpID)
	}
}

const (
	tillSessionSchema                   = "TillSession"
	refundClaimReadOperation            = "get_api_v1_refund_claims_claim"
	statementVerificationOperation      = "get_api_v1_statement_issues_issue_verification"
	providerCallbackOperation           = "post_api_v1_payment_providers_provider_callbacks"
	paymentReferenceOperation           = "get_api_v1_payment_references_reference"
	paymentReceiptReadOperation         = "get_api_v1_payment_receipts_receipt"
	paymentReceiptVerificationOperation = "get_api_v1_payment_receipts_receipt_verification"
	financialStatementsOperation        = "get_api_v1_fiscal_years_year_financial_statements"
	trialBalanceOperation               = "get_api_v1_accounting_periods_period_trial_balance"
	executionOperation                  = "get_api_v1_budget_execution"
)

func assertRequestBodyStatuses(t *testing.T, item specOperation, statuses map[string]bool) {
	t.Helper()
	_, hasBody := item.Op["requestBody"]
	if hasBody {
		for _, required := range []string{"400", "409", "413", "422"} {
			if !statuses[required] {
				t.Errorf("%s with request body is missing status %s", item.OpID, required)
			}
		}
		return
	}
	// Reports can require current totals, approval or closed books.
	// Verification requires a credential. A refund read reports journal locks.
	readConflicts := []string{trialBalanceOperation, executionOperation, financialStatementsOperation,
		statementVerificationOperation, refundClaimReadOperation, paymentReferenceOperation,
		paymentReceiptReadOperation}
	if slices.Contains(readConflicts, item.OpID) {
		if !statuses["409"] {
			t.Errorf("%s must document its read conflict", item.OpID)
		}
	} else if statuses["409"] {
		assertIdempotencyHeader(t, item)
	}
	for _, forbidden := range []string{"400", "413"} {
		if statuses[forbidden] {
			t.Errorf("%s without request body documents status %s", item.OpID, forbidden)
		}
	}
}

func assertIdempotencyHeader(t *testing.T, item specOperation) {
	t.Helper()
	for _, param := range operationParameters(t, item.Spec, item) {
		if param["in"] == "header" && param["name"] == "Idempotency-Key" {
			return
		}
	}
	t.Errorf("%s without request body documents 409 without Idempotency-Key", item.OpID)
}

func assertUnavailableStatus(t *testing.T, item specOperation, statuses map[string]bool) {
	t.Helper()
	want := false
	switch item.OpID {
	case "post_api_v1_tourist_claims", "get_api_v1_tourist_claims_claim",
		"post_api_v1_tourist_claim_batches", "get_api_v1_tourist_claim_batches_batch",
		"post_api_v1_tourist_claims_claim_exit_checks", "post_api_v1_tourist_claims_claim_inspection",
		"post_api_v1_tourist_claims_claim_payout",
		"post_api_v1_operator_reimbursements", "get_api_v1_operator_reimbursements_reimbursement",
		"post_api_v1_taxpayer_accounts_account_refund_claims", refundClaimReadOperation,
		"get_api_v1_taxpayers_taxpayer_reference_refund_claims",
		"post_api_v1_refund_claims_claim_withdrawal",
		"post_api_v1_refund_claims_claim_recommendation", "post_api_v1_refund_claims_claim_decision",
		"post_api_v1_refund_claims_claim_information_requests",
		"post_api_v1_refund_claims_claim_information_requests_number_response",
		"post_api_v1_refund_claims_claim_verification_outcome", "post_api_v1_refund_claims_claim_lane_override",
		"post_api_v1_refund_fundings", "get_api_v1_refund_fundings",
		"post_api_v1_payout_batches", "get_api_v1_payout_batches", "get_api_v1_payout_batches_batch",
		"post_api_v1_payout_batches_batch_withdrawal",
		"get_api_v1_payout_batches_batch_file",
		"post_api_v1_payout_batches_batch_signature",
		"post_api_v1_payout_batches_batch_cancellation",
		"get_api_v1_refund_interest_statements",
		"post_api_v1_payout_status_files",
		"post_api_v1_payout_instructions_instruction_outcome",
		"post_api_v1_refund_circuit_breakers", "get_api_v1_refund_circuit_breakers",
		"post_api_v1_refund_circuit_breakers_breaker_lift",
		"post_api_v1_refund_circuit_breakers_breaker_lift_decision",
		"post_api_v1_enrichment_answers_request",
		"post_api_v1_registrations_light", "post_api_v1_parties_drafts_id_evidence",
		"getPublicValidity", "get_api_v1_filing_receipts_reference_verification",
		"reviewEvidence", "downloadEvidence", "get_api_v1_register_statistics",
		"get_api_v1_ledger_accounts", "get_api_v1_ledger_accounts_code", "get_api_v1_accounting_periods_period", trialBalanceOperation,
		"get_api_v1_fiscal_years_year", "post_api_v1_fiscal_years_year_closes",
		financialStatementsOperation,
		"post_api_v1_accounting_periods_period_closes",
		"get_api_v1_registrations_registration_reference_taxpayer_accounts",
		"get_api_v1_taxpayer_accounts_account",
		"get_api_v1_taxpayer_accounts_account_liabilities",
		"get_api_v1_taxpayer_accounts_account_receipts",
		"get_api_v1_receipts_receipt",
		"get_api_v1_taxpayer_accounts_account_credits",
		"get_api_v1_liabilities_liability",
		"get_api_v1_taxpayer_accounts_account_statement",
		"get_api_v1_account_chains_account_verification",
		"get_api_v1_journals_journal_reference",
		"get_api_v1_cash_journals_bank_account",
		"post_api_v1_bank_statements", "get_api_v1_bank_statements_statement",
		"post_api_v1_bank_reconciliations", "get_api_v1_bank_reconciliations_reconciliation",
		"get_api_v1_ledger_accounts_code_ledger",
		"get_api_v1_suspense_items", "get_api_v1_suspense_items_item",
		"post_api_v1_suspense_items_item_clearances",
		"get_api_v1_taxpayers_taxpayer_reference_account_balance",
		"get_api_v1_refundable_balances",
		"get_api_v1_taxpayers_taxpayer_reference_account_statement",
		"post_api_v1_statement_issues", "get_api_v1_statement_issues_issue", statementVerificationOperation,
		paymentReceiptReadOperation, paymentReceiptVerificationOperation,
		"get_api_v1_accounting_requests_request", "get_api_v1_accounting_work",
		"post_api_v1_taxpayer_accounts_account_adjustments", "post_api_v1_taxpayer_accounts_account_credit_reallocations", "post_api_v1_liabilities_liability_waivers",
		"post_api_v1_liabilities_liability_write_offs", "post_api_v1_write_offs_write_off_reinstatements",
		"post_api_v1_journals_journal_reference_reversals",
		"post_api_v1_liabilities_liability_payment_extensions",
		"post_api_v1_receipts_receipt_problem_reports", "get_api_v1_problem_payments_problem", "post_api_v1_problem_payments_problem_verification",
		executionOperation,
		"post_api_v1_revenue_budgets", "get_api_v1_revenue_budgets_budget",
		"post_api_v1_payout_accounts_account_verification",
		paymentReferenceOperation,
		"get_api_v1_payment_health",
		"post_api_v1_liabilities_liability_penalties",
		"post_api_v1_accounting_requests_request_decision", "post_api_v1_ledger_vouchers",
		"post_api_v1_cash_lines_line_bank_reference",
		"post_api_v1_bank_statement_lines_line_match", "delete_api_v1_bank_statement_lines_line_match",
		"post_api_v1_bank_statement_lines_line_explanation",
		"post_api_v1_accounting_requests_request_submission", "post_api_v1_accounting_requests_request_cancellation":
		want = true
	}
	if statuses["503"] != want {
		t.Errorf("%s documents 503 = %t, want %t", item.OpID, statuses["503"], want)
	}
}

func schemaMap(t *testing.T, spec map[string]any, name string) map[string]any {
	t.Helper()
	schemas := asMap(t, asMap(t, spec["components"])["schemas"])
	raw, ok := schemas[name]
	if !ok {
		t.Fatalf("missing schema %q", name)
	}
	schema := asMap(t, raw)
	if ref, ok := schema["$ref"].(string); ok {
		schema = asMap(t, resolveLocalRef(t, spec, ref))
	}
	return schema
}

func schemaPropertyNames(t *testing.T, schema map[string]any) []string {
	t.Helper()
	rawProps, ok := schema["properties"]
	if !ok {
		t.Fatalf("schema has no properties")
	}
	props := asMap(t, rawProps)
	names := make([]string, 0, len(props))
	for name := range props {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func schemaRequired(t *testing.T, schema map[string]any) []string {
	t.Helper()
	raw, ok := schema["required"]
	if !ok {
		return nil
	}
	return sortedCopy(stringList(t, raw))
}

func assertSchema(t *testing.T, spec map[string]any, name string, dto reflect.Type, expectedRequired []string, checkRequiredFromDTO bool) {
	t.Helper()
	schema := schemaMap(t, spec, name)
	props := schemaPropertyNames(t, schema)
	wantProps := jsonFieldNames(dto)
	if !sameStrings(props, wantProps) {
		t.Errorf("schema %s properties = %v, Go DTO JSON fields = %v", name, props, wantProps)
	}
	required := schemaRequired(t, schema)
	wantRequired := expectedRequired
	if checkRequiredFromDTO {
		wantRequired = requiredJSONFields(dto)
	}
	if !sameStrings(required, wantRequired) {
		t.Errorf("schema %s required = %v, want %v", name, required, wantRequired)
	}
	for _, field := range required {
		found := false
		for _, prop := range props {
			if prop == field {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("schema %s required field %q is not a property", name, field)
		}
	}
}

func assertSchemasMatchDTOs(t *testing.T, spec map[string]any) {
	t.Helper()
	partyPtr := reflect.TypeOf((*party.Service)(nil))
	createReqType := methodParamType(partyPtr, "Create", 4)
	reviseReqType := methodParamType(partyPtr, "Revise", 5)
	createFields := make(map[string]reflect.StructField)
	collectJSONFields(createReqType, createFields)
	profileInputType := createFields["profile"].Type.Elem()

	responses := map[string]reflect.Type{
		"AccountingRequest":                 reflect.TypeOf(accounting.Request{}),
		"AccountStatement":                  reflect.TypeOf(accounting.AccountStatement{}),
		"ConsolidatedStatement":             reflect.TypeOf(accounting.ConsolidatedStatement{}),
		"ConsolidatedStatementAccount":      reflect.TypeOf(accounting.ConsolidatedStatementAccount{}),
		"StatementWriteOff":                 reflect.TypeOf(accounting.StatementWriteOff{}),
		"StatementIssue":                    reflect.TypeOf(accounting.StatementIssue{}),
		"StatementVerification":             reflect.TypeOf(accounting.StatementVerification{}),
		"AccountingPeriod":                  reflect.TypeOf(accounting.Period{}),
		"BudgetExecution":                   reflect.TypeOf(accounting.BudgetExecution{}),
		"BudgetExecutionLine":               reflect.TypeOf(accounting.BudgetExecutionLine{}),
		"BudgetReconciliation":              reflect.TypeOf(accounting.BudgetReconciliation{}),
		"TrialBalance":                      reflect.TypeOf(accounting.TrialBalance{}),
		"TrialBalanceAccount":               reflect.TypeOf(accounting.TrialBalanceAccount{}),
		"TrialBalanceControl":               reflect.TypeOf(accounting.TrialBalanceControl{}),
		"ConsolidatedBalance":               reflect.TypeOf(accounting.ConsolidatedBalance{}),
		"BalanceSnapshot":                   reflect.TypeOf(accounting.BalanceSnapshot{}),
		"RefundableBalance":                 reflect.TypeOf(accounting.RefundableBalance{}),
		"AccountingJob":                     reflect.TypeOf(accounting.JobRun{}),
		"PaymentJob":                        reflect.TypeOf(paymentsmodule.JobRun{}),
		"PaymentReport":                     reflect.TypeOf(paymentsmodule.ReportView{}),
		"CashOfficePayment":                 reflect.TypeOf(paymentsmodule.CashOfficePayment{}),
		"CounterPayment":                    reflect.TypeOf(paymentsmodule.CounterPayment{}),
		"Cheque":                            reflect.TypeOf(paymentsmodule.Cheque{}),
		"AgencyClaim":                       reflect.TypeOf(paymentsmodule.AgencyClaim{}),
		"Till":                              reflect.TypeOf(paymentsmodule.Till{}),
		tillSessionSchema:                   reflect.TypeOf(paymentsmodule.TillSession{}),
		"DepositSlip":                       reflect.TypeOf(paymentsmodule.DepositSlip{}),
		"CashOfficeDay":                     reflect.TypeOf(paymentsmodule.CashOfficeDay{}),
		"RefundOperator":                    reflect.TypeOf(paymentsmodule.RefundOperator{}),
		"RefundRiskScore":                   reflect.TypeOf(paymentsmodule.RefundRiskScore{}),
		"RefundRiskRule":                    reflect.TypeOf(paymentsrisk.RuleResult{}),
		"PaymentSenderFamily":               reflect.TypeOf(paymentsmodule.SenderFamily{}),
		"PaymentSenderFamilyAdoption":       reflect.TypeOf(paymentsmodule.SenderFamilyAdoption{}),
		"ProviderCallbackReceipt":           reflect.TypeOf(paymentsmodule.ProviderCallbackReceipt{}),
		"PaymentInstruction":                reflect.TypeOf(paymentsmodule.Instruction{}),
		"PaymentHealth":                     reflect.TypeOf(paymentsmodule.PaymentHealth{}),
		"PayoutAccount":                     reflect.TypeOf(paymentsmodule.PayoutAccount{}),
		"PayoutAccountLink":                 reflect.TypeOf(paymentsmodule.PayoutAccountLink{}),
		"PaymentInitiation":                 reflect.TypeOf(paymentsmodule.PaymentInitiation{}),
		"PaymentOrder":                      reflect.TypeOf(paymentsmodule.PaymentOrder{}),
		"PaymentReferenceLookup":            reflect.TypeOf(paymentsmodule.PaymentReferenceView{}),
		"Payment":                           reflect.TypeOf(paymentsmodule.Payment{}),
		"PaymentPart":                       reflect.TypeOf(paymentsmodule.PaymentPart{}),
		"PaymentPartAllocation":             reflect.TypeOf(paymentsmodule.PaymentPartAllocation{}),
		"PaymentChannel":                    reflect.TypeOf(paymentsmodule.PaymentChannelView{}),
		"PaymentReceipt":                    reflect.TypeOf(paymentsmodule.PaymentReceiptView{}),
		"PaymentReceiptAllocation":          reflect.TypeOf(paymentsmodule.PaymentReceiptAllocation{}),
		"PaymentReceiptCopy":                reflect.TypeOf(paymentsmodule.PaymentReceiptCopyView{}),
		"PaymentReceiptVerification":        reflect.TypeOf(paymentsmodule.PaymentReceiptVerification{}),
		"UnmatchedBankLine":                 reflect.TypeOf(paymentsmodule.UnmatchedBankLine{}),
		"BankLineSuggestion":                reflect.TypeOf(paymentsmodule.BankLineSuggestion{}),
		"TouristClaim":                      reflect.TypeOf(paymentsmodule.TouristClaim{}),
		"PaymentOrderLine":                  reflect.TypeOf(paymentsmodule.PaymentOrderLine{}),
		"Plan":                              reflect.TypeOf(paymentsmodule.Plan{}),
		"PlanSummary":                       reflect.TypeOf(paymentsmodule.PlanSummary{}),
		"PlanCover":                         reflect.TypeOf(paymentsmodule.PlanCover{}),
		"PlanInstalment":                    reflect.TypeOf(paymentsmodule.PlanInstalment{}),
		"PlanTermination":                   reflect.TypeOf(paymentsmodule.PlanTermination{}),
		"RefundClaimSetOff":                 reflect.TypeOf(paymentsmodule.RefundClaimSetOff{}),
		"RefundClaimPayout":                 reflect.TypeOf(paymentsmodule.RefundClaimPayout{}),
		"RefundClaimSummary":                reflect.TypeOf(paymentsmodule.RefundClaimSummary{}),
		"RefundInterestStatement":           reflect.TypeOf(paymentsmodule.RefundInterestStatement{}),
		"RefundInterestStatementLine":       reflect.TypeOf(paymentsmodule.RefundInterestStatementLine{}),
		"RefundClaim":                       reflect.TypeOf(paymentsmodule.RefundClaim{}),
		"RefundFunding":                     reflect.TypeOf(paymentsmodule.RefundFunding{}),
		"PayoutBatch":                       reflect.TypeOf(paymentsmodule.PayoutBatch{}),
		"OperatorReimbursement":             reflect.TypeOf(paymentsmodule.OperatorReimbursement{}),
		"OperatorReimbursementClaim":        reflect.TypeOf(paymentsmodule.OperatorReimbursementClaim{}),
		"PayoutBatchSummary":                reflect.TypeOf(paymentsmodule.PayoutBatchSummary{}),
		"PayoutInstruction":                 reflect.TypeOf(paymentsmodule.PayoutInstruction{}),
		"PayoutStatusFile":                  reflect.TypeOf(paymentsmodule.PayoutStatusFile{}),
		"CircuitBreaker":                    reflect.TypeOf(paymentsmodule.CircuitBreaker{}),
		"EnrichmentRequest":                 reflect.TypeOf(paymentsmodule.EnrichmentRequest{}),
		"RefundInformationRequest":          reflect.TypeOf(paymentsmodule.RefundInformationRequest{}),
		"RefundLaneOverride":                reflect.TypeOf(paymentsmodule.RefundLaneOverride{}),
		"RefundClockPause":                  reflect.TypeOf(paymentsmodule.RefundClockPause{}),
		"TouristClaimBatch":                 reflect.TypeOf(paymentsmodule.TouristClaimBatch{}),
		"TouristClaimBatchRow":              reflect.TypeOf(paymentsmodule.TouristClaimBatchRow{}),
		"AccountingImport":                  reflect.TypeOf(accounting.ImportProgress{}),
		"AccountingReport":                  reflect.TypeOf(accounting.ReportView{}),
		"AccountingReportAgeBand":           reflect.TypeOf(accounting.ReportAgeBand{}),
		"AccountingReportStock":             reflect.TypeOf(accounting.ReportStockRow{}),
		"AccountingReportFlow":              reflect.TypeOf(accounting.ReportFlowRow{}),
		"ReconciliationRun":                 reflect.TypeOf(accounting.ReconciliationRun{}),
		"ReconciliationDifference":          reflect.TypeOf(accounting.ReconciliationDifference{}),
		"CreditSweepRun":                    reflect.TypeOf(accounting.CreditSweepRun{}),
		"CreditSweepAllocation":             reflect.TypeOf(accounting.SweepAllocation{}),
		"CashReference":                     reflect.TypeOf(accounting.CashReference{}),
		"BankReconciliation":                reflect.TypeOf(accounting.BankReconciliation{}),
		"BankStatement":                     reflect.TypeOf(accounting.BankStatement{}),
		"BankStatementLine":                 reflect.TypeOf(accounting.BankStatementLine{}),
		"ReceiptSummary":                    reflect.TypeOf(accounting.ReceiptSummary{}),
		"ReceiptAllocation":                 reflect.TypeOf(accounting.ReceiptAllocation{}),
		"ReceiptDetail":                     reflect.TypeOf(accounting.ReceiptDetail{}),
		"CreditSummary":                     reflect.TypeOf(accounting.CreditSummary{}),
		"TaskNotice":                        reflect.TypeOf(clearance.TaskNotice{}),
		"Profile":                           reflect.TypeOf(party.Profile{}),
		"Identity":                          reflect.TypeOf(party.Identity{}),
		"Evidence":                          reflect.TypeOf(party.Evidence{}),
		"Address":                           reflect.TypeOf(party.Address{}),
		"Contact":                           reflect.TypeOf(party.Contact{}),
		"Draft":                             reflect.TypeOf(party.Draft{}),
		"ApplicantGuidance":                 reflect.TypeOf(party.Guidance{}),
		"CompulsoryRegistration":            reflect.TypeOf(party.CompulsoryRegistration{}),
		"CompletenessResult":                reflect.TypeOf(party.CompletenessResult{}),
		"FieldIssue":                        reflect.TypeOf(party.FieldIssue{}),
		"FieldError":                        reflect.TypeOf(api.FieldError{}),
		"Problem":                           reflect.TypeOf(api.Problem{}),
		"Choice":                            reflect.TypeOf(countrypack.Choice{}),
		"DocumentChoice":                    reflect.TypeOf(countrypack.DocumentChoice{}),
		"PublicChoices":                     reflect.TypeOf(countrypack.PublicChoices{}),
		"TaxChoice":                         reflect.TypeOf(countrypack.TaxChoice{}),
		"TaxDecision":                       reflect.TypeOf(countrypack.TaxDecision{}),
		"HistoryEntry":                      reflect.TypeOf(audit.HistoryEntry{}),
		"Decision":                          reflect.TypeOf(registration.Decision{}),
		"TaxpayerSummary":                   reflect.TypeOf(registration.TaxpayerSummary{}),
		"TradingPass":                       reflect.TypeOf(registration.TradingPass{}),
		"RiskAssessment":                    reflect.TypeOf(registration.RiskAssessment{}),
		"RiskDelivery":                      reflect.TypeOf(registration.RiskDelivery{}),
		"CheckAttempt":                      reflect.TypeOf(registration.CheckAttempt{}),
		"CheckResultReceipt":                reflect.TypeOf(registration.CheckResultReceipt{}),
		"SizeDecision":                      reflect.TypeOf(countrypack.SizeDecision{}),
		"ServiceGroupDecision":              reflect.TypeOf(countrypack.ServiceGroupDecision{}),
		"SegmentationDecision":              reflect.TypeOf(countrypack.SegmentationDecision{}),
		"SegmentationRecord":                reflect.TypeOf(registration.SegmentationRecord{}),
		"SegmentationView":                  reflect.TypeOf(registration.SegmentationView{}),
		"Candidate":                         reflect.TypeOf(duplicate.Candidate{}),
		"NameFieldScore":                    reflect.TypeOf(duplicate.NameFieldScore{}),
		"TypeStatusRequest":                 reflect.TypeOf(registration.TypeStatusRequest{}),
		"SuspensionClearanceView":           reflect.TypeOf(registration.SuspensionClearanceView{}),
		"SuspensionCaseCheck":               reflect.TypeOf(registration.SuspensionCaseCheck{}),
		"SuspensionGateView":                reflect.TypeOf(registration.SuspensionGateView{}),
		"SuspensionCase":                    reflect.TypeOf(registration.SuspensionCase{}),
		"SuspensionCheck":                   reflect.TypeOf(registration.SuspensionCheck{}),
		"DeregistrationRefundRequest":       reflect.TypeOf(registration.DeregistrationRefundRequest{}),
		"TypeRegistration":                  reflect.TypeOf(registration.TypeRegistration{}),
		"Application":                       reflect.TypeOf(registration.Application{}),
		"ChangeSetReview":                   reflect.TypeOf(registration.ChangeSetReview{}),
		"FieldChange":                       reflect.TypeOf(registration.FieldChange{}),
		"ProfileView":                       reflect.TypeOf(registration.ProfileView{}),
		"RepresentativeAgent":               reflect.TypeOf(registration.RepresentativeAgent{}),
		"RepresentativeRoleChangeRequest":   reflect.TypeOf(registration.RepresentativeRoleChangeRequest{}),
		"RepresentativeRoleDecisionRequest": reflect.TypeOf(registration.RepresentativeRoleDecisionRequest{}),
		"RepresentativeRoleChange":          reflect.TypeOf(registration.RepresentativeRoleChange{}),
		"OwnershipDeclaration":              reflect.TypeOf(registration.OwnershipDeclaration{}),
		"OwnershipVersion":                  reflect.TypeOf(registration.OwnershipVersion{}),
		"BODSExport":                        reflect.TypeOf(registration.BODSExport{}),
		"BODSEntity":                        reflect.TypeOf(registration.BODSEntity{}),
		"BODSPerson":                        reflect.TypeOf(registration.BODSPerson{}),
		"BODSRelationship":                  reflect.TypeOf(registration.BODSRelationship{}),
		"OwnershipParty":                    reflect.TypeOf(registration.OwnershipParty{}),
		"EffectiveOwnership":                reflect.TypeOf(registration.EffectiveOwnership{}),
		"EffectiveOwner":                    reflect.TypeOf(registration.EffectiveOwner{}),
		"OwnershipPath":                     reflect.TypeOf(registration.OwnershipPath{}),
		"PathLink":                          reflect.TypeOf(registration.PathLink{}),
		"CycleFlag":                         reflect.TypeOf(registration.CycleFlag{}),
		"RepresentativeMandate":             reflect.TypeOf(registration.RepresentativeMandate{}),
		"OwnerClosure":                      reflect.TypeOf(registration.OwnerClosure{}),
		"OwnerClosureProposal":              reflect.TypeOf(registration.OwnerClosureProposal{}),
		"TaxpayerStatusRequest":             reflect.TypeOf(registration.TaxpayerStatusRequest{}),
		"ProofRequirement":                  reflect.TypeOf(registration.ProofRequirement{}),
		"DeregistrationGroundVerification":  reflect.TypeOf(registration.DeregistrationGroundVerification{}),
		"EffectivePermission":               reflect.TypeOf(registration.EffectivePermission{}),
		"EffectivePermissionsView":          reflect.TypeOf(registration.EffectivePermissionsView{}),
		"OutstandingRequest":                reflect.TypeOf(registration.OutstandingRequest{}),
		"TaxpayerStatusView":                reflect.TypeOf(registration.TaxpayerStatusView{}),
		"DormantTransition":                 reflect.TypeOf(registration.DormantTransition{}),
		"DormancyException":                 reflect.TypeOf(registration.DormancyException{}),
		"DailyWorkStep":                     reflect.TypeOf(registration.DailyWorkStep{}),
		"DueWorkResult":                     reflect.TypeOf(registration.DueWorkResult{}),
		"TransferCaseView":                  reflect.TypeOf(registration.TransferCaseView{}),
		"TransferCase":                      reflect.TypeOf(registration.TransferCase{}),
		"TransferWarning":                   reflect.TypeOf(registration.TransferWarning{}),
		"TransferAcceptanceTask":            reflect.TypeOf(registration.TransferAcceptanceTask{}),
		"TypeRegistrationBatch":             reflect.TypeOf(registration.TypeRegistrationBatch{}),
		"TaxChoiceEvaluation":               reflect.TypeOf(registration.TaxChoiceEvaluation{}),
		"TimelineEntry":                     reflect.TypeOf(audit.TimelineEntry{}),
		"TimelinePage":                      reflect.TypeOf(audit.TimelinePage{}),
		"ProgressEntry":                     reflect.TypeOf(audit.ProgressEntry{}),
		"ProgressView":                      reflect.TypeOf(audit.ProgressView{}),
		"FilingRequest":                     reflect.TypeOf(filing.RequestView{}),
		"FilingRequestHistoryEntry":         reflect.TypeOf(filing.RequestHistoryEntry{}),
		"GroupExtensionMember":              reflect.TypeOf(filing.GroupExtensionMemberView{}),
		"FilingWorkItem":                    reflect.TypeOf(filing.WorkItem{}),
		"LiabilityHandoff":                  reflect.TypeOf(filing.LiabilityHandoffView{}),
		"ReviewClearance":                   reflect.TypeOf(filing.ReviewClearanceView{}),
		"FilingPerformanceChannelRow":       reflect.TypeOf(filing.PerformanceChannelRow{}),
		"FilingPerformanceReport":           reflect.TypeOf(filing.PerformanceReport{}),
		"FilingPerformanceReportRow":        reflect.TypeOf(filing.PerformanceReportRow{}),
		"ReturnAssessment":                  reflect.TypeOf(filing.AssessmentView{}),
		"ReturnChange":                      reflect.TypeOf(filing.ReturnChange{}),
		"ReturnComparison":                  reflect.TypeOf(filing.ReturnComparison{}),
		"ReturnCorrection":                  reflect.TypeOf(filing.CorrectionItemView{}),
		"ReturnValidation":                  reflect.TypeOf(filing.ReturnValidation{}),
		"ReturnValidationWarning":           reflect.TypeOf(filing.ReturnValidationWarning{}),
		"ScheduleUpload":                    reflect.TypeOf(filing.ScheduleUploadView{}),
		"ReturnFinding":                     reflect.TypeOf(filing.PostFilingFindingView{}),
		"ReturnVersion":                     reflect.TypeOf(filing.ReturnVersionView{}),
		"ReturnVersionContent":              reflect.TypeOf(filing.ReturnVersionContent{}),
		"ReturnVersionHistoryEntry":         reflect.TypeOf(filing.ReturnVersionHistoryEntry{}),
		"DeemedAssessment":                  reflect.TypeOf(filing.DeemedAssessmentView{}),
		"DeemedBaseline":                    reflect.TypeOf(filing.DeemedBaselineView{}),
		"ReturnReceipt":                     reflect.TypeOf(filing.ReturnReceiptView{}),
		"SubmissionBatch":                   reflect.TypeOf(filing.SubmissionBatchView{}),
		"SubmissionBatchItem":               reflect.TypeOf(filing.SubmissionBatchItemView{}),
		"ReceiptVerification":               reflect.TypeOf(filing.ReceiptVerificationView{}),
		"BarcodeDecoding":                   reflect.TypeOf(paper.BarcodeDecodingView{}),
		"CaptureAttempt":                    reflect.TypeOf(paper.CaptureAttemptView{}),
		"CaptureDiscrepancy":                reflect.TypeOf(paper.CaptureDiscrepancy{}),
		"CaptureResolution":                 reflect.TypeOf(paper.CaptureResolution{}),
		"CaptureWorkspace":                  reflect.TypeOf(paper.CaptureWorkspace{}),
		"FilingReceiptPrint":                reflect.TypeOf(paper.PrintView{}),
		"PaperBatch":                        reflect.TypeOf(paper.BatchView{}),
		"PaperBatchAssembly":                reflect.TypeOf(paper.BatchAssemblyView{}),
		"PaperBatchDocument":                reflect.TypeOf(paper.BatchDocumentView{}),
		"PaperDocument":                     reflect.TypeOf(paper.DocumentView{}),
		"PaperReceipt":                      reflect.TypeOf(paper.ReceiptView{}),
		"PrepopulatedReturn":                reflect.TypeOf(paper.PrepopulatedReturnView{}),
		"PrepopulatedReturnPrint":           reflect.TypeOf(paper.PrepopulatedPrintView{}),
	}
	for name, typ := range responses {
		assertSchema(t, spec, name, typ, nil, true)
	}

	variants := asSlice(t, schemaMap(t, spec, "ReviseDraftRequest")["oneOf"])
	var alternatives []string
	for _, variant := range variants {
		fields := schemaRequired(t, asMap(t, variant))
		if len(fields) != 1 {
			t.Fatalf("each draft revision variant must require one input, got %v", fields)
		}
		alternatives = append(alternatives, fields[0])
	}
	if !sameStrings(sortedCopy(alternatives), []string{"assisted_edit", "profile"}) {
		t.Fatalf("draft revision must require either profile or assisted_edit, got %v", alternatives)
	}

	requests := map[string]struct {
		typ      reflect.Type
		required []string
	}{
		"CreateDraftRequest":                    {createReqType, []string{"kind", "purpose", "profile"}},
		"BankReferenceRequest":                  {reflect.TypeOf(accounting.BankReferenceRequest{}), []string{"bank_reference"}},
		"BankReconciliationRequest":             {reflect.TypeOf(accounting.BankReconciliationRequest{}), []string{"bank_account", "from_on", "to_on"}},
		"BankStatementLineMatchRequest":         {reflect.TypeOf(accounting.BankStatementLineMatchRequest{}), []string{"ledger_lines"}},
		"BankStatementLineExplanationRequest":   {reflect.TypeOf(accounting.BankStatementLineExplanationRequest{}), []string{"reason"}},
		"CreditSweepRequest":                    {reflect.TypeOf(accounting.CreditSweepRequest{}), nil},
		"CashOfficePaymentRequest":              {reflect.TypeOf(paymentsmodule.CashOfficePaymentRequest{}), []string{"mode", "amount"}},
		"CounterPaymentRequest":                 {reflect.TypeOf(paymentsmodule.CounterPaymentRequest{}), []string{"session", "mode", "amount", "reference"}},
		"ChequeDishonourRequest":                {reflect.TypeOf(paymentsmodule.ChequeDishonourRequest{}), []string{"reason"}},
		"PayoutAccountVerificationRequest":      {reflect.TypeOf(paymentsmodule.PayoutAccountVerificationRequest{}), []string{"method"}},
		"CreatePayoutAccountLinkRequest":        {reflect.TypeOf(paymentsmodule.CreatePayoutAccountLinkRequest{}), []string{"account_reference", "taxpayers"}},
		"CreateAgencyClaimRequest":              {reflect.TypeOf(paymentsmodule.CreateAgencyClaimRequest{}), []string{"agency", "taxpayer_reference", "amount_outstanding", "basis", "evidence_sha256"}},
		"AgencyClaimDecisionRequest":            {reflect.TypeOf(paymentsmodule.AgencyClaimDecisionRequest{}), []string{"decision"}},
		"RefundRecommendationRequest":           {reflect.TypeOf(paymentsmodule.RefundRecommendationRequest{}), []string{"rationale"}},
		"RefundDecisionRequest":                 {reflect.TypeOf(paymentsmodule.RefundDecisionRequest{}), []string{"decision", "rationale"}},
		"RefundFundingRequest":                  {reflect.TypeOf(paymentsmodule.RefundFundingRequest{}), []string{"claims"}},
		"PayoutBatchRequest":                    {reflect.TypeOf(paymentsmodule.PayoutBatchRequest{}), []string{"claims"}},
		"CreateOperatorReimbursementRequest":    {reflect.TypeOf(paymentsmodule.CreateOperatorReimbursementRequest{}), []string{"payout_account_reference", "claims"}},
		"PayoutOutcomeRequest":                  {reflect.TypeOf(paymentsmodule.PayoutOutcomeRequest{}), []string{"outcome"}},
		"CircuitBreakerRequest":                 {reflect.TypeOf(paymentsmodule.CircuitBreakerRequest{}), []string{"scope", "target", "kind"}},
		"CircuitBreakerDecisionRequest":         {reflect.TypeOf(paymentsmodule.CircuitBreakerDecisionRequest{}), []string{"decision"}},
		"RefundInformationRequestInput":         {reflect.TypeOf(paymentsmodule.RefundInformationRequestInput{}), []string{"description"}},
		"RefundInformationRequestResponse":      {reflect.TypeOf(paymentsmodule.RefundInformationRequestResponse{}), []string{"evidence_sha256"}},
		"RefundVerificationOutcomeRequest":      {reflect.TypeOf(paymentsmodule.RefundVerificationOutcomeRequest{}), []string{"recommendation", "evidence_sha256"}},
		"RefundLaneOverrideRequest":             {reflect.TypeOf(paymentsmodule.RefundLaneOverrideRequest{}), []string{"lane", "rationale"}},
		"EnrichmentAnswerRequest":               {reflect.TypeOf(paymentsmodule.EnrichmentAnswerRequest{}), []string{"answer"}},
		"CreateTillRequest":                     {reflect.TypeOf(paymentsmodule.CreateTillRequest{}), nil},
		"PrepareTillSessionRequest":             {reflect.TypeOf(paymentsmodule.PrepareTillSessionRequest{}), []string{"float"}},
		"SuspendTillSessionRequest":             {reflect.TypeOf(paymentsmodule.SuspendTillSessionRequest{}), nil},
		"TillSessionTransitionRequest":          {reflect.TypeOf(paymentsmodule.TillSessionTransitionRequest{}), nil},
		"CloseTillSessionRequest":               {reflect.TypeOf(paymentsmodule.CloseTillSessionRequest{}), []string{"counted_cash"}},
		"ReconcileTillSessionRequest":           {reflect.TypeOf(paymentsmodule.ReconcileTillSessionRequest{}), nil},
		"CreateDepositSlipRequest":              {reflect.TypeOf(paymentsmodule.CreateDepositSlipRequest{}), []string{"day", "mode"}},
		"DepositSlipDecisionRequest":            {reflect.TypeOf(paymentsmodule.DepositSlipDecisionRequest{}), []string{"decision"}},
		"DepositSlipBankReceiptRequest":         {reflect.TypeOf(paymentsmodule.DepositSlipBankReceiptRequest{}), []string{"bank_receipt"}},
		"CloseCashOfficeDayRequest":             {reflect.TypeOf(paymentsmodule.CloseCashOfficeDayRequest{}), nil},
		"TouristExitCheckRequest":               {reflect.TypeOf(paymentsmodule.TouristExitCheckRequest{}), []string{"verification_code", "residency_rule"}},
		"TouristInspectionRequest":              {reflect.TypeOf(paymentsmodule.TouristInspectionRequest{}), []string{"decision"}},
		"TouristPayoutRequest":                  {reflect.TypeOf(paymentsmodule.TouristPayoutRequest{}), nil},
		"CreateRefundOperatorRequest":           {reflect.TypeOf(paymentsmodule.CreateRefundOperatorRequest{}), []string{"principal", "licence_number", "licence_valid_until", "bond_amount", "bond_expires_on", "commission"}},
		"PaymentSenderFamilyAdoptionRequest":    {reflect.TypeOf(paymentsmodule.SenderFamilyAdoptionRequest{}), []string{"reference"}},
		"CreatePaymentOrderRequest":             {reflect.TypeOf(paymentsmodule.CreatePaymentOrderRequest{}), []string{"kind"}},
		"PaymentOrderLineInput":                 {reflect.TypeOf(paymentsmodule.PaymentOrderLineInput{}), []string{"liability_reference", "amount"}},
		"PayPaymentOrderRequest":                {reflect.TypeOf(paymentsmodule.PayPaymentOrderRequest{}), []string{"channel", "bank_account", "value_date"}},
		"CancelPaymentOrderRequest":             {reflect.TypeOf(paymentsmodule.CancelPaymentOrderRequest{}), []string{"reason"}},
		"PaymentCancellationRequest":            {reflect.TypeOf(paymentsmodule.PaymentCancellationRequest{}), []string{"reason"}},
		"PaymentProblemReportRequest":           {reflect.TypeOf(paymentsmodule.PaymentProblemReportRequest{}), []string{"class", "source_party"}},
		"PaymentReceiptCopyRequest":             {reflect.TypeOf(paymentsmodule.PaymentReceiptCopyRequest{}), []string{"reason"}},
		"PlanRequest":                           {reflect.TypeOf(paymentsmodule.PlanRequest{}), []string{"track", "instalments", "method", "down_payment"}},
		"PlanSubmissionRequest":                 {reflect.TypeOf(paymentsmodule.PlanSubmissionRequest{}), nil},
		"PlanDecisionRequest":                   {reflect.TypeOf(paymentsmodule.PlanDecisionRequest{}), []string{"decision"}},
		"PlanWithdrawalRequest":                 {reflect.TypeOf(paymentsmodule.PlanWithdrawalRequest{}), nil},
		"PlanTerminationRequest":                {reflect.TypeOf(paymentsmodule.PlanTerminationRequest{}), nil},
		"PlanTerminationDecisionRequest":        {reflect.TypeOf(paymentsmodule.PlanTerminationDecisionRequest{}), []string{"decision"}},
		"ProviderCallbackRequest":               {reflect.TypeOf(paymentsmodule.ProviderCallbackRequest{}), []string{"provider_reference", "amount"}},
		"StatementIssueRequest":                 {reflect.TypeOf(accounting.StatementIssueRequest{}), []string{"from", "to", "channel"}},
		"ReviseDraftRequest":                    {reviseReqType, []string{"revision"}},
		"LightRequest":                          {reflect.TypeOf(registration.LightRequest{}), []string{"kind", "profile", "pass_reason"}},
		"SubmitRequest":                         {reflect.TypeOf(registration.SubmitRequest{}), []string{"revision"}},
		"ReasonRequest":                         {reflect.TypeOf(registration.ReasonRequest{}), []string{"revision", "reason"}},
		"ConversionRequest":                     {reflect.TypeOf(registration.ConversionRequest{}), []string{"revision", "kind", "profile"}},
		"ReviseRequest":                         {reflect.TypeOf(registration.ReviseRequest{}), []string{"revision", "profile"}},
		"RegistrationApproveRequest":            {reflect.TypeOf(registration.ApproveRequest{}), []string{"revision"}},
		"TypeApproveRequest":                    {reflect.TypeOf(registration.ApproveRequest{}), nil},
		"TypeReasonRequest":                     {reflect.TypeOf(registration.ReasonRequest{}), []string{"reason"}},
		"TypeStatusDecisionRequest":             {reflect.TypeOf(registration.TypeStatusDecisionRequest{}), []string{"reason"}},
		"SuspensionGateDecisionRequest":         {reflect.TypeOf(registration.SuspensionGateDecisionRequest{}), []string{"outcome"}},
		"SuspensionCaseDecisionRequest":         {reflect.TypeOf(registration.SuspensionCaseDecisionRequest{}), nil},
		"RefundSettlementRequest":               {reflect.TypeOf(registration.RefundSettlementRequest{}), []string{"case_reference", "refund_reference"}},
		"DeregistrationVerificationRequest":     {reflect.TypeOf(registration.DeregistrationVerificationRequest{}), nil},
		"TaxpayerStatusDecisionRequest":         {reflect.TypeOf(registration.TaxpayerStatusDecisionRequest{}), []string{"reason"}},
		"ResolveRequest":                        {reflect.TypeOf(registration.ResolveRequest{}), []string{"revision", "resolution", "reason"}},
		"EvaluateSelectionsRequest":             {reflect.TypeOf(registration.EvaluateSelectionsRequest{}), nil},
		"RequestTaxTypesRequest":                {reflect.TypeOf(registration.RequestTaxTypesRequest{}), []string{"selections"}},
		"OwnershipRequest":                      {reflect.TypeOf(registration.OwnershipRequest{}), []string{"entity_kind", "declarations"}},
		"RepresentativeRegistrationRequest":     {reflect.TypeOf(registration.RepresentativeRegistrationRequest{}), []string{"kind"}},
		"OfferMandateRequest":                   {reflect.TypeOf(registration.OfferMandateRequest{}), []string{"representative", "actions", "valid_from", "valid_until"}},
		"MandateActionRequest":                  {reflect.TypeOf(registration.MandateActionRequest{}), nil},
		"TaxpayerStatusProposalRequest":         {reflect.TypeOf(registration.TaxpayerStatusProposalRequest{}), []string{"proposed_state", "reason"}},
		"TypeRegistrationStatusProposalRequest": {reflect.TypeOf(registration.TypeStatusProposalRequest{}), []string{"proposed_state", "reason"}},
		"DueWorkRequest":                        {reflect.TypeOf(registration.DueWorkRequest{}), nil},
		"RelocationRequest":                     {reflect.TypeOf(registration.RelocationRequest{}), []string{"address", "reason"}},
		"AuthorityTransferRequest":              {reflect.TypeOf(registration.AuthorityTransferRequest{}), []string{"to_office", "to_segment", "address", "reason"}},
		"SegmentChangeRequest":                  {reflect.TypeOf(registration.SegmentChangeRequest{}), []string{"segment", "reason"}},
		"TransferApprovalRequest":               {reflect.TypeOf(registration.TransferApprovalRequest{}), []string{"revision"}},
		"NewCheckCycleRequest":                  {reflect.TypeOf(registration.NewCheckCycleRequest{}), []string{"revision", "reason"}},
		"CheckResultRequest":                    {reflect.TypeOf(registration.CheckResultRequest{}), []string{"revision", "provider", "cycle", "attempt", "outcome"}},
		"ProfileInput":                          {profileInputType, nil},
		"BarcodeDecodingRequest":                {reflect.TypeOf(paper.BarcodeDecodingInput{}), []string{"payload"}},
		"CaptureAttemptRequest":                 {reflect.TypeOf(paper.CaptureAttemptInput{}), nil},
		"CaptureResolutionRequest":              {reflect.TypeOf(paper.CaptureResolutionInput{}), []string{"revision", "resolved_value"}},
		"ExtensionRequest":                      {reflect.TypeOf(filing.ExtensionRequestInput{}), []string{"reason"}},
		"CancellationRequest":                   {reflect.TypeOf(filing.CancellationRequestInput{}), []string{"reason"}},
		"ReattributionRequest":                  {reflect.TypeOf(filing.ReattributionRequestInput{}), []string{"target_obligation", "reason"}},
		"WaiverRequest":                         {reflect.TypeOf(filing.WaiverRequestInput{}), []string{"reason"}},
		"ElectronicFilingWaiverRequest":         {reflect.TypeOf(filing.ElectronicFilingWaiverRequestInput{}), []string{"tin", "return_type", "period_start", "reason"}},
		"GroupExtensionRequest":                 {reflect.TypeOf(filing.GroupExtensionRequestInput{}), []string{"return_type", "period_start", "new_due_date", "reason", "members"}},
		"FilingRequestDecision":                 {reflect.TypeOf(filing.RequestDecisionInput{}), []string{"decision"}},
		"FilingRequestWithdrawal":               {reflect.TypeOf(filing.RequestWithdrawalInput{}), nil},
		"ReturnSubmission":                      {reflect.TypeOf(filing.ReturnSubmissionInput{}), nil},
		"SubmissionBatchRequest":                {reflect.TypeOf(filing.SubmissionBatchInput{}), []string{"items"}},
		"ReturnAmendmentRequest":                {reflect.TypeOf(filing.ReturnAmendmentInput{}), []string{"reason"}},
		"OfficerRevisionRequest":                {reflect.TypeOf(filing.OfficerRevisionRequestInput{}), []string{"reason", "fields"}},
		"ReviewClearanceRequest":                {reflect.TypeOf(filing.ReviewClearanceInput{}), []string{"reason"}},
		"PaperBatchAssemblyRequest":             {reflect.TypeOf(paper.BatchAssemblyInput{}), nil},
		"PaperBatchCountRequest":                {reflect.TypeOf(paper.BatchCountInput{}), []string{"physical_count"}},
		"PaperBatchReceiptRequest":              {reflect.TypeOf(paper.BatchReceiptInput{}), []string{"physical_count"}},
		"PaperReceiptRequest":                   {reflect.TypeOf(paper.ReceiptInput{}), []string{"tin", "return_type", "period_start", "stamp_date", "office"}},
		"IntakeCorrectionRequest":               {reflect.TypeOf(paper.IntakeCorrectionInput{}), []string{"reason"}},
		"CreateDeemedAssessmentRequest":         {reflect.TypeOf(filing.DeemedAssessmentCreateInput{}), []string{"obligation", "amount", "basis"}},
		"UpdateDeemedAssessmentRequest":         {reflect.TypeOf(filing.DeemedAssessmentUpdateInput{}), []string{"revision", "amount", "basis"}},
	}
	for name, specReq := range requests {
		assertSchema(t, spec, name, specReq.typ, specReq.required, false)
	}

	// TraderEnquiry has a custom flat JSON representation: envelope metadata plus
	// the union of fields granted for trader enquiries by the reference pack.
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	expected := map[string]bool{"recipient": true, "outcome": true, "reason": true}
	for _, grant := range pack.Grants {
		if grant.Purpose != "trader enquiry" {
			continue
		}
		for _, field := range grant.Fields {
			expected[field] = true
		}
	}
	traderSchema := schemaMap(t, spec, "TraderEnquiry")
	var wantProps []string
	for name := range expected {
		wantProps = append(wantProps, name)
	}
	sort.Strings(wantProps)
	if !sameStrings(schemaPropertyNames(t, traderSchema), wantProps) {
		t.Errorf("TraderEnquiry properties = %v, want %v", schemaPropertyNames(t, traderSchema), wantProps)
	}
	if !sameStrings(schemaRequired(t, traderSchema), []string{"outcome"}) {
		t.Errorf("TraderEnquiry required = %v, want [outcome]", schemaRequired(t, traderSchema))
	}
}

func enumFor(t *testing.T, spec map[string]any, schemaName, property string) []string {
	t.Helper()
	schema := schemaMap(t, spec, schemaName)
	prop := asMap(t, asMap(t, schema["properties"])[property])
	if ref, ok := prop["$ref"].(string); ok {
		prop = asMap(t, resolveLocalRef(t, spec, ref))
	}
	raw, ok := prop["enum"]
	if !ok {
		t.Fatalf("%s.%s has no enum", schemaName, property)
	}
	return sortedCopy(stringList(t, raw))
}

func assertConflictReasonsMatchConstants(t *testing.T, spec map[string]any, guide string) {
	t.Helper()
	schemas := asMap(t, asMap(t, spec["components"])["schemas"])
	schema := asMap(t, schemas["ConflictReason"])
	if asString(t, schema["type"]) != "string" {
		t.Fatalf("ConflictReason type = %q, want string", asString(t, schema["type"]))
	}
	got := sortedCopy(stringList(t, schema["enum"]))
	loaded := domain.AllConflictReasons()
	want := make([]string, 0, len(loaded))
	for _, code := range loaded {
		want = append(want, string(code))
	}
	want = sortedCopy(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ConflictReason enum = %v, want %v", got, want)
	}
	description := asString(t, asMap(t, spec["info"])["description"])
	for _, code := range want {
		if !strings.Contains(description, "`"+code+"`") {
			t.Errorf("OpenAPI info.description does not name conflict reason %q", code)
		}
		if !strings.Contains(guide, "- `"+code+"`") {
			t.Errorf("guide does not list conflict reason %q", code)
		}
	}
	responses := asMap(t, asMap(t, spec["components"])["responses"])
	conflict := asMap(t, responses["Conflict"])
	if !strings.Contains(asString(t, conflict["description"]), "ConflictReason") {
		t.Errorf("Conflict response description does not reference ConflictReason")
	}
	examples := asMap(t, asMap(t, spec["components"])["examples"])
	example := asMap(t, asMap(t, examples["ConflictProblemExample"])["value"])
	issues := asSlice(t, example["errors"])
	if len(issues) != 1 {
		t.Fatalf("ConflictProblemExample errors = %v, want one issue", example["errors"])
	}
	issue := asMap(t, issues[0])
	pointer := asString(t, issue["pointer"])
	reason := asString(t, issue["reason"])
	if !strings.HasPrefix(pointer, "/") || !slices.Contains(want, reason) {
		t.Errorf("ConflictProblemExample issue = %+v, want JSON Pointer and ConflictReason", issue)
	}
	if strings.TrimSpace(asString(t, issue["detail"])) == "" {
		t.Errorf("ConflictProblemExample issue has no detail")
	}
}

func assertForbiddenReasonsMatchConstants(t *testing.T, spec map[string]any, guide string) {
	t.Helper()
	schemas := asMap(t, asMap(t, spec["components"])["schemas"])
	schema := asMap(t, schemas["ForbiddenReason"])
	if asString(t, schema["type"]) != "string" {
		t.Fatalf("ForbiddenReason type = %q, want string", asString(t, schema["type"]))
	}
	got := sortedCopy(stringList(t, schema["enum"]))
	loaded := domain.AllForbiddenReasons()
	want := make([]string, 0, len(loaded))
	for _, code := range loaded {
		want = append(want, string(code))
	}
	want = sortedCopy(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ForbiddenReason enum = %v, want %v", got, want)
	}
	for _, code := range want {
		if !strings.Contains(guide, "- `"+code+"`") {
			t.Errorf("guide does not list forbidden reason %q", code)
		}
	}
	responses := asMap(t, asMap(t, spec["components"])["responses"])
	forbidden := asMap(t, responses["Forbidden"])
	description := asString(t, forbidden["description"])
	if !strings.Contains(description, "ForbiddenReason") {
		t.Errorf("Forbidden response description does not reference ForbiddenReason")
	}
	if !strings.Contains(description, "errors") {
		t.Errorf("Forbidden response description does not document errors issues")
	}
	examples := asMap(t, asMap(t, spec["components"])["examples"])
	example := asMap(t, asMap(t, examples["ForbiddenProblemExample"])["value"])
	if raw, ok := example["errors"]; ok && len(asSlice(t, raw)) != 0 {
		t.Errorf("ForbiddenProblemExample errors = %v, want none for a plain refusal", raw)
	}
}

func assertEnum(t *testing.T, spec map[string]any, schemaName, property string, expected []string) {
	t.Helper()
	got := enumFor(t, spec, schemaName, property)
	want := sortedCopy(expected)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s.%s enum = %v, want %v", schemaName, property, got, want)
	}
}

func assertEnumsAndErrorsMatchConstants(t *testing.T, spec map[string]any) {
	t.Helper()
	info := asMap(t, spec["info"])
	description := asString(t, info["description"])
	codes := []domain.Code{
		domain.CodeBadRequest, domain.CodeUnauthorized, domain.CodeForbidden,
		domain.CodeNotFound, domain.CodeConflict, domain.CodeInvalid, domain.CodeUnavailable,
	}
	expectedStatuses := []int{400, 401, 403, 404, 409, 422, 503}
	responseComponents := asMap(t, asMap(t, spec["components"])["responses"])
	for index, code := range codes {
		if !strings.Contains(description, "`"+string(code)+"`") {
			t.Errorf("OpenAPI info.description does not name error code %q", code)
		}
		status := api.Status(domain.NewError(code, "test"))
		if status != expectedStatuses[index] {
			t.Errorf("api.Status(%s) = %d, want %d", code, status, expectedStatuses[index])
		}
	}
	for _, component := range responseComponents {
		body := asMap(t, component)
		if _, ok := body["description"]; !ok {
			t.Error("error response component has no description")
		}
		content := asMap(t, asMap(t, body["content"])[api.ProblemMediaType])
		schema := asMap(t, content["schema"])
		if ref, ok := schema["$ref"].(string); ok && ref != "#/components/schemas/Problem" {
			t.Errorf("error response schema ref = %q, want Problem", ref)
		}
	}
	// Response state enums tied directly to Go constants.
	assertEnum(t, spec, "Application", "state", []string{
		registration.StateDraft, registration.StateSubmitted, registration.StateHeld,
		registration.StateReturned, registration.StateRejected, registration.StateApproved,
		registration.StateCompleted, registration.StateCancelled, string(party.StateProgramme),
	})
	assertEnum(t, spec, "Application", "kind", []string{duplicate.KindIndividual, duplicate.KindOrganisation})
	assertEnum(t, spec, "Application", "purpose", []string{"full", "light", party.PurposeDigitalVAT, party.PurposeProgramme, party.PurposeProfileAmendment, party.PurposeConversion})
	assertEnum(t, spec, "Application", "source", []string{"self_service", "assisted"})
	assertEnum(t, spec, "Decision", "action", []string{
		registration.DecisionSubmitted, registration.DecisionHeld, registration.DecisionReturned,
		registration.DecisionRejected, registration.DecisionApproved, registration.DecisionWithdrawn,
		registration.DecisionRevised, registration.DecisionActivated, registration.DecisionBlocked,
		registration.DecisionStatusProposed, registration.DecisionStatusRejected,
		registration.DecisionSuspended, registration.DecisionReactivated, registration.DecisionClosed,
		registration.DecisionDormant, registration.DecisionDeregistered, registration.DecisionDeceased,
		registration.DecisionClosureBlocked, registration.DecisionStatusCancelled,
	})
	typeStates := []string{
		registration.TypeRegistrationStatePending, registration.TypeRegistrationStateApproved,
		registration.TypeRegistrationStateRejected, registration.TypeRegistrationStateActive,
		registration.TypeRegistrationStateSuspended, registration.TypeRegistrationStateClosed,
		registration.TypeRegistrationStateCancelled,
	}
	assertEnum(t, spec, "TypeRegistration", "state", typeStates)
	assertPackTaxTypes(t, spec)
	assertEnum(t, spec, "TypeRegistration", "effective_state", []string{"active", "restricted"})
	assertEnum(t, spec, "TypeRegistration", "parent_state", historicalParentStates())
	assertEnum(t, spec, "TypeRegistration", "effective_reason", restrictionReasons())
	assertEnum(t, spec, "TypeStatusRequest", "previous_state", typeStates)
	assertEnum(t, spec, "TypeStatusRequest", "proposed_state", []string{
		registration.TypeStatusProposalSuspended, registration.TypeStatusProposalReactivate,
		registration.TypeStatusProposalClose, registration.TypeStatusProposalCancel,
	})
	assertEnum(t, spec, "TypeStatusRequest", "decision_state", []string{
		registration.TypeStatusRequestPending, registration.TypeStatusRequestApproved,
		registration.TypeStatusRequestRejected, registration.TypeStatusRequestCancelled,
	})
	assertEnum(t, spec, "TaxpayerStatusRequest", "previous_state", taxpayerStates())
	assertEnum(t, spec, "TaxpayerStatusRequest", "proposed_state", []string{
		registration.TaxpayerStatusSuspended, registration.TaxpayerStatusActive,
		registration.TaxpayerStatusDeregistered, registration.TaxpayerStatusDeceased,
	})
	assertEnum(t, spec, "TaxpayerStatusView", "status", taxpayerStates())
	assertEnum(t, spec, "TaxpayerSummary", "status", taxpayerStates())
	assertEnum(t, spec, "EffectivePermission", "parent_state", historicalParentStates())
	assertEnum(t, spec, "EffectivePermission", "type_state", typeStates)
	assertEnum(t, spec, "EffectivePermission", "effective_state", []string{"active", "restricted"})
	assertEnum(t, spec, "EffectivePermission", "reason", restrictionReasons())
	assertEnum(t, spec, "EffectivePermissionsView", "parent_state", historicalParentStates())
	assertEnum(t, spec, "EffectivePermissionsView", "parent_restriction", []string{
		registration.RestrictionParentSuspended, registration.RestrictionParentDormant,
		registration.RestrictionParentInactive,
	})
	assertEnum(t, spec, "TradingPass", "reason", []string{"non_resident", "occasional_trade"})
	assertEnum(t, spec, "TradingPass", "state", []string{"live", "expired", "revoked", "converted", "not_started"})
	assertEnum(t, spec, "PaymentInstruction", "state", []string{
		paymentsmodule.InstructionStateSent, paymentsmodule.InstructionStateAnswered, paymentsmodule.InstructionStateRefused,
	})
	assertEnum(t, spec, "AgencyClaim", "state", []string{
		paymentsmodule.AgencyClaimStateProposed, paymentsmodule.AgencyClaimStateActive,
		paymentsmodule.AgencyClaimStateRejected, paymentsmodule.AgencyClaimStateWithdrawn,
		paymentsmodule.AgencyClaimStateSatisfied,
	})
	assertEnum(t, spec, "AgencyClaimDecisionRequest", "decision", []string{
		paymentsmodule.AgencyClaimDecisionApprove, paymentsmodule.AgencyClaimDecisionReject,
		paymentsmodule.AgencyClaimDecisionWithdraw,
	})
	assertEnum(t, spec, "RefundDecisionRequest", "decision", []string{
		paymentsmodule.RefundDecisionApprove, paymentsmodule.RefundDecisionReduce, paymentsmodule.RefundDecisionReject,
		paymentsmodule.RefundDecisionReturnForInformation,
	})
	assertEnum(t, spec, "PayoutBatch", "state", []string{
		paymentsmodule.PayoutBatchStatePrepared, paymentsmodule.PayoutBatchStateWithdrawn,
		paymentsmodule.PayoutBatchStateReleased, paymentsmodule.PayoutBatchStateCancelled,
		paymentsmodule.PayoutBatchStateAccepted, paymentsmodule.PayoutBatchStatePartSettled,
		paymentsmodule.PayoutBatchStateSettled,
	})
	assertEnum(t, spec, "PayoutBatchSummary", "state", []string{
		paymentsmodule.PayoutBatchStatePrepared, paymentsmodule.PayoutBatchStateWithdrawn,
		paymentsmodule.PayoutBatchStateReleased, paymentsmodule.PayoutBatchStateCancelled,
		paymentsmodule.PayoutBatchStateAccepted, paymentsmodule.PayoutBatchStatePartSettled,
		paymentsmodule.PayoutBatchStateSettled,
	})
	assertEnum(t, spec, "PayoutInstruction", "state", []string{
		paymentsmodule.PayoutInstructionStateQueued, paymentsmodule.PayoutInstructionStateWithdrawn,
		paymentsmodule.PayoutInstructionStateSent, paymentsmodule.PayoutInstructionStateSettled,
		paymentsmodule.PayoutInstructionStateFailed, paymentsmodule.PayoutInstructionStateRecalled,
		paymentsmodule.PayoutInstructionStateUnclaimed,
	})
	assertEnum(t, spec, "RefundInformationRequest", "state", []string{
		paymentsmodule.RefundInformationRequestStateOpen,
		paymentsmodule.RefundInformationRequestStateResponded,
	})
	assertEnum(t, spec, "RefundVerificationOutcomeRequest", "recommendation", []string{
		paymentsmodule.RefundRecommendationApprove, paymentsmodule.RefundRecommendationReduce,
		paymentsmodule.RefundRecommendationReject,
	})
	assertEnum(t, spec, "RefundLaneOverrideRequest", "lane", []string{
		paymentsrisk.LaneGreen, paymentsrisk.LaneAmber, paymentsrisk.LaneRed,
	})
	assertEnum(t, spec, "RefundLaneOverride", "state", []string{
		paymentsmodule.RefundLaneOverridePending, paymentsmodule.RefundLaneOverrideConfirmed,
	})
	assertEnum(t, spec, "EnrichmentRequest", "state", []string{
		paymentsmodule.EnrichmentStateSent, paymentsmodule.EnrichmentStateAnswered,
		paymentsmodule.EnrichmentStateExpired,
	})
	assertEnum(t, spec, "EnrichmentRequest", "answer", []string{
		paymentsmodule.EnrichmentAnswerMatch, paymentsmodule.EnrichmentAnswerMismatch,
	})
	assertEnum(t, spec, "EnrichmentRequest", "timeout_action", []string{
		paymentsmodule.EnrichmentTimeoutRelease, paymentsmodule.EnrichmentTimeoutHold,
	})
	assertEnum(t, spec, "PaymentOrder", "state", []string{
		paymentsmodule.PaymentOrderStateIssued, paymentsmodule.PaymentOrderStatePartPaid,
		paymentsmodule.PaymentOrderStatePaid, paymentsmodule.PaymentOrderStateCancelled,
		paymentsmodule.PaymentOrderStateExpired,
	})
	assertEnum(t, spec, "PaymentReferenceLookup", "state", []string{
		paymentsmodule.PaymentOrderStateIssued, paymentsmodule.PaymentOrderStatePartPaid,
		paymentsmodule.PaymentOrderStatePaid, paymentsmodule.PaymentOrderStateCancelled,
		paymentsmodule.PaymentOrderStateExpired,
	})
	assertEnum(t, spec, "PaymentReferenceLookup", "amount_rule", []string{
		countrypack.AmountRuleExact, countrypack.AmountRulePartialAllowed, countrypack.AmountRuleOpen,
	})
	assertEnum(t, spec, "RefundClaim", "state", []string{
		paymentsmodule.RefundClaimStateReducing,
		"submitted", "verifying", "reserved", "refused", "pending_approval", "approved", "carried_forward",
		paymentsmodule.RefundClaimStateWithdrawn, paymentsmodule.RefundClaimStateRejected,
		paymentsmodule.RefundClaimStateSettledBySetOff, paymentsmodule.RefundClaimStateAwaitingFunding,
		paymentsmodule.RefundClaimStateOffsetting,
		paymentsmodule.RefundClaimStateQueued,
		paymentsmodule.RefundClaimStatePaid,
		paymentsmodule.RefundClaimStateReturned,
	})
	assertEnum(t, spec, "Payment", "state", []string{
		paymentsmodule.PaymentStateReceived, paymentsmodule.PaymentStateCleared,
		paymentsmodule.PaymentStateCancelled, paymentsmodule.PaymentStateReturnReported,
		paymentsmodule.PaymentStateReversed,
	})
	assertEnum(t, spec, "PaymentChannel", "state", []string{
		countrypack.PaymentChannelStateInEffect,
		countrypack.PaymentChannelStateNotYetInEffect,
		countrypack.PaymentChannelStateEnded,
	})
	assertEnum(t, spec, "CounterPayment", "state", []string{paymentsmodule.PaymentStateReceived})
	assertEnum(t, spec, "Cheque", "state", []string{
		string(paymentsmodule.ChequeStateReceived), string(paymentsmodule.ChequeStateDeposited),
		string(paymentsmodule.ChequeStateCleared), string(paymentsmodule.ChequeStateDishonoured),
	})
	assertEnum(t, spec, "PaymentPart", "state", []string{
		paymentsmodule.PaymentPartStatePending, paymentsmodule.PaymentPartStateAllocated,
		paymentsmodule.PaymentPartStateHeld, paymentsmodule.PaymentPartStateCleared,
		paymentsmodule.PaymentPartStateRefused,
	})
	assertEnum(t, spec, tillSessionSchema, "state", []string{
		string(paymentsmodule.TillSessionStatePrepared), string(paymentsmodule.TillSessionStateOpen),
		string(paymentsmodule.TillSessionStateSuspended), string(paymentsmodule.TillSessionStateClosedBlind),
		string(paymentsmodule.TillSessionStateReconciled),
	})
	assertEnum(t, spec, tillSessionSchema, "suspension_cause", []string{"manual", "logout", "forced"})
	assertEnum(t, spec, "DepositSlip", "state", []string{
		paymentsmodule.DepositSlipStatePrepared, paymentsmodule.DepositSlipStateApproved,
		paymentsmodule.DepositSlipStateRejected, paymentsmodule.DepositSlipStateReceipted,
	})
	assertEnum(t, spec, "DepositSlipDecisionRequest", "decision", []string{
		paymentsmodule.DepositSlipDecisionApprove, paymentsmodule.DepositSlipDecisionReject,
	})
	assertEnum(t, spec, "CashOfficeDay", "state", []string{paymentsmodule.CashOfficeDayStateClosed})
	assertEnum(t, spec, "TouristClaim", "state", []string{
		paymentsmodule.TouristClaimStateIssued, paymentsmodule.TouristClaimStateAtBorder,
		paymentsmodule.TouristClaimStateExitValidated, paymentsmodule.TouristClaimStateInspectionRequired,
		paymentsmodule.TouristClaimStateRejectedBorder, paymentsmodule.TouristClaimStateExpired,
		paymentsmodule.TouristClaimStatePayoutQueued, paymentsmodule.TouristClaimStatePaid,
	})
	assertEnum(t, spec, "TouristClaimBatch", "state", []string{
		paymentsmodule.TouristClaimBatchStateQueued, paymentsmodule.TouristClaimBatchStateRunning,
		paymentsmodule.TouristClaimBatchStateComplete,
	})
	assertEnum(t, spec, "TouristClaimBatchRow", "outcome", []string{
		paymentsmodule.TouristClaimBatchRowPending, paymentsmodule.TouristClaimBatchRowAccepted,
		paymentsmodule.TouristClaimBatchRowRefused,
	})
	assertEnum(t, spec, "OperatorReimbursement", "state", []string{
		paymentsmodule.OperatorReimbursementStatePending,
		paymentsmodule.OperatorReimbursementStateConfirmed,
		paymentsmodule.OperatorReimbursementStateCancelled,
	})
	assertEnum(t, spec, "TouristInspectionRequest", "decision", []string{
		paymentsmodule.InspectionDecisionPassed, paymentsmodule.InspectionDecisionRejected,
	})
	assertEnum(t, spec, "PaymentSenderFamily", "family", paymentcontract.SenderFamilies())
	assertEnum(t, spec, "PaymentSenderFamily", "state", []string{
		paymentsmodule.SenderFamilyStateSimulated, paymentsmodule.SenderFamilyStateReal,
	})
	planStates := []string{
		paymentsmodule.PlanStateDraft, paymentsmodule.PlanStatePendingApproval,
		paymentsmodule.PlanStateApproved, paymentsmodule.PlanStateAwaitingDownPayment,
		paymentsmodule.PlanStateActivating, paymentsmodule.PlanStateActive,
		paymentsmodule.PlanStateInGrace, paymentsmodule.PlanStateTerminating,
		paymentsmodule.PlanStateCompleted, paymentsmodule.PlanStateTerminated,
		paymentsmodule.PlanStateLapsed,
		paymentsmodule.PlanStateRejected, paymentsmodule.PlanStateWithdrawn,
	}
	assertEnum(t, spec, "Plan", "state", planStates)
	assertEnum(t, spec, "PlanSummary", "state", planStates)
	assertEnum(t, spec, "PlanDecisionRequest", "decision", []string{
		paymentsmodule.PlanDecisionApprove, paymentsmodule.PlanDecisionReject,
	})
	assertEnum(t, spec, "PlanTermination", "state", []string{
		paymentsmodule.PlanTerminationProposed, paymentsmodule.PlanTerminationApproved,
		paymentsmodule.PlanTerminationRejected, paymentsmodule.PlanTerminationCancel,
	})
	assertEnum(t, spec, "PlanTerminationDecisionRequest", "decision", []string{
		paymentsmodule.PlanDecisionApprove, paymentsmodule.PlanDecisionReject,
	})
	assertEnum(t, spec, "ProviderCallbackReceipt", "state", []string{paymentsmodule.ProviderEventRecorded})
	assertEnum(t, spec, "TaxDecision", "outcome", []string{
		countrypack.TaxOutcomeRefused, countrypack.TaxOutcomeVoluntaryOnly, countrypack.TaxOutcomeDirectlyEligible,
	})
	assertEnum(t, spec, "RiskAssessment", "band", []string{countrypack.RiskOutcomeStandard, countrypack.RiskOutcomeReview})
	segmentationSizes := []string{
		countrypack.SizeIndividual, countrypack.SizeMicro, countrypack.SizeSmall,
		countrypack.SizeMedium, countrypack.SizeLarge,
	}
	segmentationGroups := []string{
		countrypack.ServiceGroupHNWI, countrypack.ServiceGroupLarge, countrypack.ServiceGroupInformal,
		countrypack.ServiceGroupSME, countrypack.ServiceGroupIndividual, countrypack.ServiceGroupCustomsOnly,
	}
	for _, schema := range []string{"SegmentationDecision", "SegmentationRecord"} {
		assertEnum(t, spec, schema, "outcome", []string{countrypack.SegmentationOutcomeClassified, countrypack.SegmentationOutcomeRefused})
		assertEnum(t, spec, schema, "size", segmentationSizes)
		assertEnum(t, spec, schema, "service_group", segmentationGroups)
	}
	assertEnum(t, spec, "SizeDecision", "size", segmentationSizes)
	assertEnum(t, spec, "ServiceGroupDecision", "service_group", segmentationGroups)
	assertEnum(t, spec, "Candidate", "criterion", []string{
		duplicate.CriterionNameEqual, duplicate.CriterionNameSimilar, duplicate.CriterionPriorRejection, duplicate.CriterionExactIdentity,
		duplicate.CriterionEmail, duplicate.CriterionPhone, duplicate.CriterionLEI, duplicate.CriterionBankReference,
	})
	assertEnum(t, spec, "Candidate", "match_band", []string{
		duplicate.MatchBandBelowAdvisory, duplicate.MatchBandAdvisory, duplicate.MatchBandBlocking,
	})
	assertEnum(t, spec, "Candidate", "resolution", []string{
		duplicate.ResolutionOpen, duplicate.ResolutionDistinct, duplicate.ResolutionConfirmed,
	})
	assertEnum(t, spec, "TraderEnquiry", "outcome", []string{
		registration.EnquiryOutcomeEligible, registration.EnquiryOutcomeRestricted,
		registration.EnquiryOutcomeReviewRequired, registration.EnquiryOutcomeNotFound,
	})
	assertEnum(t, spec, "TraderEnquiry", "recipient", []string{
		registration.EnquiryRecipientCustoms, registration.EnquiryRecipientSingleWindow,
	})
	assertEnum(t, spec, "TraderEnquiry", "identifier_kind", []string{"tin", "pass"})
	assertEnum(t, spec, "TraderEnquiry", "import_role", []string{"importer", "none"})
	assertEnum(t, spec, "TraderEnquiry", "export_role", []string{"exporter", "none"})
	assertEnum(t, spec, "TraderEnquiry", "review_indication", []string{"standard", "review_required"})
	assertEnum(t, spec, "TraderEnquiry", "reason", []string{
		registration.EnquiryReasonExpiredPass, registration.EnquiryReasonPassRevoked,
		registration.EnquiryReasonPassConverted, registration.EnquiryReasonPassNotStarted,
		registration.EnquiryReasonPassUnusable, registration.EnquiryReasonSuspendedParent,
		registration.EnquiryReasonDormantParent, registration.EnquiryReasonInactiveParent,
		registration.EnquiryReasonMissingCustomsMembership,
		"disabled", "not_yet_valid", "expired", "invalid_dates",
	})
	channels := []string{audit.ChannelService, audit.ChannelStaff, audit.ChannelSelfService, audit.ChannelNone}
	assertEnum(t, spec, "HistoryEntry", "channel", channels)
	assertEnum(t, spec, "TimelineEntry", "channel", channels)
	assertEnum(t, spec, "DailyWorkStep", "stage", []string{"expire_passes", "expire_mandates", "activate_due_types", "check_dormancy", "recheck_suspension_clearance", "recheck_deregistration_clearance", "open_promotion_transfers"})
	assertEnum(t, spec, "Draft", "kind", []string{duplicate.KindIndividual, duplicate.KindOrganisation})
	assertEnum(t, spec, "Draft", "purpose", []string{"full", "light", party.PurposeDigitalVAT, party.PurposeProgramme, party.PurposeProfileAmendment})
	assertEnum(t, spec, "Draft", "state", []string{string(party.StateDraft), string(party.StateProgramme)})
}

// The catalogue varies by country. Keep all tax type fields open to pack codes
// while checking the same length boundary used by the registration service.
func assertPackTaxTypes(t *testing.T, spec map[string]any) {
	t.Helper()
	for _, name := range []string{"TaxChoice", "TaxDecision", "TypeRegistration", "EffectivePermission"} {
		schema := schemaMap(t, spec, name)
		prop := asMap(t, asMap(t, schema["properties"])["type"])
		if prop["type"] != "string" || prop["maxLength"] != 40 || prop["enum"] != nil {
			t.Errorf("%s.type must allow country pack codes up to 40 characters, got %v", name, prop)
		}
	}
}

func historicalParentStates() []string {
	return append(taxpayerStates(), registration.ParentStateUnknown)
}

func taxpayerStates() []string {
	return []string{
		registration.TaxpayerStatusActive, registration.TaxpayerStatusDormant,
		registration.TaxpayerStatusSuspended, registration.TaxpayerStatusDeregistered,
		registration.TaxpayerStatusDeceased, registration.TaxpayerStatusMerged,
	}
}

func restrictionReasons() []string {
	return []string{
		registration.RestrictionParentSuspended, registration.RestrictionParentDormant,
		registration.RestrictionParentInactive, registration.RestrictionTypeSuspended,
		registration.RestrictionTypeClosed, registration.RestrictionTypeInactive,
		registration.RestrictionIneligible,
	}
}

func assertExamplesPresentAndSynthetic(t *testing.T, spec map[string]any, ops map[string]specOperation) {
	t.Helper()
	for key, op := range ops {
		opWithPathParams := map[string]any{
			"operation": op.Op,
			"pathItem":  op.PathItem,
		}
		if !operationHasExample(t, spec, opWithPathParams) {
			t.Errorf("%s has no synthetic example", key)
		}
	}
	examples := asMap(t, asMap(t, spec["components"])["examples"])
	for name, raw := range examples {
		entry := asMap(t, raw)
		value, ok := entry["value"]
		if !ok {
			t.Errorf("component example %s has no value", name)
			continue
		}
		scanExampleValue(t, "example "+name, value)
	}
}

func assertGuideOperationsMatchSpec(t *testing.T, guide string, ops map[string]specOperation) {
	t.Helper()
	rows := parseGuideOperations(t, guide)
	if len(rows) != len(ops) {
		t.Errorf("guide operation table has %d rows, OpenAPI has %d operations", len(rows), len(ops))
	}
	seen := make(map[string]bool)
	for _, row := range rows {
		key := row.Method + " " + normalizePath(row.Path)
		op, ok := ops[key]
		if !ok {
			t.Errorf("guide operation %s %s is not in OpenAPI", row.Method, row.Path)
			continue
		}
		if op.OpID != row.OpID {
			t.Errorf("guide operation %s %s has operationId %q, OpenAPI has %q", row.Method, row.Path, row.OpID, op.OpID)
		}
		if seen[key] {
			t.Errorf("guide operation %s %s is listed twice", row.Method, row.Path)
		}
		seen[key] = true
	}
	for key, op := range ops {
		if !seen[key] {
			t.Errorf("OpenAPI operation %s %s (%s) is missing from the guide table", op.Method, op.Path, op.OpID)
		}
	}
}

func TestPublishedReviewAndSeparationRules(t *testing.T) {
	t.Parallel()
	_, ops := validateDocument(t)
	policy := func(operation string) map[string]any {
		t.Helper()
		return asMap(t, ops[normalizePath(operation)].Op["x-access-policy"])
	}
	for _, operation := range []string{
		"GET /api/v1/paper-documents/{document}",
		"POST /api/v1/refund-claims/{claim}/lane-override",
		"POST /api/v1/refund-fundings",
		"POST /api/v1/payout-batches/{batch}/signature",
		"POST /api/v1/counter-payments",
		"POST /api/v1/till-sessions/{session}/opening",
		"POST /api/v1/till-sessions/{session}/resumption",
		"POST /api/v1/till-sessions/{session}/close",
		"POST /api/v1/till-sessions/{session}/reconciliation",
	} {
		if !asBool(t, policy(operation)["separation_of_duties"]) {
			t.Errorf("%s must declare separation of duties", operation)
		}
	}
	for _, operation := range []string{"GET /api/v1/refund-fundings", "GET /api/v1/payout-batches/{batch}"} {
		if asBool(t, policy(operation)["separation_of_duties"]) {
			t.Errorf("%s must remain readable by participants", operation)
		}
	}
	for _, action := range []string{"approve", "return", "reject"} {
		roles := stringList(t, policy("POST /api/v1/registrations/{id}/" + action)["roles"])
		want := []string{"checker", "senior_approver"}
		if action == "approve" {
			want = append(want, "supervisor")
		}
		if !sameStrings(roles, want) {
			t.Errorf("application %s roles = %v, want %v", action, roles, want)
		}
	}
	for _, base := range []string{"/registrations/{id}", "/taxpayers/{tin}/tax-types/{reference}", "/type-registrations/{reference}"} {
		description := asString(t, policy("POST /api/v1" + base + "/approve")["description"])
		if !strings.Contains(description, "compulsory") || !strings.Contains(description, "supervisor") {
			t.Errorf("%s approval omits the supervisory exception for compulsory requests", base)
		}
	}
}
