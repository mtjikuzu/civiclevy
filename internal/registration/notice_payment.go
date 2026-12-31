package registration

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	// PaymentNoticeSource is the CloudEvents source of Payments notice events.
	PaymentNoticeSource     = "urn:civiclevy:payments"
	paymentNoticeTypePrefix = "io.civiclevy.payments."
	paymentReceiptedSchema  = "PaymentReceipted"
)

// IsPaymentNoticeFamily identifies pack templates served by Payments events.
func IsPaymentNoticeFamily(action string) bool {
	switch action {
	case countrypack.NoticePaymentReceipted, countrypack.NoticePayoutAccountChanged, countrypack.NoticePayoutAccountRequired:
		return true
	default:
		return false
	}
}

// PaymentNoticeEventType returns the Payments CloudEvents type for a notice family.
func PaymentNoticeEventType(action string) string {
	return paymentNoticeTypePrefix + action
}

type paymentReceiptedPayload struct {
	domain.PayloadSchema
	ReceiptReference      string `json:"receipt_reference"`
	ReceiptNumber         string `json:"receipt_number"`
	PaymentReference      string `json:"payment_reference"`
	TaxpayerReference     string `json:"taxpayer_reference"`
	RegistrationReference string `json:"registration_reference"`
	AccountReference      string `json:"account_reference"`
	Amount                string `json:"amount"`
	Currency              string `json:"currency"`
	ValueDate             string `json:"value_date"`
	VerificationURL       string `json:"verification_url"`
	RecipientCipher       string `json:"recipient_cipher"`
}

// ReceivePaymentNotice renders one owner notice from a Payments event.
func (r *NoticeReceiver) ReceivePaymentNotice(ctx context.Context, destination string, event delivery.Event) error {
	input, err := r.paymentNoticeInput(event)
	if err != nil {
		return err
	}
	return r.receive(ctx, destination, input)
}

func (r *NoticeReceiver) paymentNoticeInput(event delivery.Event) (noticeInput, error) {
	if event.ID == "" || event.Time.IsZero() || event.Subject == "" ||
		event.Source != PaymentNoticeSource {
		return noticeInput{}, domain.ErrMalformedPayload
	}
	action, ok := strings.CutPrefix(event.Type, paymentNoticeTypePrefix)
	if !ok || !IsPaymentNoticeFamily(action) {
		return noticeInput{}, domain.ErrMalformedPayload
	}
	if r.pack == nil {
		return noticeInput{}, domain.ErrMalformedPayload
	}
	if _, ok := r.pack.Notices[action]; !ok {
		return noticeInput{}, domain.ErrMalformedPayload
	}
	switch action {
	case countrypack.NoticePayoutAccountRequired:
		return payoutRequiredNotice(event)
	case countrypack.NoticePayoutAccountChanged:
		return payoutChangeNotice(event)
	}
	return r.paymentReceiptedInput(event, action)
}

func (r *NoticeReceiver) paymentReceiptedInput(event delivery.Event, family string) (noticeInput, error) {
	var data paymentReceiptedPayload
	if json.Unmarshal(event.Data, &data) != nil ||
		data.PayloadSchema != domain.VersionOne(paymentReceiptedSchema) {
		return noticeInput{}, domain.ErrMalformedPayload
	}
	receipt := cmp.Or(strings.TrimSpace(data.ReceiptReference), strings.TrimSpace(data.ReceiptNumber))
	taxpayer := strings.TrimSpace(data.TaxpayerReference)
	registration := strings.TrimSpace(data.RegistrationReference)
	verificationURL := strings.TrimSpace(data.VerificationURL)
	recipientCipher, err := decodeNoticeRecipient(data.RecipientCipher)
	if err != nil {
		return noticeInput{}, err
	}
	if receipt == "" || (taxpayer == "" && registration == "" && len(recipientCipher) == 0) ||
		(len(recipientCipher) > 0 && verificationURL == "") {
		return noticeInput{}, domain.ErrMalformedPayload
	}
	return noticeInput{
		id: event.ID, subject: event.Subject, eventType: event.Type, time: event.Time.UTC(),
		family: family, taxpayerReference: taxpayer, registrationReference: registration,
		recipientCipher: recipientCipher,
		fields: map[string]string{
			noticeReferenceField:        receipt,
			noticeFieldReceiptReference: receipt,
			"payment_reference":         data.PaymentReference,
			"account_reference":         data.AccountReference,
			"verification_url":          verificationURL,
			"amount":                    data.Amount,
			noticeFieldCurrency:         data.Currency,
			"value_date":                data.ValueDate,
		},
	}, nil
}

func decodeNoticeRecipient(raw string) ([]byte, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	sealed, err := base64.StdEncoding.DecodeString(raw)
	if err != nil || len(sealed) == 0 {
		return nil, domain.ErrMalformedPayload
	}
	return sealed, nil
}

func payoutRequiredNotice(event delivery.Event) (noticeInput, error) {
	var data struct {
		domain.PayloadSchema
		Account  string `json:"account_reference"`
		Taxpayer string `json:"taxpayer_reference"`
	}
	if json.Unmarshal(event.Data, &data) != nil ||
		data.PayloadSchema != domain.VersionOne("PayoutAccountRequired") ||
		data.Account != event.Subject || strings.TrimSpace(data.Taxpayer) == "" {
		return noticeInput{}, domain.ErrMalformedPayload
	}
	return noticeInput{
		id: event.ID, subject: event.Subject, eventType: event.Type, time: event.Time.UTC(),
		family: countrypack.NoticePayoutAccountRequired, taxpayerReference: data.Taxpayer,
		forcedChannel: portalChannel, fields: map[string]string{noticeReferenceField: data.Account},
	}, nil
}

func payoutChangeNotice(event delivery.Event) (noticeInput, error) {
	var data struct {
		domain.PayloadSchema
		Account      string    `json:"account_reference"`
		Taxpayer     string    `json:"taxpayer_reference"`
		RegisteredAt time.Time `json:"registered_at"`
	}
	if json.Unmarshal(event.Data, &data) != nil ||
		data.PayloadSchema != domain.VersionOne("PayoutAccountChanged") ||
		data.Account != event.Subject || strings.TrimSpace(data.Taxpayer) == "" ||
		data.RegisteredAt.IsZero() || data.RegisteredAt.After(event.Time) {
		return noticeInput{}, domain.ErrMalformedPayload
	}
	return noticeInput{
		id: event.ID, subject: event.Subject, eventType: event.Type, time: event.Time.UTC(),
		family: countrypack.NoticePayoutAccountChanged, taxpayerReference: data.Taxpayer,
		contactCutoff: &data.RegisteredAt,
		fields:        map[string]string{noticeReferenceField: data.Account},
	}, nil
}
