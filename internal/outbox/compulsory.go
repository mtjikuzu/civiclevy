package outbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	fieldEffectiveDate = "effective_date"
	// ActionCompulsoryRegistrationNotice queues the formal notice delivered to
	// the owner of a taxpayer registered or extended by compulsory order.
	ActionCompulsoryRegistrationNotice = "compulsory_registration_notice"
	// ActionFilingRegistrationStart queues the approved statutory start date
	// for upstream modules such as Filing.
	ActionFilingRegistrationStart = "filing_registration_start"
)

// CompulsoryRegistrationNotice is one formal notice queued for the owner when
// a compulsory registration is approved.
type CompulsoryRegistrationNotice struct {
	Request           string
	Registration      string
	Taxpayer          string
	Owner             string
	Recipient         string
	TaxType           string
	Outcome           string
	EffectiveDate     string
	Source            string
	EvidenceReference string
	TIN               string
	Actor             string
	Office            string
	RequestID         string
	Time              time.Time
}

// CompulsoryRegistrationNoticeEventID derives the stable event id for one
// compulsory registration notice. Repeating or racing the approval converges
// on one stored notice.
func CompulsoryRegistrationNoticeEventID(request string) string {
	sum := sha256.Sum256([]byte("compulsory-notice|" + request))
	return "cnotice-" + hex.EncodeToString(sum[:])
}

func validOutboxDay(day string) bool {
	parsed, err := time.Parse("2006-01-02", day)
	return err == nil && parsed.Format("2006-01-02") == day
}

// AppendCompulsoryRegistrationNotice appends one formal owner notice event
// idempotently through db, which may be a pool or a transaction.
func AppendCompulsoryRegistrationNotice(ctx context.Context, db store.DBTX,
	n CompulsoryRegistrationNotice) (Event, error) {
	if n.Request == "" || n.Recipient == "" || n.TaxType == "" || n.Outcome == "" ||
		!validOutboxDay(n.EffectiveDate) || n.Time.IsZero() {
		return Event{}, fmt.Errorf("invalid compulsory registration notice for request %q", n.Request)
	}
	event := Event{
		SpecVersion: SpecVersion,
		ID:          CompulsoryRegistrationNoticeEventID(n.Request),
		Source:      Source,
		Type:        EventType(ActionCompulsoryRegistrationNotice),
		Subject:     "compulsory-registration:" + n.Request,
		Time:        n.Time.UTC(),
		Sequence:    1,
		Data: TransitionData{
			SchemaID:              transitionSchema,
			SchemaVersion:         1,
			Target:                n.Request,
			TargetKind:            "compulsory-registration",
			Revision:              1,
			Action:                ActionCompulsoryRegistrationNotice,
			PreviousState:         "submitted",
			NextState:             n.Outcome,
			ChangedFields:         []string{"state", fieldEffectiveDate},
			Actor:                 n.Actor,
			Office:                n.Office,
			Reason:                n.Source,
			Purpose:               "compulsory_registration",
			BasisReference:        n.EvidenceReference,
			CorrelationReference:  n.RequestID,
			Recipient:             n.Recipient,
			RequestReference:      n.Request,
			RegistrationReference: n.Registration,
			TaxpayerReference:     n.Taxpayer,
			TIN:                   n.TIN,
			TaxType:               n.TaxType,
			EffectiveDate:         n.EffectiveDate,
		},
	}
	if err := writeEvent(ctx, db, event, 1, true); err != nil {
		return Event{}, err
	}
	return event, nil
}

// FilingRegistrationStartNotice is the approved statutory start date queued
// to Filing for one registration.
type FilingRegistrationStartNotice struct {
	Mandatory       bool
	OrdinaryIncome  bool
	Application     string
	Registration    string
	Taxpayer        string
	TaxType         string
	FilingCadence   string
	FiscalYearStart string
	EffectiveDate   string
	Source          string
	TIN             string
	Actor           string
	Office          string
	RequestID       string
	Time            time.Time
}

// FilingRegistrationStart is the parsed start date consumed by Filing.
type FilingRegistrationStart struct {
	EventID         string
	Subject         string
	Application     string
	Registration    string
	Taxpayer        string
	TaxType         string
	FilingCadence   string
	FiscalYearStart string
	EffectiveDate   string
	TIN             string
	Time            time.Time
}

// FilingRegistrationStartEventID derives the stable event id for one approved
// registration start date so approval and delivery retries converge.
func FilingRegistrationStartEventID(registration, effectiveDate string) string {
	sum := sha256.Sum256([]byte("filing-registration-start|" + registration + "|" + effectiveDate))
	return "fstart-" + hex.EncodeToString(sum[:])
}

// AppendFilingRegistrationStart appends the approved statutory start event
// idempotently through db, which may be a pool or a transaction.
func AppendFilingRegistrationStart(ctx context.Context, db store.DBTX,
	n FilingRegistrationStartNotice) (Event, error) {
	if n.Registration == "" || n.Taxpayer == "" || n.TaxType == "" ||
		!validFilingStart(n.EffectiveDate, n.FiscalYearStart) || n.Time.IsZero() {
		return Event{}, fmt.Errorf("invalid filing registration start for registration %q", n.Registration)
	}
	purpose := "compulsory_registration"
	if n.Mandatory {
		purpose = "mandatory_registration"
	} else if n.OrdinaryIncome {
		purpose = "income_registration"
	}
	event := Event{
		SpecVersion: SpecVersion,
		ID:          FilingRegistrationStartEventID(n.Registration, n.EffectiveDate),
		Source:      Source,
		Type:        EventType(ActionFilingRegistrationStart),
		Subject:     "filing-registration:" + n.Registration,
		Time:        n.Time.UTC(),
		Sequence:    1,
		Data: TransitionData{
			SchemaID:              transitionSchema,
			SchemaVersion:         1,
			Target:                n.Taxpayer,
			TargetKind:            targetKindTaxpayer,
			Revision:              1,
			Action:                ActionFilingRegistrationStart,
			PreviousState:         "pending",
			NextState:             "scheduled",
			ChangedFields:         []string{fieldEffectiveDate},
			Actor:                 n.Actor,
			Office:                n.Office,
			Reason:                n.Source,
			Purpose:               purpose,
			Destination:           DestinationFiling,
			CorrelationReference:  n.RequestID,
			RequestReference:      n.Application,
			RegistrationReference: n.Registration,
			TaxpayerReference:     n.Taxpayer,
			TIN:                   n.TIN,
			TaxType:               n.TaxType,
			EffectiveDate:         n.EffectiveDate,
			FilingCadence:         n.FilingCadence,
			FiscalYearStart:       n.FiscalYearStart,
		},
	}
	if err := writeEvent(ctx, db, event, 1, true); err != nil {
		return Event{}, err
	}
	return event, nil
}

func validFilingStart(day, fiscal string) bool {
	return validOutboxDay(day) && (fiscal == "" || (validOutboxDay(fiscal) && fiscal <= day))
}

// ReadFilingRegistrationStart validates and decodes one stored filing
// registration start event.
func ReadFilingRegistrationStart(event Event) (FilingRegistrationStart, error) {
	data, err := event.CanonicalData()
	if err != nil {
		return FilingRegistrationStart{}, err
	}
	if event.ID == "" || event.Type != EventType(ActionFilingRegistrationStart) {
		return FilingRegistrationStart{}, fmt.Errorf("invalid filing registration start event %q", event.ID)
	}
	if data.Action != ActionFilingRegistrationStart || data.RegistrationReference == "" ||
		data.TaxpayerReference == "" || data.TaxType == "" || data.EffectiveDate == "" {
		return FilingRegistrationStart{}, fmt.Errorf("invalid filing registration start event %s: missing fields", event.ID)
	}
	if !validFilingStart(data.EffectiveDate, data.FiscalYearStart) {
		return FilingRegistrationStart{}, fmt.Errorf("invalid filing registration start event %s: invalid date %q",
			event.ID, data.EffectiveDate)
	}
	return FilingRegistrationStart{
		EventID:         event.ID,
		Subject:         event.Subject,
		Application:     data.RequestReference,
		Registration:    data.RegistrationReference,
		Taxpayer:        data.TaxpayerReference,
		TaxType:         data.TaxType,
		EffectiveDate:   data.EffectiveDate,
		FilingCadence:   data.FilingCadence,
		FiscalYearStart: data.FiscalYearStart,
		TIN:             data.TIN,
		Time:            event.Time.UTC(),
	}, nil
}
