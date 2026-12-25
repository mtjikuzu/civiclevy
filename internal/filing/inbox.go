package filing

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Destination is the registry dispatcher destination that delivers the
// registry facts Filing consumes.
const Destination = "filing"

// CloudEvents types of the registry fact events Filing subscribes to.
const (
	EventTypeFilingRegistrationStart     = "io.civiclevy.registry.filing_registration_start"
	EventTypeTypeRegistrationActivated   = "io.civiclevy.registry.type_registration_activated"
	EventTypeTypeRegistrationSuspended   = "io.civiclevy.registry.type_registration_suspended"
	EventTypeTypeRegistrationReactivated = "io.civiclevy.registry.type_registration_reactivated"
	EventTypeTypeStatusProposed          = "io.civiclevy.registry.type_status_proposed"
	EventTypeTaxpayerStatusProposed      = "io.civiclevy.registry.taxpayer_status_proposed"
	EventTypeTypeRegistrationClosed      = "io.civiclevy.registry.type_registration_closed"
	EventTypeTaxpayerDeregistered        = "io.civiclevy.registry.taxpayer_deregistered"
	EventTypeTaxpayerDeceased            = "io.civiclevy.registry.taxpayer_deceased"
	EventTypeTypeStatusRejected          = "io.civiclevy.registry.type_status_rejected"
	EventTypeTypeStatusCancelled         = "io.civiclevy.registry.type_status_cancelled"
	EventTypeTaxpayerStatusRejected      = "io.civiclevy.registry.taxpayer_status_rejected"
	EventTypeTaxpayerStatusWithdrawn     = "io.civiclevy.registry.taxpayer_status_withdrawn"
	EventTypeSuspensionExecuted          = "io.civiclevy.registry.suspension_executed"
	EventTypeTaxpayerSuspended           = "io.civiclevy.registry.taxpayer_suspended"
	EventTypeTaxpayerDormant             = "io.civiclevy.registry.taxpayer_dormant"
	EventTypeTaxpayerReactivated         = "io.civiclevy.registry.taxpayer_reactivated"
	EventTypeAccreditationSuspended      = "io.civiclevy.registry.accreditation_exemption_suspended" //nolint:gosec // event type name, not a credential
	EventTypeAccreditationStatusApproved = "io.civiclevy.registry.accreditation_status_approved"     //nolint:gosec // event type name, not a credential
	EventTypeAccreditationRenewal        = "io.civiclevy.registry.accreditation_renewal_approved"    //nolint:gosec // event type name, not a credential
	EventTypeAccreditationExtension      = "io.civiclevy.registry.accreditation_extension_approved"  //nolint:gosec // event type name, not a credential
	EventTypeAccountBound                = "io.civiclevy.registry.account_bound"
	EventTypeDetailsApproved             = "io.civiclevy.registry.details_approved"
	EventTypeOfficeAssigned              = "io.civiclevy.registry.office_assigned"
	EventTypeTransferAccepted            = "io.civiclevy.registry.transfer_accepted"
	EventTypeSegmentationRecorded        = "io.civiclevy.registry.segmentation_recorded"
	EventTypeAnnualSegmentation          = "io.civiclevy.registry.annual_segmentation"
	EventTypeTransferSegmentChanged      = "io.civiclevy.registry.transfer_segment_changed"
	EventTypeFrequencyApprove            = "io.civiclevy.registry.frequency_approve"
)

const (
	registryEventPrefix      = "io.civiclevy.registry."
	accreditationEventPrefix = registryEventPrefix + "accreditation_"
	transitionSchema         = "TransitionData"
)

// IsAccreditationEventType reports whether eventType is one of the registry's
// accreditation lifecycle facts.
func IsAccreditationEventType(eventType string) bool {
	return strings.HasPrefix(eventType, accreditationEventPrefix) &&
		len(eventType) > len(accreditationEventPrefix)
}

// Event is the transport-neutral registry event delivered to Filing's inbox.
type Event struct {
	ID      string
	Source  string
	Type    string
	Subject string
	Time    time.Time
	Data    json.RawMessage
}

// InboxStore is the Filing store capability the inbox needs: a transaction
// whose callback commits or rolls back with the inbox record.
type InboxStore interface {
	WithTx(ctx context.Context, fn func(context.Context, pgx.Tx) error) error
}

// InboxApply applies a newly recorded inbox event inside the same Filing
// transaction. Returning an error rolls back both the change and the inbox
// record; at this stage the default apply records the event only.
type InboxApply func(ctx context.Context, tx pgx.Tx, event Event) error

// InboxOption configures an Inbox.
type InboxOption func(*Inbox)

// WithInboxApply installs the apply callback invoked once per newly recorded
// event.
func WithInboxApply(apply InboxApply) InboxOption {
	return func(i *Inbox) {
		i.apply = apply
	}
}

// Inbox is Filing's idempotent receiver for subscribed registry events. It
// records each event once in filing.inbox_event in the transaction that
// applies it.
type Inbox struct {
	store InboxStore
	clock clock.Clock
	apply InboxApply
}

// NewInbox builds a Filing inbox backed by st and c.
func NewInbox(st InboxStore, c clock.Clock, opts ...InboxOption) *Inbox {
	if c == nil {
		c = clock.RealClock{}
	}
	i := &Inbox{store: st, clock: c}
	for _, opt := range opts {
		opt(i)
	}
	return i
}

// Receive validates and applies one registry event delivery at most once per
// source and event id. A redelivery of an already recorded event succeeds
// without invoking the apply callback again.
func (i *Inbox) Receive(ctx context.Context, destination string, event Event) error {
	if err := validateDelivery(destination, event); err != nil {
		return err
	}
	if i == nil || i.store == nil {
		return fmt.Errorf("filing inbox store unavailable")
	}
	now := i.clock.Now().UTC()
	var rejected error
	err := i.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		applied, err := recordInboxEvent(ctx, tx, event, now)
		if err != nil || !applied || i.apply == nil {
			return err
		}
		applyErr := i.apply(ctx, tx, event)
		if applyErr == nil {
			return nil
		}
		if !commitsRejection(applyErr) {
			return applyErr
		}
		// Keep the durable side effect, such as marking a stale view, while
		// leaving the event unconsumed so delivery retries and dead-letters it.
		if err := dropInboxEvent(ctx, tx, event); err != nil {
			return err
		}
		rejected = applyErr
		return nil
	})
	if err != nil {
		return fmt.Errorf("receive event %s: %w", event.ID, err)
	}
	if rejected != nil {
		return fmt.Errorf("receive event %s: %w", event.ID, rejected)
	}
	return nil
}

func recordInboxEvent(ctx context.Context, tx pgx.Tx, event Event, now time.Time) (bool, error) {
	tag, err := tx.Exec(ctx,
		`INSERT INTO inbox_event (source, event_id, type, subject, applied_at)
		 VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (source, event_id) DO NOTHING`,
		event.Source, event.ID, event.Type, event.Subject, now,
	)
	if err != nil {
		return false, fmt.Errorf("record inbox event: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func dropInboxEvent(ctx context.Context, tx pgx.Tx, event Event) error {
	if _, err := tx.Exec(ctx,
		`DELETE FROM inbox_event WHERE source = $1 AND event_id = $2`,
		event.Source, event.ID); err != nil {
		return fmt.Errorf("drop rejected inbox event: %w", err)
	}
	return nil
}

// commitRejection is implemented by apply errors whose transaction carries a
// durable refusal effect that must commit while the event stays unconsumed.
type commitRejection interface {
	commitRejection() bool
}

func commitsRejection(err error) bool {
	for err != nil {
		rejected, ok := err.(commitRejection)
		if ok && rejected.commitRejection() {
			return true
		}
		unwrapper, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = unwrapper.Unwrap()
	}
	return false
}

func validateDelivery(destination string, event Event) error {
	if destination != "" && destination != Destination {
		return fmt.Errorf("filing inbox received delivery for destination %q", destination)
	}
	if isEnforcementDelivery(event) {
		return validateEnforcementDelivery(event)
	}
	if isAccountingDelivery(event) {
		return validateAccountingDelivery(event)
	}
	payload, err := decodeInboxEvent(event)
	if err != nil {
		return err
	}
	return validateInboxEvent(event, payload)
}

type inboxPayload struct {
	SchemaID                string        `json:"schema_id"`
	SchemaVersion           int           `json:"schema_version"`
	Action                  string        `json:"action"`
	PreviousState           string        `json:"previous_state"`
	NextState               string        `json:"next_state"`
	Target                  string        `json:"target"`
	Actor                   string        `json:"actor"`
	Revision                int           `json:"revision"`
	ChangedFields           []string      `json:"changed_fields"`
	RegistrationReference   string        `json:"registration_reference"`
	TaxpayerReference       string        `json:"taxpayer_reference"`
	OwnerPrincipal          string        `json:"owner_principal"`
	TaxType                 string        `json:"tax_type"`
	EffectiveDate           string        `json:"effective_date"`
	FilingCadence           string        `json:"filing_cadence"`
	Office                  string        `json:"office"`
	Segment                 string        `json:"segment"`
	PreviousSegment         string        `json:"previous_segment"`
	FiscalYearStart         string        `json:"fiscal_year_start"`
	PreviousYearEnd         string        `json:"previous_year_end"`
	NewYearEnd              string        `json:"new_year_end"`
	TaxpayerRevision        int           `json:"taxpayer_revision"`
	OrderingKey             string        `json:"ordering_key"`
	DetailChange            *detailChange `json:"detail_change"`
	Actions                 []string      `json:"actions"`
	ClientReference         string        `json:"client_reference"`
	MandateReference        string        `json:"mandate_reference"`
	RepresentativePrincipal string        `json:"representative_principal"`
	RepresentativeReference string        `json:"representative_reference"`
	State                   string        `json:"state"`
	TaxTypes                []string      `json:"tax_types"`
	ValidFrom               string        `json:"valid_from"`
	ValidUntil              string        `json:"valid_until"`
}

type detailChange struct {
	EffectiveDate   string `json:"effective_date"`
	Version         int    `json:"version"`
	CorrectsVersion int    `json:"corrects_version"`
}

func decodeInboxEvent(event Event) (inboxPayload, error) {
	var payload inboxPayload
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return inboxPayload{}, malformed("decode event payload: %v", err)
	}
	schema := domain.PayloadSchema{SchemaID: payload.SchemaID, SchemaVersion: payload.SchemaVersion}
	if err := schema.CheckSchema(transitionSchema); err != nil {
		return inboxPayload{}, fmt.Errorf("%w: schema %q version %d", err, payload.SchemaID, payload.SchemaVersion)
	}
	return payload, nil
}

func validateInboxEvent(event Event, payload inboxPayload) error {
	if err := validateInboxEnvelope(event, payload); err != nil {
		return err
	}
	if IsAccreditationEventType(event.Type) {
		return validateAccreditationEvent(payload)
	}
	return validateInboxPayload(event, payload)
}

func validateInboxEnvelope(event Event, payload inboxPayload) error {
	if event.ID == "" {
		return malformed("missing event id")
	}
	if !subscribed(event.Type) {
		return malformed("unsupported event type %q", event.Type)
	}
	if payload.Action == "" || payload.Target == "" || payload.Revision < 1 || payload.ChangedFields == nil {
		return malformed("missing transition fields")
	}
	if event.Type != registryEventPrefix+payload.Action {
		return malformed("event type %q does not match action %q", event.Type, payload.Action)
	}
	return nil
}

func validateInboxPayload(event Event, payload inboxPayload) error {
	if IsMandateEventType(event.Type) {
		return validateMandateInboxEvent(event, payload)
	}
	switch event.Type {
	case EventTypeFilingRegistrationStart:
		return validateFilingStart(payload)
	case EventTypeTypeRegistrationActivated, EventTypeAccountBound:
		return nil
	case EventTypeFrequencyApprove:
		return validateFrequencyChangeEvent(payload)
	case EventTypeSuspensionExecuted, EventTypeTypeRegistrationSuspended,
		EventTypeTypeRegistrationReactivated, EventTypeTypeStatusProposed,
		EventTypeTypeStatusRejected, EventTypeTypeStatusCancelled,
		EventTypeTypeRegistrationClosed:
		return validateRegistrationLifecycleEvent(payload)
	case EventTypeTaxpayerSuspended, EventTypeTaxpayerDormant,
		EventTypeTaxpayerReactivated, EventTypeTaxpayerStatusProposed,
		EventTypeTaxpayerStatusRejected, EventTypeTaxpayerStatusWithdrawn,
		EventTypeTaxpayerDeregistered, EventTypeTaxpayerDeceased:
		return validateTaxpayerLifecycleEvent(payload)
	case EventTypeDetailsApproved:
		return validateDetailsApproved(event, payload)
	case EventTypeOfficeAssigned, EventTypeTransferAccepted,
		EventTypeSegmentationRecorded, EventTypeAnnualSegmentation,
		EventTypeTransferSegmentChanged:
		return validateAssignmentEvent(payload)
	case EventTypeYearEndChange:
		return validateYearEndEvent(payload)
	default:
		return malformed("unsupported event type %q", event.Type)
	}
}

func validateAccreditationEvent(payload inboxPayload) error {
	if !validDay(payload.EffectiveDate) {
		return malformed("accreditation event is missing a valid effective date")
	}
	if payload.RegistrationReference == "" && payload.TaxpayerReference == "" {
		return malformed("accreditation event is missing a registration or taxpayer reference")
	}
	return nil
}

func validateFrequencyChangeEvent(payload inboxPayload) error {
	if payload.RegistrationReference == "" || !validDay(payload.EffectiveDate) {
		return malformed("frequency change event is missing a registration reference or effective date")
	}
	if payload.FilingCadence == "" {
		return malformed("frequency change event is missing its filing cadence")
	}
	if _, ok := countrypack.CadenceMonths(payload.FilingCadence); !ok {
		return malformed("frequency change event has unknown filing cadence %q", payload.FilingCadence)
	}
	return nil
}

func validateYearEndEvent(payload inboxPayload) error {
	if payload.TaxpayerReference == "" {
		return malformed("year end change is missing a taxpayer reference")
	}
	if !validYearEnd(payload.PreviousYearEnd) || !validYearEnd(payload.NewYearEnd) {
		return malformed("year end change has invalid year end dates")
	}
	if payload.EffectiveDate != "" && !validDay(payload.EffectiveDate) {
		return malformed("year end change has an invalid effective date")
	}
	if payload.TaxpayerRevision < 0 {
		return malformed("year end change has an invalid taxpayer revision")
	}
	return nil
}

func validateRegistrationLifecycleEvent(payload inboxPayload) error {
	if payload.RegistrationReference == "" || !validDay(payload.EffectiveDate) {
		return malformed("registration lifecycle event is missing a registration reference or effective date")
	}
	return nil
}

func validateTaxpayerLifecycleEvent(payload inboxPayload) error {
	if payload.TaxpayerReference == "" || !validDay(payload.EffectiveDate) {
		return malformed("taxpayer lifecycle event is missing a taxpayer reference or effective date")
	}
	return nil
}

func validateFilingStart(payload inboxPayload) error {
	if payload.RegistrationReference == "" || payload.TaxpayerReference == "" ||
		payload.TaxType == "" || !validDay(payload.EffectiveDate) {
		return malformed("filing registration start is missing required fields or a valid effective date")
	}
	if payload.FiscalYearStart != "" &&
		(!validDay(payload.FiscalYearStart) || payload.FiscalYearStart > payload.EffectiveDate) {
		return malformed("invalid fiscal year start %q", payload.FiscalYearStart)
	}
	return nil
}

func validateAssignmentEvent(payload inboxPayload) error {
	if !validDay(payload.EffectiveDate) {
		return malformed("assignment event is missing a valid effective date")
	}
	if payload.Office == "" && payload.Segment == "" {
		return malformed("assignment event carries neither an office nor a segment")
	}
	switch payload.Action {
	case "office_assigned", "transfer_accepted":
		if payload.Office == "" {
			return malformed("%s event is missing the assigned office", payload.Action)
		}
	case "segmentation_recorded", "annual_segmentation", "transfer_segment_changed":
		if payload.Segment == "" {
			return malformed("%s event is missing the segment", payload.Action)
		}
	}
	return nil
}

func validateDetailsApproved(event Event, payload inboxPayload) error {
	if payload.RegistrationReference == "" || payload.OrderingKey == "" ||
		payload.DetailChange == nil || !validDetailChange(payload.DetailChange) {
		return malformed("details approval is missing required detail change fields")
	}
	if event.Subject != payload.Target || payload.RegistrationReference != payload.Target ||
		payload.OrderingKey != payload.Target {
		return malformed("details approval identifiers do not agree")
	}
	return nil
}

func validDetailChange(change *detailChange) bool {
	return change != nil && validDay(change.EffectiveDate) &&
		change.Version > 1 && change.CorrectsVersion == change.Version-1
}

func validDay(value string) bool {
	parsed, err := time.Parse("2006-01-02", value)
	return err == nil && parsed.Format("2006-01-02") == value
}

func subscribed(eventType string) bool {
	if IsAccreditationEventType(eventType) {
		return true
	}
	switch eventType {
	case EventTypeFilingRegistrationStart, EventTypeTypeRegistrationActivated,
		EventTypeTypeRegistrationSuspended, EventTypeTypeRegistrationReactivated,
		EventTypeTypeStatusProposed, EventTypeTypeStatusRejected,
		EventTypeTypeStatusCancelled, EventTypeTaxpayerStatusProposed,
		EventTypeTaxpayerStatusRejected, EventTypeTaxpayerStatusWithdrawn,
		EventTypeTypeRegistrationClosed, EventTypeTaxpayerDeregistered,
		EventTypeTaxpayerDeceased, EventTypeSuspensionExecuted,
		EventTypeTaxpayerSuspended, EventTypeTaxpayerDormant,
		EventTypeTaxpayerReactivated, EventTypeAccountBound, EventTypeDetailsApproved,
		EventTypeOfficeAssigned, EventTypeTransferAccepted, EventTypeSegmentationRecorded,
		EventTypeAnnualSegmentation, EventTypeTransferSegmentChanged,
		EventTypeFrequencyApprove, EventTypeYearEndChange,
		EventTypeMandateAccepted, EventTypeMandateEnded, EventTypeMandateExpired,
		EventTypeMandateRevoked, EventTypeMandateRenounced, EventTypeMandateWithdrawn,
		EventTypeRepresentativeRoleSuspended, EventTypeRepresentativeRoleClosed,
		EventTypeRepresentativeRoleReinstated:
		return true
	default:
		return false
	}
}

func malformed(format string, args ...any) error {
	return fmt.Errorf("%w: %s", domain.ErrMalformedPayload, fmt.Sprintf(format, args...))
}
