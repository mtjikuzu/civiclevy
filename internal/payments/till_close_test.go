package payments

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	tillCloseFloat      = "50.00"
	tillCloseCash300    = "300.00"
	tillCloseShortCount = "340.00"
	tillCloseSurplusCnt = "360.00"
	tillCloseVoucher    = "26AD000001"
	tillCloseTen        = "10.00"
	tillCloseEmpty      = "{}"
	tillCloseRequestID  = "req-close"
)

type tillOutboxEvidence struct {
	BankAccount string
	Amount      string
	Purpose     string
	RevenueCode string
}

type tillClosePaymentSpec struct {
	Session string
	Mode    string
	Amount  string
	Number  int64
}

func tillCloseService(t *testing.T) (*Store, *countrypack.Pack, clock.Clock, *TillService, http.Handler) {
	t.Helper()
	st, pack, c := counterPaymentTestRuntime(t)
	svc := NewTillService(TillDeps{Store: st, Pack: pack, Clock: c})
	return st, pack, c, svc, NewTillHandler(svc)
}

func tillCloseOpenSession(t *testing.T, svc *TillService, supervisor, cashier auth.Principal,
	float string,
) string {
	t.Helper()
	ctx := t.Context()
	till, err := svc.CreateTill(ctx, supervisor, tillCloseRequestID)
	if err != nil {
		t.Fatalf("create till: %v", err)
	}
	prepared, err := svc.PrepareSession(ctx, supervisor, tillCloseRequestID, till.Reference,
		PrepareTillSessionRequest{Float: float})
	if err != nil {
		t.Fatalf("prepare session: %v", err)
	}
	opened, err := svc.OpenSession(ctx, cashier, tillCloseRequestID, prepared.Reference)
	if err != nil {
		t.Fatalf("open session: %v", err)
	}
	return opened.Reference
}

func tillClosePayment(t *testing.T, st *Store, pack *countrypack.Pack, c clock.Clock,
	spec tillClosePaymentSpec,
) CounterPayment {
	t.Helper()
	svc := NewCounterPaymentService(CounterPaymentDeps{Store: st, Pack: pack, Clock: c})
	view, err := svc.Record(t.Context(), tillCashier(tillCashierID), tillCloseRequestID,
		CounterPaymentRequest{
			Session: spec.Session, Mode: spec.Mode, Amount: spec.Amount,
			Reference: counterReferenceFor(t, pack, spec.Number),
		})
	if err != nil {
		t.Fatalf("record counter payment: %v", err)
	}
	return view
}

func tillCloseCashPayment(t *testing.T, st *Store, pack *countrypack.Pack, c clock.Clock,
	session, amount string, number int64,
) CounterPayment {
	t.Helper()
	return tillClosePayment(t, st, pack, c, tillClosePaymentSpec{
		Session: session, Mode: countrypack.CashOfficeModeCash, Amount: amount, Number: number,
	})
}

func tillCloseRequestBody(cash, cheques string) string {
	body := `{"counted_cash":"` + cash + `"`
	if cheques != "" {
		body += `,"counted_cheques":"` + cheques + `"`
	}
	return body + "}"
}

func tillCloseCall(t *testing.T, h http.Handler, actor auth.Principal, template, session, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	return tillRequest(t, h, actor, http.MethodPost,
		tillPath(template, tillPathSessionParam, session), body)
}

func tillCloseEvidence(t *testing.T, st *Store, paymentReference string) tillOutboxEvidence {
	t.Helper()
	var out tillOutboxEvidence
	err := st.QueryRow(t.Context(), `SELECT data->>'bank_account', data->>'amount',
		coalesce(data->'target'->>'purpose', ''), coalesce(data->'target'->>'revenue_code', '')
		FROM payments.outbox
		WHERE event_type = $1 AND data->>'payment_reference' = $2`,
		PaymentClearedType, paymentReference).
		Scan(&out.BankAccount, &out.Amount, &out.Purpose, &out.RevenueCode)
	if err != nil {
		t.Fatalf("outbox evidence for %s: %v", paymentReference, err)
	}
	return out
}

func tillCloseEvidenceCount(t *testing.T, st *Store, where string, args ...any) int {
	t.Helper()
	var count int
	query := `SELECT count(*) FROM payments.outbox WHERE event_type = $1 ` + where
	values := append([]any{PaymentClearedType}, args...)
	if err := st.QueryRow(t.Context(), query, values...).Scan(&count); err != nil {
		t.Fatalf("outbox evidence count: %v", err)
	}
	return count
}

func tillCloseCashAccount(pack *countrypack.Pack) string {
	for _, account := range pack.Accounting.BankAccounts {
		if account.Purpose == counterPaymentCashOnHandPurpose {
			return account.Code
		}
	}
	return ""
}

func assertTillCashierBlind(t *testing.T, rec *httptest.ResponseRecorder) TillSession {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("close answer = %d %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	if strings.Contains(body, "expected_cash") || strings.Contains(body, "variance") ||
		strings.Contains(body, "float") {
		t.Fatalf("cashier answer leaked the expected amount: %s", body)
	}
	var session TillSession
	if err := json.Unmarshal(rec.Body.Bytes(), &session); err != nil {
		t.Fatal(err)
	}
	return session
}

func TestTillCloseBlindVarianceRecordsShortage(t *testing.T) {
	t.Parallel()
	st, pack, c, svc, h := tillCloseService(t)
	session := tillCloseOpenSession(t, svc, tillSupervisor(), tillCashier(tillCashierID), tillCloseFloat)
	tillCloseCashPayment(t, st, pack, c, session, tillCloseCash300, 1)
	rec := tillCloseCall(t, h, tillCashier(tillCashierID), TillSessionClosePath, session,
		tillCloseRequestBody(tillCloseShortCount, "5.00"))
	closed := assertTillCashierBlind(t, rec)
	if closed.State != string(TillSessionStateClosedBlind) ||
		closed.CountedCash != tillCloseShortCount || closed.CountedCheques != "5.00" ||
		closed.ClosedAt == nil {
		t.Fatalf("closed session = %+v", closed)
	}
	supervisor, err := svc.GetSession(t.Context(), tillSupervisor(), session)
	if err != nil || supervisor.Variance != "-10.00" || supervisor.ExpectedCash != "350.00" ||
		supervisor.Float != tillCloseFloat || supervisor.State != string(TillSessionStateClosedBlind) {
		t.Fatalf("supervisor session = %+v, %v", supervisor, err)
	}
	assertTillShortageRow(t, st, session, tillCloseTen)
	if got := tillHistoryCount(t, st, tillSessionTargetKind, tillSessionClosedBlindAction); got != 1 {
		t.Fatalf("close history rows = %d, want 1", got)
	}
	if got := tillHistoryCount(t, st, tillShortageTargetKind, tillShortageRecordedAction); got != 1 {
		t.Fatalf("shortage history rows = %d, want 1", got)
	}
	if got := tillCloseEvidenceCount(t, st, ""); got != 0 {
		t.Fatalf("close sent %d evidence messages, want 0", got)
	}
}

func assertTillShortageRow(t *testing.T, st *Store, session, wantAmount string) {
	t.Helper()
	var cashier, amount, state, voucher, recovery string
	var settled *string
	err := st.QueryRow(t.Context(), `SELECT cashier, amount, state, voucher_number,
		recovery_payment, settled_at::text FROM payments.till_shortage WHERE session = $1`, session).
		Scan(&cashier, &amount, &state, &voucher, &recovery, &settled)
	if err != nil {
		t.Fatalf("load shortage: %v", err)
	}
	if cashier != tillCashierID || amount != wantAmount ||
		state != tillShortageStateOpen || voucher != "" || recovery != "" || settled != nil {
		t.Fatalf("shortage = cashier=%s amount=%s state=%s voucher=%s recovery=%s settled=%v",
			cashier, amount, state, voucher, recovery, settled)
	}
}

func TestTillCloseValidationAndAuthorization(t *testing.T) {
	t.Parallel()
	st, _, _, svc, h := tillCloseService(t)
	session := tillCloseOpenSession(t, svc, tillSupervisor(), tillCashier(tillCashierID), tillCloseFloat)
	for _, tc := range []struct {
		name, body, reason, pointer string
	}{
		{"missing count", tillCloseEmpty, string(domain.ReasonCountRequired), tillCountedCashPointer},
		{"malformed cash", `{"counted_cash":"bad"}`, tillInvalidAmountReason, tillCountedCashPointer},
		{"malformed cheques", `{"counted_cash":"50.00","counted_cheques":"bad"}`,
			tillInvalidAmountReason, tillCountedChequesPointer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := tillCloseCall(t, h, tillCashier(tillCashierID), TillSessionClosePath, session, tc.body)
			assertTillProblem(t, rec, http.StatusUnprocessableEntity, tc.reason, tc.pointer)
		})
	}
	other := tillCashier(tillCashierTwoID)
	rec := tillCloseCall(t, h, other, TillSessionClosePath, session,
		tillCloseRequestBody(tillCloseFloat, ""))
	assertTillProblem(t, rec, http.StatusForbidden, string(domain.ReasonRoleMissing), tillRolesPointer)
	assertTillOpenAfterRefusal(t, st, session)
	prepared := tillClosePreparedSession(t, svc, tillSupervisor())
	rec = tillCloseCall(t, h, tillCashier(tillCashierID), TillSessionClosePath, prepared,
		tillCloseRequestBody(tillCloseFloat, ""))
	assertTillProblem(t, rec, http.StatusConflict, string(domain.ReasonInvalidState), tillStatePointer)
	rec = tillCloseCall(t, h, tillCashier(tillCashierID), TillSessionClosePath, tillTestMissing,
		tillCloseRequestBody(tillCloseFloat, ""))
	assertTillProblem(t, rec, http.StatusNotFound, "", "")
	if _, err := svc.CloseSession(t.Context(), auth.Principal{}, tillCloseRequestID, session,
		CloseTillSessionRequest{CountedCash: tillCloseFloat}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("anonymous close = %v, want forbidden", err)
	}
	if _, err := svc.ReconcileSession(t.Context(), auth.Principal{}, tillCloseRequestID, session,
		ReconcileTillSessionRequest{}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("anonymous reconcile = %v, want forbidden", err)
	}
}

func tillClosePreparedSession(t *testing.T, svc *TillService, supervisor auth.Principal) string {
	t.Helper()
	ctx := t.Context()
	till, err := svc.CreateTill(ctx, supervisor, tillCloseRequestID)
	if err != nil {
		t.Fatalf("create till: %v", err)
	}
	prepared, err := svc.PrepareSession(ctx, supervisor, tillCloseRequestID, till.Reference,
		PrepareTillSessionRequest{Float: tillCloseFloat})
	if err != nil {
		t.Fatalf("prepare session: %v", err)
	}
	return prepared.Reference
}

func assertTillOpenAfterRefusal(t *testing.T, st *Store, session string) {
	t.Helper()
	var state string
	if err := st.QueryRow(t.Context(), `SELECT state FROM payments.till_session
		WHERE reference = $1`, session).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != string(TillSessionStateOpen) {
		t.Fatalf("session state after refusal = %q, want open", state)
	}
}

func TestTillCloseSupervisorCannotOperateAsCashier(t *testing.T) {
	t.Parallel()
	_, _, _, svc, h := tillCloseService(t)
	supervisor := tillBothRoles(tillTestBothID)
	session := tillCloseOpenSession(t, svc, supervisor, tillCashier(tillCashierID), tillCloseFloat)
	rec := tillCloseCall(t, h, supervisor, TillSessionClosePath, session,
		tillCloseRequestBody(tillCloseFloat, ""))
	assertTillProblem(t, rec, http.StatusForbidden,
		string(domain.ReasonSupervisorIsCashier), tillSupervisorPointer)
}

func TestTillReconcileSupervisorMustDifferFromCashier(t *testing.T) {
	t.Parallel()
	_, _, _, svc, h := tillCloseService(t)
	cashier := tillBothRoles(tillCashierID)
	session := tillCloseOpenSession(t, svc, tillSupervisor(), cashier, tillCloseFloat)
	rec := tillCloseCall(t, h, cashier, TillSessionClosePath, session,
		tillCloseRequestBody(tillCloseFloat, ""))
	assertTillCashierBlind(t, rec)
	rec = tillCloseCall(t, h, cashier, TillSessionReconciliationPath, session, tillCloseEmpty)
	assertTillProblem(t, rec, http.StatusForbidden,
		string(domain.ReasonSupervisorIsCashier), tillSupervisorPointer)
	rec = tillCloseCall(t, h, tillCashier(tillCashierID), TillSessionReconciliationPath, session, tillCloseEmpty)
	assertTillProblem(t, rec, http.StatusForbidden, string(domain.ReasonRoleMissing), tillRolesPointer)
}

func TestTillReconcileRequiresClosedSession(t *testing.T) {
	t.Parallel()
	_, _, _, svc, h := tillCloseService(t)
	session := tillCloseOpenSession(t, svc, tillSupervisor(), tillCashier(tillCashierID), tillCloseFloat)
	rec := tillCloseCall(t, h, tillSupervisor(), TillSessionReconciliationPath, session, tillCloseEmpty)
	assertTillProblem(t, rec, http.StatusConflict, string(domain.ReasonInvalidState), tillStatePointer)
	rec = tillCloseCall(t, h, tillSupervisor(), TillSessionReconciliationPath, tillTestMissing, tillCloseEmpty)
	assertTillProblem(t, rec, http.StatusNotFound, "", "")
}

func TestTillReconcileClearsCashAndCardPayments(t *testing.T) {
	t.Parallel()
	st, pack, c, svc, h := tillCloseService(t)
	session := tillCloseOpenSession(t, svc, tillSupervisor(), tillCashier(tillCashierID), tillCloseFloat)
	cashOne := tillCloseCashPayment(t, st, pack, c, session, "100.00", 1)
	cashTwo := tillCloseCashPayment(t, st, pack, c, session, "200.00", 2)
	card := tillClosePayment(t, st, pack, c, tillClosePaymentSpec{
		Session: session, Mode: countrypack.CashOfficeModeCard, Amount: "50.00", Number: 3,
	})
	cheque := tillClosePayment(t, st, pack, c, tillClosePaymentSpec{
		Session: session, Mode: countrypack.CashOfficeModeCheque, Amount: "25.00", Number: 4,
	})
	rec := tillCloseCall(t, h, tillCashier(tillCashierID), TillSessionClosePath, session,
		tillCloseRequestBody("350.00", ""))
	assertTillCashierBlind(t, rec)
	rec = tillCloseCall(t, h, tillSupervisor(), TillSessionReconciliationPath, session, tillCloseEmpty)
	if rec.Code != http.StatusOK {
		t.Fatalf("reconcile answer = %d %s", rec.Code, rec.Body)
	}
	var reconciled TillSession
	if err := json.Unmarshal(rec.Body.Bytes(), &reconciled); err != nil {
		t.Fatal(err)
	}
	if reconciled.State != string(TillSessionStateReconciled) ||
		reconciled.ReconciledBy != tillTestSupervisorID || reconciled.Variance != "0.00" ||
		reconciled.ReconciledAt == nil {
		t.Fatalf("reconciled session = %+v", reconciled)
	}
	cashAccount := tillCloseCashAccount(pack)
	if cashAccount == "" {
		t.Fatal("pack has no cash on hand account")
	}
	for _, payment := range []struct {
		view   CounterPayment
		amount string
	}{
		{cashOne, "100.00"}, {cashTwo, "200.00"}, {card, "50.00"},
	} {
		evidence := tillCloseEvidence(t, st, payment.view.Reference+"-1")
		if evidence.BankAccount != cashAccount || evidence.Amount != payment.amount ||
			evidence.Purpose != "" || evidence.RevenueCode != "" {
			t.Fatalf("evidence for %s = %+v", payment.view.Reference, evidence)
		}
		if row := loadCounterPayment(t, st, payment.view.Reference); row.State != PaymentStateCleared {
			t.Fatalf("payment %s state = %q, want cleared", payment.view.Reference, row.State)
		}
	}
	if row := loadCounterPayment(t, st, cheque.Reference); row.State != PaymentStateReceived {
		t.Fatalf("cheque state = %q, want received", row.State)
	}
	if got := tillCloseEvidenceCount(t, st, ""); got != 3 {
		t.Fatalf("cleared evidence messages = %d, want 3", got)
	}
	if got := tillCloseEvidenceCount(t, st, `AND data->>'payment_reference' = $2`,
		cheque.Reference+"-1"); got != 0 {
		t.Fatalf("cheque evidence messages = %d, want 0", got)
	}
	if got := tillHistoryCount(t, st, tillSessionTargetKind, tillSessionReconciledAction); got != 1 {
		t.Fatalf("reconcile history rows = %d, want 1", got)
	}
}

func TestTillReconcileShortageSettlesWithRecoveryCode(t *testing.T) {
	t.Parallel()
	st, pack, c, svc, h := tillCloseService(t)
	session := tillCloseOpenSession(t, svc, tillSupervisor(), tillCashier(tillCashierID), tillCloseFloat)
	tillCloseCashPayment(t, st, pack, c, session, tillCloseCash300, 1)
	rec := tillCloseCall(t, h, tillCashier(tillCashierID), TillSessionClosePath, session,
		tillCloseRequestBody(tillCloseShortCount, ""))
	assertTillCashierBlind(t, rec)
	rec = tillCloseCall(t, h, tillSupervisor(), TillSessionReconciliationPath, session,
		`{"voucher_number":"`+tillCloseVoucher+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("reconcile answer = %d %s", rec.Code, rec.Body)
	}
	assertTillShortageSettled(t, st, session)
	recovery := tillCloseEvidence(t, st, tillRecoveryReferencePrefix+session)
	if recovery.BankAccount != tillCloseCashAccount(pack) || recovery.Amount != tillCloseTen ||
		recovery.Purpose != "non_tax" || recovery.RevenueCode != pack.CashOfficeRecoveryCode() {
		t.Fatalf("recovery evidence = %+v", recovery)
	}
	if got := tillHistoryCount(t, st, tillShortageTargetKind, tillShortageSettledAction); got != 1 {
		t.Fatalf("shortage settle history rows = %d, want 1", got)
	}
}

func assertTillShortageSettled(t *testing.T, st *Store, session string) {
	t.Helper()
	var state, voucher, recovery string
	var settled *string
	err := st.QueryRow(t.Context(), `SELECT state, voucher_number, recovery_payment,
		settled_at::text FROM payments.till_shortage WHERE session = $1`, session).
		Scan(&state, &voucher, &recovery, &settled)
	if err != nil {
		t.Fatalf("load settled shortage: %v", err)
	}
	if state != tillShortageStateSettled || voucher != tillCloseVoucher ||
		recovery != tillRecoveryReferencePrefix+session || settled == nil {
		t.Fatalf("settled shortage = state=%s voucher=%s recovery=%s settled=%v",
			state, voucher, recovery, settled)
	}
}

func TestTillReconcileSurplusRecordsSurplusCode(t *testing.T) {
	t.Parallel()
	st, pack, c, svc, h := tillCloseService(t)
	session := tillCloseOpenSession(t, svc, tillSupervisor(), tillCashier(tillCashierID), tillCloseFloat)
	tillCloseCashPayment(t, st, pack, c, session, tillCloseCash300, 1)
	rec := tillCloseCall(t, h, tillCashier(tillCashierID), TillSessionClosePath, session,
		tillCloseRequestBody(tillCloseSurplusCnt, ""))
	assertTillCashierBlind(t, rec)
	rec = tillCloseCall(t, h, tillSupervisor(), TillSessionReconciliationPath, session, tillCloseEmpty)
	if rec.Code != http.StatusOK {
		t.Fatalf("reconcile answer = %d %s", rec.Code, rec.Body)
	}
	surplus := tillCloseEvidence(t, st, tillSurplusReferencePrefix+session)
	if surplus.BankAccount != tillCloseCashAccount(pack) || surplus.Amount != tillCloseTen ||
		surplus.Purpose != "non_tax" || surplus.RevenueCode != pack.CashOfficeSurplusCode() {
		t.Fatalf("surplus evidence = %+v", surplus)
	}
	if got := tillCloseEvidenceCount(t, st, `AND data->>'payment_reference' = $2`,
		tillSurplusReferencePrefix+session); got != 1 {
		t.Fatalf("surplus evidence messages = %d, want 1", got)
	}
	if got := tillCloseEvidenceCount(t, st, `AND data->>'payment_reference' = $2`,
		tillRecoveryReferencePrefix+session); got != 0 {
		t.Fatalf("recovery evidence messages = %d, want 0", got)
	}
	var shortages int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM payments.till_shortage
		WHERE session = $1`, session).Scan(&shortages); err != nil {
		t.Fatal(err)
	}
	if shortages != 0 {
		t.Fatalf("shortage rows = %d, want 0", shortages)
	}
}

func TestTillReconcileRequiresPackCodes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, counted string
		clear         func(*countrypack.Pack)
	}{
		{"surplus code", tillCloseSurplusCnt, func(p *countrypack.Pack) {
			p.Payments.CashOffice.SurplusCode = ""
		}},
		{"recovery code", tillCloseShortCount, func(p *countrypack.Pack) {
			p.Payments.CashOffice.RecoveryCode = ""
		}},
		{"cash bank account", tillCloseSurplusCnt, func(p *countrypack.Pack) {
			p.Accounting.BankAccounts = nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st, pack, c, svc, h := tillCloseService(t)
			session := tillCloseOpenSession(t, svc, tillSupervisor(),
				tillCashier(tillCashierID), tillCloseFloat)
			tillCloseCashPayment(t, st, pack, c, session, tillCloseCash300, 1)
			rec := tillCloseCall(t, h, tillCashier(tillCashierID), TillSessionClosePath,
				session, tillCloseRequestBody(tc.counted, ""))
			assertTillCashierBlind(t, rec)
			tc.clear(pack)
			rec = tillCloseCall(t, h, tillSupervisor(), TillSessionReconciliationPath,
				session, tillCloseEmpty)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("reconcile without pack code = %d %s, want 503", rec.Code, rec.Body)
			}
		})
	}
}

func TestTillReconcileRequiresShortageRow(t *testing.T) {
	t.Parallel()
	st, _, _, svc, h := tillCloseService(t)
	session := tillCloseOpenSession(t, svc, tillSupervisor(), tillCashier(tillCashierID), tillCloseFloat)
	if _, err := st.Exec(t.Context(), `UPDATE payments.till_session
		SET state = 'closed_blind', counted_cash = '40.00', counted_cheques = '0.00',
		    variance = '-10.00', closed_at = now(), updated_at = now(),
		    revision = revision + 1
		WHERE reference = $1`, session); err != nil {
		t.Fatal(err)
	}
	rec := tillCloseCall(t, h, tillSupervisor(), TillSessionReconciliationPath,
		session, tillCloseEmpty)
	assertTillProblem(t, rec, http.StatusNotFound, "", "")
}

func TestTillReconcileRefusesSettledShortage(t *testing.T) {
	t.Parallel()
	st, pack, c, svc, h := tillCloseService(t)
	session := tillCloseOpenSession(t, svc, tillSupervisor(), tillCashier(tillCashierID), tillCloseFloat)
	tillCloseCashPayment(t, st, pack, c, session, tillCloseCash300, 1)
	rec := tillCloseCall(t, h, tillCashier(tillCashierID), TillSessionClosePath, session,
		tillCloseRequestBody(tillCloseShortCount, ""))
	assertTillCashierBlind(t, rec)
	if _, err := st.Exec(t.Context(), `UPDATE payments.till_shortage
		SET state = 'settled', settled_at = now() WHERE session = $1`, session); err != nil {
		t.Fatal(err)
	}
	rec = tillCloseCall(t, h, tillSupervisor(), TillSessionReconciliationPath, session, tillCloseEmpty)
	assertTillProblem(t, rec, http.StatusConflict, string(domain.ReasonInvalidState), tillStatePointer)
}

func TestTillCloseSuspendedSession(t *testing.T) {
	t.Parallel()
	st, _, _, svc, h := tillCloseService(t)
	session := tillCloseOpenSession(t, svc, tillSupervisor(), tillCashier(tillCashierID), tillCloseFloat)
	if _, err := svc.SuspendSession(t.Context(), tillCashier(tillCashierID), tillCloseRequestID,
		session, SuspendTillSessionRequest{Cause: tillCauseManual}); err != nil {
		t.Fatalf("suspend session: %v", err)
	}
	rec := tillCloseCall(t, h, tillCashier(tillCashierID), TillSessionClosePath, session,
		tillCloseRequestBody(tillCloseFloat, ""))
	closed := assertTillCashierBlind(t, rec)
	if closed.State != string(TillSessionStateClosedBlind) {
		t.Fatalf("closed session = %+v", closed)
	}
	var state string
	if err := st.QueryRow(t.Context(), `SELECT state FROM payments.till_session
		WHERE reference = $1`, session).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != string(TillSessionStateClosedBlind) {
		t.Fatalf("stored state = %q, want closed_blind", state)
	}
}
