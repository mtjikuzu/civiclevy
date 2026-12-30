package payments

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type paymentReversedPayload struct {
	domain.PayloadSchema
	PaymentReference string `json:"payment_reference"`
	Class            string `json:"class"`
	PenaltyAmount    string `json:"penalty_amount"`
	JournalReference string `json:"journal_reference"`
}

func decodePaymentReversed(event delivery.Event) (paymentReversedEvent, error) {
	var payload paymentReversedPayload
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return paymentReversedEvent{}, fmt.Errorf("%w: decode %s: %w",
			domain.ErrMalformedPayload, PaymentReversedAction, err)
	}
	if err := checkAnswerSchema(payload.SchemaID, payload.SchemaVersion, PaymentReversedSchema); err != nil {
		return paymentReversedEvent{}, err
	}
	reference := strings.TrimSpace(payload.PaymentReference)
	if reference == "" || reference != event.Subject ||
		strings.TrimSpace(payload.Class) == "" || strings.TrimSpace(payload.JournalReference) == "" {
		return paymentReversedEvent{}, malformed("incomplete %s payload", PaymentReversedAction)
	}
	return paymentReversedEvent{
		PaymentReference: reference, Class: strings.TrimSpace(payload.Class),
		JournalReference: strings.TrimSpace(payload.JournalReference),
	}, nil
}
