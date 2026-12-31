package registration

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func paymentNoticeReceiverWithRefundFamilies() *NoticeReceiver {
	template := func(body string) countrypack.NoticeFamily {
		return countrypack.NoticeFamily{Templates: []countrypack.NoticeTemplate{{
			Channel: "email", Language: "en", Version: 1,
			EffectiveFrom: "2026-01-01", Body: body,
		}}}
	}
	return &NoticeReceiver{pack: &countrypack.Pack{Notices: map[string]countrypack.NoticeFamily{
		countrypack.NoticeRefundSetOffNotified: template(
			"Set-off {claim_reference} {net_residual} {interest} {voucher_number}."),
		countrypack.NoticeRefundSettledNotified: template(
			"Paid {claim_reference} {approved_amount} {interest} {amount_paid}."),
		countrypack.NoticePaymentReturnNotified: template(
			"Returned {payment_reference} {class} {source_party}."),
	}}}
}

func refundSetOffNoticeEvent(t *testing.T, taxpayer string, at time.Time) delivery.Event {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"schema_id": refundSetOffNotifiedSchema, "schema_version": 1,
		"claim_reference": "RFC-1", "taxpayer_reference": taxpayer,
		"refund_reference": "RFC-1", "net_residual": "120.00",
		"interest": "5.00", "voucher_number": "V-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	return delivery.Event{
		Source: PaymentNoticeSource, ID: "refund-set-off:RFC-1", Subject: "RFC-1", Time: at,
		Type: PaymentNoticeEventType(countrypack.NoticeRefundSetOffNotified), Data: data,
	}
}

func refundSettledNoticeEvent(t *testing.T, taxpayer string, at time.Time) delivery.Event {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"schema_id": refundSettledNotifiedSchema, "schema_version": 1,
		"claim_reference": "RFC-1", "taxpayer_reference": taxpayer,
		"refund_reference": "RFC-1", "approved_amount": "200.00",
		"interest": "5.00", "amount_paid": "125.00",
	})
	if err != nil {
		t.Fatal(err)
	}
	return delivery.Event{
		Source: PaymentNoticeSource, ID: "refund-settled:RFC-1", Subject: "RFC-1", Time: at,
		Type: PaymentNoticeEventType(countrypack.NoticeRefundSettledNotified), Data: data,
	}
}

func paymentReturnNoticeEvent(t *testing.T, at time.Time, fields map[string]any) delivery.Event {
	t.Helper()
	payload := map[string]any{
		"schema_id": paymentReturnNotifiedSchema, "schema_version": 1,
		"payment_reference": "PAY-1", "class": "dishonoured", "source_party": "taxpayer",
		"taxpayer_reference": "TP-1",
	}
	for key, value := range fields {
		payload[key] = value
	}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return delivery.Event{
		Source: PaymentNoticeSource, ID: "payment-return:PAY-1", Subject: "PAY-1", Time: at,
		Type: PaymentNoticeEventType(countrypack.NoticePaymentReturnNotified), Data: data,
	}
}

func TestPaymentRefundNoticeInputsMapFields(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	receiver := paymentNoticeReceiverWithRefundFamilies()
	setOff, err := receiver.paymentNoticeInput(refundSetOffNoticeEvent(t, "TP-1", at))
	if err != nil || setOff.family != countrypack.NoticeRefundSetOffNotified ||
		setOff.taxpayerReference != "TP-1" ||
		setOff.fields[noticeFieldClaimReference] != "RFC-1" ||
		setOff.fields[noticeFieldNetResidual] != "120.00" ||
		setOff.fields[noticeFieldInterest] != "5.00" ||
		setOff.fields[noticeFieldVoucherNumber] != "V-1" {
		t.Fatalf("set-off input = %+v, %v", setOff, err)
	}
	settled, err := receiver.paymentNoticeInput(refundSettledNoticeEvent(t, "TP-1", at))
	if err != nil || settled.family != countrypack.NoticeRefundSettledNotified ||
		settled.taxpayerReference != "TP-1" ||
		settled.fields[noticeFieldApprovedAmount] != "200.00" ||
		settled.fields[noticeFieldInterest] != "5.00" ||
		settled.fields[noticeFieldAmountPaid] != "125.00" {
		t.Fatalf("settled input = %+v, %v", settled, err)
	}
	returned, err := receiver.paymentNoticeInput(paymentReturnNoticeEvent(t, at, nil))
	if err != nil || returned.family != countrypack.NoticePaymentReturnNotified ||
		returned.taxpayerReference != "TP-1" ||
		returned.fields[noticeFieldPaymentReference] != "PAY-1" ||
		returned.fields[noticeFieldClass] != "dishonoured" ||
		returned.fields[noticeFieldSourceParty] != "taxpayer" {
		t.Fatalf("return input = %+v, %v", returned, err)
	}
}

func TestPaymentReturnNoticeUsesRegistrationOrSkipsUnknownOwner(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	receiver := paymentNoticeReceiverWithRefundFamilies()
	byRegistration, err := receiver.paymentNoticeInput(paymentReturnNoticeEvent(t, at, map[string]any{
		"taxpayer_reference": "", "registration_reference": "CLREG-1",
	}))
	if err != nil || byRegistration.taxpayerReference != "" ||
		byRegistration.registrationReference != "CLREG-1" {
		t.Fatalf("registration return input = %+v, %v", byRegistration, err)
	}
	ownerlessEvent := paymentReturnNoticeEvent(t, at, map[string]any{
		"taxpayer_reference": "",
	})
	ownerless, err := receiver.paymentNoticeInput(ownerlessEvent)
	if err != nil || ownerless.id != "" || ownerless.family != "" {
		t.Fatalf("ownerless return input = %+v, %v", ownerless, err)
	}
	if err := receiver.ReceivePaymentNotice(t.Context(), NoticeDestination, ownerlessEvent); err != nil {
		t.Fatalf("ownerless return delivery = %v", err)
	}
}

func TestPaymentRefundAndReturnNoticesRejectMalformedEvents(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	receiver := paymentNoticeReceiverWithRefundFamilies()
	cases := []struct {
		name   string
		event  delivery.Event
		fields map[string]any
	}{
		{"set-off wrong schema", refundSetOffNoticeEvent(t, "TP-1", at), map[string]any{"schema_id": "Other"}},
		{"set-off wrong version", refundSetOffNoticeEvent(t, "TP-1", at), map[string]any{"schema_version": 2}},
		{"set-off blank claim", refundSetOffNoticeEvent(t, "TP-1", at), map[string]any{"claim_reference": ""}},
		{"set-off subject mismatch", refundSetOffNoticeEvent(t, "TP-1", at), map[string]any{"claim_reference": "RFC-2"}},
		{"set-off missing taxpayer", refundSetOffNoticeEvent(t, "TP-1", at), map[string]any{"taxpayer_reference": ""}},
		{"set-off missing refund", refundSetOffNoticeEvent(t, "TP-1", at), map[string]any{"refund_reference": ""}},
		{"set-off missing residual", refundSetOffNoticeEvent(t, "TP-1", at), map[string]any{"net_residual": ""}},
		{"set-off missing interest", refundSetOffNoticeEvent(t, "TP-1", at), map[string]any{"interest": ""}},
		{"set-off missing voucher", refundSetOffNoticeEvent(t, "TP-1", at), map[string]any{"voucher_number": ""}},
		{"settled wrong schema", refundSettledNoticeEvent(t, "TP-1", at), map[string]any{"schema_id": "Other"}},
		{"settled blank claim", refundSettledNoticeEvent(t, "TP-1", at), map[string]any{"claim_reference": ""}},
		{"settled subject mismatch", refundSettledNoticeEvent(t, "TP-1", at), map[string]any{"claim_reference": "RFC-2"}},
		{"settled missing taxpayer", refundSettledNoticeEvent(t, "TP-1", at), map[string]any{"taxpayer_reference": ""}},
		{"settled missing refund", refundSettledNoticeEvent(t, "TP-1", at), map[string]any{"refund_reference": ""}},
		{"settled missing approved", refundSettledNoticeEvent(t, "TP-1", at), map[string]any{"approved_amount": ""}},
		{"settled missing interest", refundSettledNoticeEvent(t, "TP-1", at), map[string]any{"interest": ""}},
		{"settled missing paid", refundSettledNoticeEvent(t, "TP-1", at), map[string]any{"amount_paid": ""}},
		{"return wrong schema", paymentReturnNoticeEvent(t, at, nil), map[string]any{"schema_id": "Other"}},
		{"return blank payment", paymentReturnNoticeEvent(t, at, nil), map[string]any{"payment_reference": ""}},
		{"return subject mismatch", paymentReturnNoticeEvent(t, at, nil), map[string]any{"payment_reference": "PAY-2"}},
		{"return missing class", paymentReturnNoticeEvent(t, at, nil), map[string]any{"class": ""}},
		{"return missing source", paymentReturnNoticeEvent(t, at, nil), map[string]any{"source_party": ""}},
	}
	for _, tc := range cases {
		if tc.fields != nil {
			raw, err := eventPayloadWithFields(tc.event.Data, tc.fields)
			if err != nil {
				t.Fatal(err)
			}
			tc.event.Data = raw
		}
		if _, err := receiver.paymentNoticeInput(tc.event); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("%s: err = %v, want malformed payload", tc.name, err)
		}
	}
}

func eventPayloadWithFields(original []byte, fields map[string]any) ([]byte, error) {
	var data map[string]any
	if err := json.Unmarshal(original, &data); err != nil {
		return nil, err
	}
	for key, value := range fields {
		data[key] = value
	}
	return json.Marshal(data)
}

func TestPaymentRefundAndReturnNoticesDeliverToOwner(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	owner := approveIndividual(t, s)
	receiver := NewNoticeReceiver(s.store, s.clock, s.pack)
	at := s.clock.Now()
	events := []struct {
		event   delivery.Event
		family  string
		contain string
	}{
		{refundSetOffNoticeEvent(t, owner.TaxpayerRef, at), countrypack.NoticeRefundSetOffNotified, "V-1"},
		{refundSettledNoticeEvent(t, owner.TaxpayerRef, at), countrypack.NoticeRefundSettledNotified, "125.00"},
		{paymentReturnNoticeEvent(t, at, map[string]any{"taxpayer_reference": owner.TaxpayerRef}),
			countrypack.NoticePaymentReturnNotified, "dishonoured"},
	}
	for _, item := range events {
		for range 2 {
			if err := receiver.ReceivePaymentNotice(t.Context(), NoticeDestination, item.event); err != nil {
				t.Fatalf("%s delivery: %v", item.family, err)
			}
		}
		assertPaymentNoticeBody(t, s, item.event.ID, item.family, item.contain)
	}
}

func assertPaymentNoticeBody(t *testing.T, s *testServer, eventID, family, want string) {
	t.Helper()
	var count int
	var body string
	err := s.store.QueryRow(t.Context(), `SELECT count(*), coalesce(min(body),'')
		FROM owner_notice WHERE event_id=$1 AND family=$2`, eventID, family).Scan(&count, &body)
	if err != nil || count != 1 || !strings.Contains(body, want) {
		t.Fatalf("%s notice count=%d body=%q err=%v", family, count, body, err)
	}
}
