package registration

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// PenaltyNoticeFamily names the owner notice for a completed penalty journal.
const PenaltyNoticeFamily = "penalty_notice"

// ReceivePenaltyNotice handles only officer impositions on the shared charge
// stream. The owner and delivery channels come from the registry profile.
func (r *NoticeReceiver) ReceivePenaltyNotice(ctx context.Context, destination string, event delivery.Event) error {
	var data struct {
		domain.PayloadSchema
		Kind      string `json:"penalty_kind"`
		Taxpayer  string `json:"taxpayer_reference"`
		Liability string `json:"liability_reference"`
		Component string `json:"component"`
		Amount    string `json:"amount"`
		From      string `json:"covers_from"`
		To        string `json:"covers_to"`
	}
	if event.Source != "urn:civiclevy:accounting" || event.Type != "io.civiclevy.accounting.charge_posted" ||
		event.ID == "" || event.Time.IsZero() || json.Unmarshal(event.Data, &data) != nil || data.PayloadSchema != domain.VersionOne("ChargePosted") {
		return domain.ErrMalformedPayload
	}
	if data.Kind == "" && data.Taxpayer == "" {
		return nil
	}
	if data.Liability != event.Subject {
		return domain.ErrMalformedPayload
	}
	for _, field := range []string{data.Kind, data.Taxpayer, data.Liability, data.Component, data.Amount, data.From, data.To} {
		if strings.TrimSpace(field) == "" {
			return domain.ErrMalformedPayload
		}
	}
	return r.receive(ctx, destination, noticeInput{
		id: event.ID, subject: event.Subject, eventType: event.Type, time: event.Time.UTC(),
		family: PenaltyNoticeFamily, taxpayerReference: data.Taxpayer,
		fields: map[string]string{noticeReferenceField: data.Liability, fieldKind: strings.ReplaceAll(data.Kind, "_", " "),
			"amount": data.Amount, "component": data.Component, noticeFieldCurrency: r.pack.Currency,
			noticeFieldStart: data.From, noticeFieldEnd: data.To},
	})
}
