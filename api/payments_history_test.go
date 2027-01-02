package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/payments/payref"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	tillHistorySupervisorToken = "till-history-supervisor"
	tillHistoryCashierToken    = "till-history-cashier"
	tillHistoryOffice          = "A"
	tillHistoryFloat           = "250.00"
	tillHistoryEmptyBody       = "{}"
	tillHistoryTillKind        = "till"
	tillHistorySessionKind     = "till_session"
	tillHistoryCreated         = "till_created"
	tillHistoryPrepared        = "till_session_prepared"
	tillHistoryOpened          = "till_session_opened"
	tillHistorySuspended       = "till_session_suspended"
	tillHistoryResumed         = "till_session_resumed"
	tillHistoryClosedBlind     = "till_session_closed_blind"
	tillHistoryReconciled      = "till_session_reconciled"
	tillHistoryJSONContentType = "application/json"
)

const paymentsContractTag = "Payments"

const paymentsTagsField = "tags"

const (
	historyOperatorToken = "claim-operator"
	historyCustomsToken  = "customs"
	historyClaimPath     = "/api/v1/tourist-claims"
)

func TestStateChangingPaymentsRoutesWriteHistory(t *testing.T) {
	t.Parallel()
	_, ops := validateDocument(t)
	routes := stateChangingPaymentsRoutes(ops)
	writes := observePaymentsRouteHistory(t, routes)
	if missing := paymentsRoutesWithoutHistory(routes, writes); len(missing) > 0 {
		t.Fatalf("state-changing Payments routes wrote no history record: %s", strings.Join(missing, ", "))
	}
}

func TestPaymentsRouteHistoryGuardNamesMissingRoute(t *testing.T) {
	t.Parallel()
	ops := map[string]specOperation{
		"POST /api/v1/payments/refunds": {
			Method: http.MethodPost, Path: "/api/v1/payments/refunds",
			OpID: "post_api_v1_payments_refunds",
			Op:   map[string]any{paymentsTagsField: []any{paymentsContractTag}},
		},
		"GET /api/v1/payments/refunds": {
			Method: http.MethodGet, Path: "/api/v1/payments/refunds",
			OpID: "get_api_v1_payments_refunds",
			Op:   map[string]any{paymentsTagsField: []any{paymentsContractTag}},
		},
		"POST /api/v1/accounts": {
			Method: http.MethodPost, Path: "/api/v1/accounts",
			OpID: "post_api_v1_accounts",
			Op:   map[string]any{paymentsTagsField: []any{"Accounting"}},
		},
	}
	routes := stateChangingPaymentsRoutes(ops)
	if len(routes) != 1 || routes[0].OpID != "post_api_v1_payments_refunds" {
		t.Fatalf("state-changing Payments routes = %+v", routes)
	}
	want := []string{"POST /api/v1/payments/refunds (post_api_v1_payments_refunds)"}
	if got := paymentsRoutesWithoutHistory(routes, map[string]bool{}); !slices.Equal(got, want) {
		t.Fatalf("missing history routes = %v, want %v", got, want)
	}
	if got := paymentsRoutesWithoutHistory(routes, map[string]bool{paymentsOperationKey(routes[0]): true}); len(got) != 0 {
		t.Fatalf("routes with history reported as missing: %v", got)
	}
}

// observePaymentsRouteHistory runs the scenario registered for each
// state-changing Payments route. A route without a scenario has unproven
// history and stays false. Add the scenario beside each new Payments route.
func observePaymentsRouteHistory(t *testing.T, routes []specOperation) map[string]bool {
	t.Helper()
	changes := onceHistoryScenario(observePayoutDisputeHistory)
	refundApproval := onceHistoryScenario(observeRefundApprovalHistory)
	refundDesk := onceHistoryScenario(observeRefundDeskHistory)
	circuitBreaker := onceHistoryScenario(observeCircuitBreakerHistory)
	depositSlip := onceHistoryScenario(observeDepositSlipHistory)
	scenarios := map[string]func(*testing.T) bool{
		"POST /api/v1/cash-office/payments":                              cashOfficePaymentHistoryScenario,
		"POST /api/v1/counter-payments":                                  observeCounterPaymentHistory,
		"POST /api/v1/cheques/{}/dishonour":                              observeChequeDishonourHistory,
		"POST /api/v1/tourist-claims":                                    observeTouristClaimHistory,
		"POST /api/v1/tourist-claim-batches":                             observeTouristClaimBatchHistory,
		"POST /api/v1/tourist-claims/{}/exit-checks":                     observeTouristExitCheckHistory,
		"POST /api/v1/tourist-claims/{}/inspection":                      observeTouristInspectionHistory,
		"POST /api/v1/tourist-claims/{}/payout":                          observeTouristPayoutHistory,
		"POST /api/v1/operator-reimbursements":                           observeOperatorReimbursementHistory,
		"POST /api/v1/operator-reimbursements/{}/closure":                observeOperatorReimbursementClosureHistory,
		"POST /api/v1/payout-accounts":                                   observePayoutAccountRegistrationHistory,
		"POST /api/v1/payout-accounts/{}/verification":                   observePayoutAccountVerificationHistory,
		"POST /api/v1/payout-accounts/{}/third-party-approval":           observePayoutAccountThirdPartyApprovalHistory,
		"POST /api/v1/payout-account-links":                              observePayoutAccountLinkRecordHistory,
		"POST /api/v1/payout-account-links/{}/approval":                  observePayoutAccountLinkApprovalHistory,
		"POST /api/v1/agency-claims":                                     observeAgencyClaimRecordHistory,
		"POST /api/v1/agency-claims/{}/decision":                         observeAgencyClaimDecisionHistory,
		"POST /api/v1/taxpayer-accounts/{}/refund-claims":                observeRefundClaimHistory,
		"POST /api/v1/refund-claims/{}/withdrawal":                       observeRefundClaimWithdrawalHistory,
		"POST /api/v1/refund-verifications/{}/decision":                  observeRefundVerificationHistory,
		"POST /api/v1/refund-claims/{}/recommendation":                   refundApproval,
		"POST /api/v1/refund-claims/{}/decision":                         refundApproval,
		"POST /api/v1/refund-claims/{}/verification-outcome":             refundDesk,
		"POST /api/v1/refund-claims/{}/lane-override":                    refundDesk,
		"POST /api/v1/refund-circuit-breakers":                           circuitBreaker,
		"POST /api/v1/refund-circuit-breakers/{}/lift":                   circuitBreaker,
		"POST /api/v1/refund-circuit-breakers/{}/lift/decision":          circuitBreaker,
		"POST /api/v1/refund-claims/{}/information-requests":             observeRefundInformationRequestHistory,
		"POST /api/v1/refund-claims/{}/information-requests/{}/response": observeRefundInformationResponseHistory,
		"POST /api/v1/refund-fundings":                                   observeRefundFundingHistory,
		"POST /api/v1/payout-batches":                                    observePayoutBatchHistory,
		"POST /api/v1/payout-batches/{}/withdrawal":                      observePayoutBatchWithdrawalHistory,
		"POST /api/v1/payout-batches/{}/signature":                       observePayoutBatchReleaseHistory,
		"POST /api/v1/payout-batches/{}/cancellation":                    observePayoutBatchCancellationHistory,
		"POST /api/v1/payout-status-files":                               observePayoutStatusFileHistory,
		"POST /api/v1/payout-instructions/{}/outcome":                    observePayoutOutcomeHistory,
		"POST /api/v1/payout-accounts/{}/dispute":                        changes,
		"POST /api/v1/payout-accounts/{}/suspension-lift":                changes,
		"POST /api/v1/tills":                                             tillCreateHistoryScenario,
		"POST /api/v1/tills/{}/sessions":                                 tillPrepareHistoryScenario,
		"POST /api/v1/till-sessions/{}/opening":                          tillOpenHistoryScenario,
		"POST /api/v1/till-sessions/{}/suspension":                       tillSuspendHistoryScenario,
		"POST /api/v1/till-sessions/{}/resumption":                       tillResumeHistoryScenario,
		"POST /api/v1/till-sessions/{}/close":                            tillCloseHistoryScenario,
		"POST /api/v1/till-sessions/{}/reconciliation":                   tillReconcileHistoryScenario,
		"POST /api/v1/deposit-slips":                                     depositSlip,
		"POST /api/v1/deposit-slips/{}/decision":                         depositSlip,
		"POST /api/v1/deposit-slips/{}/bank-receipt":                     depositSlip,
		"POST /api/v1/cash-offices/{}/days/{}/close":                     depositSlip,
		"POST /api/v1/refund-operators":                                  observeRefundOperatorRegistrationHistory,
		"POST /api/v1/payment-sender-families/{}/takeover":               observeSenderFamilyTakeoverHistory,
		"POST /api/v1/payment-sender-families/{}/adoptions":              observeSenderFamilyAdoptionHistory,
		"POST /api/v1/payment-orders":                                    observePaymentOrderHistory,
		"POST /api/v1/payment-orders/{}/initiations":                     observeInitiationHistory,
		"POST /api/v1/payment-orders/{}/payment":                         observeNonTaxOrderPaymentHistory,
		"POST /api/v1/payment-orders/{}/cancellation":                    observePaymentOrderCancellationHistory,
		"POST /api/v1/payments/{}/cancellation":                          observePaymentCancellationHistory,
		"POST /api/v1/payments/{}/problem-reports":                       observePaymentProblemReportHistory,
		"POST /api/v1/payment-receipts/{}/copies":                        observePaymentReceiptCopyHistory,
		"POST /api/v1/taxpayer-accounts/{}/plans":                        observePlanRequestHistory,
		"POST /api/v1/plans/{}/submission":                               observePlanSubmissionHistory,
		"POST /api/v1/plans/{}/decision":                                 observePlanDecisionHistory,
		"POST /api/v1/plans/{}/withdrawal":                               observePlanWithdrawalHistory,
		"POST /api/v1/plans/{}/terminations":                             observePlanTerminationProposalHistory,
		"POST /api/v1/plan-terminations/{}/decision":                     observePlanTerminationDecisionHistory,
		"POST /api/v1/payment-providers/{}/callbacks":                    providerCallbackHistoryScenario,
		"POST /api/v1/enrichment-answers/{}":                             observeEnrichmentAnswerHistory,
	}
	writes := make(map[string]bool, len(routes))
	for _, route := range routes {
		key := paymentsOperationKey(route)
		if scenario, ok := scenarios[key]; ok {
			// Release each route's stores and database slot before the next route.
			t.Run(route.OpID, func(t *testing.T) {
				writes[key] = scenario(t)
			})
		}
	}
	return writes
}

// Several routes can share one scenario. Keep only its result after cleanup.
func onceHistoryScenario(scenario func(*testing.T) bool) func(*testing.T) bool {
	var once sync.Once
	var wrote bool
	return func(t *testing.T) bool {
		t.Helper()
		once.Do(func() { wrote = scenario(t) })
		return wrote
	}
}

func observeRefundOperatorRegistrationHistory(t *testing.T) bool {
	t.Helper()
	const token = "payments-officer-history"
	env := newTestEnv(t, map[string]auth.Principal{
		token: {
			ID:    "principal-payments-officer-history",
			Roles: []auth.Role{auth.Role("payments_officer")},
		},
	})
	body := `{"principal":"principal-operator-1","licence_number":"OP-123456",` +
		`"licence_valid_until":"2027-01-01","bond_amount":"1000.00",` +
		`"bond_expires_on":"2027-01-01","commission":"0.10"}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/api/v1/refund-operators", strings.NewReader(body))
	req.Header.Set("X-Synthetic-Principal", token)
	rec := httptest.NewRecorder()
	env.server.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("refund operator registration = %d; body=%s", rec.Code, rec.Body)
	}
	var rows int
	if err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'refund_operator' AND action = 'refund_operator_registered'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows == 1
}

func cashOfficePaymentHistoryScenario(t *testing.T) bool {
	t.Helper()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	pack, err := testpack.Default(clock.NewFixedClock(now))
	if err != nil {
		t.Fatal(err)
	}
	pack.Payments.CashOffice.Enabled = true
	const token = "cashier-history"
	tokens := map[string]auth.Principal{
		token: {
			ID: "cashier-history", Roles: []auth.Role{auth.Role("cashier")},
			Office: "A", Offices: []auth.Office{"A"},
		},
	}
	env := newTestEnvWithPack(t, tokens, pack)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/api/v1/cash-office/payments", strings.NewReader(`{"mode":"cheque","amount":"125.50"}`))
	req.Header.Set("X-Synthetic-Principal", token)
	rec := httptest.NewRecorder()
	env.server.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("cash office payment = %d %s", rec.Code, rec.Body)
	}
	var rows int
	if err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'cash_office_payment'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows == 1
}

func observeChequeDishonourHistory(t *testing.T) bool {
	t.Helper()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	pack, err := testpack.Default(clock.NewFixedClock(now))
	if err != nil {
		t.Fatal(err)
	}
	pack.Payments.CashOffice.Enabled = true
	env := newTestEnvWithPack(t, chequeTokens(), pack)
	session := openChequeTillSession(t, env)
	reference := chequePaymentReference(t, pack)
	payment := postChequeCounterPayment(t, env, session, reference)
	var chequeRef string
	if err := env.payments.QueryRow(t.Context(), `SELECT reference FROM payments.cheque
		WHERE payment = $1`, payment.Reference).Scan(&chequeRef); err != nil {
		t.Fatal(err)
	}
	path := strings.Replace(paymentsmodule.ChequeDishonourPath, "{cheque}", chequeRef, 1)
	rec := tillHistoryCall(t, env, chequeOfficerToken, path, `{"reason":"insufficient_funds"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("cheque dishonour = %d %s", rec.Code, rec.Body)
	}
	return tillHistoryCount(t, env, "cheque", "cheque_dishonoured") == 1
}

func observeCounterPaymentHistory(t *testing.T) bool {
	t.Helper()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	pack, err := testpack.Default(clock.NewFixedClock(now))
	if err != nil {
		t.Fatal(err)
	}
	pack.Payments.CashOffice.Enabled = true
	env := newTestEnvWithPack(t, map[string]auth.Principal{
		tillHistorySupervisorToken: {
			ID:     "principal-till-history-supervisor",
			Roles:  []auth.Role{auth.Role(paymentsmodule.RoleTillSupervisor)},
			Office: tillHistoryOffice, Offices: []auth.Office{tillHistoryOffice},
		},
		tillHistoryCashierToken: {
			ID:     "principal-till-history-cashier",
			Roles:  []auth.Role{auth.Role(paymentsmodule.RoleCashier)},
			Office: tillHistoryOffice, Offices: []auth.Office{tillHistoryOffice},
		},
	}, pack)
	till := tillHistoryCreateTill(t, env)
	session := tillHistoryPrepareSession(t, env, till)
	tillHistorySessionAction(t, env, paymentsmodule.TillSessionOpeningPath, session)
	reference, err := payref.Build(pack.Payments.References.Kind,
		pack.Payments.References.Prefix, "V", "00001")
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"session":%q,"mode":"cash","amount":"100.00","reference":%q}`,
		session, reference)
	rec := tillHistoryCall(t, env, tillHistoryCashierToken,
		paymentsmodule.CounterPaymentsPath, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("counter payment = %d %s", rec.Code, rec.Body)
	}
	var rows int
	if err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'payment' AND action = 'payment_received' AND next_state = 'received'`).
		Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows == 1
}

func tillHistoryEnv(t *testing.T) *testEnv {
	t.Helper()
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	pack.Payments.CashOffice.Enabled = true
	return newTestEnvWithPack(t, map[string]auth.Principal{
		tillHistorySupervisorToken: {
			ID:     "principal-till-history-supervisor",
			Roles:  []auth.Role{auth.Role(paymentsmodule.RoleTillSupervisor)},
			Office: tillHistoryOffice, Offices: []auth.Office{tillHistoryOffice},
		},
		tillHistoryCashierToken: {
			ID:     "principal-till-history-cashier",
			Roles:  []auth.Role{auth.Role(paymentsmodule.RoleCashier)},
			Office: tillHistoryOffice, Offices: []auth.Office{tillHistoryOffice},
		},
	}, pack)
}

func tillHistoryCall(t *testing.T, env *testEnv, token, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
	req.Header.Set(auth.SyntheticPrincipalHeader, token)
	if body != "" {
		req.Header.Set("Content-Type", tillHistoryJSONContentType)
	}
	rec := httptest.NewRecorder()
	env.server.ServeHTTP(rec, req)
	return rec
}

func tillHistoryRoute(template, name, value string) string {
	return strings.Replace(template, "{"+name+"}", value, 1)
}

func tillHistoryCreateTill(t *testing.T, env *testEnv) string {
	t.Helper()
	rec := tillHistoryCall(t, env, tillHistorySupervisorToken,
		paymentsmodule.TillsPath, tillHistoryEmptyBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create till = %d %s", rec.Code, rec.Body)
	}
	var till paymentsmodule.Till
	if err := json.Unmarshal(rec.Body.Bytes(), &till); err != nil {
		t.Fatal(err)
	}
	return till.Reference
}

func tillHistoryPrepareSession(t *testing.T, env *testEnv, till string) string {
	t.Helper()
	rec := tillHistoryCall(t, env, tillHistorySupervisorToken,
		tillHistoryRoute(paymentsmodule.TillSessionsPath, "till", till),
		`{"float":"`+tillHistoryFloat+`"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("prepare session = %d %s", rec.Code, rec.Body)
	}
	var session paymentsmodule.TillSession
	if err := json.Unmarshal(rec.Body.Bytes(), &session); err != nil {
		t.Fatal(err)
	}
	return session.Reference
}

func tillHistorySessionAction(t *testing.T, env *testEnv, template, session string) {
	t.Helper()
	rec := tillHistoryCall(t, env, tillHistoryCashierToken,
		tillHistoryRoute(template, "session", session), tillHistoryEmptyBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("session action = %d %s", rec.Code, rec.Body)
	}
}

func tillHistoryCount(t *testing.T, env *testEnv, kind, action string) int {
	t.Helper()
	var rows int
	if err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = $1 AND action = $2`, kind, action).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func tillCreateHistoryScenario(t *testing.T) bool {
	t.Helper()
	env := tillHistoryEnv(t)
	tillHistoryCreateTill(t, env)
	return tillHistoryCount(t, env, tillHistoryTillKind, tillHistoryCreated) == 1
}

func tillPrepareHistoryScenario(t *testing.T) bool {
	t.Helper()
	env := tillHistoryEnv(t)
	till := tillHistoryCreateTill(t, env)
	tillHistoryPrepareSession(t, env, till)
	return tillHistoryCount(t, env, tillHistorySessionKind, tillHistoryPrepared) == 1
}

func tillOpenHistoryScenario(t *testing.T) bool {
	t.Helper()
	env := tillHistoryEnv(t)
	till := tillHistoryCreateTill(t, env)
	session := tillHistoryPrepareSession(t, env, till)
	tillHistorySessionAction(t, env, paymentsmodule.TillSessionOpeningPath, session)
	return tillHistoryCount(t, env, tillHistorySessionKind, tillHistoryOpened) == 1
}

func tillSuspendHistoryScenario(t *testing.T) bool {
	t.Helper()
	env := tillHistoryEnv(t)
	till := tillHistoryCreateTill(t, env)
	session := tillHistoryPrepareSession(t, env, till)
	tillHistorySessionAction(t, env, paymentsmodule.TillSessionOpeningPath, session)
	tillHistorySessionAction(t, env, paymentsmodule.TillSessionSuspensionPath, session)
	return tillHistoryCount(t, env, tillHistorySessionKind, tillHistorySuspended) == 1
}

func tillResumeHistoryScenario(t *testing.T) bool {
	t.Helper()
	env := tillHistoryEnv(t)
	till := tillHistoryCreateTill(t, env)
	session := tillHistoryPrepareSession(t, env, till)
	tillHistorySessionAction(t, env, paymentsmodule.TillSessionOpeningPath, session)
	tillHistorySessionAction(t, env, paymentsmodule.TillSessionSuspensionPath, session)
	tillHistorySessionAction(t, env, paymentsmodule.TillSessionResumptionPath, session)
	return tillHistoryCount(t, env, tillHistorySessionKind, tillHistoryResumed) == 1
}

func tillCloseHistoryScenario(t *testing.T) bool {
	t.Helper()
	env := tillHistoryEnv(t)
	session := tillHistoryOpenSession(t, env)
	tillHistoryClosedSession(t, env, session)
	return tillHistoryCount(t, env, tillHistorySessionKind, tillHistoryClosedBlind) == 1
}

func tillReconcileHistoryScenario(t *testing.T) bool {
	t.Helper()
	env := tillHistoryEnv(t)
	session := tillHistoryOpenSession(t, env)
	tillHistoryClosedSession(t, env, session)
	rec := tillHistoryCall(t, env, tillHistorySupervisorToken,
		tillHistoryRoute(paymentsmodule.TillSessionReconciliationPath, "session", session), tillHistoryEmptyBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("reconcile session = %d %s", rec.Code, rec.Body)
	}
	return tillHistoryCount(t, env, tillHistorySessionKind, tillHistoryReconciled) == 1
}

func tillHistoryOpenSession(t *testing.T, env *testEnv) string {
	t.Helper()
	till := tillHistoryCreateTill(t, env)
	session := tillHistoryPrepareSession(t, env, till)
	tillHistorySessionAction(t, env, paymentsmodule.TillSessionOpeningPath, session)
	return session
}

func tillHistoryClosedSession(t *testing.T, env *testEnv, session string) {
	t.Helper()
	rec := tillHistoryCall(t, env, tillHistoryCashierToken,
		tillHistoryRoute(paymentsmodule.TillSessionClosePath, "session", session),
		`{"counted_cash":"`+tillHistoryFloat+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("close session = %d %s", rec.Code, rec.Body)
	}
}

func observeDepositSlipHistory(t *testing.T) bool {
	t.Helper()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	pack, err := testpack.Default(clock.NewFixedClock(now))
	if err != nil {
		t.Fatal(err)
	}
	pack.Payments.CashOffice.Enabled = true
	const approverToken = "till-history-approver"
	env := newTestEnvWithPack(t, map[string]auth.Principal{
		tillHistorySupervisorToken: {
			ID:     "principal-till-history-supervisor",
			Roles:  []auth.Role{auth.Role(paymentsmodule.RoleTillSupervisor)},
			Office: tillHistoryOffice, Offices: []auth.Office{tillHistoryOffice},
		},
		approverToken: {
			ID:     "principal-till-history-approver",
			Roles:  []auth.Role{auth.Role(paymentsmodule.RoleTillSupervisor)},
			Office: tillHistoryOffice, Offices: []auth.Office{tillHistoryOffice},
		},
		tillHistoryCashierToken: {
			ID:     "principal-till-history-cashier",
			Roles:  []auth.Role{auth.Role(paymentsmodule.RoleCashier)},
			Office: tillHistoryOffice, Offices: []auth.Office{tillHistoryOffice},
		},
	}, pack)
	till := tillHistoryCreateTill(t, env)
	session := tillHistoryPrepareSession(t, env, till)
	tillHistorySessionAction(t, env, paymentsmodule.TillSessionOpeningPath, session)
	reference, err := payref.Build(pack.Payments.References.Kind,
		pack.Payments.References.Prefix, "V", "00002")
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"session":%q,"mode":"cash","amount":"100.00","reference":%q}`,
		session, reference)
	rec := tillHistoryCall(t, env, tillHistoryCashierToken,
		paymentsmodule.CounterPaymentsPath, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("counter payment = %d %s", rec.Code, rec.Body)
	}
	rec = tillHistoryCall(t, env, tillHistoryCashierToken,
		tillHistoryRoute(paymentsmodule.TillSessionClosePath, "session", session),
		`{"counted_cash":"350.00"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("close session = %d %s", rec.Code, rec.Body)
	}
	rec = tillHistoryCall(t, env, tillHistorySupervisorToken,
		tillHistoryRoute(paymentsmodule.TillSessionReconciliationPath, "session", session),
		tillHistoryEmptyBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("reconcile session = %d %s", rec.Code, rec.Body)
	}
	rec = tillHistoryCall(t, env, tillHistorySupervisorToken,
		paymentsmodule.DepositSlipsPath, `{"day":"2026-12-15","mode":"cash"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create deposit slip = %d %s", rec.Code, rec.Body)
	}
	var slip paymentsmodule.DepositSlip
	if err := json.Unmarshal(rec.Body.Bytes(), &slip); err != nil {
		t.Fatal(err)
	}
	rec = tillHistoryCall(t, env, approverToken,
		tillHistoryRoute(paymentsmodule.DepositSlipDecisionPath, "slip", slip.Reference),
		`{"decision":"approve"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve deposit slip = %d %s", rec.Code, rec.Body)
	}
	rec = tillHistoryCall(t, env, tillHistorySupervisorToken,
		tillHistoryRoute(paymentsmodule.DepositSlipBankReceiptPath, "slip", slip.Reference),
		`{"bank_receipt":"BANK-RECEIPT-001"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("receipt deposit slip = %d %s", rec.Code, rec.Body)
	}
	rec = tillHistoryCall(t, env, tillHistorySupervisorToken,
		"/api/v1/cash-offices/A/days/2026-12-15/close", tillHistoryEmptyBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("close office day = %d %s", rec.Code, rec.Body)
	}
	return tillHistoryCount(t, env, "deposit_slip", "deposit_slip_prepared") == 1 &&
		tillHistoryCount(t, env, "deposit_slip", "deposit_slip_approved") == 1 &&
		tillHistoryCount(t, env, "deposit_slip", "deposit_slip_receipted") == 1 &&
		tillHistoryCount(t, env, "cash_office_day", "cash_office_day_closed") == 1
}

func observePayoutAccountRegistrationHistory(t *testing.T) bool {
	t.Helper()
	env, _ := registerPayoutForHistory(t)
	var count int
	if err := env.db.QueryRow(t.Context(),
		`SELECT count(*) FROM history_record WHERE target_kind = 'payout_account' AND action = 'payout_account_registered'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count == 1
}

func observePayoutAccountVerificationHistory(t *testing.T) bool {
	t.Helper()
	env, account := verifiedPayoutForHistory(t)
	var recorded, confirmed int
	err := env.db.QueryRow(t.Context(), `SELECT
		count(*) FILTER (WHERE action = 'payout_account_verification_recorded'),
		count(*) FILTER (WHERE action = 'payout_account_verification_confirmed')
		FROM history_record WHERE target_kind = 'payout_account' AND target = $1`, account).Scan(&recorded, &confirmed)
	if err != nil {
		t.Fatal(err)
	}
	return recorded == 1 && confirmed == 1
}

func verifiedPayoutForHistory(t *testing.T) (*testEnv, string) {
	t.Helper()
	env, account := registerPayoutForHistory(t)
	if checkPayoutLetterHistory(t, env, account) != "verified" {
		t.Fatal("first account did not verify")
	}
	return env, account
}

func checkPayoutLetterHistory(t *testing.T, env *testEnv, account string) string {
	t.Helper()
	path := "/api/v1/payout-accounts/" + account
	const letter = `{"method":"bank_letter","evidence_sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"`
	verify := func(token, body string, status int) string {
		return payoutHistoryRequest(t, env, token, path+"/verification", letter+body+"}", status)
	}
	verify("maker", "", http.StatusOK)
	const decision = `,"decision":"verified"`
	if body := verify("maker", decision, http.StatusForbidden); !strings.Contains(body, "maker_is_approver") {
		t.Fatalf("self-confirmation problem = %s", body)
	}
	verify("checker", decision, http.StatusOK)
	body := payoutHistoryRequest(t, env, "owner", path, "", http.StatusOK)
	var read struct {
		State string `json:"state"`
	}
	if json.Unmarshal([]byte(body), &read) != nil {
		t.Fatalf("owner read after confirmation = %s", body)
	}
	return read.State
}

func observePayoutDisputeHistory(t *testing.T) bool {
	t.Helper()
	env, _ := verifiedPayoutForHistory(t)
	next := createPayoutForHistory(t, env, "PAYOUT000002")
	if checkPayoutLetterHistory(t, env, next) != "cooling_off" {
		t.Fatal("replacement did not enter cooling")
	}
	path := "/api/v1/payout-accounts/" + next
	payoutHistoryRequest(t, env, "owner", path+"/dispute", "{}", http.StatusOK)
	payoutHistoryRequest(t, env, "checker", path+"/suspension-lift", "{}", http.StatusOK)
	var disputes, lifts int
	err := env.db.QueryRow(t.Context(), `SELECT
		count(*) FILTER (WHERE previous_state='cooling_off' AND next_state='suspended'),
		count(*) FILTER (WHERE previous_state='suspended' AND next_state='cooling_off')
		FROM history_record WHERE target_kind='payout_account' AND target=$1`, next).Scan(&disputes, &lifts)
	if err != nil {
		t.Fatal(err)
	}
	return disputes == 1 && lifts == 1
}

func seedRefundHistoryEarlierClaim(t *testing.T, env *testEnv, payout string) {
	t.Helper()
	path := refundClaimPath(t, env)
	account := strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/taxpayer-accounts/"), "/refund-claims")
	if _, err := env.payments.Exec(t.Context(), `INSERT INTO payments.refund_claim
		(reference, taxpayer, account_reference, tax_type, payout_account_reference,
		 amount_minor, currency, fractional_digits, intake, state, refusal_reason,
		 requested_by, created_at, pack_version, revision)
		VALUES ('RFC-EARLIER', 'taxpayer-payout', $1, 'vat', $2, 1000, $3, $4,
		 'claim', 'refused', 'journal_lock_active', 'owner', $5, $6, 1)`,
		account, payout, env.pack.Currency, env.pack.FractionalDigits,
		env.clock.Now().Add(-48*time.Hour), env.pack.Edition); err != nil {
		t.Fatalf("seed earlier claim: %v", err)
	}
}

func refundHistoryClaim(t *testing.T, env *testEnv, amount string) paymentsmodule.RefundClaim {
	t.Helper()
	body := requestRefund(t, env, refundHistoryPayout(t, env), amount, http.StatusCreated)
	var claim paymentsmodule.RefundClaim
	if err := json.Unmarshal([]byte(body), &claim); err != nil || claim.Reference == "" {
		t.Fatalf("claim = %s", body)
	}
	return claim
}

func refundHistoryPayout(t *testing.T, env *testEnv) string {
	t.Helper()
	var payout string
	if err := env.payments.QueryRow(t.Context(), `SELECT reference FROM payments.payout_account
		WHERE taxpayer='taxpayer-payout' ORDER BY created_at, reference LIMIT 1`).Scan(&payout); err != nil {
		t.Fatalf("find payout account: %v", err)
	}
	return payout
}

func observeRefundApprovalHistory(t *testing.T) bool {
	t.Helper()
	env, payout := newRefundEnv(t)
	if _, err := env.db.Exec(t.Context(), `UPDATE taxpayer SET registered_on='2024-03-01'
		WHERE reference='taxpayer-payout'`); err != nil {
		t.Fatalf("age taxpayer registration: %v", err)
	}
	postRefundAssessment(t, env, "FREE", -150000, refundDay, false)
	seedRefundHistoryEarlierClaim(t, env, payout)
	claim := refundHistoryClaim(t, env, "1500.00")
	dispatchRefund(t, env)
	recommend := payoutHistoryRequest(t, env, "refund-officer",
		"/api/v1/refund-claims/"+claim.Reference+"/recommendation",
		`{"rationale":"The credit is refundable."}`, http.StatusOK)
	var view paymentsmodule.RefundClaim
	if err := json.Unmarshal([]byte(recommend), &view); err != nil || view.State != "pending_approval" {
		t.Fatalf("recommendation = %s", recommend)
	}
	decision := payoutHistoryRequest(t, env, "refund-approver",
		"/api/v1/refund-claims/"+claim.Reference+"/decision",
		`{"decision":"approve","rationale":"Amount checked."}`, http.StatusOK)
	if err := json.Unmarshal([]byte(decision), &view); err != nil || view.State != "approved" {
		t.Fatalf("decision = %s", decision)
	}
	var recommended, decided int
	err := env.db.QueryRow(t.Context(), `SELECT
		count(*) FILTER (WHERE action = 'refund_claim_recommended'),
		count(*) FILTER (WHERE action = 'refund_claim_approved')
		FROM history_record WHERE target_kind = 'refund_claim' AND target = $1`, claim.Reference).
		Scan(&recommended, &decided)
	if err != nil {
		t.Fatal(err)
	}
	return recommended == 1 && decided == 1
}

func observeRefundDeskHistory(t *testing.T) bool {
	t.Helper()
	env, payout := newRefundEnv(t)
	postRefundAssessment(t, env, "FREE", -40000, refundDay, false)
	claim := submitRefund(t, env, payout)
	dispatchRefund(t, env)
	overridePath := "/api/v1/refund-claims/" + claim.Reference + "/lane-override"
	overrideBody := `{"lane":"green","rationale":"Evidence checked."}`
	payoutHistoryRequest(t, env, "refund-officer", overridePath, overrideBody, http.StatusOK)
	confirmed := payoutHistoryRequest(t, env, "refund-officer-2", overridePath, overrideBody, http.StatusOK)
	var override paymentsmodule.RefundLaneOverride
	if err := json.Unmarshal([]byte(confirmed), &override); err != nil || override.State != "confirmed" {
		t.Fatalf("confirmed override = %s", confirmed)
	}
	outcomeBody := payoutHistoryRequest(t, env, "refund-officer-3",
		"/api/v1/refund-claims/"+claim.Reference+"/verification-outcome",
		`{"recommendation":"approve","evidence_sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`,
		http.StatusOK)
	var claimView paymentsmodule.RefundClaim
	if err := json.Unmarshal([]byte(outcomeBody), &claimView); err != nil || claimView.State != "pending_approval" {
		t.Fatalf("outcome = %s", outcomeBody)
	}
	var requested, agreed, outcome int
	err := env.db.QueryRow(t.Context(), `SELECT
		count(*) FILTER (WHERE action='refund_claim_lane_override_requested'),
		count(*) FILTER (WHERE action='refund_claim_lane_override_confirmed'),
		count(*) FILTER (WHERE action='refund_claim_verification_outcome')
		FROM history_record WHERE target_kind='refund_claim' AND target=$1`, claim.Reference).
		Scan(&requested, &agreed, &outcome)
	if err != nil {
		t.Fatal(err)
	}
	return requested == 1 && agreed == 1 && outcome == 1
}

func observeEnrichmentAnswerHistory(t *testing.T) bool {
	t.Helper()
	env, payout := newRefundEnv(t)
	postRefundAssessment(t, env, "FREE", -40000, refundDay, false)
	claim := submitRefund(t, env, payout)
	const reference = "ENR-HISTORY-1"
	if _, err := env.payments.Exec(t.Context(), `INSERT INTO payments.enrichment_request
		(reference, claim_reference, tax_type, state, timeout_action, requested_at, deadline_at, pack_version)
		VALUES ($1, $2, 'vat', 'sent', 'hold', $3, $4, $5)`,
		reference, claim.Reference, env.clock.Now(), env.clock.Now().Add(time.Hour),
		env.pack.Edition); err != nil {
		t.Fatalf("seed enrichment request: %v", err)
	}
	payoutHistoryRequest(t, env, "service", "/api/v1/enrichment-answers/"+reference,
		`{"answer":"mismatch"}`, http.StatusOK)
	var rows int
	if err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind='enrichment_request' AND target=$1 AND action='enrichment_request_answered'`,
		reference).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows == 1
}

func observeCircuitBreakerHistory(t *testing.T) bool {
	t.Helper()
	env := newTestEnv(t, map[string]auth.Principal{
		"commissioner-a": {ID: "principal-commissioner-a", Roles: []auth.Role{auth.RoleCommissioner}},
		"commissioner-b": {ID: "principal-commissioner-b", Roles: []auth.Role{auth.RoleCommissioner}},
	})
	body := `{"scope":"tax_type","target":"vat","kind":"pause"}`
	response := payoutHistoryRequest(t, env, "commissioner-a",
		paymentsmodule.RefundCircuitBreakersPath, body, http.StatusCreated)
	var created historyClaimReference
	if err := json.Unmarshal([]byte(response), &created); err != nil || created.Reference == "" {
		t.Fatalf("raise circuit breaker = %s, %v", response, err)
	}
	liftPath := strings.Replace(paymentsmodule.RefundCircuitBreakerLiftPath, "{breaker}", created.Reference, 1)
	payoutHistoryRequest(t, env, "commissioner-a", liftPath, tillHistoryEmptyBody, http.StatusOK)
	decisionPath := strings.Replace(paymentsmodule.RefundCircuitBreakerLiftDecisionPath, "{breaker}", created.Reference, 1)
	payoutHistoryRequest(t, env, "commissioner-b", decisionPath, `{"decision":"approve"}`, http.StatusOK)
	var raised, requested, lifted int
	err := env.db.QueryRow(t.Context(), `SELECT
		count(*) FILTER (WHERE action = 'circuit_breaker_raised'),
		count(*) FILTER (WHERE action = 'circuit_breaker_lift_requested'),
		count(*) FILTER (WHERE action = 'circuit_breaker_lifted')
		FROM history_record WHERE target_kind = 'circuit_breaker' AND target = $1`,
		created.Reference).Scan(&raised, &requested, &lifted)
	return err == nil && raised == 1 && requested == 1 && lifted == 1
}

func observePayoutAccountThirdPartyApprovalHistory(t *testing.T) bool {
	t.Helper()
	env := newTestEnv(t, map[string]auth.Principal{
		"owner":    {ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant}},
		"recorder": {ID: "principal-recorder", Roles: []auth.Role{"payments_officer"}, Office: "A", Offices: []auth.Office{"A"}},
		"first":    {ID: "principal-first", Roles: []auth.Role{"payments_officer"}, Office: "A", Offices: []auth.Office{"A"}},
		"second":   {ID: "principal-second", Roles: []auth.Role{"payments_officer"}, Office: "A", Offices: []auth.Office{"A"}},
	})
	seedPaymentTaxpayer(t, env)
	const body = `{"taxpayer_reference":"taxpayer-payout","account_identifier":"PAYOUT000001","holder_name":"Estate of Ada","basis":"estate","evidence_sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`
	response := payoutHistoryRequest(t, env, "recorder", "/api/v1/payout-accounts", body, http.StatusCreated)
	var created struct {
		Reference string `json:"reference"`
	}
	if json.Unmarshal([]byte(response), &created) != nil || created.Reference == "" {
		t.Fatalf("third-party registration = %s", response)
	}
	path := "/api/v1/payout-accounts/" + created.Reference + "/third-party-approval"
	payoutHistoryRequest(t, env, "first", path, "{}", http.StatusOK)
	payoutHistoryRequest(t, env, "second", path, "{}", http.StatusOK)
	var rows int
	err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'payout_account' AND target = $1 AND action = 'payout_account_third_party_approval'`,
		created.Reference).Scan(&rows)
	if err != nil {
		t.Fatal(err)
	}
	return rows == 2
}

func newPayoutLinkHistoryEnv(t *testing.T) (*testEnv, string) {
	t.Helper()
	env := newTestEnv(t, map[string]auth.Principal{
		"owner":    {ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant}},
		"recorder": {ID: "principal-recorder", Roles: []auth.Role{"payments_officer"}, Office: "A", Offices: []auth.Office{"A"}},
		"approver": {ID: "principal-approver", Roles: []auth.Role{"payments_officer"}, Office: "A", Offices: []auth.Office{"A"}},
	})
	seedPaymentTaxpayer(t, env)
	return env, createPayoutForHistory(t, env, "PAYOUT000001")
}

func recordPayoutLinkForHistory(t *testing.T, env *testEnv, account string) string {
	t.Helper()
	body := `{"account_reference":"` + account +
		`","taxpayers":["taxpayer-payout","taxpayer-shared"]}`
	response := payoutHistoryRequest(t, env, "recorder", "/api/v1/payout-account-links",
		body, http.StatusCreated)
	var link historyClaimReference
	if err := json.Unmarshal([]byte(response), &link); err != nil || link.Reference == "" {
		t.Fatalf("payout account link = %s, %v", response, err)
	}
	return link.Reference
}

func observePayoutAccountLinkRecordHistory(t *testing.T) bool {
	t.Helper()
	env, account := newPayoutLinkHistoryEnv(t)
	link := recordPayoutLinkForHistory(t, env, account)
	var rows int
	err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'payout_account_link' AND target = $1
		  AND action = 'payout_account_link_recorded'`, link).Scan(&rows)
	if err != nil {
		t.Fatal(err)
	}
	return rows == 1
}

func observePayoutAccountLinkApprovalHistory(t *testing.T) bool {
	t.Helper()
	env, account := newPayoutLinkHistoryEnv(t)
	link := recordPayoutLinkForHistory(t, env, account)
	payoutHistoryRequest(t, env, "approver",
		"/api/v1/payout-account-links/"+link+"/approval", "{}", http.StatusOK)
	var rows int
	err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'payout_account_link' AND target = $1
		  AND action = 'payout_account_link_approved'`, link).Scan(&rows)
	if err != nil {
		t.Fatal(err)
	}
	return rows == 1
}

func payoutHistoryRequest(t *testing.T, env *testEnv, token, path, body string, status int) string {
	t.Helper()
	method := http.MethodPost
	if body == "" {
		method = http.MethodGet
	}
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(auth.SyntheticPrincipalHeader, token)
	rec := httptest.NewRecorder()
	env.server.ServeHTTP(rec, req)
	if rec.Code != status {
		t.Fatalf("POST %s as %s = %d %s, want %d", path, token, rec.Code, rec.Body, status)
	}
	return rec.Body.String()
}

func registerPayoutForHistory(t *testing.T) (*testEnv, string) {
	t.Helper()
	env := newTestEnv(t, payoutHistoryTokens())
	seedPaymentTaxpayer(t, env)

	return env, createPayoutForHistory(t, env, "PAYOUT000001")
}

func payoutHistoryTokens() map[string]auth.Principal {
	return map[string]auth.Principal{
		verificationMaker:   {ID: verificationMaker, Roles: []auth.Role{paymentsmodule.RoleRefundOfficer}},
		verificationChecker: {ID: verificationChecker, Roles: []auth.Role{paymentsmodule.RoleRefundOfficer}},
		"owner":             {ID: domain.PrincipalID("principal-owner"), Roles: []auth.Role{auth.RoleApplicant}},
		"maker":             {ID: "principal-maker", Roles: []auth.Role{"payments_officer"}},
		"checker":           {ID: "principal-checker", Roles: []auth.Role{"payments_officer"}},
		"refund-officer":    {ID: "principal-refund-officer", Roles: []auth.Role{paymentsmodule.RoleRefundOfficer}},
		"refund-approver":   {ID: "principal-refund-approver", Roles: []auth.Role{paymentsmodule.RoleRefundApprover}},
		"journal-maker":     {ID: "journal-maker", Roles: []auth.Role{"accounting_officer"}, Office: "A", Offices: []auth.Office{"A"}},
		"supervisor":        {ID: "principal-supervisor", Roles: []auth.Role{"supervisor"}},
		"refund-officer-2":  {ID: "principal-refund-officer-2", Roles: []auth.Role{paymentsmodule.RoleRefundOfficer}},
		"refund-officer-3":  {ID: "principal-refund-officer-3", Roles: []auth.Role{paymentsmodule.RoleRefundOfficer}},
		"service":           {ID: "principal-service", Roles: []auth.Role{auth.RoleService}, Office: "A", Offices: []auth.Office{"A"}},
	}
}

func createPayoutForHistory(t *testing.T, env *testEnv, identifier string) string {
	t.Helper()
	body := `{"taxpayer_reference":"taxpayer-payout","account_identifier":"` + identifier + `","holder_name":"Ada Lovelace","step_up_proof":"123456"}`
	response := payoutHistoryRequest(t, env, "owner", "/api/v1/payout-accounts", body, http.StatusCreated)
	var created historyClaimReference
	if json.Unmarshal([]byte(response), &created) != nil || created.Reference == "" {
		t.Fatalf("payout account registration = %s", response)
	}
	return created.Reference
}

const agencyClaimHistoryBody = `{"agency":"example_agency","taxpayer_reference":"taxpayer-1","amount_outstanding":"125.00","basis":"statute 1","evidence_sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`

func newAgencyClaimHistoryEnv(t *testing.T) (*testEnv, string) {
	t.Helper()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	pack, err := testpack.Default(clock.NewFixedClock(now))
	if err != nil {
		t.Fatal(err)
	}
	pack.Payments.Refunds.AgencyOffsets.Enabled = true
	tokens := map[string]auth.Principal{
		"agency-officer-1": {ID: "officer-1", Roles: []auth.Role{"refund_officer"}, Office: "A", Offices: []auth.Office{"A"}},
		"agency-officer-2": {ID: "officer-2", Roles: []auth.Role{"refund_officer"}, Office: "A", Offices: []auth.Office{"A"}},
	}
	env := newTestEnvWithPack(t, tokens, pack)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/api/v1/agency-claims", strings.NewReader(agencyClaimHistoryBody))
	req.Header.Set("X-Synthetic-Principal", "agency-officer-1")
	rec := httptest.NewRecorder()
	env.server.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("agency claim record = %d %s", rec.Code, rec.Body)
	}
	var created historyClaimReference
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || created.Reference == "" {
		t.Fatalf("decode agency claim = %s, %v", rec.Body, err)
	}
	return env, created.Reference
}

func observeAgencyClaimRecordHistory(t *testing.T) bool {
	t.Helper()
	env, _ := newAgencyClaimHistoryEnv(t)
	var rows int
	if err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'agency_claim' AND action = 'agency_claim_recorded'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows == 1
}

func observeAgencyClaimDecisionHistory(t *testing.T) bool {
	t.Helper()
	env, reference := newAgencyClaimHistoryEnv(t)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/api/v1/agency-claims/"+reference+"/decision", strings.NewReader(`{"decision":"approve"}`))
	req.Header.Set("X-Synthetic-Principal", "agency-officer-2")
	rec := httptest.NewRecorder()
	env.server.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("agency claim decision = %d %s", rec.Code, rec.Body)
	}
	var rows int
	if err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'agency_claim' AND action = 'agency_claim_approved'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows == 1
}

func refundInformationHistoryClaim(t *testing.T) (*testEnv, string) {
	t.Helper()
	env, payout := newRefundReadEnv(t)
	postRefundAssessment(t, env, "CREDIT", -25000, "2026-02-10", false)
	body := requestRefund(t, env, payout, "110.00", http.StatusCreated)
	var claim struct {
		Reference string `json:"reference"`
	}
	if err := json.Unmarshal([]byte(body), &claim); err != nil || claim.Reference == "" {
		t.Fatalf("claim = %s, %v", body, err)
	}
	return env, claim.Reference
}

func observeRefundInformationRequestHistory(t *testing.T) bool {
	t.Helper()
	env, reference := refundInformationHistoryClaim(t)
	path := "/api/v1/refund-claims/" + reference + "/information-requests"
	payoutHistoryRequest(t, env, "refund-officer-a", path,
		`{"description":"Supply the bank statement."}`, http.StatusCreated)
	return refundInformationHistoryCount(t, env, reference, "refund_information_request_opened") == 1
}

func observeRefundInformationResponseHistory(t *testing.T) bool {
	t.Helper()
	env, reference := refundInformationHistoryClaim(t)
	path := "/api/v1/refund-claims/" + reference + "/information-requests"
	payoutHistoryRequest(t, env, "refund-officer-a", path,
		`{"description":"Supply the bank statement."}`, http.StatusCreated)
	payoutHistoryRequest(t, env, "owner", path+"/1/response",
		`{"evidence_sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`,
		http.StatusOK)
	return refundInformationHistoryCount(t, env, reference, "refund_information_request_responded") == 1
}

func refundInformationHistoryCount(t *testing.T, env *testEnv, reference, action string) int {
	t.Helper()
	var count int
	err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind='refund_claim' AND target=$1 AND action=$2`, reference, action).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}
	return count
}

// readOnlyPaymentsOperations answer a calculation and store nothing, so they
// write no history record.
var readOnlyPaymentsOperations = map[string]bool{
	"post_api_v1_taxpayer_accounts_account_plan_simulations": true,
}

func senderFamilyHistoryEnv(t *testing.T) *testEnv {
	t.Helper()
	return newTestEnv(t, map[string]auth.Principal{
		"payments-officer": {
			ID: "principal-payments-history", Roles: []auth.Role{auth.Role("payments_officer")},
			Office: "A", Offices: []auth.Office{"A"},
		},
	})
}

func senderFamilyHistoryRequest(t *testing.T, env *testEnv, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-Synthetic-Principal", "payments-officer")
	rec := httptest.NewRecorder()
	env.server.ServeHTTP(rec, req)
	return rec
}

func observeSenderFamilyTakeoverHistory(t *testing.T) bool {
	t.Helper()
	env := senderFamilyHistoryEnv(t)
	rec := senderFamilyHistoryRequest(t, env,
		"/api/v1/payment-sender-families/refund/takeover", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("sender family takeover = %d %s", rec.Code, rec.Body)
	}
	var count int
	if err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'payment_sender_family' AND action = 'sender_family_taken_over'`).
		Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count == 1
}

func observeSenderFamilyAdoptionHistory(t *testing.T) bool {
	t.Helper()
	env := senderFamilyHistoryEnv(t)
	rec := senderFamilyHistoryRequest(t, env,
		"/api/v1/payment-sender-families/tourist_refund/takeover", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("sender family takeover = %d %s", rec.Code, rec.Body)
	}
	rec = senderFamilyHistoryRequest(t, env,
		"/api/v1/payment-sender-families/tourist_refund/adoptions",
		`{"reference":"REF-HISTORY"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("sender family adoption = %d %s", rec.Code, rec.Body)
	}
	var count int
	if err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'payment_sender_family_adoption' AND action = 'sender_family_adopted'`).
		Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count == 1
}

func providerCallbackHistoryScenario(t *testing.T) bool {
	t.Helper()
	env := newTestEnv(t, map[string]auth.Principal{})
	body := `{"provider_reference":"TXN-HISTORY-1","amount":"125.25"}`
	timestamp := strconv.FormatInt(env.clock.Now().UTC().Unix(), 10)
	mac := hmac.New(sha256.New, []byte("example-callback-key"))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write([]byte(body))
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/api/v1/payment-providers/example_bank/callbacks", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Callback-Timestamp", timestamp)
	req.Header.Set("X-Callback-Signature", hex.EncodeToString(mac.Sum(nil)))
	rec := httptest.NewRecorder()
	env.server.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("provider callback = %d %s", rec.Code, rec.Body)
	}
	var events, payments int
	if err := env.db.QueryRow(t.Context(), `SELECT
		count(*) FILTER (WHERE target_kind = 'provider_event' AND action = 'provider_event_recorded'),
		count(*) FILTER (WHERE target_kind = 'payment' AND action = 'payment_cleared')
		FROM history_record`).Scan(&events, &payments); err != nil {
		t.Fatal(err)
	}
	return events == 1 && payments == 1
}

func observePaymentProblemReportHistory(t *testing.T) bool {
	t.Helper()
	const token = "payments-problem-officer"
	env := newTestEnv(t, map[string]auth.Principal{
		token: {
			ID: "principal-payments-problem", Roles: []auth.Role{"payments_officer"},
			Office: "A", Offices: []auth.Office{"A"},
		},
	})
	svc := paymentsmodule.NewPaymentService(paymentsmodule.PaymentDeps{
		Store: env.payments, Pack: env.pack, Clock: env.clock,
	})
	actor := auth.Principal{
		ID: "principal-payments-problem", Roles: []auth.Role{auth.Role("payments_officer")}, Office: "A",
	}
	created, err := svc.Record(t.Context(), actor, "payment-problem-history",
		paymentsmodule.RecordPaymentRequest{
			Channel: "bank_transfer", BankAccount: "collections", ValueOn: "2026-12-15",
			Amount: "125.25", PayerReference: "History payer", EntryReference: "E-PROBLEM-HISTORY",
		})
	if err != nil {
		t.Fatalf("record payment: %v", err)
	}
	if _, err := svc.Clear(t.Context(), actor, "payment-problem-clear", created.Reference); err != nil {
		t.Fatalf("clear payment: %v", err)
	}
	path := strings.Replace(paymentsmodule.PaymentProblemReportPath, "{payment}", created.Reference, 1)
	response := payoutHistoryRequest(t, env, token, path,
		`{"class":"dishonoured","source_party":"taxpayer"}`, http.StatusOK)
	var view paymentsmodule.Payment
	if err := json.Unmarshal([]byte(response), &view); err != nil ||
		view.State != paymentsmodule.PaymentStateReturnReported {
		t.Fatalf("problem report = %s, %v", response, err)
	}
	var rows int
	if err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'payment' AND target = $1 AND action = 'payment_return_reported'`,
		created.Reference).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows == 1
}

func stateChangingPaymentsRoutes(ops map[string]specOperation) []specOperation {
	keys := make([]string, 0, len(ops))
	for key, op := range ops {
		if isPaymentsOperation(op) && stateChangingPaymentMethod(op.Method) && !readOnlyPaymentsOperations[op.OpID] {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	routes := make([]specOperation, 0, len(keys))
	for _, key := range keys {
		routes = append(routes, ops[key])
	}
	return routes
}

func isPaymentsOperation(op specOperation) bool {
	raw, ok := op.Op[paymentsTagsField]
	if !ok {
		return false
	}
	tags, ok := raw.([]any)
	if !ok {
		return false
	}
	for _, tag := range tags {
		if name, ok := tag.(string); ok && name == paymentsContractTag {
			return true
		}
	}
	return false
}

func stateChangingPaymentMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func paymentsOperationKey(op specOperation) string {
	return op.Method + " " + normalizePath(op.Path)
}

func paymentsRoutesWithoutHistory(routes []specOperation, writes map[string]bool) []string {
	var missing []string
	for _, route := range routes {
		if !writes[paymentsOperationKey(route)] {
			missing = append(missing, route.Method+" "+route.Path+" ("+route.OpID+")")
		}
	}
	return missing
}

func TestPlanSimulationRouteIsReadOnly(t *testing.T) {
	t.Parallel()
	_, ops := validateDocument(t)
	for _, route := range stateChangingPaymentsRoutes(ops) {
		if route.OpID == "post_api_v1_taxpayer_accounts_account_plan_simulations" {
			t.Fatalf("plan simulation route classified as state-changing: %+v", route)
		}
	}
}

func TestPlanSimulationRouteStoresNothing(t *testing.T) {
	t.Parallel()
	const token = "plan-owner"
	env := newTestEnv(t, map[string]auth.Principal{
		token: {ID: token, Roles: []auth.Role{auth.RoleApplicant}},
	})
	before := paymentHistoryRows(t, env)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/api/v1/taxpayer-accounts/ACC-MISSING/plan-simulations",
		strings.NewReader(`{"track":"standard","instalments":12,"method":"annuity","down_payment":"0.00"}`))
	req.Header.Set(auth.SyntheticPrincipalHeader, token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	env.server.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing account simulation = %d %s", rec.Code, rec.Body)
	}
	if after := paymentHistoryRows(t, env); after != before {
		t.Fatalf("plan simulation wrote %d history rows, want none", after-before)
	}
}

func paymentHistoryRows(t *testing.T, env *testEnv) int {
	t.Helper()
	var rows int
	if err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func seedPaymentTaxpayer(t *testing.T, env *testEnv) {
	t.Helper()
	at := env.clock.Now().UTC()
	for _, stmt := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO party_application
		  (reference, kind, purpose, state, owner, source, maker, office, pack_version, revision, created_at, updated_at, lineage)
		  VALUES ('app-payout', 'individual', 'full', 'draft', 'principal-owner', 'self_service',
		          'principal-owner', 'A', $1, 1, $2, $2, 'app-payout')`, []any{env.pack.Edition, at}},
		{`INSERT INTO party
		  (reference, application, kind, owner, office, pack_version, revision,
		   display_name, created_at, updated_at)
		  VALUES ('party-payout', 'app-payout', 'individual', 'principal-owner', 'A', $1, 1,
		          'Ada Lovelace', $2, $2)`, []any{env.pack.Edition, at}},
		{`INSERT INTO party_profile_version (party, revision, profile, recorded_at)
		  VALUES ('party-payout', 1, '{"contact":{"email":"owner@example.test"}}'::jsonb, $1)`, []any{at}},
		{`INSERT INTO taxpayer (reference, party, tin, registered_on, status, created_at)
		  VALUES ('taxpayer-payout', 'party-payout', '000000991', '2026-12-15', 'active', $1)`, []any{at}},
	} {
		if _, err := env.db.Exec(t.Context(), stmt.query, stmt.args...); err != nil {
			t.Fatalf("seed payment taxpayer: %v", err)
		}
	}
}

type historyClaimReference struct {
	Reference string `json:"reference"`
}

type historyIssuedClaim struct {
	Reference        string `json:"reference"`
	VerificationCode string `json:"verification_code"`
}

func touristBorderHistoryEnv(t *testing.T) *testEnv {
	t.Helper()
	env := newTestEnv(t, map[string]auth.Principal{
		historyOperatorToken: {ID: historyOperatorToken, Roles: []auth.Role{"refund_operator"}},
		historyCustomsToken:  {ID: historyCustomsToken, Roles: []auth.Role{"customs_officer"}},
	})
	seedPaymentTaxpayer(t, env)
	_, err := env.db.Exec(t.Context(), `INSERT INTO type_registration
		(reference,taxpayer,type,state,requested_start,effective_start,requester,requested_at,pack_version,revision,created_at,updated_at,fin)
		VALUES ('seller-type','taxpayer-payout','vat','active','2026-01-01','2026-01-01','principal-owner',$1,$2,1,$1,$1,'VAT-TEST')`,
		env.clock.Now(), env.pack.Edition)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func issueTouristClaimForHistory(t *testing.T, env *testEnv, spend string) (string, string) {
	t.Helper()
	body := `{"traveller_document":"SAMPLE","planned_departure":"2026-12-21","payout_mode":"card",
		"invoices":[{"seller_registration":"VAT-TEST","invoice_number":"HIST-1","invoice_day":"2026-12-14","spend":"` +
		spend + `","vat":"0.00"}]}`
	response := payoutHistoryRequest(t, env, historyOperatorToken, historyClaimPath, body, http.StatusCreated)
	var issued historyIssuedClaim
	if json.Unmarshal([]byte(response), &issued) != nil || issued.Reference == "" || issued.VerificationCode == "" {
		t.Fatalf("claim issue = %s", response)
	}
	return issued.Reference, issued.VerificationCode
}

func observeTouristExitCheckHistory(t *testing.T) bool {
	t.Helper()
	env := touristBorderHistoryEnv(t)
	claim, code := issueTouristClaimForHistory(t, env, "240.00")
	path := historyClaimPath + "/" + claim + "/exit-checks"
	response := payoutHistoryRequest(t, env, historyCustomsToken, path,
		`{"verification_code":"`+code+`","residency_rule":"non_resident"}`, http.StatusOK)
	var view struct {
		State string `json:"state"`
	}
	if json.Unmarshal([]byte(response), &view) != nil || view.State != "exit_validated" {
		t.Fatalf("exit check = %s", response)
	}
	countTouristClaimHistory(t, env, `action IN ('tourist_claim_at_border','tourist_claim_exit_checked')`, claim)
	return true
}

func observeTouristClaimBatchHistory(t *testing.T) bool {
	t.Helper()
	const token = "claim-batch-history"
	env := newTestEnv(t, map[string]auth.Principal{
		token: {ID: token, Roles: []auth.Role{"refund_operator"}},
	})
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", "claims.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte(`[{"traveller_document":""}]`)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/api/v1/tourist-claim-batches", &body)
	req.Header.Set(auth.SyntheticPrincipalHeader, token)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	rec := httptest.NewRecorder()
	env.server.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("claim batch upload = %d; body=%s", rec.Code, rec.Body)
	}
	var batch paymentsmodule.TouristClaimBatch
	if err := json.Unmarshal(rec.Body.Bytes(), &batch); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'tourist_claim_batch' AND action = 'tourist_claim_batch_loaded'`).
		Scan(&count); err != nil {
		t.Fatal(err)
	}
	waitTouristClaimBatchStatus(t, env, token, batch.Reference)
	return count == 1
}

func waitTouristClaimBatchStatus(t *testing.T, env *testEnv, token, reference string) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet,
			"/api/v1/tourist-claim-batches/"+reference, nil)
		req.Header.Set(auth.SyntheticPrincipalHeader, token)
		rec := httptest.NewRecorder()
		env.server.ServeHTTP(rec, req)
		var batch paymentsmodule.TouristClaimBatch
		if rec.Code == http.StatusOK && json.Unmarshal(rec.Body.Bytes(), &batch) == nil &&
			batch.State == paymentsmodule.TouristClaimBatchStateComplete {
			return
		}
		select {
		case <-deadline:
			t.Fatalf("claim batch %s did not complete", reference)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func observeTouristPayoutHistory(t *testing.T) bool {
	t.Helper()
	const payoutToken = "tourist-payout-officer"
	env := newTestEnv(t, map[string]auth.Principal{
		historyOperatorToken: {ID: historyOperatorToken, Roles: []auth.Role{"refund_operator"}},
		historyCustomsToken:  {ID: historyCustomsToken, Roles: []auth.Role{"customs_officer"}},
		payoutToken:          {ID: payoutToken, Roles: []auth.Role{"payments_officer"}},
	})
	seedPaymentTaxpayer(t, env)
	_, err := env.db.Exec(t.Context(), `INSERT INTO type_registration
		(reference,taxpayer,type,state,requested_start,effective_start,requester,requested_at,pack_version,revision,created_at,updated_at,fin)
		VALUES ('seller-type','taxpayer-payout','vat','active','2026-01-01','2026-01-01','principal-owner',$1,$2,1,$1,$1,'VAT-TEST')`,
		env.clock.Now(), env.pack.Edition)
	if err != nil {
		t.Fatal(err)
	}
	body := `{"traveller_document":"SAMPLE","planned_departure":"2026-12-21","payout_mode":"card",
		"invoices":[{"seller_registration":"VAT-TEST","invoice_number":"HIST-1","invoice_day":"2026-12-14","spend":"240.00","vat":"240.00"}]}`
	issued := payoutHistoryRequest(t, env, historyOperatorToken, historyClaimPath, body, http.StatusCreated)
	var claim historyIssuedClaim
	if json.Unmarshal([]byte(issued), &claim) != nil || claim.Reference == "" || claim.VerificationCode == "" {
		t.Fatalf("claim issue = %s", issued)
	}
	checkPath := historyClaimPath + "/" + claim.Reference + "/exit-checks"
	payoutHistoryRequest(t, env, historyCustomsToken, checkPath,
		`{"verification_code":"`+claim.VerificationCode+`","residency_rule":"non_resident"}`, http.StatusOK)
	payoutBody := `{"evidence_sha256":"` + strings.Repeat("a", 64) + `"}`
	response := payoutHistoryRequest(t, env, payoutToken, historyClaimPath+"/"+claim.Reference+"/payout",
		payoutBody, http.StatusOK)
	if !strings.Contains(response, `"state":"paid"`) {
		t.Fatalf("payout = %s", response)
	}
	countTouristClaimHistory(t, env, `action = 'tourist_claim_paid'`, claim.Reference)
	return true
}

const (
	operatorReimbursementHistoryToken     = "operator-reimb-history"
	operatorReimbursementHistoryPrincipal = "principal-operator-history"
	operatorReimbursementHistoryTreasury  = "operator-reimb-treasury"
	operatorReimbursementHistoryPath      = "/api/v1/operator-reimbursements"
)

// Seed an operator, a verified payout account and one validated claim, then
// let the operator claim its reimbursement.
func requestOperatorReimbursementForHistory(t *testing.T) (*testEnv, string) {
	t.Helper()
	token, principal := operatorReimbursementHistoryToken, operatorReimbursementHistoryPrincipal
	env := newTestEnv(t, map[string]auth.Principal{
		token: {ID: domain.PrincipalID(principal), Roles: []auth.Role{"refund_operator"}},
		operatorReimbursementHistoryTreasury: {ID: operatorReimbursementHistoryTreasury,
			Roles: []auth.Role{"treasury_officer"}},
	})
	at := env.clock.Now().UTC()
	if _, err := env.payments.Exec(t.Context(), `INSERT INTO payments.refund_operator
		(reference,principal,licence_number,licence_valid_until,bond_amount_minor,
		 bond_expires_on,commission,pack_version,revision,created_at,updated_at)
		VALUES ('operator-history',$1,'OP-HISTORY','2027-01-01',100000,'2027-01-01',
		 '0.10',$2,1,$3,$3)`, principal, env.pack.Edition, at); err != nil {
		t.Fatal(err)
	}
	cipher, err := store.ProfileKey(env.payments).Seal([]byte("PAYOUTHISTORY0001"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.payments.Exec(t.Context(), `INSERT INTO payments.payout_account
		(reference,taxpayer,holder_name,account_identifier_cipher,account_identifier_index,
		 account_identifier_last_four,account_identifier_length,state,step_up_reference,
		 pack_version,revision,created_at,updated_at)
		VALUES ('payout-history','taxpayer-history','Operator Example',$1,
		 'index-history','0001',4,'verified','stepup-history',$2,1,$3,$3)`,
		cipher, env.pack.Edition, at); err != nil {
		t.Fatal(err)
	}
	if _, err := env.payments.Exec(t.Context(), `INSERT INTO payments.tourist_claim
		(reference,state,traveller_document_cipher,traveller_document_index,planned_departure,
		 payout_mode,verification_code_hash,invoice_count,currency,fractional_digits,
		 pack_version,issued_at,revision,reason,operator_principal)
		VALUES ('CLM-REIMB','exit_validated','\x01'::bytea,'doc-index','2026-12-20',
		 'operator','code-hash',1,$1,$2,$3,$4,3,'',$5)`,
		env.pack.Currency, env.pack.FractionalDigits, env.pack.Edition, at, principal); err != nil {
		t.Fatal(err)
	}
	if _, err := env.payments.Exec(t.Context(), `INSERT INTO payments.tourist_invoice
		(claim,line_number,seller_registration,invoice_number,invoice_day,spend_minor,vat_minor)
		VALUES ('CLM-REIMB',1,'VAT-HISTORY','INV-HISTORY','2026-12-10',10000,10000)`); err != nil {
		t.Fatal(err)
	}
	body := `{"payout_account_reference":"payout-history","claims":["CLM-REIMB"]}`
	var created historyClaimReference
	response := payoutHistoryRequest(t, env, token, operatorReimbursementHistoryPath, body, http.StatusCreated)
	if json.Unmarshal([]byte(response), &created) != nil || created.Reference == "" {
		t.Fatalf("operator reimbursement = %s", response)
	}
	return env, created.Reference
}

func observeOperatorReimbursementHistory(t *testing.T) bool {
	t.Helper()
	env, _ := requestOperatorReimbursementForHistory(t)
	var count int
	if err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind='operator_reimbursement'
		  AND action='operator_reimbursement_requested' AND actor=$1`,
		operatorReimbursementHistoryPrincipal).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count == 1
}

// The bank rejected the payout, so an officer closes the reimbursement.
func observeOperatorReimbursementClosureHistory(t *testing.T) bool {
	t.Helper()
	env, reference := requestOperatorReimbursementForHistory(t)
	for _, state := range []string{"sent", "failed"} {
		if _, err := env.payments.Exec(t.Context(),
			`UPDATE payments.payout_instruction SET state=$2 WHERE operator_reimbursement_reference=$1`,
			reference, state); err != nil {
			t.Fatal(err)
		}
	}
	payoutHistoryRequest(t, env, operatorReimbursementHistoryTreasury,
		operatorReimbursementHistoryPath+"/"+reference+"/closure", `{"reason":"bank rejected the file"}`, http.StatusOK)
	var count int
	if err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind='operator_reimbursement'
		  AND action='operator_reimbursement_closed' AND actor=$1`,
		operatorReimbursementHistoryTreasury).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count == 1
}

func observeTouristInspectionHistory(t *testing.T) bool {
	t.Helper()
	env := touristBorderHistoryEnv(t)
	claim, code := issueTouristClaimForHistory(t, env, "8000.00")
	checkPath := historyClaimPath + "/" + claim + "/exit-checks"
	check := payoutHistoryRequest(t, env, historyCustomsToken, checkPath,
		`{"verification_code":"`+code+`","residency_rule":"non_resident"}`, http.StatusOK)
	if !strings.Contains(check, `"state":"inspection_required"`) {
		t.Fatalf("exit check = %s", check)
	}
	inspectPath := historyClaimPath + "/" + claim + "/inspection"
	inspected := payoutHistoryRequest(t, env, historyCustomsToken, inspectPath, `{"decision":"passed"}`, http.StatusOK)
	if !strings.Contains(inspected, `"state":"exit_validated"`) {
		t.Fatalf("inspection = %s", inspected)
	}
	countTouristClaimHistory(t, env, `action = 'tourist_claim_inspection_recorded'`, claim)
	return true
}

func countTouristClaimHistory(t *testing.T, env *testEnv, filter, claim string) {
	t.Helper()
	var count int
	err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'tourist_claim' AND target = $1 AND `+filter, claim).Scan(&count)
	if err != nil || count == 0 {
		t.Fatalf("tourist claim history (%s) = %d, %v", filter, count, err)
	}
}

const planHistoryToken = "plan-owner"
const planHistorySupervisor = "plan-supervisor"
const planHistoryOfficer = "plan-officer"
const planHistoryAccount = "taxpayer-payout"

func newPlanHistoryEnv(t *testing.T, arrears string) (*testEnv, string) {
	t.Helper()
	env := newTestEnv(t, map[string]auth.Principal{
		planHistoryToken: {ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant}},
		planHistorySupervisor: {ID: "supervisor-1", Roles: []auth.Role{auth.RoleSupervisor},
			Office: "A", Offices: []auth.Office{"A"}},
		planHistoryOfficer: {ID: "payments-officer-history", Roles: []auth.Role{"payments_officer"},
			Office: "A", Offices: []auth.Office{"A"}},
	})
	seedPaymentTaxpayer(t, env)
	money, err := env.pack.Money(arrears)
	if err != nil {
		t.Fatal(err)
	}
	account := seedPlanAccounting(t, env, planHistoryAccount, money.MinorUnits())
	return env, account
}

func seedPlanAccounting(t *testing.T, env *testEnv, taxpayer string, arrearsMinor int64) string {
	t.Helper()
	ctx := t.Context()
	if err := accounting.LoadChart(ctx, env.ledger, env.pack.Accounting.Chart); err != nil {
		t.Fatal(err)
	}
	var accountReference string
	err := env.ledger.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var accountID, journalID int64
		var err error
		accountReference, accountID, err = seedPlanAccount(ctx, tx, env, taxpayer)
		if err != nil {
			return err
		}
		journalID, err = seedPlanJournal(ctx, tx, env, accountID)
		if err != nil {
			return err
		}
		return seedPlanLiability(ctx, tx, env, accountID, journalID, arrearsMinor)
	})
	if err != nil {
		t.Fatal(err)
	}
	return accountReference
}

func seedPlanAccount(ctx context.Context, tx pgx.Tx, env *testEnv,
	taxpayer string,
) (string, int64, error) {
	var accountID int64
	var accountReference string
	err := tx.QueryRow(ctx, `INSERT INTO taxpayer_account
		(registration_reference,taxpayer_reference,tax_type,currency)
		VALUES ('REG-PLAN',$1,'vat',$2) RETURNING id, account_reference`,
		taxpayer, env.pack.Currency).Scan(&accountID, &accountReference)
	return accountReference, accountID, err
}

func seedPlanJournal(ctx context.Context, tx pgx.Tx, env *testEnv,
	accountID int64,
) (int64, error) {
	if _, err := tx.Exec(ctx, `INSERT INTO accounting_period
		(period, fiscal_year) VALUES ('2026-12', 2026)`); err != nil {
		return 0, err
	}
	at := env.clock.Now().UTC()
	var journalID int64
	if err := tx.QueryRow(ctx, `INSERT INTO ledger_journal
		(journal_reference, recorded_at, posting_period, actor, pack_version)
		VALUES ('JRN-PLAN-HIST',$1,'2026-12','principal-owner',$2) RETURNING id`,
		at, env.pack.Edition).Scan(&journalID); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO account_chain
		(account_id, revision, journal_id, previous_sha256, sha256)
		VALUES ($1,1,$2,decode(repeat('00',32),'hex'),decode(repeat('aa',32),'hex'))`,
		accountID, journalID); err != nil {
		return 0, err
	}
	return journalID, nil
}

func seedPlanLiability(ctx context.Context, tx pgx.Tx, env *testEnv,
	accountID, journalID, arrearsMinor int64,
) error {
	at := env.clock.Now().UTC()
	var entryID int64
	if err := tx.QueryRow(ctx, `INSERT INTO ledger_entry
		(journal_id, source, kind, business_reference, content_sha256, effective_on, currency)
		VALUES ($1,'urn:civiclevy:filing','post','plan-history-1',$2,'2026-11-01',$3)
		RETURNING id`, journalID, strings.Repeat("a", 64), env.pack.Currency).Scan(&entryID); err != nil {
		return err
	}
	var liabilityID int64
	if err := tx.QueryRow(ctx, `INSERT INTO liability
		(account_id, origin, origin_reference, period_start, period_end, settlement)
		VALUES ($1,'return','plan-history-1','2026-10-01','2026-11-01','open')
		RETURNING id`, accountID).Scan(&liabilityID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO liability_due_date
		(liability_id, due_on, statutory_due_on, cause, recorded_at)
		VALUES ($1,'2026-12-01','2026-12-01','first_posting',$2)`, liabilityID, at); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ledger_line
		(entry_id, line_no, ledger_account, side, amount_minor, account_id, liability_id, component)
		VALUES ($1,1,'1100','debit',$2,$3,$4,'TAXLB')`,
		entryID, arrearsMinor, accountID, liabilityID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO ledger_line
		(entry_id, line_no, ledger_account, side, amount_minor)
		VALUES ($1,2,'4100','credit',$2)`, entryID, arrearsMinor)
	return err
}

func planHistoryRequest(t *testing.T, env *testEnv, token, path, body string,
	status int,
) string {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(auth.SyntheticPrincipalHeader, token)
	rec := httptest.NewRecorder()
	env.server.ServeHTTP(rec, req)
	if rec.Code != status {
		t.Fatalf("POST %s as %s = %d %s, want %d", path, token, rec.Code, rec.Body, status)
	}
	return rec.Body.String()
}

func createPlanForHistory(t *testing.T, env *testEnv, account string, instalments int) string {
	t.Helper()
	body := fmt.Sprintf(`{"track":"standard","instalments":%d,"method":"annuity",`+
		`"down_payment":"0.00","accepted_terms":true}`, instalments)
	response := planHistoryRequest(t, env, planHistoryToken,
		"/api/v1/taxpayer-accounts/"+account+"/plans", body, http.StatusCreated)
	var created struct {
		Reference string `json:"reference"`
	}
	if err := json.Unmarshal([]byte(response), &created); err != nil || created.Reference == "" {
		t.Fatalf("create plan = %s, %v", response, err)
	}
	return created.Reference
}

func planHistoryActionRows(t *testing.T, env *testEnv, action string) int {
	t.Helper()
	var rows int
	if err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'plan' AND action = $1`, action).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func observePlanRequestHistory(t *testing.T) bool {
	t.Helper()
	env, account := newPlanHistoryEnv(t, "5000.00")
	createPlanForHistory(t, env, account, 10)
	return planHistoryActionRows(t, env, "plan_requested") == 1
}

func observePlanSubmissionHistory(t *testing.T) bool {
	t.Helper()
	env, account := newPlanHistoryEnv(t, "5000.00")
	reference := createPlanForHistory(t, env, account, 10)
	planHistoryRequest(t, env, planHistoryToken,
		"/api/v1/plans/"+reference+"/submission", `{"revision":1}`, http.StatusOK)
	return planHistoryActionRows(t, env, "plan_approved") == 1
}

func observePlanDecisionHistory(t *testing.T) bool {
	t.Helper()
	env, account := newPlanHistoryEnv(t, "50000.00")
	reference := createPlanForHistory(t, env, account, 12)
	planHistoryRequest(t, env, planHistoryToken,
		"/api/v1/plans/"+reference+"/submission", `{"revision":1}`, http.StatusOK)
	planHistoryRequest(t, env, planHistorySupervisor,
		"/api/v1/plans/"+reference+"/decision",
		`{"decision":"approve","revision":2}`, http.StatusOK)
	return planHistoryActionRows(t, env, "plan_approved") == 1
}

func observePlanWithdrawalHistory(t *testing.T) bool {
	t.Helper()
	env, account := newPlanHistoryEnv(t, "5000.00")
	reference := createPlanForHistory(t, env, account, 10)
	planHistoryRequest(t, env, planHistoryToken,
		"/api/v1/plans/"+reference+"/withdrawal",
		`{"revision":1,"reason":"No longer needed."}`, http.StatusOK)
	return planHistoryActionRows(t, env, "plan_withdrawn") == 1
}

func observePlanTerminationProposalHistory(t *testing.T) bool {
	t.Helper()
	env, account := newPlanHistoryEnv(t, "5000.00")
	proposePlanTerminationForHistory(t, env, account)
	return planTerminationHistoryRows(t, env, "plan_termination_proposed") == 1
}

func observePlanTerminationDecisionHistory(t *testing.T) bool {
	t.Helper()
	env, account := newPlanHistoryEnv(t, "5000.00")
	reference := proposePlanTerminationForHistory(t, env, account)
	planHistoryRequest(t, env, planHistorySupervisor,
		"/api/v1/plan-terminations/"+reference+"/decision",
		`{"decision":"reject","reason":"Plan is affordable.","revision":1}`, http.StatusOK)
	return planTerminationHistoryRows(t, env, "plan_termination_rejected") == 1
}

func proposePlanTerminationForHistory(t *testing.T, env *testEnv, account string) string {
	t.Helper()
	planReference := createPlanForHistory(t, env, account, 10)
	planHistoryRequest(t, env, planHistoryToken,
		"/api/v1/plans/"+planReference+"/submission", `{"revision":1}`, http.StatusOK)
	// Activation needs the ledger's booked instalment references; this
	// scenario drives only the termination history routes.
	if _, err := env.payments.Exec(t.Context(), `UPDATE payments.plan
		SET state = 'active',
		    instalment_liability_references = ARRAY(SELECT 'LIAB-HIST-' || g
		        FROM generate_series(1, term_months) g),
		    revision = revision + 1, updated_at = $2
		WHERE reference = $1`, planReference, env.clock.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	response := planHistoryRequest(t, env, planHistoryOfficer,
		"/api/v1/plans/"+planReference+"/terminations", `{}`, http.StatusCreated)
	var proposed struct {
		Reference string `json:"reference"`
	}
	if err := json.Unmarshal([]byte(response), &proposed); err != nil || proposed.Reference == "" {
		t.Fatalf("propose plan termination = %s, %v", response, err)
	}
	return proposed.Reference
}

func planTerminationHistoryRows(t *testing.T, env *testEnv, action string) int {
	t.Helper()
	var rows int
	if err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'plan_termination' AND action = $1`, action).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func observeTouristClaimHistory(t *testing.T) bool {
	t.Helper()
	const token = historyOperatorToken
	env := newTestEnv(t, map[string]auth.Principal{token: {ID: token, Roles: []auth.Role{"refund_operator"}}})
	seedPaymentTaxpayer(t, env)
	const body = `{"traveller_document":"SAMPLE","planned_departure":"2026-12-21","payout_mode":"card",
		"invoices":[{"seller_registration":"VAT-TEST","invoice_number":"AB12","invoice_day":"2026-12-14","spend":"120.00","vat":"15.00"}]}`
	post := func() *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/tourist-claims", strings.NewReader(body))
		req.Header.Set(auth.SyntheticPrincipalHeader, token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		env.server.ServeHTTP(rec, req)
		return rec
	}
	if rec := post(); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "seller_not_registered") {
		t.Fatalf("unknown VAT seller = %d %s", rec.Code, rec.Body)
	}
	_, err := env.db.Exec(t.Context(), `INSERT INTO type_registration
		(reference,taxpayer,type,state,requested_start,effective_start,requester,requested_at,pack_version,revision,created_at,updated_at,fin)
		VALUES ('seller-type','taxpayer-payout','vat','active','2026-01-01','2026-01-01','principal-owner',$1,$2,1,$1,$1,'VAT-TEST')`,
		env.clock.Now(), env.pack.Edition)
	if err != nil {
		t.Fatal(err)
	}
	if rec := post(); rec.Code != http.StatusCreated {
		t.Fatalf("claim issue = %d %s", rec.Code, rec.Body)
	}
	var count int
	if err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind='tourist_claim' AND action='tourist_claim_issued' AND actor=$1 AND next_state='issued'`, token).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count == 1
}

const paymentOrderHistoryBody = `{"kind":"composed","lines":[{"liability_reference":"LIAB-HISTORY","amount":"125.00"}]}`

func observePaymentOrderHistory(t *testing.T) bool {
	t.Helper()
	tokens := map[string]auth.Principal{
		"order-officer": {ID: "order-officer", Roles: []auth.Role{"payments_officer"}, Office: "A", Offices: []auth.Office{"A"}},
	}
	env := newTestEnv(t, tokens)
	_, err := env.payments.Exec(t.Context(), `INSERT INTO payments.liability_fact
		(liability_reference,account_reference,registration_reference,tax_type,currency,
		 origin,period_start,period_end,due_date,settlement,open_by_component,revision)
		VALUES ('LIAB-HISTORY','ACC-1','REG-1','vat',$1,'return','2026-01-01','2026-03-31',
		 '2026-04-24','open','{"TAXLB":"125.00"}'::jsonb,1)`, env.pack.Currency)
	if err != nil {
		t.Fatalf("seed liability fact: %v", err)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/api/v1/payment-orders", strings.NewReader(paymentOrderHistoryBody))
	req.Header.Set(auth.SyntheticPrincipalHeader, "order-officer")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	env.server.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("compose payment order = %d %s", rec.Code, rec.Body)
	}
	var order struct {
		Reference string `json:"reference"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &order); err != nil || order.Reference == "" {
		t.Fatalf("decode payment order = %s, %v", rec.Body, err)
	}
	var rows int
	if err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'payment_order' AND action = 'payment_order_issued' AND target = $1`,
		order.Reference).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows == 1
}

func observeNonTaxOrderPaymentHistory(t *testing.T) bool {
	t.Helper()
	tokens := map[string]auth.Principal{
		"order-officer": {ID: "order-officer", Roles: []auth.Role{"payments_officer"}, Office: "A", Offices: []auth.Office{"A"}},
	}
	env := newTestEnv(t, tokens)
	rec := orderHistoryPost(t, env, "/api/v1/payment-orders",
		`{"kind":"non_tax","revenue_code":"fees","payer_text":"History payer","amount":"50.00"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create non-tax order = %d %s", rec.Code, rec.Body)
	}
	var order struct {
		Reference string `json:"reference"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &order); err != nil || order.Reference == "" {
		t.Fatalf("decode non-tax order = %s, %v", rec.Body, err)
	}
	pay := orderHistoryPost(t, env, "/api/v1/payment-orders/"+order.Reference+"/payment",
		`{"channel":"bank_transfer","bank_account":"collections","value_date":"2026-12-15"}`)
	if pay.Code != http.StatusOK {
		t.Fatalf("pay non-tax order = %d %s", pay.Code, pay.Body)
	}
	var rows int
	if err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'payment_order' AND action = 'payment_order_paid' AND target = $1`,
		order.Reference).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows == 1
}

func orderHistoryPost(t *testing.T, env *testEnv, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	return orderHistoryPostToken(t, env, "order-officer", path, body)
}

const (
	orderCancellationToken = "order-owner"
	orderCancellationBody  = `{"reason":"Cancelled for history."}`
)

func ownerOrderFixture(t *testing.T) (*testEnv, string) {
	t.Helper()
	env := newTestEnv(t, map[string]auth.Principal{
		orderCancellationToken: {ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant}},
	})
	seedPaymentTaxpayer(t, env)
	seedCancellationRegistration(t, env)
	seedCancellationLiability(t, env)
	return env, createCancellationOrder(t, env)
}

func observeInitiationHistory(t *testing.T) bool {
	t.Helper()
	env, order := ownerOrderFixture(t)
	rec := orderHistoryPostToken(t, env, orderCancellationToken,
		"/api/v1/payment-orders/"+order+"/initiations", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("initiation = %d %s", rec.Code, rec.Body)
	}
	var rows int
	if err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind='payment_order' AND action='payment_order_initiated'
		AND target=$1 AND actor='principal-owner' AND target_revision=2`, order).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows == 1
}

func observePaymentOrderCancellationHistory(t *testing.T) bool {
	t.Helper()
	env, order := ownerOrderFixture(t)
	cancel := orderHistoryPostToken(t, env, orderCancellationToken,
		"/api/v1/payment-orders/"+order+"/cancellation", orderCancellationBody)
	if cancel.Code != http.StatusOK {
		t.Fatalf("cancel payment order = %d %s", cancel.Code, cancel.Body)
	}
	var rows int
	if err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'payment_order' AND action = 'payment_order_cancelled'
		AND target = $1 AND actor = 'principal-owner'`, order).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows == 1
}

func seedCancellationLiability(t *testing.T, env *testEnv) {
	t.Helper()
	if _, err := env.payments.Exec(t.Context(), `INSERT INTO payments.liability_fact
		(liability_reference,account_reference,registration_reference,tax_type,currency,
		 origin,period_start,period_end,due_date,settlement,open_by_component,revision)
		VALUES ('LIAB-ORDER-CANCEL','ACC-ORDER-CANCEL','REG-ORDER-CANCEL','vat',$1,'return',
		 '2026-01-01','2026-03-31','2026-04-24','open','{"TAXLB":"125.00"}'::jsonb,1)`,
		env.pack.Currency); err != nil {
		t.Fatalf("seed cancellation liability: %v", err)
	}
}

func createCancellationOrder(t *testing.T, env *testEnv) string {
	t.Helper()
	rec := orderHistoryPostToken(t, env, orderCancellationToken, "/api/v1/payment-orders",
		`{"kind":"composed","lines":[{"liability_reference":"LIAB-ORDER-CANCEL","amount":"125.00"}]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("compose cancellation order = %d %s", rec.Code, rec.Body)
	}
	var order struct {
		Reference string `json:"reference"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &order); err != nil || order.Reference == "" {
		t.Fatalf("decode cancellation order = %s, %v", rec.Body, err)
	}
	return order.Reference
}

func seedCancellationRegistration(t *testing.T, env *testEnv) {
	t.Helper()
	at := env.clock.Now()
	if _, err := env.db.Exec(t.Context(), `INSERT INTO type_registration
		(reference,taxpayer,type,state,requested_start,effective_start,requester,requested_at,
		 pack_version,revision,created_at,updated_at,fin)
		VALUES ('REG-ORDER-CANCEL','taxpayer-payout','vat','active','2026-01-01','2026-01-01',
		 'principal-owner',$1,$2,1,$1,$1,'VAT-CANCEL')`, at, env.pack.Edition); err != nil {
		t.Fatalf("seed cancellation registration: %v", err)
	}
	if _, err := env.db.Exec(t.Context(), `INSERT INTO type_registration_details
		(registration,details) VALUES ('REG-ORDER-CANCEL','{}'::jsonb)`); err != nil {
		t.Fatalf("seed cancellation registration details: %v", err)
	}
	if _, err := env.db.Exec(t.Context(), `INSERT INTO history_record
		(target,target_kind,target_revision,action,actor,office,recorded_at,outcome,
		 previous_state,next_state,changed_fields,purpose,basis_reference,channel,correlation_reference)
		VALUES ('REG-ORDER-CANCEL','type_registration',1,'type_registration_activated',
		 'principal-owner','A',$1,'success','approved','active','{state}',
		 'tax_type_registration',$2,'officer','seed-cancel-history')`, at, env.pack.Edition); err != nil {
		t.Fatalf("seed cancellation registration history: %v", err)
	}
}

func orderHistoryPostToken(t *testing.T, env *testEnv, token, path, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
	req.Header.Set(auth.SyntheticPrincipalHeader, token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	env.server.ServeHTTP(rec, req)
	return rec
}

func observePaymentReceiptCopyHistory(t *testing.T) bool {
	t.Helper()
	const token = "payments-copy-officer"
	const receipt = "payment-receipt-history-1"
	env := newTestEnv(t, map[string]auth.Principal{
		token: {
			ID: "principal-payments-copy", Roles: []auth.Role{"payments_officer"},
			Office: "A", Offices: []auth.Office{"A"},
		},
	})
	svc := paymentsmodule.NewPaymentService(paymentsmodule.PaymentDeps{
		Store: env.payments, Pack: env.pack, Clock: env.clock,
	})
	payment, err := svc.Record(t.Context(), auth.Principal{
		ID: "principal-payments-copy-intake", Roles: []auth.Role{auth.RoleService}, Office: "A",
	}, "payment-copy-history", paymentsmodule.RecordPaymentRequest{
		Channel: "bank_transfer", BankAccount: "collections", ValueOn: "2026-12-15",
		Amount: "125.25", PayerReference: "History payer", EntryReference: "E-COPY",
	})
	if err != nil {
		t.Fatalf("record payment: %v", err)
	}
	if _, err := env.payments.Exec(t.Context(), `INSERT INTO payments.receipt
		(number, payment, reference_number, channel, value_on, amount_minor, currency,
		 fractional_digits, allocated, allocations, serial, credential, digest, issued_at)
		VALUES ($1, $2, '', 'bank_transfer', '2026-12-15', 12525, 'example', 2,
		 false, '[]'::jsonb, 'SERIAL-HISTORY', 'credential-history', repeat('a', 64),
		 '2026-12-15T12:00:00Z')`, receipt, payment.Reference); err != nil {
		t.Fatalf("insert receipt: %v", err)
	}
	path := strings.Replace(paymentsmodule.PaymentReceiptCopiesPath, "{receipt}", receipt, 1)
	payoutHistoryRequest(t, env, token, path, `{"reason":"taxpayer_request"}`, http.StatusOK)
	var rows int
	if err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'payment_receipt' AND target = $1 AND action = 'payment_receipt_copy_issued'`,
		receipt).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows == 1
}

func observePaymentCancellationHistory(t *testing.T) bool {
	t.Helper()
	const token = "payments-cancel-officer"
	env := newTestEnv(t, map[string]auth.Principal{
		token: {
			ID: "principal-payments-cancel", Roles: []auth.Role{"payments_officer"},
			Office: "A", Offices: []auth.Office{"A"},
		},
	})
	svc := paymentsmodule.NewPaymentService(paymentsmodule.PaymentDeps{
		Store: env.payments, Pack: env.pack, Clock: env.clock,
	})
	created, err := svc.Record(t.Context(), auth.Principal{
		ID: "principal-payments-intake", Roles: []auth.Role{auth.RoleService}, Office: "A",
	}, "payment-cancel-history", paymentsmodule.RecordPaymentRequest{
		Channel: "bank_transfer", BankAccount: "collections", ValueOn: "2026-12-15",
		Amount: "125.25", PayerReference: "History payer", EntryReference: "E-HISTORY",
	})
	if err != nil {
		t.Fatalf("record payment: %v", err)
	}
	path := strings.Replace(paymentsmodule.PaymentCancellationPath, "{payment}", created.Reference, 1)
	response := payoutHistoryRequest(t, env, token, path, `{"reason":"Duplicate intake"}`, http.StatusOK)
	var view paymentsmodule.Payment
	if err := json.Unmarshal([]byte(response), &view); err != nil ||
		view.State != paymentsmodule.PaymentStateCancelled {
		t.Fatalf("cancel payment = %s, %v", response, err)
	}
	var rows int
	if err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'payment' AND target = $1 AND action = 'payment_cancelled'`,
		created.Reference).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows == 1
}
