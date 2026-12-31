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

	paymentReceiptedSchema      = "PaymentReceipted"
	refundSetOffNotifiedSchema  = "RefundSetOffNotified"
	refundSettledNotifiedSchema = "RefundSettledNotified"
	paymentReturnNotifiedSchema = "PaymentReturnNotified"
	noticeFieldClaimReference   = "claim_reference"
	noticeFieldPaymentReference = "payment_reference"
	noticeFieldRefundReference  = "refund_reference"
	noticeFieldApprovedAmount   = "approved_amount"
	noticeFieldNetResidual      = "net_residual"
	noticeFieldInterest         = "interest"
	noticeFieldVoucherNumber    = "voucher_number"
	noticeFieldAmountPaid       = "amount_paid"
	noticeFieldClass            = "class"
	noticeFieldSourceParty      = "source_party"
)

// IsPaymentNoticeFamily identifies pack templates served by Payments events.
func IsPaymentNoticeFamily(action string) bool {
	switch action {
	case countrypack.NoticePaymentReceipted, countrypack.NoticePayoutAccountChanged,
		countrypack.NoticePayoutAccountRequired, countrypack.NoticeRefundSetOffNotified,
		countrypack.NoticeRefundSettledNotified, countrypack.NoticePaymentReturnNotified:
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
	if input.id == "" {
		return nil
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
	case countrypack.NoticeRefundSetOffNotified:
		return paymentRefundSetOffNotice(event)
	case countrypack.NoticeRefundSettledNotified:
		return paymentRefundSettledNotice(event)
	case countrypack.NoticePaymentReturnNotified:
		return paymentReturnNotice(event)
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
			noticeFieldPaymentReference: data.PaymentReference,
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

type refundSetOffNoticePayload struct {
	domain.PayloadSchema
	ClaimReference    string `json:"claim_reference"`
	TaxpayerReference string `json:"taxpayer_reference"`
	RefundReference   string `json:"refund_reference"`
	NetResidual       string `json:"net_residual"`
	Interest          string `json:"interest"`
	VoucherNumber     string `json:"voucher_number"`
}

func paymentRefundSetOffNotice(event delivery.Event) (noticeInput, error) {
	var data refundSetOffNoticePayload
	if json.Unmarshal(event.Data, &data) != nil ||
		data.PayloadSchema != domain.VersionOne(refundSetOffNotifiedSchema) {
		return noticeInput{}, domain.ErrMalformedPayload
	}
	claim := strings.TrimSpace(data.ClaimReference)
	taxpayer := strings.TrimSpace(data.TaxpayerReference)
	refund := strings.TrimSpace(data.RefundReference)
	residual := strings.TrimSpace(data.NetResidual)
	interest := strings.TrimSpace(data.Interest)
	voucher := strings.TrimSpace(data.VoucherNumber)
	if claim == "" || claim != event.Subject || taxpayer == "" || refund == "" ||
		residual == "" || interest == "" || voucher == "" {
		return noticeInput{}, domain.ErrMalformedPayload
	}
	return noticeInput{
		id: event.ID, subject: event.Subject, eventType: event.Type, time: event.Time.UTC(),
		family: countrypack.NoticeRefundSetOffNotified, taxpayerReference: taxpayer,
		fields: map[string]string{
			noticeReferenceField:       claim,
			noticeFieldClaimReference:  claim,
			noticeFieldRefundReference: refund,
			noticeFieldNetResidual:     residual,
			noticeFieldInterest:        interest,
			noticeFieldVoucherNumber:   voucher,
		},
	}, nil
}

type refundSettledNoticePayload struct {
	domain.PayloadSchema
	ClaimReference    string `json:"claim_reference"`
	TaxpayerReference string `json:"taxpayer_reference"`
	RefundReference   string `json:"refund_reference"`
	ApprovedAmount    string `json:"approved_amount"`
	Interest          string `json:"interest"`
	AmountPaid        string `json:"amount_paid"`
}

func paymentRefundSettledNotice(event delivery.Event) (noticeInput, error) {
	var data refundSettledNoticePayload
	if json.Unmarshal(event.Data, &data) != nil ||
		data.PayloadSchema != domain.VersionOne(refundSettledNotifiedSchema) {
		return noticeInput{}, domain.ErrMalformedPayload
	}
	claim := strings.TrimSpace(data.ClaimReference)
	taxpayer := strings.TrimSpace(data.TaxpayerReference)
	refund := strings.TrimSpace(data.RefundReference)
	approved := strings.TrimSpace(data.ApprovedAmount)
	interest := strings.TrimSpace(data.Interest)
	paid := strings.TrimSpace(data.AmountPaid)
	if claim == "" || claim != event.Subject || taxpayer == "" || refund == "" ||
		approved == "" || interest == "" || paid == "" {
		return noticeInput{}, domain.ErrMalformedPayload
	}
	return noticeInput{
		id: event.ID, subject: event.Subject, eventType: event.Type, time: event.Time.UTC(),
		family: countrypack.NoticeRefundSettledNotified, taxpayerReference: taxpayer,
		fields: map[string]string{
			noticeReferenceField:       claim,
			noticeFieldClaimReference:  claim,
			noticeFieldRefundReference: refund,
			noticeFieldApprovedAmount:  approved,
			noticeFieldInterest:        interest,
			noticeFieldAmountPaid:      paid,
		},
	}, nil
}

type paymentReturnNoticePayload struct {
	domain.PayloadSchema
	PaymentReference      string `json:"payment_reference"`
	Class                 string `json:"class"`
	SourceParty           string `json:"source_party"`
	TaxpayerReference     string `json:"taxpayer_reference"`
	RegistrationReference string `json:"registration_reference"`
	AccountReference      string `json:"account_reference"`
}

func paymentReturnNotice(event delivery.Event) (noticeInput, error) {
	var data paymentReturnNoticePayload
	if json.Unmarshal(event.Data, &data) != nil ||
		data.PayloadSchema != domain.VersionOne(paymentReturnNotifiedSchema) {
		return noticeInput{}, domain.ErrMalformedPayload
	}
	payment := strings.TrimSpace(data.PaymentReference)
	class := strings.TrimSpace(data.Class)
	source := strings.TrimSpace(data.SourceParty)
	taxpayer := strings.TrimSpace(data.TaxpayerReference)
	registration := strings.TrimSpace(data.RegistrationReference)
	if payment == "" || payment != event.Subject || class == "" || source == "" {
		return noticeInput{}, domain.ErrMalformedPayload
	}
	if taxpayer == "" && registration == "" {
		// A return can be recorded before an owner is known; only notified
		// returns with an owner produce a notice.
		return noticeInput{}, nil
	}
	return noticeInput{
		id: event.ID, subject: event.Subject, eventType: event.Type, time: event.Time.UTC(),
		family: countrypack.NoticePaymentReturnNotified, taxpayerReference: taxpayer,
		registrationReference: registration,
		fields: map[string]string{
			noticeReferenceField:        payment,
			noticeFieldPaymentReference: payment,
			noticeFieldClass:            class,
			noticeFieldSourceParty:      source,
		},
	}, nil
}
