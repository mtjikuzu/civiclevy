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
	"github.com/mtjikuzu/civiclevy/internal/party"
)

const testReceiptReference = "RCT-1"

func paymentNoticeEvent(t *testing.T, taxpayer, receipt string, at time.Time) delivery.Event {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"schema_id":          paymentReceiptedSchema,
		"schema_version":     1,
		"receipt_reference":  receipt,
		"payment_reference":  "PAY-" + receipt,
		"taxpayer_reference": taxpayer,
		"amount":             "12.50",
		"currency":           "example",
	})
	if err != nil {
		t.Fatal(err)
	}
	return delivery.Event{
		Source:  PaymentNoticeSource,
		Type:    PaymentNoticeEventType(countrypack.NoticePaymentReceipted),
		ID:      "payment-receipted:" + receipt,
		Subject: receipt,
		Time:    at,
		Data:    data,
	}
}

func paymentNoticeReceiver() *NoticeReceiver {
	return &NoticeReceiver{pack: &countrypack.Pack{Notices: map[string]countrypack.NoticeFamily{
		countrypack.NoticePaymentReceipted: {Templates: []countrypack.NoticeTemplate{{
			Channel: "email", Language: "en", Version: 1, EffectiveFrom: "2026-01-01",
			Body: "Payment receipt {receipt_reference}.",
		}}},
	}}}
}

func TestPaymentNoticeInputMapsReceiptFields(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	event := paymentNoticeEvent(t, "TP-1", testReceiptReference, at)
	input, err := paymentNoticeReceiver().paymentNoticeInput(event)
	if err != nil {
		t.Fatal(err)
	}
	if input.family != countrypack.NoticePaymentReceipted || input.taxpayerReference != "TP-1" ||
		input.fields[noticeFieldReceiptReference] != testReceiptReference ||
		input.fields[noticeReferenceField] != testReceiptReference ||
		input.fields["amount"] != "12.50" || input.fields["currency"] != "example" {
		t.Fatalf("payment notice input = %+v", input)
	}
}

func TestPaymentNoticeInputAcceptsReceiptNumberAndRegistration(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	event := paymentNoticeEvent(t, "TP-1", testReceiptReference, at)
	setPaymentNoticeField(t, &event, "receipt_reference", "")
	setPaymentNoticeField(t, &event, "receipt_number", "RCT-NUM-2")
	setPaymentNoticeField(t, &event, "taxpayer_reference", "")
	setPaymentNoticeField(t, &event, "registration_reference", "CLREG-1")
	input, err := paymentNoticeReceiver().paymentNoticeInput(event)
	if err != nil {
		t.Fatal(err)
	}
	if input.registrationReference != "CLREG-1" ||
		input.fields[noticeFieldReceiptReference] != "RCT-NUM-2" ||
		input.fields[noticeReferenceField] != "RCT-NUM-2" {
		t.Fatalf("fallback payment notice input = %+v", input)
	}
}

func TestPaymentNoticeRejectsMalformedEvents(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	valid := paymentNoticeEvent(t, "TP-1", testReceiptReference, at)
	cases := []struct {
		name   string
		mutate func(*delivery.Event)
	}{
		{"wrong source", func(e *delivery.Event) { e.Source = "other" }},
		{"wrong type prefix", func(e *delivery.Event) { e.Type = "io.civiclevy.accounting.payment_receipted" }},
		{"unknown family", func(e *delivery.Event) { e.Type = "io.civiclevy.payments.unknown" }},
		{"empty id", func(e *delivery.Event) { e.ID = "" }},
		{"zero time", func(e *delivery.Event) { e.Time = time.Time{} }},
		{"empty subject", func(e *delivery.Event) { e.Subject = "" }},
		{"invalid json", func(e *delivery.Event) { e.Data = []byte("{") }},
		{"wrong schema", func(e *delivery.Event) { setPaymentNoticeField(t, e, "schema_id", "Other") }},
		{"wrong version", func(e *delivery.Event) { setPaymentNoticeField(t, e, "schema_version", 2) }},
		{"missing receipt", func(e *delivery.Event) { setPaymentNoticeField(t, e, "receipt_reference", "") }},
		{"missing taxpayer", func(e *delivery.Event) { setPaymentNoticeField(t, e, "taxpayer_reference", "") }},
	}
	for _, tc := range cases {
		event := valid
		tc.mutate(&event)
		if err := paymentNoticeReceiver().ReceivePaymentNotice(t.Context(), NoticeDestination, event); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("%s: err = %v, want malformed payload", tc.name, err)
		}
	}
	absent := &NoticeReceiver{pack: &countrypack.Pack{}}
	if err := absent.ReceivePaymentNotice(t.Context(), NoticeDestination, valid); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("missing pack family err = %v", err)
	}
}

func setPaymentNoticeField(t *testing.T, event *delivery.Event, field string, value any) {
	t.Helper()
	var data map[string]any
	if err := json.Unmarshal(event.Data, &data); err != nil {
		t.Fatal(err)
	}
	data[field] = value
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	event.Data = raw
}

func TestPaymentReceiptedNoticeDeliversOnceInOwnerLanguage(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	owner := approveIndividual(t, s)
	s.pack.Languages = append(s.pack.Languages, countrypack.Language{Code: "fr", Label: "French"})
	family := s.pack.Notices[countrypack.NoticePaymentReceipted]
	family.Templates = append(family.Templates, countrypack.NoticeTemplate{
		Channel: "email", Language: "fr", Version: 1, EffectiveFrom: "2026-01-01",
		Body: "Reçu {receipt_reference}.",
	})
	s.pack.Notices[countrypack.NoticePaymentReceipted] = family
	receiver := NewNoticeReceiver(s.store, s.clock, s.pack)
	event := paymentNoticeEvent(t, owner.TaxpayerRef, testReceiptReference, s.clock.Now())
	for range 2 {
		if err := receiver.ReceivePaymentNotice(t.Context(), NoticeDestination, event); err != nil {
			t.Fatal(err)
		}
	}
	assertPaymentReceiptNotice(t, s, event.ID, "en", testReceiptReference)
	if _, err := s.store.Exec(t.Context(),
		`UPDATE party_profile_version SET profile = jsonb_set(profile, '{contact,language}', '"fr"')
		 WHERE party = $1`, owner.Party); err != nil {
		t.Fatal(err)
	}
	french := paymentNoticeEvent(t, owner.TaxpayerRef, "RCT-2", s.clock.Now())
	if err := receiver.ReceivePaymentNotice(t.Context(), NoticeDestination, french); err != nil {
		t.Fatal(err)
	}
	assertPaymentReceiptNotice(t, s, french.ID, "fr", "RCT-2")
}

func assertPaymentReceiptNotice(t *testing.T, s *testServer, eventID, language, receipt string) {
	t.Helper()
	var count int
	var gotLanguage, body string
	err := s.store.QueryRow(t.Context(),
		`SELECT count(*), coalesce(min(language),''), coalesce(min(body),'')
		 FROM owner_notice WHERE event_id=$1 AND family=$2`,
		eventID, countrypack.NoticePaymentReceipted).Scan(&count, &gotLanguage, &body)
	if err != nil || count != 1 || gotLanguage != language || !strings.Contains(body, receipt) {
		t.Fatalf("%s notice count=%d language=%q body=%q err=%v", eventID, count, gotLanguage, body, err)
	}
}

func TestPayoutChangeValidatesContactCutoffAndIgnoresCorrespondencePreference(t *testing.T) {
	t.Parallel()
	event := delivery.Event{
		ID: "change", Subject: "account", Source: PaymentNoticeSource,
		Type: PaymentNoticeEventType(countrypack.NoticePayoutAccountChanged),
		Time: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC),
		Data: json.RawMessage(`{"schema_id":"PayoutAccountChanged","schema_version":1,
			"taxpayer_reference":"taxpayer","account_reference":"account","registered_at":"2026-12-01T00:00:00Z"}`),
	}
	input, err := payoutChangeNotice(event)
	if err != nil || input.contactCutoff == nil || !input.contactCutoff.Equal(event.Time.AddDate(0, 0, -2)) {
		t.Fatalf("change input = %+v, %v", input, err)
	}
	owner := noticeOwner{profile: party.Profile{Contact: &party.Contact{
		Email: stringPtr("owner@example.test"), Phone: stringPtr("+12345678"),
		CorrespondencePreference: stringPtr("portal"), Language: stringPtr("fr"),
	}}}
	family := countrypack.NoticeFamily{}
	for _, channel := range []string{channelEmail, channelSMS} {
		family.Templates = append(family.Templates, countrypack.NoticeTemplate{Language: "en", Channel: channel, Version: 1, Body: "{reference}"})
	}
	lang, notices := owner.renderNotice(input, family, "en", nil)
	if lang != "en" || len(notices) != 2 {
		t.Fatalf("fallback language=%s, alerts=%v", lang, notices)
	}
	for field, value := range map[string]any{"registered_at": event.Time.Add(time.Minute), "schema_version": 2, "account_reference": "other", "taxpayer_reference": ""} {
		bad := event
		setPaymentNoticeField(t, &bad, field, value)
		if _, err := payoutChangeNotice(bad); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("invalid %s accepted: %v", field, err)
		}
	}
}

func TestPayoutRequestValidatesOwnerAndUsesPortalFallback(t *testing.T) {
	t.Parallel()
	event := delivery.Event{
		ID: "required", Subject: "account", Source: PaymentNoticeSource,
		Type: PaymentNoticeEventType(countrypack.NoticePayoutAccountRequired),
		Time: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC),
		Data: json.RawMessage(`{"schema_id":"PayoutAccountRequired","schema_version":1,
			"taxpayer_reference":"taxpayer","account_reference":"account"}`),
	}
	input, err := payoutRequiredNotice(event)
	if err != nil || input.taxpayerReference != "taxpayer" {
		t.Fatalf("request input = %+v, %v", input, err)
	}
	owner := noticeOwner{owner: "owner", profile: party.Profile{Contact: &party.Contact{Language: stringPtr("fr")}}}
	family := countrypack.NoticeFamily{Templates: []countrypack.NoticeTemplate{
		{Language: "en", Channel: portalChannel, Version: 1, Body: "{reference}"},
	}}
	lang, notices := owner.renderNotice(input, family, "en", nil)
	if lang != "en" || len(notices) != 1 || notices[0].recipient != owner.owner || notices[0].body != event.Subject {
		t.Fatalf("language=%s notices=%v", lang, notices)
	}
	for field, value := range map[string]any{"schema_version": 2, "account_reference": "other", "taxpayer_reference": ""} {
		bad := event
		setPaymentNoticeField(t, &bad, field, value)
		if _, err := payoutRequiredNotice(bad); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("invalid %s accepted: %v", field, err)
		}
	}
}
