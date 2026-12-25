// Package outbox stores versioned CloudEvents 1.0 lifecycle events in the
// PostgreSQL transactional outbox.
package outbox

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// CloudEvents 1.0 envelope values written to the outbox.
const (
	SpecVersion = "1.0"
	Source      = "urn:civiclevy:registry"
	// ActionTaskEscalated is the event action emitted for an overdue task notice.
	ActionTaskEscalated = "task_escalated"

	// ActionAmendmentDecision notifies the owner of a profile amendment decision.
	ActionAmendmentDecision = "amendment_decision"

	// ActionSuspensionReminder notifies the owner that prerequisite filing
	// periods remain outstanding before a requested suspension.
	ActionSuspensionReminder = "suspension_reminder"
	// ActionSuspensionCancelled notifies the owner that an outstanding
	// suspension request was automatically cancelled at the pack deadline.
	ActionSuspensionCancelled = "suspension_request_cancelled"
	// ActionSuspensionReturnOfficer notifies the return officer that a return
	// is unposted and awaiting posting.
	ActionSuspensionReturnOfficer = "suspension_return_officer"
	// ActionSuspensionReturnEscalated notifies the processing manager that an
	// unposted return exceeded the two-business-day clearance window.
	ActionSuspensionReturnEscalated = "suspension_return_escalated"
	// ActionSuspensionPaymentNotice notifies the owner that an unpaid debit
	// balance exists on a tax type undergoing suspension clearance.
	ActionSuspensionPaymentNotice = "suspension_payment_notice"
	// ActionSuspensionExecuted notifies the owner that the tax type is now
	// suspended after final clearance.
	ActionSuspensionExecuted = "suspension_executed"
	// ActionSuspensionExpiryWarning notifies the owner that a time-bound
	// suspension is approaching its end date.
	ActionSuspensionExpiryWarning = "suspension_expiry_warning"
	// ActionSuspensionReactivationNotice is the owner-facing reactivation-due
	// notice emitted at the configured expiry warning lead time. It reuses the
	// existing expiry-warning event so E3c consumers keep converging on one event.
	ActionSuspensionReactivationNotice = ActionSuspensionExpiryWarning
	// ActionFilingResumption queues the filing resumption instruction when a
	// suspended tax type is reinstated.
	ActionFilingResumption = "filing_resumption"
	// ActionCertificateReplacement queues the replacement certificate request
	// when a suspended tax type is reinstated.
	ActionCertificateReplacement = "certificate_replacement"
	// ActionDeregistrationStatement delivers the owner a statement of account
	// for a debit balance that blocks deregistration clearance.
	ActionDeregistrationStatement = "deregistration_statement"
	// ActionDeregistrationPaymentNotice delivers the owner a payment notice
	// for a debit balance that blocks deregistration clearance.
	ActionDeregistrationPaymentNotice = "deregistration_payment_notice"
	// ActionDeregistrationNotice delivers the formal notice that terminal
	// deregistration committed with its effective date.
	ActionDeregistrationNotice = "deregistration_notice"
	// ActionDeregistrationCertificate queues the deregistration certificate for
	// the terminal taxpayer.
	ActionDeregistrationCertificate = "deregistration_certificate"
	// ActionDeregistrationReturnNotice notifies the owner that an outstanding
	// final or intervening return must be filed for deregistration clearance.
	ActionDeregistrationReturnNotice = "deregistration_return_notice"
	// ActionLegalAdviceReferred routes a statutory question to the legal queue.
	ActionLegalAdviceReferred = "legal_advice_referred"
	// ActionLegalAdviceReturned notifies the referring supervisor that the
	// legal officer recorded a written opinion and evidence.
	ActionLegalAdviceReturned = "legal_advice_returned"
)

// Event is one CloudEvents 1.0 envelope for a lifecycle transition.
// Sequence is also carried as a CloudEvents extension attribute so the stored
// envelope orders steps within one subject revision.
type Event struct {
	SpecVersion string         `json:"specversion"`
	ID          string         `json:"id"`
	Source      string         `json:"source"`
	Type        string         `json:"type"`
	Subject     string         `json:"subject"`
	Time        time.Time      `json:"time"`
	Sequence    int            `json:"sequence"`
	Data        TransitionData `json:"data"`
}

// DetailChange links an approved declaration to the version it supersedes
// from EffectiveDate. The envelope time is the history recording instant.
type DetailChange struct {
	EffectiveDate   string `json:"effective_date"`
	Version         int    `json:"version"`
	CorrectsVersion int    `json:"corrects_version"`
}

// TransitionData is the data payload of a lifecycle transition event.
type TransitionData struct {
	DetailChange *DetailChange `json:"detail_change,omitempty"`
	// Legacy wire names are resolved only by readers that own the identifier.
	Taxpayer     string `json:"taxpayer,omitempty"`
	Registration string `json:"registration,omitempty"`
	CaseRef      string `json:"case_ref,omitempty"`
	Amendment    string `json:"amendment,omitempty"`

	Target                string       `json:"target"`
	TargetKind            string       `json:"target_kind,omitempty"`
	Revision              int          `json:"revision"`
	Action                string       `json:"action"`
	PreviousState         string       `json:"previous_state"`
	NextState             string       `json:"next_state"`
	ChangedFields         []string     `json:"changed_fields"`
	Actor                 string       `json:"actor,omitempty"`
	Office                string       `json:"office,omitempty"`
	Outcome               string       `json:"outcome,omitempty"`
	Reason                string       `json:"reason,omitempty"`
	Purpose               string       `json:"purpose,omitempty"`
	BasisReference        string       `json:"basis_reference,omitempty"`
	Channel               string       `json:"channel,omitempty"`
	CorrelationReference  string       `json:"correlation_reference,omitempty"`
	IdempotencyKey        string       `json:"idempotency_key,omitempty"`
	CaseReference         string       `json:"case_reference,omitempty"`
	Destination           string       `json:"destination,omitempty"`
	TaskAction            string       `json:"task_action,omitempty"`
	TaskNoticeID          int64        `json:"task_notice_id,omitempty"`
	TaskDeadline          *time.Time   `json:"task_deadline,omitempty"`
	Recipient             string       `json:"recipient,omitempty"`
	RequestReference      string       `json:"request_reference,omitempty"`
	RegistrationReference string       `json:"registration_reference,omitempty"`
	TaxType               string       `json:"tax_type,omitempty"`
	OutstandingPeriods    []string     `json:"outstanding_periods,omitempty"`
	FilingCadence         string       `json:"filing_cadence,omitempty"`
	FiscalYearStart       string       `json:"fiscal_year_start,omitempty"`
	EffectiveDate         string       `json:"effective_date,omitempty"`
	SchemaID              string       `json:"schema_id,omitempty"`
	SchemaVersion         int          `json:"schema_version,omitempty"`
	TaskID                int64        `json:"task_id,omitempty"`
	OrderingKey           string       `json:"ordering_key,omitempty"`
	TaskPayload           *TaskPayload `json:"task_payload,omitempty"`
	PreviousYearEnd       string       `json:"previous_year_end,omitempty"`
	NewYearEnd            string       `json:"new_year_end,omitempty"`
	TaxpayerReference     string       `json:"taxpayer_reference,omitempty"`
	TIN                   string       `json:"tin,omitempty"`
	TaxpayerRevision      int          `json:"taxpayer_revision,omitempty"`
	Segment               string       `json:"segment,omitempty"`
	PreviousSegment       string       `json:"previous_segment,omitempty"`

	Actions                 []string `json:"actions,omitempty"`
	ClientReference         string   `json:"client_reference,omitempty"`
	MandateReference        string   `json:"mandate_reference,omitempty"`
	RepresentativePrincipal string   `json:"representative_principal,omitempty"`
	RepresentativeReference string   `json:"representative_reference,omitempty"`
	State                   string   `json:"state,omitempty"`
	TaxTypes                []string `json:"tax_types,omitempty"`
	ValidFrom               string   `json:"valid_from,omitempty"`
	ValidUntil              string   `json:"valid_until,omitempty"`

	YearEndPeriod *domain.YearEndPeriod `json:"transitional_period,omitempty"`
}

// TaskPayload carries the clearance task details delivered to a destination
// consumer alongside the versioned task event identifiers. The optional
// subject fields keep a task traceable to the exact return, owner notice or
// refund subject it was generated for without changing the required shape.
type TaskPayload struct {
	CaseReference      string    `json:"case_reference"`
	Action             string    `json:"action"`
	Deadline           time.Time `json:"deadline"`
	TaxType            string    `json:"tax_type,omitempty"`
	Registration       string    `json:"registration,omitempty"`
	ReturnReference    string    `json:"return_reference,omitempty"`
	OwnerNoticeEventID string    `json:"owner_notice_event_id,omitempty"`
	RefundReference    string    `json:"refund_reference,omitempty"`
}

// Transition is one lifecycle step to append to the outbox.
type Transition struct {
	DetailChange          *DetailChange
	Subject               string
	TargetKind            string
	Revision              int
	Action                string
	PreviousState         string
	NextState             string
	ChangedFields         []string
	Actor                 string
	Office                string
	Outcome               string
	Reason                string
	Purpose               string
	BasisReference        string
	Channel               string
	CorrelationReference  string
	RegistrationReference string
	TaxpayerReference     string
	TaxType               string
	EffectiveDate         string
	FilingCadence         string
	Segment               string
	PreviousSegment       string
	Time                  time.Time

	Actions                 []string
	ClientReference         string
	MandateReference        string
	RepresentativePrincipal string
	RepresentativeReference string
	State                   string
	TaxTypes                []string
	ValidFrom               string
	ValidUntil              string
}

// TaskEscalation is one overdue task notice escalation appended to the
// outbox. Its event id is derived from the notice idempotency key so retries
// and crashes cannot emit a second escalation for the same notice.
type TaskEscalation struct {
	NoticeID       int64
	CaseReference  string
	IdempotencyKey string
	Destination    string
	TaskAction     string
	Deadline       time.Time
	Actor          string
	Office         string
	RequestID      string
	Time           time.Time
}

// OwnerNotice is one owner-facing notice emitted for a request.
// Reference distinguishes separate decisions or obligations on the same request.
type OwnerNotice struct {
	EffectiveDate      string
	TargetKind         string
	Outcome            string
	Request            string
	Registration       string
	Owner              string
	TaxType            string
	Kind               string
	Reference          string
	OutstandingPeriods []string
	ChangedFields      []string
	PreviousState      string
	NextState          string
	Revision           int
	Reason             string
	Purpose            string
	Actor              string
	Office             string
	RequestID          string
	Time               time.Time
}

// SuspensionNotice is one notice emitted by a suspension clearance case, such
// as a processing-manager escalation or the owner execution notice. Reference
// distinguishes independent notices of the same kind on one case.
type SuspensionNotice struct {
	CaseReference string
	Registration  string
	TaxType       string
	Recipient     string
	Kind          string
	Reference     string
	Reason        string
	EffectiveDate string
	Actor         string
	Office        string
	RequestID     string
	Time          time.Time
}

const pendingState = "pending"

// DeregistrationNotice is one terminal deregistration notification or
// certificate request. The case, kind and effective date make repeated or
// concurrent finalisation converge on a single event.
type DeregistrationNotice struct {
	CaseReference string
	Taxpayer      string
	Owner         string
	Recipient     string
	Kind          string
	Registration  string
	TaxType       string
	EffectiveDate string
	Reason        string
	Actor         string
	Office        string
	RequestID     string
	Time          time.Time
}

// DeregistrationNoticeEventID derives the stable event id for one terminal
// deregistration notice kind, case and effective date.
func DeregistrationNoticeEventID(caseRef, kind, effectiveDate string) string {
	sum := sha256.Sum256([]byte("deregistration-notice|" + kind + "|" + caseRef + "|" + effectiveDate))
	return "dnotice-" + hex.EncodeToString(sum[:])
}

// AppendDeregistrationNotice appends one terminal deregistration notice event
// idempotently through db, which may be a pool or a transaction.
func AppendDeregistrationNotice(ctx context.Context, db store.DBTX, n DeregistrationNotice) (Event, error) {
	if n.Kind == "" {
		n.Kind = ActionDeregistrationNotice
	}
	return appendDeregistrationEvent(ctx, db, n)
}

// AppendDeregistrationCertificate queues one deregistration certificate event
// idempotently through db, which may be a pool or a transaction.
func AppendDeregistrationCertificate(ctx context.Context, db store.DBTX, n DeregistrationNotice) (Event, error) {
	if n.Kind == "" {
		n.Kind = ActionDeregistrationCertificate
	}
	return appendDeregistrationEvent(ctx, db, n)
}

func appendDeregistrationEvent(ctx context.Context, db store.DBTX, n DeregistrationNotice) (Event, error) {
	if n.CaseReference == "" || n.Kind == "" || n.Recipient == "" ||
		n.EffectiveDate == "" || n.Time.IsZero() {
		return Event{}, fmt.Errorf("invalid deregistration notice for case %q kind %q", n.CaseReference, n.Kind)
	}
	if _, err := time.Parse("2006-01-02", n.EffectiveDate); err != nil {
		return Event{}, fmt.Errorf("invalid deregistration effective date %q", n.EffectiveDate)
	}
	subject := "taxpayer-status-request:" + n.CaseReference + ":" + n.Kind
	event := Event{
		SpecVersion: SpecVersion,
		ID:          DeregistrationNoticeEventID(n.CaseReference, n.Kind, n.EffectiveDate),
		Source:      Source,
		Type:        EventType(n.Kind),
		Subject:     subject,
		Time:        n.Time.UTC(),
		Sequence:    1,
		Data: TransitionData{
			SchemaID:              transitionSchema,
			SchemaVersion:         1,
			Target:                n.CaseReference,
			TargetKind:            "taxpayer-status-request",
			Revision:              1,
			Action:                n.Kind,
			PreviousState:         pendingState,
			NextState:             "queued",
			ChangedFields:         []string{},
			Actor:                 n.Actor,
			Office:                n.Office,
			Reason:                n.Reason,
			Purpose:               "deregistration_closure",
			CorrelationReference:  n.RequestID,
			IdempotencyKey:        n.CaseReference + ":" + n.EffectiveDate,
			CaseReference:         n.CaseReference,
			Recipient:             n.Recipient,
			RequestReference:      n.CaseReference,
			RegistrationReference: n.Registration,
			TaxType:               n.TaxType,
			EffectiveDate:         n.EffectiveDate,
		},
	}
	if err := writeEvent(ctx, db, event, 1, true); err != nil {
		return Event{}, err
	}
	return event, nil
}

// SuspensionNoticeEventID derives the stable event id for one suspension
// notice kind, case and optional reference.
func SuspensionNoticeEventID(caseRef, kind, reference string) string {
	sum := sha256.Sum256([]byte("suspension-notice|" + kind + "|" + caseRef + "|" + reference))
	return "snotice-" + hex.EncodeToString(sum[:])
}

// AppendSuspensionNotice appends one suspension notice event idempotently
// through db, which may be a pool or a transaction.
func AppendSuspensionNotice(ctx context.Context, db store.DBTX, n SuspensionNotice) (Event, error) {
	if n.CaseReference == "" || n.Kind == "" || n.Recipient == "" || n.Time.IsZero() {
		return Event{}, fmt.Errorf("invalid suspension notice for case %q kind %q", n.CaseReference, n.Kind)
	}
	subject := "suspension-case:" + n.CaseReference + ":" + n.Kind
	if n.Reference != "" {
		subject += ":" + n.Reference
	}
	event := Event{
		SpecVersion: SpecVersion,
		ID:          SuspensionNoticeEventID(n.CaseReference, n.Kind, n.Reference),
		Source:      Source,
		Type:        EventType(n.Kind),
		Subject:     subject,
		Time:        n.Time.UTC(),
		Sequence:    1,
		Data: TransitionData{
			SchemaID:              transitionSchema,
			SchemaVersion:         1,
			Target:                n.CaseReference,
			TargetKind:            "suspension-case",
			Revision:              1,
			Action:                n.Kind,
			PreviousState:         pendingState,
			NextState:             "notified",
			ChangedFields:         []string{},
			Actor:                 n.Actor,
			Office:                n.Office,
			Reason:                n.Reason,
			Purpose:               "suspension_case",
			CorrelationReference:  n.RequestID,
			IdempotencyKey:        n.Reference,
			Recipient:             n.Recipient,
			RequestReference:      n.CaseReference,
			RegistrationReference: n.Registration,
			TaxType:               n.TaxType,
			EffectiveDate:         n.EffectiveDate,
		},
	}
	if err := writeEvent(ctx, db, event, 1, true); err != nil {
		return Event{}, err
	}
	return event, nil
}

// OwnerNoticeEventID derives the stable event id for one owner notice kind on
// one suspension request.
func OwnerNoticeEventID(request, kind string) string {
	return OwnerNoticeEventIDFor(request, kind, "")
}

// OwnerNoticeEventIDFor derives the stable event id for one owner notice kind
// on one request and optional subject reference such as a return obligation.
// A reference-selected notice is independent of other references of the same
// kind on the same request.
func OwnerNoticeEventIDFor(request, kind, reference string) string {
	name := "owner-notice|" + kind + "|" + request
	if reference != "" {
		name += "|" + reference
	}
	sum := sha256.Sum256([]byte(name))
	return "notice-" + hex.EncodeToString(sum[:])
}

// subjectReference distinguishes debit types without altering the original
// evidence reference. Length framing keeps the type and reference unambiguous.
func (n OwnerNotice) subjectReference() (string, error) {
	if n.Kind != ActionDeregistrationStatement && n.Kind != ActionDeregistrationPaymentNotice {
		return n.Reference, nil
	}
	if n.TaxType == "" {
		return "", fmt.Errorf("missing tax type for deregistration debit")
	}
	return fmt.Sprintf("%d:%s|%s", len(n.TaxType), n.TaxType, n.Reference), nil
}

// AppendOwnerNotice stores one notice per request, kind and subject reference.
func AppendOwnerNotice(ctx context.Context, db store.DBTX, n OwnerNotice) (Event, error) {
	if n.Request == "" || n.Kind == "" || n.Owner == "" || n.Time.IsZero() {
		return Event{}, fmt.Errorf("invalid owner notice for request %q kind %q", n.Request, n.Kind)
	}
	fields := n.ChangedFields
	if fields == nil {
		fields = []string{}
	}
	periods := n.OutstandingPeriods
	if periods == nil {
		periods = []string{}
	}
	revision := n.Revision
	if revision < 1 {
		revision = 1
	}
	reference, err := n.subjectReference()
	if err != nil {
		return Event{}, err
	}
	sequence := 1
	switch n.Kind {
	case ActionSuspensionCancelled:
		sequence = 2
	case ActionDeregistrationStatement:
		sequence = 3
	case ActionDeregistrationPaymentNotice:
		sequence = 4
	case ActionDeregistrationReturnNotice:
		sequence = 5
	}
	purpose := cmp.Or(n.Purpose, "suspension_monitor")
	targetKind := cmp.Or(n.TargetKind, "type-status-request")
	subject := targetKind + ":" + n.Request
	if reference != "" {
		subject += ":" + reference
	}
	event := Event{
		SpecVersion: SpecVersion,
		ID:          OwnerNoticeEventIDFor(n.Request, n.Kind, reference),
		Source:      Source,
		Type:        EventType(n.Kind),
		Subject:     subject,
		Time:        n.Time.UTC(),
		Sequence:    sequence,
		Data: TransitionData{
			SchemaID:              transitionSchema,
			SchemaVersion:         1,
			Target:                n.Request,
			EffectiveDate:         n.EffectiveDate,
			TargetKind:            targetKind,
			Outcome:               n.Outcome,
			Revision:              revision,
			Action:                n.Kind,
			PreviousState:         n.PreviousState,
			NextState:             n.NextState,
			ChangedFields:         fields,
			Actor:                 n.Actor,
			Office:                n.Office,
			Reason:                n.Reason,
			Purpose:               purpose,
			BasisReference:        n.Reference,
			CorrelationReference:  n.RequestID,
			IdempotencyKey:        reference,
			Recipient:             n.Owner,
			CaseReference:         n.Request,
			RequestReference:      n.Request,
			RegistrationReference: n.Registration,
			TaxType:               n.TaxType,
			OutstandingPeriods:    periods,
		},
	}
	if err := writeEvent(ctx, db, event, revision, true); err != nil {
		return Event{}, err
	}
	return event, nil
}

// ReinstatementNotice is one reinstatement follow-up event queued for a
// tax type. The effective date is carried in the event payload and in the
// stable event id so replays converge.
type ReinstatementNotice struct {
	Registration     string
	Taxpayer         string
	TaxType          string
	RequestReference string
	Owner            string
	EffectiveDate    string
	Reason           string
	Actor            string
	Office           string
	RequestID        string
	Revision         int
	Time             time.Time
}

// ReinstatementEventID derives the stable event id for one reinstatement
// follow-up action.
func ReinstatementEventID(registration, action, effectiveDate string) string {
	sum := sha256.Sum256([]byte("reinstatement|" + action + "|" + registration + "|" + effectiveDate))
	return "reinst-" + hex.EncodeToString(sum[:])
}

func (n ReinstatementNotice) validate() error {
	if n.Registration == "" || n.EffectiveDate == "" || n.Time.IsZero() {
		return fmt.Errorf("invalid reinstatement notice for registration %q effective %q",
			n.Registration, n.EffectiveDate)
	}
	return nil
}

func (n ReinstatementNotice) event(action string) Event {
	revision := n.Revision
	if revision < 1 {
		revision = 1
	}
	return Event{
		SpecVersion: SpecVersion,
		ID:          ReinstatementEventID(n.Registration, action, n.EffectiveDate),
		Source:      Source,
		Type:        EventType(action),
		Subject:     "type-reinstatement:" + n.Registration + ":" + action,
		Time:        n.Time.UTC(),
		Sequence:    1,
		Data: TransitionData{
			SchemaID:              transitionSchema,
			SchemaVersion:         1,
			Target:                n.Registration,
			TargetKind:            "type-registration",
			Revision:              revision,
			Action:                action,
			PreviousState:         "suspended",
			NextState:             "active",
			ChangedFields:         []string{"state", fieldEffectiveDate},
			Actor:                 n.Actor,
			Office:                n.Office,
			Reason:                n.Reason,
			Purpose:               "type_reactivation",
			CorrelationReference:  n.RequestID,
			Recipient:             n.Owner,
			RequestReference:      n.RequestReference,
			RegistrationReference: n.Registration,
			TaxType:               n.TaxType,
			EffectiveDate:         n.EffectiveDate,
		},
	}
}

// AppendFilingResumption queues one filing-resumption event idempotently
// through db, which may be a pool or a transaction.
func AppendFilingResumption(ctx context.Context, db store.DBTX, n ReinstatementNotice) (Event, error) {
	if err := n.validate(); err != nil {
		return Event{}, err
	}
	event := n.event(ActionFilingResumption)
	if err := writeEvent(ctx, db, event, event.Data.Revision, true); err != nil {
		return Event{}, err
	}
	return event, nil
}

// AppendCertificateReplacement queues one certificate-replacement event
// idempotently through db, which may be a pool or a transaction.
func AppendCertificateReplacement(ctx context.Context, db store.DBTX, n ReinstatementNotice) (Event, error) {
	if err := n.validate(); err != nil {
		return Event{}, err
	}
	event := n.event(ActionCertificateReplacement)
	if err := writeEvent(ctx, db, event, event.Data.Revision, true); err != nil {
		return Event{}, err
	}
	return event, nil
}

// AppendReinstatementEvents queues both the filing-resumption event and the
// certificate-replacement request together through db, so callers write them
// in the same transaction as the activation.
func AppendReinstatementEvents(ctx context.Context, db store.DBTX, n ReinstatementNotice) ([]Event, error) {
	if err := n.validate(); err != nil {
		return nil, err
	}
	events := make([]Event, 0, 2)
	for _, action := range []string{ActionFilingResumption, ActionCertificateReplacement} {
		event := n.event(action)
		if err := writeEvent(ctx, db, event, event.Data.Revision, true); err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, nil
}

// EventType returns the CloudEvents type for one transition action.
func EventType(action string) string {
	return "io.civiclevy.registry." + action
}

// EventID derives a stable id from the transition identity. Separate steps in
// the same revision stay distinct because sequence and states are part of the
// hashed name.
func EventID(subject string, revision, sequence int, action, previousState, nextState string) string {
	name := fmt.Sprintf("%s|%d|%d|%s|%s|%s", subject, revision, sequence, action, previousState, nextState)
	sum := sha256.Sum256([]byte(name))
	return "evt-" + hex.EncodeToString(sum[:])
}

// NewEvent builds the CloudEvents 1.0 envelope for t at sequence.
func NewEvent(t Transition, sequence int) Event {
	registration := t.RegistrationReference
	if registration == "" && t.DetailChange != nil {
		registration = t.Subject
	}
	orderingKey := registration
	if orderingKey == "" {
		orderingKey = t.TaxpayerReference
	}
	fields := t.ChangedFields
	if fields == nil {
		fields = []string{}
	}
	return Event{
		SpecVersion: SpecVersion,
		ID:          EventID(t.Subject, t.Revision, sequence, t.Action, t.PreviousState, t.NextState),
		Source:      Source,
		Type:        EventType(t.Action),
		Subject:     t.Subject,
		Time:        t.Time.UTC(),
		Sequence:    sequence,
		Data: TransitionData{
			SchemaID:              transitionSchema,
			SchemaVersion:         1,
			Target:                t.Subject,
			RegistrationReference: registration,
			OrderingKey:           orderingKey,
			DetailChange:          t.DetailChange,
			TargetKind:            t.TargetKind,
			Revision:              t.Revision,
			Action:                t.Action,
			PreviousState:         t.PreviousState,
			NextState:             t.NextState,
			ChangedFields:         fields,
			Actor:                 t.Actor,
			Office:                t.Office,
			Outcome:               t.Outcome,
			Reason:                t.Reason,
			Purpose:               t.Purpose,
			BasisReference:        t.BasisReference,
			Channel:               t.Channel,
			CorrelationReference:  t.CorrelationReference,
			TaxpayerReference:     t.TaxpayerReference,
			TaxType:               t.TaxType,
			EffectiveDate:         t.EffectiveDate,
			FilingCadence:         t.FilingCadence,
			Segment:               t.Segment,
			PreviousSegment:       t.PreviousSegment,

			Actions:                 t.Actions,
			ClientReference:         t.ClientReference,
			MandateReference:        t.MandateReference,
			RepresentativePrincipal: t.RepresentativePrincipal,
			RepresentativeReference: t.RepresentativeReference,
			State:                   t.State,
			TaxTypes:                t.TaxTypes,
			ValidFrom:               t.ValidFrom,
			ValidUntil:              t.ValidUntil,
		},
	}
}

// AppendTransition appends t to the outbox using db, which may be a pool or a
// transaction. Writes made through a transaction commit or roll back with it.
func AppendTransition(ctx context.Context, db store.DBTX, t Transition) (Event, error) {
	if t.Subject == "" || t.Revision < 0 || t.Action == "" || t.PreviousState == "" ||
		t.NextState == "" || t.Time.IsZero() {
		return Event{}, fmt.Errorf("invalid lifecycle transition for subject %q action %q", t.Subject, t.Action)
	}
	sequence, err := nextSequence(ctx, db, t.Subject, t.Revision)
	if err != nil {
		return Event{}, err
	}
	event := NewEvent(t, sequence)
	if err := writeEvent(ctx, db, event, t.Revision, false); err != nil {
		return Event{}, err
	}
	return event, nil
}

// TaskEscalationEventID derives the stable per-notice escalation event id.
func TaskEscalationEventID(idempotencyKey string) string {
	sum := sha256.Sum256([]byte("task-escalation|" + idempotencyKey))
	return "esc-" + hex.EncodeToString(sum[:])
}

// AppendTaskEscalation appends one overdue task escalation event through db,
// which may be a pool or a transaction. The insert is idempotent on the stable
// per-notice event id, so a retry or a crash between the outbox insert and the
// notice mark never emits a second escalation.
func AppendTaskEscalation(ctx context.Context, db store.DBTX, e TaskEscalation) (Event, error) {
	if e.IdempotencyKey == "" || e.CaseReference == "" || e.Destination == "" ||
		e.TaskAction == "" || e.Deadline.IsZero() || e.Time.IsZero() {
		return Event{}, fmt.Errorf("invalid task escalation for notice %d", e.NoticeID)
	}
	subject := "task-notice:" + e.IdempotencyKey
	deadline := e.Deadline.UTC()
	reason := "task_notice_deadline_elapsed"
	if e.Time.Before(deadline) {
		reason = "task_notice_deadline_at_risk"
	}
	event := Event{
		SpecVersion: SpecVersion,
		ID:          TaskEscalationEventID(e.IdempotencyKey),
		Source:      Source,
		Type:        EventType(ActionTaskEscalated),
		Subject:     subject,
		Time:        e.Time.UTC(),
		Sequence:    1,
		Data: TransitionData{
			SchemaID:             transitionSchema,
			SchemaVersion:        1,
			Target:               e.CaseReference,
			TargetKind:           "clearance-case",
			Revision:             1,
			Action:               ActionTaskEscalated,
			PreviousState:        pendingState,
			NextState:            "escalated",
			ChangedFields:        []string{"escalation_state"},
			Actor:                e.Actor,
			Office:               e.Office,
			Reason:               reason,
			Purpose:              "task_escalation",
			CorrelationReference: e.RequestID,
			IdempotencyKey:       e.IdempotencyKey,
			CaseReference:        e.CaseReference,
			Destination:          e.Destination,
			TaskAction:           e.TaskAction,
			TaskNoticeID:         e.NoticeID,
			TaskDeadline:         &deadline,
		},
	}
	if err := writeEvent(ctx, db, event, 1, true); err != nil {
		return Event{}, err
	}
	return event, nil
}

// writeEvent stores one CloudEvents envelope. When idempotent is true, an
// existing event with the same event_id is left untouched.
func writeEvent(ctx context.Context, db store.DBTX, event Event, revision int, idempotent bool) error {
	data, err := json.Marshal(event.Data)
	if err != nil {
		return fmt.Errorf("encode lifecycle event data: %w", err)
	}
	envelope, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("encode lifecycle event envelope: %w", err)
	}
	query := `INSERT INTO domain_events_outbox
		 (event_id, specversion, event_type, source, subject, revision, sequence,
		  event_time, data, envelope)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`
	if idempotent {
		query += ` ON CONFLICT (event_id) DO NOTHING`
	}
	_, err = db.Exec(ctx, query,
		event.ID, event.SpecVersion, event.Type, event.Source, event.Subject,
		revision, event.Sequence, event.Time, data, envelope,
	)
	if err != nil {
		return fmt.Errorf("append lifecycle event: %w", err)
	}
	return nil
}

func nextSequence(ctx context.Context, db store.DBTX, subject string, revision int) (int, error) {
	var sequence int
	err := db.QueryRow(ctx,
		`SELECT COALESCE(MAX(sequence), 0) + 1
		 FROM domain_events_outbox
		 WHERE subject = $1 AND revision = $2`, subject, revision,
	).Scan(&sequence)
	if err != nil {
		return 0, fmt.Errorf("next lifecycle event sequence: %w", err)
	}
	return sequence, nil
}
