package accounting

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestSuspenseQueueShowsChannelNotInEffectReason(t *testing.T) {
	t.Parallel()
	f := newReceiptFixture(t, nil)
	f.Pack.Payments.Channels = []countrypack.PaymentChannel{{
		Code: "mobile_money_legacy", Kind: countrypack.PaymentChannelMobileMoney,
		Provider: "example_mobile", BankAccount: "collections",
		EffectiveDay: "2026-01-01", SunsetDay: "2026-01-31",
	}}
	payment := f.ClearedPayment("PAY-CH-1", 12500)
	delete(payment, "target")
	payment["channel"] = "mobile_money_legacy"
	payment["value_date"] = "2026-02-02"
	if err := f.deliver(t, "evt-channel-not-in-effect", payment); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := f.st.QueryRow(t.Context(), `SELECT r.state FROM receipt r
		WHERE r.payment_reference = 'PAY-CH-1'`).Scan(&state); err != nil || state != "suspense" {
		t.Fatalf("receipt state = %q, %v", state, err)
	}
	handler := NewChartHandler(f.st, f.Pack, audit.NewWriter(f.Clock))
	var items []suspenseItem
	suspenseRead(t, handler, "", http.StatusOK, &items)
	if len(items) != 1 || items[0].PaymentReference != "PAY-CH-1" ||
		items[0].Reason != channelNotInEffectReason {
		t.Fatalf("suspense queue = %+v", items)
	}
}
