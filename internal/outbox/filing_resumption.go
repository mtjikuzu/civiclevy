package outbox

import (
	"fmt"
	"time"
)

// FilingResumption is the parsed filing resumption event consumed by Filing.
// The effective date is the first period from which filing resumes.
type FilingResumption struct {
	EventID          string
	Subject          string
	Registration     string
	TaxType          string
	EffectiveDate    string
	RequestReference string
	Time             time.Time
}

func validFilingResumptionDay(day string) bool {
	parsed, err := time.Parse("2006-01-02", day)
	return err == nil && parsed.Format("2006-01-02") == day
}

// ReadFilingResumption validates and decodes one stored filing resumption
// event produced by the approved tax type reactivation.
func ReadFilingResumption(event Event) (FilingResumption, error) {
	if event.ID == "" {
		return FilingResumption{}, fmt.Errorf("invalid filing resumption event: missing event id")
	}
	if event.Type != EventType(ActionFilingResumption) {
		return FilingResumption{}, fmt.Errorf("invalid filing resumption event %s: unexpected type %q",
			event.ID, event.Type)
	}
	data, err := event.CanonicalData()
	if err != nil {
		return FilingResumption{}, err
	}
	if data.Action != ActionFilingResumption || data.RegistrationReference == "" ||
		data.TaxType == "" || data.EffectiveDate == "" || data.Revision < 1 {
		return FilingResumption{}, fmt.Errorf("invalid filing resumption event %s: missing resumption fields",
			event.ID)
	}
	if !validFilingResumptionDay(data.EffectiveDate) {
		return FilingResumption{}, fmt.Errorf("invalid filing resumption event %s: invalid effective date %q",
			event.ID, data.EffectiveDate)
	}
	return FilingResumption{
		EventID:          event.ID,
		Subject:          event.Subject,
		Registration:     data.RegistrationReference,
		TaxType:          data.TaxType,
		EffectiveDate:    data.EffectiveDate,
		RequestReference: data.RequestReference,
		Time:             event.Time.UTC(),
	}, nil
}
