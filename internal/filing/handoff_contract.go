package filing

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Liability handoff contract names shared with api/asyncapi-filing.yaml.
const (
	// ActionLiabilityHandoffRequested is the Filing action that asks
	// Accounting to apply one handoff.
	ActionLiabilityHandoffRequested = "liability_handoff_requested"
	// SchemaLiabilityHandoffRequested names the requested payload.
	SchemaLiabilityHandoffRequested = "LiabilityHandoffRequested"
	// SchemaLiabilityHandoffAcknowledged names Accounting's acknowledgement.
	SchemaLiabilityHandoffAcknowledged = "LiabilityHandoffAcknowledged"
	// SchemaLiabilityHandoffRefused names Accounting's refusal.
	SchemaLiabilityHandoffRefused = "LiabilityHandoffRefused"
	// EventLiabilityHandoffAcknowledged is the action of Accounting's
	// acknowledgement event.
	EventLiabilityHandoffAcknowledged = "liability_handoff_acknowledged"
	// EventLiabilityHandoffRefused is the action of Accounting's refusal event.
	EventLiabilityHandoffRefused = "liability_handoff_refused"
	// LiabilityHandoffSchemaVersion is the only supported contract version.
	LiabilityHandoffSchemaVersion = 1
)

// Handoff causes and entry kinds.
const (
	HandoffCauseFirstPosting      = "first_posting"
	HandoffCauseSupersede         = "supersede"
	HandoffCauseCancel            = "cancel"
	HandoffCauseRestore           = "restore"
	HandoffCauseDeemedReplacement = "deemed_replacement"

	HandoffEntryPost    = "post"
	HandoffEntryReverse = "reverse"
)

const handoffReferenceField = "handoff_reference"

var handoffMoneyPattern = regexp.MustCompile(`^-?[0-9]{1,14}(\.[0-9]{1,9})?$`)

// LiabilityHandoffEntry is one ordered posting or reversal in a handoff.
// BusinessReference is <return reference>/v<version>/<post or reverse>/<sequence>.
type LiabilityHandoffEntry struct {
	Kind              string `json:"kind"`
	BusinessReference string `json:"business_reference"`
	VersionNo         int    `json:"version_no"`
	Amount            string `json:"amount"`
	Currency          string `json:"currency"`
	Reverses          string `json:"reverses,omitempty"`
}

// LiabilityHandoffLateness carries filing lateness facts without a penalty
// amount.
type LiabilityHandoffLateness struct {
	DaysLate              int  `json:"days_late"`
	Nil                   bool `json:"nil"`
	Deemed                bool `json:"deemed"`
	LateFilingsInLookback int  `json:"late_filings_in_lookback"`
}

// LiabilityHandoffRequested is the version 1 outbound handoff payload.
type LiabilityHandoffRequested struct {
	SchemaID              string                   `json:"schema_id"`
	SchemaVersion         int                      `json:"schema_version"`
	HandoffReference      string                   `json:"handoff_reference"`
	RegistrationReference string                   `json:"registration_reference"`
	TaxpayerReference     string                   `json:"taxpayer_reference"`
	TaxType               string                   `json:"tax_type"`
	ReturnReference       string                   `json:"return_reference"`
	ReturnType            string                   `json:"return_type"`
	PeriodStart           string                   `json:"period_start"`
	PeriodEnd             string                   `json:"period_end"`
	Cause                 string                   `json:"cause"`
	Entries               []LiabilityHandoffEntry  `json:"entries"`
	DueDate               string                   `json:"due_date"`
	StatutoryDueDate      string                   `json:"statutory_due_date"`
	FiledAt               time.Time                `json:"filed_at"`
	FiledOn               string                   `json:"filed_on"`
	FirstFiledOn          string                   `json:"first_filed_on"`
	Lateness              LiabilityHandoffLateness `json:"lateness"`
	RefundVerifyHold      bool                     `json:"refund_verify_hold"`
}

// Schema identifies LiabilityHandoffRequested as a version 1 Filing payload.
func (LiabilityHandoffRequested) Schema() domain.PayloadSchema {
	return domain.VersionOne(SchemaLiabilityHandoffRequested)
}

// LiabilityHandoffAcknowledged is Accounting's version 1 acknowledgement.
type LiabilityHandoffAcknowledged struct {
	SchemaID           string    `json:"schema_id"`
	SchemaVersion      int       `json:"schema_version"`
	HandoffReference   string    `json:"handoff_reference"`
	BusinessReferences []string  `json:"business_references"`
	JournalReference   string    `json:"journal_reference"`
	AcknowledgedAt     time.Time `json:"acknowledged_at"`
}

// LiabilityHandoffRefused is Accounting's version 1 refusal.
type LiabilityHandoffRefused struct {
	SchemaID         string `json:"schema_id"`
	SchemaVersion    int    `json:"schema_version"`
	HandoffReference string `json:"handoff_reference"`
	Reason           string `json:"reason"`
}

// BusinessReferenceParts are the four components of a handoff business
// reference.
type BusinessReferenceParts struct {
	ReturnReference string
	VersionNo       int
	Kind            string
	Sequence        int
}

// BusinessReference applies the rule
// <return reference>/v<version>/<post or reverse>/<sequence>.
func BusinessReference(returnReference string, versionNo int, kind string, sequence int) (string, error) {
	if !validHandoffReferencePart(returnReference) {
		return "", fmt.Errorf("invalid return reference %q", returnReference)
	}
	if versionNo < 1 {
		return "", fmt.Errorf("invalid business reference version %d", versionNo)
	}
	if kind != HandoffEntryPost && kind != HandoffEntryReverse {
		return "", fmt.Errorf("invalid business reference kind %q", kind)
	}
	if sequence < 1 {
		return "", fmt.Errorf("invalid business reference sequence %d", sequence)
	}
	return fmt.Sprintf("%s/v%d/%s/%d", returnReference, versionNo, kind, sequence), nil
}

// ParseBusinessReference parses and validates a handoff business reference.
func ParseBusinessReference(reference string) (BusinessReferenceParts, error) {
	parts := strings.Split(reference, "/")
	if len(parts) != 4 || !validHandoffReferencePart(parts[0]) {
		return BusinessReferenceParts{}, fmt.Errorf("invalid business reference %q", reference)
	}
	version, ok := canonicalPositive(parts[1], "v")
	if !ok {
		return BusinessReferenceParts{}, fmt.Errorf("invalid business reference %q", reference)
	}
	kind := parts[2]
	if kind != HandoffEntryPost && kind != HandoffEntryReverse {
		return BusinessReferenceParts{}, fmt.Errorf("invalid business reference %q", reference)
	}
	sequence, ok := canonicalPositive(parts[3], "")
	if !ok {
		return BusinessReferenceParts{}, fmt.Errorf("invalid business reference %q", reference)
	}
	return BusinessReferenceParts{
		ReturnReference: parts[0],
		VersionNo:       version,
		Kind:            kind,
		Sequence:        sequence,
	}, nil
}

func canonicalPositive(text, prefix string) (int, bool) {
	digits, found := strings.CutPrefix(text, prefix)
	if prefix == "" {
		digits = text
	} else if !found {
		return 0, false
	}
	value, err := strconv.Atoi(digits)
	if err != nil || value < 1 || strconv.Itoa(value) != digits {
		return 0, false
	}
	return value, true
}

func validHandoffReferencePart(value string) bool {
	if value == "" || strings.Contains(value, "/") {
		return false
	}
	return !strings.ContainsAny(value, " \t\r\n")
}

// HandoffRequestInput is everything needed to build a requested handoff.
// Entry business references are derived by the builder from the return
// reference, version, kind and sequence.
type HandoffRequestInput struct {
	HandoffReference      string
	RegistrationReference string
	TaxpayerReference     string
	TaxType               string
	ReturnReference       string
	ReturnType            string
	PeriodStart           string
	PeriodEnd             string
	Cause                 string
	Entries               []HandoffEntryInput
	DueDate               string
	StatutoryDueDate      string
	FiledAt               time.Time
	FiledOn               string
	FirstFiledOn          string
	Lateness              LiabilityHandoffLateness
	RefundVerifyHold      bool
}

// HandoffEntryInput is one entry before its business reference is derived.
type HandoffEntryInput struct {
	Kind      string
	VersionNo int
	Sequence  int
	Amount    string
	Currency  string
	Reverses  string
}

// BuildLiabilityHandoffRequested builds and validates a version 1 handoff
// payload.
func BuildLiabilityHandoffRequested(in HandoffRequestInput) (LiabilityHandoffRequested, error) {
	entries := make([]LiabilityHandoffEntry, 0, len(in.Entries))
	for _, entry := range in.Entries {
		reference, err := BusinessReference(in.ReturnReference, entry.VersionNo, entry.Kind, entry.Sequence)
		if err != nil {
			return LiabilityHandoffRequested{}, malformed("build handoff entry: %v", err)
		}
		entries = append(entries, LiabilityHandoffEntry{
			Kind:              entry.Kind,
			BusinessReference: reference,
			VersionNo:         entry.VersionNo,
			Amount:            entry.Amount,
			Currency:          entry.Currency,
			Reverses:          entry.Reverses,
		})
	}
	payload := LiabilityHandoffRequested{
		SchemaID:              SchemaLiabilityHandoffRequested,
		SchemaVersion:         LiabilityHandoffSchemaVersion,
		HandoffReference:      in.HandoffReference,
		RegistrationReference: in.RegistrationReference,
		TaxpayerReference:     in.TaxpayerReference,
		TaxType:               in.TaxType,
		ReturnReference:       in.ReturnReference,
		ReturnType:            in.ReturnType,
		PeriodStart:           in.PeriodStart,
		PeriodEnd:             in.PeriodEnd,
		Cause:                 in.Cause,
		Entries:               entries,
		DueDate:               in.DueDate,
		StatutoryDueDate:      in.StatutoryDueDate,
		FiledAt:               in.FiledAt.UTC(),
		FiledOn:               in.FiledOn,
		FirstFiledOn:          in.FirstFiledOn,
		Lateness:              in.Lateness,
		RefundVerifyHold:      in.RefundVerifyHold,
	}
	if err := payload.Validate(); err != nil {
		return LiabilityHandoffRequested{}, err
	}
	return payload, nil
}

// BuildLiabilityHandoffAcknowledged builds and validates Accounting's
// version 1 acknowledgement payload.
func BuildLiabilityHandoffAcknowledged(handoffReference string, businessReferences []string, journalReference string, acknowledgedAt time.Time) (LiabilityHandoffAcknowledged, error) {
	payload := LiabilityHandoffAcknowledged{
		SchemaID:           SchemaLiabilityHandoffAcknowledged,
		SchemaVersion:      LiabilityHandoffSchemaVersion,
		HandoffReference:   handoffReference,
		BusinessReferences: append([]string(nil), businessReferences...),
		JournalReference:   journalReference,
		AcknowledgedAt:     acknowledgedAt.UTC(),
	}
	if err := payload.Validate(); err != nil {
		return LiabilityHandoffAcknowledged{}, err
	}
	return payload, nil
}

// BuildLiabilityHandoffRefused builds and validates Accounting's version 1
// refusal payload.
func BuildLiabilityHandoffRefused(handoffReference, reason string) (LiabilityHandoffRefused, error) {
	payload := LiabilityHandoffRefused{
		SchemaID:         SchemaLiabilityHandoffRefused,
		SchemaVersion:    LiabilityHandoffSchemaVersion,
		HandoffReference: handoffReference,
		Reason:           reason,
	}
	if err := payload.Validate(); err != nil {
		return LiabilityHandoffRefused{}, err
	}
	return payload, nil
}

// Validate checks the version 1 requested handoff payload.
func (p LiabilityHandoffRequested) Validate() error {
	if err := checkHandoffSchema(SchemaLiabilityHandoffRequested, p.SchemaID, p.SchemaVersion); err != nil {
		return err
	}
	if err := validateHandoffRequestFields(p); err != nil {
		return err
	}
	if err := validateHandoffRequestDates(p); err != nil {
		return err
	}
	if p.Lateness.DaysLate < 0 || p.Lateness.LateFilingsInLookback < 0 {
		return malformed("handoff requested has a negative lateness count")
	}
	return validateHandoffEntries(p.ReturnReference, p.Entries)
}

func validateHandoffRequestFields(p LiabilityHandoffRequested) error {
	required := []string{
		p.HandoffReference, p.RegistrationReference, p.TaxpayerReference,
		p.TaxType, p.ReturnReference, p.ReturnType,
	}
	for _, value := range required {
		if value == "" {
			return malformed("handoff requested is missing an account or return field")
		}
	}
	if !validHandoffCause(p.Cause) {
		return malformed("handoff requested has unknown cause %q", p.Cause)
	}
	return nil
}

func validateHandoffRequestDates(p LiabilityHandoffRequested) error {
	if !validHandoffDay(p.PeriodStart) || !validHandoffDay(p.PeriodEnd) || p.PeriodEnd <= p.PeriodStart {
		return malformed("handoff requested has an invalid return period")
	}
	if !validHandoffDay(p.DueDate) || !validHandoffDay(p.StatutoryDueDate) ||
		!validHandoffDay(p.FiledOn) || !validHandoffDay(p.FirstFiledOn) {
		return malformed("handoff requested has an invalid date")
	}
	if p.FiledAt.IsZero() {
		return malformed("handoff requested is missing filed_at")
	}
	if _, offset := p.FiledAt.Zone(); offset != 0 {
		return malformed("handoff requested filed_at is not in UTC")
	}
	return nil
}

func validateHandoffEntries(returnReference string, entries []LiabilityHandoffEntry) error {
	if len(entries) == 0 {
		return malformed("handoff requested has no entries")
	}
	seen := make(map[string]int, len(entries))
	postIndex := make(map[string]int, len(entries))
	for index, entry := range entries {
		if err := validateHandoffEntry(returnReference, entry, index, seen); err != nil {
			return err
		}
		if entry.Kind == HandoffEntryPost {
			postIndex[entry.BusinessReference] = index
		}
	}
	reversed := make(map[string]bool)
	for index, entry := range entries {
		if entry.Kind != HandoffEntryReverse {
			continue
		}
		if reversed[entry.Reverses] {
			return malformed("handoff reverses posting %q more than once", entry.Reverses)
		}
		reversed[entry.Reverses] = true
		if postAt, present := postIndex[entry.Reverses]; present && postAt >= index {
			return malformed("handoff reverse entry names posting %q that is not earlier", entry.Reverses)
		}
	}
	return nil
}

func validateHandoffEntry(returnReference string, entry LiabilityHandoffEntry, index int, seen map[string]int) error {
	if err := validateHandoffEntryShape(entry); err != nil {
		return err
	}
	if err := validateHandoffEntryReference(returnReference, entry, index, seen); err != nil {
		return err
	}
	return validateHandoffEntryDirection(returnReference, entry)
}

func validateHandoffEntryShape(entry LiabilityHandoffEntry) error {
	if entry.Kind != HandoffEntryPost && entry.Kind != HandoffEntryReverse {
		return malformed("handoff entry has unknown kind %q", entry.Kind)
	}
	if entry.VersionNo < 1 {
		return malformed("handoff entry has invalid version %d", entry.VersionNo)
	}
	if !handoffMoneyPattern.MatchString(entry.Amount) {
		return malformed("handoff entry has invalid amount %q", entry.Amount)
	}
	if strings.TrimSpace(entry.Currency) == "" {
		return malformed("handoff entry is missing currency")
	}
	return nil
}

func validateHandoffEntryReference(returnReference string, entry LiabilityHandoffEntry, index int, seen map[string]int) error {
	parsed, err := ParseBusinessReference(entry.BusinessReference)
	if err != nil {
		return malformed("handoff entry: %v", err)
	}
	if parsed.ReturnReference != returnReference || parsed.VersionNo != entry.VersionNo || parsed.Kind != entry.Kind {
		return malformed("handoff entry business reference %q does not match its return, version and kind", entry.BusinessReference)
	}
	if previous, duplicate := seen[entry.BusinessReference]; duplicate {
		return malformed("handoff entries %d and %d share business reference %q", previous, index, entry.BusinessReference)
	}
	seen[entry.BusinessReference] = index
	return nil
}

func validateHandoffEntryDirection(returnReference string, entry LiabilityHandoffEntry) error {
	if entry.Kind == HandoffEntryPost {
		if entry.Reverses != "" {
			return malformed("post entry %q must not name a reversed posting", entry.BusinessReference)
		}
		return nil
	}
	if entry.Reverses == "" {
		return malformed("reverse entry %q names no earlier posting", entry.BusinessReference)
	}
	target, err := ParseBusinessReference(entry.Reverses)
	if err != nil {
		return malformed("reverse entry %q names no valid earlier posting: %v", entry.BusinessReference, err)
	}
	if target.Kind != HandoffEntryPost || target.ReturnReference != returnReference || target.VersionNo != entry.VersionNo {
		return malformed("reverse entry %q does not name an earlier posting of version %d", entry.BusinessReference, entry.VersionNo)
	}
	return nil
}

// Validate checks the version 1 acknowledgement payload.
func (p LiabilityHandoffAcknowledged) Validate() error {
	if err := checkHandoffSchema(SchemaLiabilityHandoffAcknowledged, p.SchemaID, p.SchemaVersion); err != nil {
		return err
	}
	if p.HandoffReference == "" || p.JournalReference == "" {
		return malformed("handoff acknowledgement is missing its handoff or journal reference")
	}
	if p.AcknowledgedAt.IsZero() {
		return malformed("handoff acknowledgement is missing acknowledged_at")
	}
	if _, offset := p.AcknowledgedAt.Zone(); offset != 0 {
		return malformed("handoff acknowledgement acknowledged_at is not in UTC")
	}
	if len(p.BusinessReferences) == 0 {
		return malformed("handoff acknowledgement names no business references")
	}
	seen := make(map[string]bool, len(p.BusinessReferences))
	for _, reference := range p.BusinessReferences {
		if _, err := ParseBusinessReference(reference); err != nil {
			return malformed("handoff acknowledgement: %v", err)
		}
		if seen[reference] {
			return malformed("handoff acknowledgement repeats business reference %q", reference)
		}
		seen[reference] = true
	}
	return nil
}

// Validate checks the version 1 refusal payload.
func (p LiabilityHandoffRefused) Validate() error {
	if err := checkHandoffSchema(SchemaLiabilityHandoffRefused, p.SchemaID, p.SchemaVersion); err != nil {
		return err
	}
	if p.HandoffReference == "" || p.Reason == "" {
		return malformed("handoff refusal is missing its handoff reference or reason")
	}
	return nil
}

// ReadLiabilityHandoffRequested decodes and validates one version 1 requested
// handoff payload.
func ReadLiabilityHandoffRequested(raw []byte) (LiabilityHandoffRequested, error) {
	var payload LiabilityHandoffRequested
	object, err := decodeHandoffPayload(raw, SchemaLiabilityHandoffRequested, &payload, []string{
		handoffReferenceField, "registration_reference", "taxpayer_reference", "tax_type",
		"return_reference", "return_type", "period_start", "period_end", "cause",
		"entries", "due_date", "statutory_due_date", "filed_at", "filed_on",
		"first_filed_on", "lateness", "refund_verify_hold",
	})
	if err != nil {
		return LiabilityHandoffRequested{}, fmt.Errorf("read liability handoff requested: %w", err)
	}
	if err := requireLatenessFields(object["lateness"]); err != nil {
		return LiabilityHandoffRequested{}, fmt.Errorf("read liability handoff requested: %w", err)
	}
	if err := payload.Validate(); err != nil {
		return LiabilityHandoffRequested{}, fmt.Errorf("read liability handoff requested: %w", err)
	}
	return payload, nil
}

// ReadLiabilityHandoffAcknowledged decodes and validates one version 1
// acknowledgement payload.
func ReadLiabilityHandoffAcknowledged(raw []byte) (LiabilityHandoffAcknowledged, error) {
	var payload LiabilityHandoffAcknowledged
	_, err := decodeHandoffPayload(raw, SchemaLiabilityHandoffAcknowledged, &payload, []string{
		handoffReferenceField, "business_references", "journal_reference", "acknowledged_at",
	})
	if err != nil {
		return LiabilityHandoffAcknowledged{}, fmt.Errorf("read liability handoff acknowledged: %w", err)
	}
	if err := payload.Validate(); err != nil {
		return LiabilityHandoffAcknowledged{}, fmt.Errorf("read liability handoff acknowledged: %w", err)
	}
	return payload, nil
}

// ReadLiabilityHandoffRefused decodes and validates one version 1 refusal
// payload.
func ReadLiabilityHandoffRefused(raw []byte) (LiabilityHandoffRefused, error) {
	var payload LiabilityHandoffRefused
	_, err := decodeHandoffPayload(raw, SchemaLiabilityHandoffRefused, &payload, []string{
		handoffReferenceField, "reason",
	})
	if err != nil {
		return LiabilityHandoffRefused{}, fmt.Errorf("read liability handoff refused: %w", err)
	}
	if err := payload.Validate(); err != nil {
		return LiabilityHandoffRefused{}, fmt.Errorf("read liability handoff refused: %w", err)
	}
	return payload, nil
}

func decodeHandoffPayload(raw []byte, schemaID string, out any, required []string) (map[string]json.RawMessage, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, malformed("decode %s payload: body must be a JSON object", schemaID)
	}
	if err := checkHandoffRawMarker(object, schemaID); err != nil {
		return nil, err
	}
	for _, field := range required {
		value, present := object[field]
		if !present {
			return nil, malformed("%s is missing %s", schemaID, field)
		}
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return nil, malformed("%s field %s must not be null", schemaID, field)
		}
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return nil, malformed("decode %s payload: %v", schemaID, err)
	}
	return object, nil
}

func checkHandoffRawMarker(object map[string]json.RawMessage, schemaID string) error {
	id, err := decodeHandoffMarkerString(object["schema_id"])
	if err != nil {
		return err
	}
	version, err := decodeHandoffMarkerInt(object["schema_version"])
	if err != nil {
		return err
	}
	return checkHandoffSchema(schemaID, id, version)
}

func decodeHandoffMarkerString(raw json.RawMessage) (string, error) {
	if len(raw) == 0 {
		return "", malformed("payload is missing schema_id")
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", malformed("payload schema_id is not a string")
	}
	return value, nil
}

func decodeHandoffMarkerInt(raw json.RawMessage) (int, error) {
	if len(raw) == 0 {
		return 0, malformed("payload is missing schema_version")
	}
	var value int
	if err := json.Unmarshal(raw, &value); err != nil {
		return 0, malformed("payload schema_version is not an integer")
	}
	return value, nil
}

func checkHandoffSchema(want, got string, version int) error {
	if got != want {
		return malformed("payload schema_id %q, want %q", got, want)
	}
	if version == 0 {
		return malformed("payload is missing schema_version")
	}
	if version != LiabilityHandoffSchemaVersion {
		return fmt.Errorf("%w: schema %q version %d", domain.ErrUnknownVersion, want, version)
	}
	return nil
}

func requireLatenessFields(raw json.RawMessage) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return malformed("lateness must be an object")
	}
	for _, field := range []string{"days_late", "nil", "deemed", "late_filings_in_lookback"} {
		value, present := fields[field]
		if !present {
			return malformed("lateness is missing %s", field)
		}
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return malformed("lateness field %s must not be null", field)
		}
	}
	return nil
}

func validHandoffCause(cause string) bool {
	switch cause {
	case HandoffCauseFirstPosting, HandoffCauseSupersede, HandoffCauseCancel,
		HandoffCauseRestore, HandoffCauseDeemedReplacement:
		return true
	default:
		return false
	}
}

func validHandoffDay(day string) bool {
	parsed, err := time.Parse("2006-01-02", day)
	return err == nil && parsed.Format("2006-01-02") == day
}
