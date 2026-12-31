package wiring

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func insertWiringPaymentEvent(t *testing.T, st *store.Store, id, subject, eventType string,
	at time.Time, payload any,
) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := json.Marshal(paymentNoticeWireEvent{
		SpecVersion: "1.0", ID: id, Source: paymentsmodule.Source, Type: eventType,
		Subject: subject, Time: at, Sequence: 1, Data: raw,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Exec(t.Context(), `INSERT INTO payments.outbox
		(event_id, specversion, event_type, source, subject, revision, sequence,
		 event_time, data, envelope)
		VALUES ($1, $2, $3, $4, $5, 0, 1, $6, $7, $8)`,
		id, "1.0", eventType, paymentsmodule.Source, subject, at, string(raw), string(envelope))
	if err != nil {
		t.Fatal(err)
	}
}

func assertWiringOwnerNotice(t *testing.T, registry *store.Store, eventID, family string,
	contains ...string,
) {
	t.Helper()
	var count int
	var body string
	err := registry.QueryRow(t.Context(), `SELECT count(*), coalesce(min(body),'')
		FROM owner_notice WHERE event_id=$1 AND family=$2`, eventID, family).Scan(&count, &body)
	if err != nil || count != 1 {
		t.Fatalf("%s notice count=%d err=%v", family, count, err)
	}
	for _, want := range contains {
		if !strings.Contains(body, want) {
			t.Fatalf("%s notice body %q does not contain %q", family, body, want)
		}
	}
}

func TestSettlementAndReturnNotifiedEventsDeliverOwnerNotices(t *testing.T) {
	t.Parallel()
	services, registry, _, _ := paymentNoticeServices(t)
	at := services.Clock.Now()
	insertWiringPaymentEvent(t, services.PaymentsStore,
		"refund-settled-notified:RFC-W1", "RFC-W1", paymentsmodule.RefundSettledNotifiedType,
		at, paymentsmodule.RefundSettledNotified{
			PayloadSchema:  domain.VersionOne(paymentsmodule.SchemaRefundSettledNotified),
			ClaimReference: "RFC-W1", TaxpayerReference: wiringTaxpayer,
			RefundReference: "RFC-W1", ApprovedAmount: "200.00",
			SetOffs: []paymentcontract.LiabilityAmount{}, Interest: "0.00", AmountPaid: "125.00",
		})
	insertWiringPaymentEvent(t, services.PaymentsStore,
		"payment-return-notified:PAY-W1", "PAY-W1", paymentsmodule.PaymentReturnNotifiedType,
		at, paymentsmodule.PaymentReturnNotified{
			SchemaID: paymentsmodule.SchemaPaymentReturnNotified, SchemaVersion: 1,
			PaymentReference: "PAY-W1", Class: "dishonoured", SourceParty: "taxpayer",
			TaxpayerReference: wiringTaxpayer,
		})
	result, err := services.Dispatcher.DispatchDue(t.Context())
	if err != nil || result.Acknowledged != 2 || result.Failed != 0 || result.DeadLettered != 0 {
		t.Fatalf("DispatchDue = %+v, %v", result, err)
	}
	assertWiringOwnerNotice(t, registry, "refund-settled-notified:RFC-W1",
		countrypack.NoticeRefundSettledNotified, "125.00", "RFC-W1")
	assertWiringOwnerNotice(t, registry, "payment-return-notified:PAY-W1",
		countrypack.NoticePaymentReturnNotified, "PAY-W1", "dishonoured")
}
