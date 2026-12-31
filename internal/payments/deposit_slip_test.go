package payments

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	depositApproverID  = "principal-deposit-approver"
	depositDayCloseReq = "{}"
)

func depositSupervisor(id string) auth.Principal {
	return auth.Principal{
		ID: domain.PrincipalID(id), Roles: []auth.Role{RoleTillSupervisor},
		Office: tillTestOffice, Offices: []auth.Office{tillTestOffice},
	}
}

func depositSlipHandlerFor(t *testing.T, st *Store, pack *countrypack.Pack,
	c clock.Clock,
) http.Handler {
	t.Helper()
	svc := NewDepositSlipService(DepositSlipDeps{Store: st, Pack: pack, Clock: c})
	return NewDepositSlipHandler(svc)
}

func depositReconcileSession(t *testing.T, tillH http.Handler,
	session, countedCash string,
) {
	t.Helper()
	rec := tillCloseCall(t, tillH, tillCashier(tillCashierID), TillSessionClosePath,
		session, tillCloseRequestBody(countedCash, ""))
	assertTillCashierBlind(t, rec)
	rec = tillCloseCall(t, tillH, tillSupervisor(), TillSessionReconciliationPath,
		session, tillCloseEmpty)
	if rec.Code != http.StatusOK {
		t.Fatalf("reconcile answer = %d %s", rec.Code, rec.Body)
	}
}

func depositReconciledWithCashAndCard(t *testing.T, tillSvc *TillService, tillH http.Handler,
	st *Store, pack *countrypack.Pack, c clock.Clock,
) {
	t.Helper()
	session := tillCloseOpenSession(t, tillSvc, tillSupervisor(), tillCashier(tillCashierID))
	tillCloseCashPayment(t, st, pack, c, session, "100.00", 1)
	tillClosePayment(t, st, pack, c, tillClosePaymentSpec{
		Session: session, Mode: countrypack.CashOfficeModeCard, Amount: "50.00", Number: 2,
	})
	depositReconcileSession(t, tillH, session, "350.00")
}

func depositCreateSlip(t *testing.T, h http.Handler, actor auth.Principal,
	mode string,
) DepositSlip {
	t.Helper()
	body := `{"day":"` + depositPureDay + `","mode":"` + mode + `"}`
	rec := tillRequest(t, h, actor, http.MethodPost, DepositSlipsPath, body)
	return depositSlipDecode(t, rec, http.StatusCreated)
}

func depositDecision(t *testing.T, h http.Handler, actor auth.Principal, slip, decision string,
) *httptest.ResponseRecorder {
	t.Helper()
	body := `{"decision":"` + decision + `"}`
	return tillRequest(t, h, actor, http.MethodPost,
		depositSlipPath(DepositSlipDecisionPath, slip), body)
}

func depositReceipt(t *testing.T, h http.Handler, actor auth.Principal, slip, receipt string,
) *httptest.ResponseRecorder {
	t.Helper()
	body := `{"bank_receipt":"` + receipt + `"}`
	return tillRequest(t, h, actor, http.MethodPost,
		depositSlipPath(DepositSlipBankReceiptPath, slip), body)
}

func depositCloseDay(t *testing.T, h http.Handler, actor auth.Principal,
	office, day string,
) *httptest.ResponseRecorder {
	t.Helper()
	return tillRequest(t, h, actor, http.MethodPost,
		depositSlipDayPath(office, day), depositDayCloseReq)
}

func depositSlipState(t *testing.T, st *Store, reference string) string {
	t.Helper()
	var state string
	if err := st.QueryRow(t.Context(), `SELECT state FROM payments.deposit_slip
		WHERE reference = $1`, reference).Scan(&state); err != nil {
		t.Fatalf("load deposit slip state: %v", err)
	}
	return state
}

func TestDepositSlipCloseRefusesUnreconciledSession(t *testing.T) {
	t.Parallel()
	st, pack, c, tillSvc, tillH := tillCloseService(t)
	session := tillCloseOpenSession(t, tillSvc, tillSupervisor(), tillCashier(tillCashierID))
	rec := tillCloseCall(t, tillH, tillCashier(tillCashierID), TillSessionClosePath,
		session, tillCloseRequestBody(tillCloseFloat, ""))
	assertTillCashierBlind(t, rec)
	depositH := depositSlipHandlerFor(t, st, pack, c)
	rec = depositCloseDay(t, depositH, depositSupervisor(depositPurePreparer),
		tillTestOffice, depositPureDay)
	assertTillProblem(t, rec, http.StatusConflict,
		string(domain.ReasonTillNotReconciled), "/sessions")
}

func TestDepositSlipPreparerCannotApprove(t *testing.T) {
	t.Parallel()
	st, pack, c, tillSvc, tillH := tillCloseService(t)
	depositReconciledWithCashAndCard(t, tillSvc, tillH, st, pack, c)
	depositH := depositSlipHandlerFor(t, st, pack, c)
	preparer := depositSupervisor(depositPurePreparer)
	slip := depositCreateSlip(t, depositH, preparer, depositPureCashMode)
	rec := depositDecision(t, depositH, preparer, slip.Reference, DepositSlipDecisionApprove)
	assertTillProblem(t, rec, http.StatusForbidden,
		string(domain.ReasonPreparerIsApprover), depositSlipPreparedByPointer)
	if state := depositSlipState(t, st, slip.Reference); state != DepositSlipStatePrepared {
		t.Fatalf("state after refused approval = %q, want prepared", state)
	}
	approver := depositSupervisor(depositApproverID)
	rec = depositDecision(t, depositH, approver, slip.Reference, DepositSlipDecisionApprove)
	approved := depositSlipDecode(t, rec, http.StatusOK)
	if approved.State != DepositSlipStateApproved || approved.DecidedBy != depositApproverID {
		t.Fatalf("approved slip = %+v", approved)
	}
	rec = depositDecision(t, depositH, approver, slip.Reference, DepositSlipDecisionApprove)
	assertTillProblem(t, rec, http.StatusConflict, string(domain.ReasonInvalidState),
		depositSlipStatePointer)
}

func TestDepositSlipDayCloseRequiresBankReceipt(t *testing.T) {
	t.Parallel()
	st, pack, c, tillSvc, tillH := tillCloseService(t)
	depositReconciledWithCashAndCard(t, tillSvc, tillH, st, pack, c)
	depositH := depositSlipHandlerFor(t, st, pack, c)
	preparer := depositSupervisor(depositPurePreparer)
	approver := depositSupervisor(depositApproverID)
	slip := depositCreateSlip(t, depositH, preparer, depositPureCashMode)
	if slip.Amount != "100.00" || slip.PaymentCount != 1 || slip.State != DepositSlipStatePrepared ||
		slip.Number == "" || slip.PreparedBy != depositPurePreparer {
		t.Fatalf("prepared slip = %+v", slip)
	}
	rec := depositDecision(t, depositH, approver, slip.Reference, DepositSlipDecisionApprove)
	depositSlipDecode(t, rec, http.StatusOK)
	rec = depositCloseDay(t, depositH, preparer, tillTestOffice, depositPureDay)
	assertTillProblem(t, rec, http.StatusConflict,
		string(domain.ReasonDepositReceiptMissing), "/slips")
	rec = depositReceipt(t, depositH, preparer, slip.Reference, depositPureReceiptNo)
	receipted := depositSlipDecode(t, rec, http.StatusOK)
	if receipted.State != DepositSlipStateReceipted ||
		receipted.BankReceipt != depositPureReceiptNo ||
		receipted.ReceiptedBy != depositPurePreparer || receipted.ReceiptedAt == nil {
		t.Fatalf("receipted slip = %+v", receipted)
	}
	rec = depositCloseDay(t, depositH, preparer, tillTestOffice, depositPureDay)
	if rec.Code != http.StatusOK {
		t.Fatalf("close day answer = %d %s", rec.Code, rec.Body)
	}
	var day CashOfficeDay
	if err := json.Unmarshal(rec.Body.Bytes(), &day); err != nil {
		t.Fatal(err)
	}
	if day.Office != tillTestOffice || day.Day != depositPureDay ||
		day.State != CashOfficeDayStateClosed || day.SessionCount != 1 ||
		day.SlipCount != 1 || day.ClosedBy != depositPurePreparer ||
		day.ClosedAt.IsZero() || day.Revision != 1 {
		t.Fatalf("closed day = %+v", day)
	}
	assertDepositHistoryCount(t, st, depositSlipTargetKind, depositSlipPreparedAction)
	assertDepositHistoryCount(t, st, depositSlipTargetKind, depositSlipApprovedAction)
	assertDepositHistoryCount(t, st, depositSlipTargetKind, depositSlipReceiptedAction)
	assertDepositHistoryCount(t, st, depositSlipDayTargetKind, depositSlipDayClosedAction)
	rec = depositCloseDay(t, depositH, preparer, tillTestOffice, depositPureDay)
	assertTillProblem(t, rec, http.StatusConflict, string(domain.ReasonInvalidState),
		depositSlipDayPointer)
}

func assertDepositHistoryCount(t *testing.T, st *Store, kind, action string) {
	t.Helper()
	if got := tillHistoryCount(t, st, kind, action); got != 1 {
		t.Fatalf("history %s %s = %d, want 1", kind, action, got)
	}
}

func TestDepositSlipGroupsReconciledTakingsByMode(t *testing.T) {
	t.Parallel()
	st, pack, c, tillSvc, tillH := tillCloseService(t)
	depositReconciledWithCashAndCard(t, tillSvc, tillH, st, pack, c)
	second := tillCloseOpenSession(t, tillSvc, tillSupervisor(), tillCashier(tillCashierID))
	tillCloseCashPayment(t, st, pack, c, second, "20.00", 3)
	depositReconcileSession(t, tillH, second, "270.00")
	depositH := depositSlipHandlerFor(t, st, pack, c)
	preparer := depositSupervisor(depositPurePreparer)
	cash := depositCreateSlip(t, depositH, preparer, depositPureCashMode)
	if cash.Amount != "120.00" || cash.PaymentCount != 2 || len(cash.PaymentReferences) != 2 ||
		cash.Office != tillTestOffice || cash.Currency != pack.Currency {
		t.Fatalf("cash slip = %+v", cash)
	}
	card := depositCreateSlip(t, depositH, preparer,
		countrypack.CashOfficeModeCard)
	if card.Amount != "50.00" || card.PaymentCount != 1 || card.Number == cash.Number {
		t.Fatalf("card slip = %+v", card)
	}
	rec := tillRequest(t, depositH, preparer, http.MethodPost, DepositSlipsPath,
		`{"day":"`+depositPureDay+`","mode":"`+depositPureCashMode+`"}`)
	assertTillProblem(t, rec, http.StatusConflict, string(domain.ReasonInvalidState),
		depositSlipDayPointer)
	rec = depositCloseDay(t, depositH, preparer, tillTestOffice, depositPureDay)
	assertTillProblem(t, rec, http.StatusConflict,
		string(domain.ReasonDepositReceiptMissing), "/slips")
}

func TestDepositSlipValidationAndNotFound(t *testing.T) {
	t.Parallel()
	st, pack, c, tillSvc, tillH := tillCloseService(t)
	depositReconciledWithCashAndCard(t, tillSvc, tillH, st, pack, c)
	depositH := depositSlipHandlerFor(t, st, pack, c)
	preparer := depositSupervisor(depositPurePreparer)
	approver := depositSupervisor(depositApproverID)
	rec := tillRequest(t, depositH, preparer, http.MethodPost, DepositSlipsPath,
		`{"day":"2026-12-15","mode":"cheque"}`)
	assertTillProblem(t, rec, http.StatusConflict, string(domain.ReasonInvalidState),
		depositSlipDayPointer)
	rec = tillRequest(t, depositH, preparer, http.MethodPost, DepositSlipsPath,
		`{"day":"bad","mode":"cash"}`)
	assertTillProblem(t, rec, http.StatusUnprocessableEntity, paymentReasonInvalid,
		depositSlipDayPointer)
	rec = tillRequest(t, depositH, preparer, http.MethodPost, DepositSlipsPath,
		`{"day":"2026-12-15","mode":"crypto"}`)
	assertTillProblem(t, rec, http.StatusUnprocessableEntity, reasonCashOfficeMode,
		depositSlipModePointer)
	slip := depositCreateSlip(t, depositH, preparer, depositPureCashMode)
	rec = depositReceipt(t, depositH, preparer, slip.Reference, depositPureReceiptNo)
	assertTillProblem(t, rec, http.StatusConflict, string(domain.ReasonInvalidState),
		depositSlipStatePointer)
	rec = depositDecision(t, depositH, approver, slip.Reference, DepositSlipDecisionApprove)
	depositSlipDecode(t, rec, http.StatusOK)
	rec = depositReceipt(t, depositH, preparer, slip.Reference, " ")
	assertTillProblem(t, rec, http.StatusUnprocessableEntity, paymentReasonRequired,
		depositSlipBankReceiptPointer)
	rec = depositDecision(t, depositH, approver, slip.Reference, "maybe")
	assertTillProblem(t, rec, http.StatusUnprocessableEntity, paymentReasonInvalid,
		depositSlipDecisionPointer)
	rec = depositDecision(t, depositH, approver, tillTestMissing, DepositSlipDecisionApprove)
	assertTillProblem(t, rec, http.StatusNotFound, "", "")
	rec = depositReceipt(t, depositH, preparer, tillTestMissing, depositPureReceiptNo)
	assertTillProblem(t, rec, http.StatusNotFound, "", "")
	rec = depositCloseDay(t, depositH, preparer, "B", depositPureDay)
	assertTillProblem(t, rec, http.StatusForbidden, string(domain.ReasonOfficeScope),
		depositSlipOfficePointer)
	rec = depositCloseDay(t, depositH, preparer, tillTestOffice, "bad")
	assertTillProblem(t, rec, http.StatusUnprocessableEntity, paymentReasonInvalid,
		depositSlipDayPointer)
}
