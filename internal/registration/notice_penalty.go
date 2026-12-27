package registration

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// IsChargeNoticeFamily identifies pack templates served by charge_posted.
func IsChargeNoticeFamily(action string) bool {
	switch action {
	case countrypack.NoticePenalty, countrypack.NoticeInterest, countrypack.NoticePenaltyCorrection:
		return true
	default:
		return false
	}
}

type chargeNotice struct {
	domain.PayloadSchema
	Kind        string `json:"penalty_kind"`
	Taxpayer    string `json:"taxpayer_reference"`
	Liability   string `json:"liability_reference"`
	Component   string `json:"component"`
	Amount      string `json:"amount"`
	InterestDue string `json:"interest_due"`
	From        string `json:"covers_from"`
	To          string `json:"covers_to"`
}

// ReceiveChargeNotice uses the same owner lookup and durable receipt as Filing.
func (r *NoticeReceiver) ReceiveChargeNotice(ctx context.Context, destination string, event delivery.Event) error {
	var data chargeNotice
	if event.Source != "urn:civiclevy:accounting" || event.Type != "io.civiclevy.accounting.charge_posted" ||
		event.ID == "" || event.Time.IsZero() || json.Unmarshal(event.Data, &data) != nil || data.PayloadSchema != domain.VersionOne("ChargePosted") {
		return domain.ErrMalformedPayload
	}
	// Reporting-only charges, including earlier automatic postings, have no notice fields.
	if data.Taxpayer == "" && data.Kind == "" && data.InterestDue == "" {
		return nil
	}
	if data.Liability != event.Subject || !data.valid(r.pack.FractionalDigits) {
		return domain.ErrMalformedPayload
	}
	family, amount := data.notice(r.pack.Accounting.Interest.Cadence)
	if family == "" {
		return nil
	}
	return r.receive(ctx, destination, noticeInput{
		id: event.ID, subject: event.Subject, eventType: event.Type, time: event.Time.UTC(),
		family: family, taxpayerReference: data.Taxpayer,
		fields: map[string]string{noticeReferenceField: data.Liability, fieldKind: strings.ReplaceAll(data.Kind, "_", " "),
			"amount": amount, "component": data.Component, noticeFieldCurrency: r.pack.Currency,
			noticeFieldStart: data.From, noticeFieldEnd: data.To},
	})
}

func (d chargeNotice) valid(scale int) bool {
	for _, field := range []string{d.Taxpayer, d.Liability, d.Component} {
		if strings.TrimSpace(field) == "" {
			return false
		}
	}
	if _, minor, err := domain.ParseMoneyInput(strings.TrimPrefix(d.Amount, "-"), scale); err != nil || minor == 0 {
		return false
	}
	if d.Component == "INTRES" {
		_, due, err := domain.ParseMoneyInput(d.InterestDue, scale)
		if err != nil || due == 0 || d.Kind != "" || strings.HasPrefix(d.Amount, "-") {
			return false
		}
	} else if strings.TrimSpace(d.Kind) == "" || d.InterestDue != "" {
		return false
	}
	_, startErr := time.Parse(time.DateOnly, d.From)
	_, endErr := time.Parse(time.DateOnly, d.To)
	return startErr == nil && endErr == nil && d.From <= d.To
}

func (d chargeNotice) notice(cadence string) (string, string) {
	if d.Kind != "" {
		if amount, negative := strings.CutPrefix(d.Amount, "-"); negative {
			return countrypack.NoticePenaltyCorrection, amount
		}
		return countrypack.NoticePenalty, d.Amount
	}
	through, _ := time.Parse(time.DateOnly, d.To)
	if cadence == countrypack.FrequencyMonthly && through.AddDate(0, 0, 1).Day() != 1 {
		return "", ""
	}
	return countrypack.NoticeInterest, d.InterestDue
}
