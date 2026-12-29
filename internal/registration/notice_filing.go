package registration

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	filingNoticeSource     = "urn:civiclevy:filing"
	filingNoticeTypePrefix = "io.civiclevy.filing."
)

const (
	noticeFieldDueDate          = "due_date"
	noticeFieldVersion          = "version"
	noticeFieldCurrency         = "currency"
	noticeFieldReceiptReference = "receipt_reference"
)

// SendEvent applies one Filing outbox event. The event carries the family's
// identifiers and facts only; the receiver adds masked contact details from
// the taxpayer's registry profile while rendering the pack template.
func (r *NoticeReceiver) SendEvent(ctx context.Context, destination string, event delivery.Event) error {
	input, err := r.filingNoticeInput(event)
	if err != nil {
		return err
	}
	return r.receive(ctx, destination, input)
}

func (r *NoticeReceiver) filingNoticeInput(event delivery.Event) (noticeInput, error) {
	if event.ID == "" || event.Time.IsZero() || event.Source != filingNoticeSource ||
		event.Action == "" || event.Type != filingNoticeTypePrefix+event.Action {
		return noticeInput{}, fmt.Errorf("invalid owner notice event")
	}
	if _, ok := r.pack.Notices[event.Action]; !ok {
		return noticeInput{}, fmt.Errorf("invalid owner notice event")
	}
	fields, err := decodeFilingNoticeFields(event.Data)
	if err != nil {
		return noticeInput{}, err
	}
	if err := validateFilingNoticeFields(event.Action, fields); err != nil {
		return noticeInput{}, err
	}
	if fields[noticeReferenceField] == "" {
		fields[noticeReferenceField] = fields[noticeFieldReceiptReference]
	}
	if fields["period"] == "" {
		fields["period"] = fields["period_start"] + " to " + fields["period_end"]
	}
	return noticeInput{
		id: event.ID, subject: event.Subject, eventType: event.Type,
		family: event.Action, time: event.Time.UTC(),
		noticeNumber:          fields["notice_number"],
		taxpayerReference:     fields["taxpayer_reference"],
		registrationReference: fields["registration_reference"],
		fields:                fields,
	}, nil
}

func decodeFilingNoticeFields(raw json.RawMessage) (map[string]string, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, fmt.Errorf("%w: decode Filing notice payload: %w",
			domain.ErrMalformedPayload, err)
	}
	if object == nil {
		return nil, fmt.Errorf("%w: Filing notice payload must be an object",
			domain.ErrMalformedPayload)
	}
	schemaID, ok := noticeStringField(object["schema_id"])
	if !ok || schemaID == "" {
		return nil, fmt.Errorf("%w: Filing notice payload without schema id",
			domain.ErrMalformedPayload)
	}
	var schemaVersion int
	if err := json.Unmarshal(object["schema_version"], &schemaVersion); err != nil {
		return nil, fmt.Errorf("%w: Filing notice payload schema version",
			domain.ErrMalformedPayload)
	}
	if schemaVersion != 1 {
		return nil, fmt.Errorf("%w: Filing notice schema %s version %d",
			domain.ErrUnknownVersion, schemaID, schemaVersion)
	}
	fields := make(map[string]string, len(object))
	for key, value := range object {
		if key == "schema_id" || key == "schema_version" {
			continue
		}
		if text, ok := noticeStringField(value); ok {
			fields[key] = text
		}
	}
	return fields, nil
}

func noticeStringField(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", false
	}
	if raw[0] == '"' {
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return "", false
		}
		return value, true
	}
	switch raw[0] {
	case '{', '[':
		return "", false
	default:
		return string(raw), true
	}
}

func validateFilingNoticeFields(action string, fields map[string]string) error {
	for _, name := range []string{
		"notice_number", "taxpayer_reference", "obligation", "return_type",
		noticeFieldStart, noticeFieldEnd,
	} {
		if strings.TrimSpace(fields[name]) == "" {
			return fmt.Errorf("%w: Filing %s notice missing %s",
				domain.ErrMalformedPayload, action, name)
		}
	}
	for _, name := range filingNoticeRequiredFields[action] {
		if strings.TrimSpace(fields[name]) == "" {
			return fmt.Errorf("%w: Filing %s notice missing %s",
				domain.ErrMalformedPayload, action, name)
		}
	}
	if action == "filing_reminder" {
		for _, name := range []string{noticeFieldDueDate, "offset_days", "step"} {
			if strings.TrimSpace(fields[name]) == "" {
				return fmt.Errorf("%w: Filing %s notice missing %s",
					domain.ErrMalformedPayload, action, name)
			}
		}
	}
	return nil
}

var filingNoticeRequiredFields = map[string][]string{
	"filing_receipt":                  {noticeFieldReceiptReference},
	"filing_assessment_notice":        {"declared_tax_due", "assessed_tax_due", noticeFieldDueDate, noticeFieldVersion},
	"filing_deemed_assessment_notice": {"assessed_tax_due", noticeFieldDueDate, noticeFieldVersion},
	"filing_missing_return_notice":    {noticeFieldReceiptReference},
	"filing_rejection_notice":         {noticeFieldVersion, balanceReasonField},
	"filing_revision_notice":          {noticeFieldVersion, "prior_version", noticeFieldCurrency, "change_summary"},
	"filing_cancellation_notice":      {noticeFieldVersion},
	"filing_correction_appendix":      {"assessment_notice_number", "corrections", noticeFieldVersion},
}
