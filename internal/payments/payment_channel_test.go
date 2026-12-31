package payments

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const (
	channelTestProvider = "example_bank"
	channelTestSecret   = "example-callback-key"
	channelTestRef      = "TXN-CH-1"
	channelTestBody     = `{"provider_reference":%q,"amount":"125.25","channel":%q,"payment_reference":%q}`
)

type channelStatementReader struct {
	line StatementLine
}

func (r channelStatementReader) BookedLines(_ context.Context, account string, after int64) ([]StatementLine, error) {
	if account != paymentTestBank || after > 0 {
		return nil, nil
	}
	return []StatementLine{r.line}, nil
}

func setChannelDates(pack *countrypack.Pack, code, effective, sunset string) {
	for i := range pack.Payments.Channels {
		if pack.Payments.Channels[i].Code == code {
			pack.Payments.Channels[i].EffectiveDay = effective
			pack.Payments.Channels[i].SunsetDay = sunset
		}
	}
}

func TestProviderCallbackOutOfEffectChannelRecordsUntargetedPayment(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	pack, c := paymentTestPack(t)
	setChannelDates(pack, paymentTestChannel, "2026-01-01", "2026-12-01")
	ref := paymentReferenceFor(t, pack, 25)
	insertClearTestOrder(t, st, clearTestOrderSpec{
		Reference: ref, Kind: OrderKindLiability, Liability: "L-1", Account: "A-1",
		Registration: "REG-1", TaxType: "vat", Currency: pack.Currency, AmountMinor: 12525,
	})
	handler := NewProviderCallbackHandler(st, pack, c, map[string]string{channelTestProvider: channelTestSecret})
	body := fmt.Sprintf(channelTestBody, channelTestRef, paymentTestChannel, ref)
	stamp := strconv.FormatInt(c.Now().Unix(), 10)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/api/v1/payment-providers/"+channelTestProvider+"/callbacks", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(CallbackTimestampHeader, stamp)
	req.Header.Set(CallbackSignatureHeader, callbackSignature([]byte(channelTestSecret), stamp, []byte(body)))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("callback = %d %s", rec.Code, rec.Body)
	}
	var state, channel, valueOn, paymentRef string
	err := st.QueryRow(t.Context(), `SELECT p.state, p.channel, p.value_on::text, coalesce(p.payment_reference, '')
		FROM payments.payment p JOIN payments.payment_part pt ON pt.payment_reference = p.reference
		WHERE pt.provider = $1 AND pt.provider_reference = $2`,
		channelTestProvider, channelTestRef).Scan(&state, &channel, &valueOn, &paymentRef)
	if err != nil || state != PaymentStateCleared || channel != paymentTestChannel ||
		valueOn != paymentTestDay || paymentRef != ref {
		t.Fatalf("payment = %s/%s/%s/%s, %v", state, channel, valueOn, paymentRef, err)
	}
	evidence := clearTestEvidence(t, st)
	if len(evidence) != 1 || evidence[0].HasTarget || evidence[0].ValueDate != paymentTestDay ||
		evidence[0].BankEntry != channelTestRef || evidence[0].SchemaVersion != 2 {
		t.Fatalf("evidence = %+v", evidence)
	}
}

func TestBankLineOutOfEffectChannelRecordsUntargetedPayment(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openHistoryStore(t)
	pack, c := paymentTestPack(t)
	setChannelDates(pack, countrypack.PaymentChannelBankTransfer, "2026-01-01", prefYesterday)
	insertClearTestOrder(t, st, clearTestOrderSpec{
		Reference: prefValidRef, Kind: OrderKindLiability, Liability: "L-1", Account: "A-1",
		Registration: prefRegistration, TaxType: "vat", Currency: pack.Currency, AmountMinor: prefAmountMinor,
	})
	jobs, err := NewJobService(ctx, st, c)
	if err != nil {
		t.Fatal(err)
	}
	reader := channelStatementReader{line: StatementLine{
		ID: 1, EntryReference: paymentTestBankRef, AmountMinor: 100,
		ValueOn: prefYesterday, CreditorReference: prefValidRef,
	}}
	if err := jobs.ConfigureBankLines(pack, reader); err != nil {
		t.Fatal(err)
	}
	if err := jobs.BankLines.RunDaily(ctx, "channel"); err != nil {
		t.Fatal(err)
	}
	var state, paymentRef string
	err = st.QueryRow(ctx, `SELECT p.state, coalesce(p.payment_reference, '')
		FROM payments.payment p JOIN payments.payment_part pt ON pt.payment_reference = p.reference`).
		Scan(&state, &paymentRef)
	if err != nil || state != PaymentStateCleared || paymentRef != "" {
		t.Fatalf("payment = %s/%s, %v", state, paymentRef, err)
	}
	var outcome, reason, linePayment string
	if err := st.QueryRow(ctx, `SELECT outcome, coalesce(reason, ''), coalesce(payment_reference, '')
		FROM payments.bank_line`).Scan(&outcome, &reason, &linePayment); err != nil ||
		outcome != bankUnmatched || reason != bankChannelNotInEffect || linePayment == "" {
		t.Fatalf("bank line = %s/%s/%s, %v", outcome, reason, linePayment, err)
	}
	evidence := clearTestEvidence(t, st)
	if len(evidence) != 1 || evidence[0].HasTarget || evidence[0].ValueDate != prefYesterday {
		t.Fatalf("evidence = %+v", evidence)
	}
}
