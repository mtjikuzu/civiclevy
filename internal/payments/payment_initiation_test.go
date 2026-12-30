package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestBankTransferEligibility(t *testing.T) {
	t.Parallel()
	pack := orderTestPack(t)
	pack.Payments.Channels = append(pack.Payments.Channels[:1], countrypack.PaymentChannel{
		Code: "test_transfer", Kind: countrypack.PaymentChannelOpenBanking, BankAccount: paymentTestOther,
		EffectiveDay: prefToday, SunsetDay: prefTomorrow,
	})
	for _, tc := range []struct {
		state, day, until string
		amount            int64
		want              domain.Code
	}{
		{PaymentOrderStateIssued, prefToday, prefTomorrow, prefAmountMinor, ""},
		{PaymentOrderStatePartPaid, prefToday, "", prefAmountMinor, ""},
		{PaymentOrderStateIssued, prefYesterday, "", prefAmountMinor, domain.ReasonChannelNotInEffect},
		{PaymentOrderStateIssued, prefTomorrow, "", prefAmountMinor, domain.ReasonChannelNotInEffect},
		{PaymentOrderStateIssued, prefToday, prefToday, prefAmountMinor, domain.ReasonPaymentReferenceExpired},
		{PaymentOrderStateExpired, prefToday, "", prefAmountMinor, domain.ReasonPaymentReferenceExpired},
		{PaymentOrderStateCancelled, prefToday, "", prefAmountMinor, domain.ReasonOrderClosed},
		{PaymentOrderStateIssued, prefToday, "", 0, domain.ReasonOrderClosed},
	} {
		row := storedPaymentOrder{Reference: prefValidRef, State: tc.state, Currency: pack.Currency,
			AmountMinor: tc.amount, ValidUntil: tc.until}
		got, err := bankTransferFor(pack, row, tc.day)
		if conflictReason(err) != tc.want {
			t.Fatalf("transfer for %+v: %v", tc, err)
		}
		if tc.want != "" {
			continue
		}
		if err != nil || got.BankAccount != paymentTestOther || got.Amount != orderTestAmount ||
			got.Reference != prefValidRef || got.Channel != "test_transfer" {
			t.Fatalf("transfer for %+v = %+v, %v", tc, got, err)
		}
	}
	row := storedPaymentOrder{State: PaymentOrderStateIssued, AmountMinor: 1}
	if _, err := bankTransferFor(pack, row, prefToday); err == nil {
		t.Fatal("accepted empty currency")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := (LocalPaymentInitiator{}).Initiate(ctx, BankTransfer{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled transfer: %v", err)
	}
}

type brokenInitiator struct{ err error }

func (b brokenInitiator) Initiate(context.Context, BankTransfer) (PaymentInitiation, error) {
	return PaymentInitiation{}, b.err
}

func initiateRequest(t *testing.T, h http.Handler, ref, key string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := auth.WithPrincipal(api.WithRequestID(t.Context(), paymentTestRequest), ownerApplicant())
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, paymentOrderURLPrefix+ref+"/initiations",
		strings.NewReader(`{"amount":"1.00","reference":"wrong","bank_account":"wrong"}`))
	req.Header.Set("Idempotency-Key", key)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestBankInitiationOnlyChangesAuthorizedOrdersAfterSuccess(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	pack, c := paymentTestPack(t)
	ref := createOrderForRead(t, st)
	for _, tc := range []struct {
		port      PaymentInitiator
		owner     domain.PrincipalID
		reference string
		status    int
	}{
		{nil, paymentOrderTestActor, ref, http.StatusServiceUnavailable},
		{brokenInitiator{domain.ErrUnavailable}, paymentOrderTestActor, ref, http.StatusServiceUnavailable},
		{brokenInitiator{}, paymentOrderTestActor, ref, http.StatusServiceUnavailable},
		{LocalPaymentInitiator{}, paymentOrderOtherOwner, ref, http.StatusNotFound},
		{LocalPaymentInitiator{}, paymentOrderTestActor, "missing", http.StatusNotFound},
	} {
		handler := NewPaymentOrderHandler(st, pack, c, orderTestRegistry(tc.owner, nil), WithPaymentInitiator(tc.port))
		rec := initiateRequest(t, handler, tc.reference, "")
		if rec.Code != tc.status {
			t.Fatalf("expected %d, got %d %s", tc.status, rec.Code, rec.Body)
		}
	}
	assertOrderStateAndRevision(t, st, ref, PaymentOrderStateIssued, 1)
	handler := NewPaymentOrderHandler(st, pack, c, orderTestRegistry(paymentOrderTestActor, nil), WithPaymentInitiator(LocalPaymentInitiator{}))
	first := initiateRequest(t, handler, ref, "same")
	replay := initiateRequest(t, handler, ref, "same")
	if first.Code != http.StatusOK || replay.Body.String() != first.Body.String() {
		t.Fatalf("initiation %d %s vs replay %d %s", first.Code, first.Body, replay.Code, replay.Body)
	}
	assertOrderStateAndRevision(t, st, ref, PaymentOrderStateIssued, 2)
	pack.Payments.Channels = nil
	assertOrderProblemIssue(t, initiateRequest(t, handler, ref, ""), http.StatusConflict,
		paymentChannelPointer, string(domain.ReasonChannelNotInEffect))
}

type transferReport []StatementLine

func (r transferReport) BookedLines(_ context.Context, account string, after int64) ([]StatementLine, error) {
	if account != paymentTestBank || after != 0 {
		return nil, nil
	}
	return r, nil
}

func prepareTwoLinks(t *testing.T, st *Store) [2]string {
	t.Helper()
	pack, c := paymentTestPack(t)
	ref := createOrderForRead(t, st)
	h := NewPaymentOrderHandler(st, pack, c, orderTestRegistry(paymentOrderTestActor, nil), WithPaymentInitiator(LocalPaymentInitiator{}))
	var ids [2]string
	for i := range ids {
		rec := initiateRequest(t, h, ref, "")
		var result PaymentInitiation
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || result.EndToEndID == "" {
			t.Fatalf("initiation %d %s, %v", rec.Code, rec.Body, err)
		}
		ids[i] = result.EndToEndID
	}
	row, found, err := loadPaymentOrderByReference(t.Context(), st, ref)
	if err != nil || !found || row.EndToEndID != ids[1] || ids[0] == ids[1] {
		t.Fatalf("latest transfer = %q, ids = %v, %v", row.EndToEndID, ids, err)
	}
	return ids
}

func TestTwoLinksKeepDistinctBankIdentities(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	pack, c := paymentTestPack(t)
	ids := prepareTwoLinks(t, st)
	jobs, err := NewJobService(t.Context(), st, c)
	if err != nil {
		t.Fatal(err)
	}
	lines := transferReport{
		{ID: 1, EntryReference: ids[0], AmountMinor: 1, ValueOn: prefYesterday},
		{ID: 2, EntryReference: ids[0], AmountMinor: prefAmountMinor, ValueOn: prefYesterday},
		{ID: 3, EntryReference: ids[1], AmountMinor: prefAmountMinor, ValueOn: prefYesterday},
		{ID: 4, EntryReference: paymentTestBankRef, AmountMinor: 1, ValueOn: prefYesterday},
	}
	if err := jobs.ConfigureBankLines(pack, lines); err != nil {
		t.Fatal(err)
	}
	svc := jobs.BankLines.service
	assertOrderConflict(t, recordTransferCallback(t, svc, ids[1], paymentTestBankRef, "0.01"), domain.ReasonPaymentReferenceConflict, callbackReferencePointer)
	if err := recordTransferCallback(t, svc, ids[1], paymentTestBankRef, orderTestAmount); err != nil {
		t.Fatal(err)
	}
	if err := jobs.BankLines.RunDaily(t.Context(), prefToday); err != nil {
		t.Fatal(err)
	}
	if err := recordTransferCallback(t, svc, ids[0], "entry-a", orderTestAmount); err != nil {
		t.Fatal(err)
	}
	assertOrderConflict(t, recordTransferCallback(t, svc, ids[0], paymentTestBankRef, orderTestAmount), domain.ReasonPaymentReferenceConflict, callbackReferencePointer)
	assertOrderConflict(t, recordTransferCallback(t, svc, "", paymentTestBankRef, "0.01"),
		domain.ReasonPaymentReferenceConflict, paymentEntryRefPointer)
	var mismatches int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM payments.bank_line WHERE outcome='unmatched'
		AND reason='payment_reference_conflict'`).Scan(&mismatches); err != nil || mismatches != 2 {
		t.Fatalf("mismatches = %d, %v", mismatches, err)
	}
	if got := clearTestEvidence(t, st); len(got) != 3 || got[0].Amount != orderTestAmount {
		t.Fatalf("expected two transfer clearances and one suspense clearance, got %+v", got)
	}
}

func TestBankConfirmationRefusesConflictingOrderOrChannel(t *testing.T) {
	t.Parallel()
	cmd := paymentCommand{value: paymentValue{Channel: countrypack.PaymentChannelOpenBanking, PaymentReference: prefValidRef}}
	for _, row := range []storedPayment{
		{Reference: paymentTestProvRef, Channel: countrypack.PaymentChannelCard},
		{Reference: paymentTestProvRef, Channel: paymentTestChannel, PaymentReference: paymentTestOther},
	} {
		err := (&PaymentService{}).bookOrConfirm(t.Context(), nil, cmd, row, &Payment{})
		assertOrderConflict(t, err, domain.ReasonPaymentReferenceConflict, callbackReferencePointer)
	}
}

func recordTransferCallback(t *testing.T, svc *PaymentService, id, entry, amount string) error {
	t.Helper()
	body := fmt.Sprintf(`{"provider_reference":%q,"entry_reference":%q,"end_to_end_id":%q,"amount":%q}`,
		"txn-"+id+entry, entry, id, amount)
	parsed, err := parseProviderCallback([]byte(body), svc.pack)
	if err != nil {
		t.Fatal(err)
	}
	_, err = recordProviderEvent(t.Context(), svc, providerEvent{
		parsedProviderCallback: parsed, Provider: "example_open_banking", ContentSHA256: callbackContentSHA256(parsed.CanonicalBody),
		Signature: cbSignature, SignedAt: svc.clock.Now(), ReceivedAt: svc.clock.Now(),
	})
	return err
}
