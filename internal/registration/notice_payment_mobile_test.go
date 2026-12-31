package registration

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	mobileNoticeNumber   = "+254712345678"
	mobileNoticeProfile  = "+254799999999"
	mobileNoticeURL      = "https://registry.example/api/v1/payment-receipts/RCT-1/verification"
	mobileNoticeStandby  = "+254788888888"
	mobileNoticeStandbyR = "RCT-SMS-STANDY"
	mobileRecipientField = "recipient_cipher"
	mobileURLField       = "verification_url"
)

func TestPaymentNoticeInputMapsSealedRecipientAndLink(t *testing.T) {
	t.Parallel()
	event := paymentNoticeEvent(t, "TP-1", testReceiptReference,
		time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	setPaymentNoticeField(t, &event, "taxpayer_reference", "")
	sealed := base64.StdEncoding.EncodeToString([]byte("sealed-recipient"))
	setPaymentNoticeField(t, &event, mobileURLField, mobileNoticeURL)
	setPaymentNoticeField(t, &event, mobileRecipientField, sealed)
	input, err := paymentNoticeReceiver().paymentNoticeInput(event)
	if err != nil || len(input.recipientCipher) == 0 ||
		input.fields[mobileURLField] != mobileNoticeURL ||
		input.taxpayerReference != "" {
		t.Fatalf("payment notice input = %+v, %v", input, err)
	}
	assertMalformedPaymentNotice(t, event, mobileRecipientField, "not base64!")
	assertMalformedPaymentNotice(t, event, mobileRecipientField, base64.StdEncoding.EncodeToString(nil))
	assertMalformedPaymentNotice(t, event, mobileURLField, "")
}

func assertMalformedPaymentNotice(t *testing.T, event delivery.Event, field string, value any) {
	t.Helper()
	bad := event
	setPaymentNoticeField(t, &bad, field, value)
	if _, err := paymentNoticeReceiver().paymentNoticeInput(bad); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("%s=%v: err = %v, want malformed payload", field, value, err)
	}
}

func TestPaymentReceiptedNoticeSendsSMSToExplicitPayingNumber(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	owner := approveIndividual(t, s)
	setReceiptProfilePhone(t, s, owner.Party, mobileNoticeProfile)
	sealed, err := store.ProfileKey(s.store).Seal([]byte(mobileNoticeNumber))
	if err != nil {
		t.Fatal(err)
	}
	event := paymentNoticeEvent(t, owner.TaxpayerRef, testReceiptReference, s.clock.Now())
	setPaymentNoticeField(t, &event, "payment_reference", "PAY-RCT-1")
	setPaymentNoticeField(t, &event, mobileURLField, mobileNoticeURL)
	setPaymentNoticeField(t, &event, mobileRecipientField, base64.StdEncoding.EncodeToString(sealed))
	receiver := NewNoticeReceiver(s.store, s.clock, s.pack)
	for range 2 {
		if err := receiver.ReceivePaymentNotice(t.Context(), NoticeDestination, event); err != nil {
			t.Fatalf("receive receipt notice: %v", err)
		}
	}
	assertMobileSMSNotice(t, s, event.ID, mobileNoticeNumber, testReceiptReference, "PAY-RCT-1")
	assertNoNoticeForRecipient(t, s, event.ID, mobileNoticeProfile)
	assertNoticeChannelCount(t, s, event.ID, channelEmail, 1)
}

func TestPaymentReceiptedSMSCreatesStandaloneNoticeWithoutOwner(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	sealed, err := store.ProfileKey(s.store).Seal([]byte(mobileNoticeStandby))
	if err != nil {
		t.Fatal(err)
	}
	event := paymentNoticeEvent(t, "", mobileNoticeStandbyR, s.clock.Now())
	setPaymentNoticeField(t, &event, "payment_reference", "PAY-STANDY")
	setPaymentNoticeField(t, &event, mobileURLField, mobileNoticeURL)
	setPaymentNoticeField(t, &event, mobileRecipientField, base64.StdEncoding.EncodeToString(sealed))
	receiver := NewNoticeReceiver(s.store, s.clock, s.pack)
	if err := receiver.ReceivePaymentNotice(t.Context(), NoticeDestination, event); err != nil {
		t.Fatalf("receive standalone sms notice: %v", err)
	}
	assertMobileSMSNotice(t, s, event.ID, mobileNoticeStandby, mobileNoticeStandbyR, "PAY-STANDY")
	assertNoticeChannelCount(t, s, event.ID, channelEmail, 0)
}

func TestPaymentReceiptedRejectsUnopenableRecipient(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	owner := approveIndividual(t, s)
	receiver := NewNoticeReceiver(s.store, s.clock, s.pack)
	for _, tc := range []struct {
		receipt string
		cipher  []byte
	}{
		{"RCT-BAD", []byte("not a sealed value")},
		{"RCT-BLANK", sealedBlankRecipient(t, s)},
	} {
		event := paymentNoticeEvent(t, owner.TaxpayerRef, tc.receipt, s.clock.Now())
		setPaymentNoticeField(t, &event, mobileURLField, mobileNoticeURL)
		setPaymentNoticeField(t, &event, mobileRecipientField,
			base64.StdEncoding.EncodeToString(tc.cipher))
		if err := receiver.ReceivePaymentNotice(t.Context(), NoticeDestination, event); err == nil {
			t.Fatalf("%s recipient accepted", tc.receipt)
		}
		assertNoticeChannelCount(t, s, event.ID, channelSMS, 0)
	}
}

func sealedBlankRecipient(t *testing.T, s *testServer) []byte {
	t.Helper()
	sealed, err := store.ProfileKey(s.store).Seal([]byte(" "))
	if err != nil {
		t.Fatal(err)
	}
	return sealed
}

func setReceiptProfilePhone(t *testing.T, s *testServer, partyReference, phone string) {
	t.Helper()
	if _, err := s.store.Exec(t.Context(), `UPDATE party_profile_version
		SET profile = jsonb_set(jsonb_set(profile, '{contact,phone}', to_jsonb($2::text)),
			'{contact,correspondencePreference}', '"email"')
		WHERE party = $1`, partyReference, phone); err != nil {
		t.Fatal(err)
	}
}

func assertMobileSMSNotice(t *testing.T, s *testServer, eventID, recipient, receipt, reference string) {
	t.Helper()
	var count int
	var channel, gotRecipient, body, state string
	err := s.store.QueryRow(t.Context(), `SELECT count(*), coalesce(min(channel),''),
		coalesce(min(recipient),''), coalesce(min(body),''), coalesce(min(state),'')
		FROM owner_notice WHERE event_id = $1 AND family = $2 AND channel = 'sms'`,
		eventID, countrypack.NoticePaymentReceipted).Scan(&count, &channel, &gotRecipient, &body, &state)
	if err != nil || count != 1 || channel != channelSMS || gotRecipient != recipient || state != "pending" {
		t.Fatalf("sms notice count=%d channel=%q recipient=%q state=%q err=%v",
			count, channel, gotRecipient, state, err)
	}
	for _, want := range []string{receipt, reference, "12.50", "example", mobileNoticeURL} {
		if !strings.Contains(body, want) {
			t.Fatalf("sms body %q does not contain %q", body, want)
		}
	}
}

func assertNoNoticeForRecipient(t *testing.T, s *testServer, eventID, recipient string) {
	t.Helper()
	var count int
	err := s.store.QueryRow(t.Context(), `SELECT count(*) FROM owner_notice
		WHERE event_id = $1 AND recipient = $2`, eventID, recipient).Scan(&count)
	if err != nil || count != 0 {
		t.Fatalf("notices for profile phone = %d, %v", count, err)
	}
}

func assertNoticeChannelCount(t *testing.T, s *testServer, eventID, channel string, want int) {
	t.Helper()
	var count int
	err := s.store.QueryRow(t.Context(), `SELECT count(*) FROM owner_notice
		WHERE event_id = $1 AND channel = $2`, eventID, channel).Scan(&count)
	if err != nil || count != want {
		t.Fatalf("%s notices = %d, %v; want %d", channel, count, err, want)
	}
}
