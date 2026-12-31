package payments

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestAnswerInterestValidatesInputsAndStoreErrors(t *testing.T) {
	t.Parallel()
	pack := refundReadPack(t)
	writer := audit.NewWriter(staticClock{at: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)})
	claims := refundClaims{pack: pack, writer: writer}
	ctx := t.Context()
	valid := InstructionAnswer{
		Outcome: InstructionStateAnswered, Reference: "RFC-1", DaysOfDelay: 5,
		Payable: "12517.12", InterestCredited: "17.12",
	}
	if err := claims.answerInterest(ctx, riskFailTx{},
		InstructionAnswer{Outcome: InstructionStateRefused}); err != nil {
		t.Fatalf("refusal = %v", err)
	}
	if err := (refundClaims{}).answerInterest(ctx, riskFailTx{}, valid); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unwired = %v", err)
	}
	if err := (refundClaims{pack: pack}).answerInterest(ctx, riskFailTx{}, valid); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("missing writer = %v", err)
	}
	for _, tc := range []struct {
		name string
		edit func(*InstructionAnswer)
	}{
		{"bad payable", func(a *InstructionAnswer) { a.Payable = "bad" }},
		{"bad interest", func(a *InstructionAnswer) { a.InterestCredited = "bad" }},
		{"interest over payable", func(a *InstructionAnswer) { a.InterestCredited = "20000.00" }},
		{"zero days", func(a *InstructionAnswer) { a.DaysOfDelay = 0 }},
	} {
		answer := valid
		tc.edit(&answer)
		if err := claims.answerInterest(ctx, riskFailTx{}, answer); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("%s: err = %v", tc.name, err)
		}
	}
	sentinel := errors.New("history read failed")
	if err := claims.answerInterest(ctx, riskFailTx{queryRowErr: sentinel}, valid); !errors.Is(err, sentinel) {
		t.Fatalf("store error = %v", err)
	}
	if err := claims.answerInterest(ctx, riskFailTx{queryRowErr: pgx.ErrNoRows}, valid); err != nil {
		t.Fatalf("unknown claim = %v", err)
	}
}

func TestRefundInterestHistoryLookupsErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sentinel := errors.New("history failed")
	if _, err := refundInterestAnswerOutstanding(ctx, riskFailTx{queryRowErr: sentinel}, "RFC-1"); !errors.Is(err, sentinel) {
		t.Fatalf("outstanding error = %v", err)
	}
	if _, found, err := refundInterestAnswerPayable(ctx,
		riskFailTx{queryRowErr: pgx.ErrNoRows}, "RFC-1", "RFC-1:2026-12-15"); err != nil || found {
		t.Fatalf("missing payable = %t, %v", found, err)
	}
	if _, _, err := refundInterestAnswerPayable(ctx, riskFailTx{queryRowErr: sentinel},
		"RFC-1", "RFC-1:2026-12-15"); !errors.Is(err, sentinel) {
		t.Fatalf("payable error = %v", err)
	}
	if _, found, err := latestRefundInterestCredit(ctx,
		riskFailTx{queryRowErr: pgx.ErrNoRows}, "RFC-1"); err != nil || found {
		t.Fatalf("missing credit = %t, %v", found, err)
	}
	if _, _, err := latestRefundInterestCredit(ctx, riskFailTx{queryRowErr: sentinel}, "RFC-1"); !errors.Is(err, sentinel) {
		t.Fatalf("credit error = %v", err)
	}
}

func TestRefundNoticeInterestErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pack := refundReadPack(t)
	claim := RefundClaim{Reference: "RFC-1"}
	if _, err := (refundClaims{}).refundNoticeInterest(ctx, riskFailTx{}, claim); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("missing pack = %v", err)
	}
	sentinel := errors.New("interest lookup failed")
	if _, err := (refundClaims{pack: pack}).refundNoticeInterest(ctx,
		riskFailTx{queryRowErr: sentinel}, claim); !errors.Is(err, sentinel) {
		t.Fatalf("history error = %v", err)
	}
	ledgerErr := &refundTestLedger{refundLedgerErr: sentinel}
	if _, err := (refundClaims{pack: pack, ledger: ledgerErr}).refundNoticeInterest(ctx,
		riskFailTx{queryRowErr: pgx.ErrNoRows}, claim); !errors.Is(err, sentinel) {
		t.Fatalf("ledger error = %v", err)
	}
	notFound := &refundTestLedger{refundLedgerErr: domain.ErrNotFound}
	interest, err := (refundClaims{pack: pack, ledger: notFound}).refundNoticeInterest(ctx,
		riskFailTx{queryRowErr: pgx.ErrNoRows}, claim)
	if err != nil || interest != "0.00" {
		t.Fatalf("missing ledger = %q, %v", interest, err)
	}
	badPayable := refundLedger(pack.Currency)
	badPayable.refundLedger.Payable = &RefundLedgerPayable{Interest: "bad"}
	if _, err := (refundClaims{pack: pack, ledger: badPayable}).refundNoticeInterest(ctx,
		riskFailTx{queryRowErr: pgx.ErrNoRows}, claim); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("bad ledger interest = %v", err)
	}
}

func TestPayoutInterestHelperFailures(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pack := refundReadPack(t)
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	badZone := *pack
	badZone.Timezone = "Invalid/Zone"
	claims := []RefundClaim{{Reference: "RFC-1", TaxType: "vat"}}
	if _, _, err := (&PayoutBatchService{pack: &badZone}).resolvePayoutAmounts(ctx,
		riskFailTx{}, claims, at); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("bad zone = %v", err)
	}
	if _, _, err := (&PayoutBatchService{pack: pack}).claimPayoutAmount(ctx,
		riskFailTx{}, RefundClaim{Reference: "RFC-1", TaxType: "missing"}, "2026-12-15", at); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("missing policy = %v", err)
	}
	sentinel := errors.New("payout store failed")
	noBank := *pack
	noBank.Accounting.BankAccounts = nil
	if err := (&PayoutBatchService{pack: &noBank}).sendRefundDisbursed(ctx,
		riskFailTx{}, claims, map[string]int64{"RFC-1": 100}, at); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("missing bank = %v", err)
	}
	if err := (&PayoutBatchService{pack: pack}).sendRefundDisbursed(ctx,
		riskFailTx{execErr: sentinel}, claims, map[string]int64{"RFC-1": 100}, at); !errors.Is(err, sentinel) {
		t.Fatalf("disbursement append = %v", err)
	}
	badCurrency := *pack
	badCurrency.Currency = ""
	if err := (&PayoutBatchService{pack: &badCurrency}).sendRefundDisbursed(ctx,
		riskFailTx{}, claims, map[string]int64{"RFC-1": 100}, at); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("bad currency = %v", err)
	}
}

func TestRefundInterestStatementRejectsBadQueryAndLines(t *testing.T) {
	t.Parallel()
	f := newRefundListFixture(t)
	path := RefundInterestStatementsPath + "?taxpayer_reference=" + payoutTestTaxpayer
	rec := payoutHTTP(t, f.handler, payoutOwner(), http.MethodGet, path, "")
	if rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(rec.Body.String(), "year_invalid") {
		t.Fatalf("missing year = %d %s", rec.Code, rec.Body)
	}
	rec = payoutHTTP(t, f.handler, payoutOwner(), http.MethodGet,
		RefundInterestStatementsPath+"?year=2026", "")
	if rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(rec.Body.String(), "taxpayer_reference_required") {
		t.Fatalf("missing taxpayer = %d %s", rec.Code, rec.Body)
	}
	if _, _, err := listRefundInterestStatementLines(t.Context(), riskFailTx{},
		[]string{"RFC-1"}, 2026, nil); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil pack lines = %v", err)
	}
	pack := refundReadPack(t)
	if _, _, err := listRefundInterestStatementLines(t.Context(), riskFailTx{queryErr: errors.New("x")},
		[]string{"RFC-1"}, 2026, pack); err == nil {
		t.Fatal("store error accepted")
	}
}
