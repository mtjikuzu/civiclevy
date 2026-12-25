package filing

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Enforcement contract names shared with api/asyncapi-filing.yaml.
const (
	// ActionNonFilerCaseRequested is the Filing action that asks Enforcement
	// to open a non-filer case.
	ActionNonFilerCaseRequested = "non_filer_case_requested"
	// SchemaNonFilerCaseRequested names the requested payload.
	SchemaNonFilerCaseRequested = "NonFilerCaseRequested"
	// SchemaNonFilerCaseObligation names one covered obligation in the case
	// request payload.
	SchemaNonFilerCaseObligation = "NonFilerCaseObligation"
	// EventReliefHoldPlaced is Enforcement's action that places a relief hold.
	EventReliefHoldPlaced = "relief_hold_placed"
	// EventReliefHoldLifted is Enforcement's action that lifts a relief hold.
	EventReliefHoldLifted = "relief_hold_lifted"
	// SchemaReliefHoldPlaced names Enforcement's placed hold payload.
	SchemaReliefHoldPlaced = "ReliefHoldPlaced"
	// SchemaReliefHoldLifted names Enforcement's lifted hold payload.
	SchemaReliefHoldLifted = "ReliefHoldLifted"
	// EnforcementSource is the CloudEvents source of Enforcement events.
	EnforcementSource = "urn:civiclevy:enforcement"
	// EnforcementSchemaVersion is the only supported enforcement contract
	// version.
	EnforcementSchemaVersion = 1
)

const (
	contractRegistrationReferenceField = "registration_reference"
	contractTaxpayerReferenceField     = "taxpayer_reference"
	contractTaxTypeField               = "tax_type"
)

// NonFilerCaseObligation is one obligation covered by a non-filer case
// request.
type NonFilerCaseObligation struct {
	Reference   string `json:"reference"`
	PeriodStart string `json:"period_start"`
	PeriodEnd   string `json:"period_end"`
	DueDate     string `json:"due_date"`
	DaysOverdue int    `json:"days_overdue"`
}

// NonFilerCaseRequested is the version 1 outbound non-filer case request
// payload.
type NonFilerCaseRequested struct {
	SchemaID                 string                   `json:"schema_id"`
	SchemaVersion            int                      `json:"schema_version"`
	RequestReference         string                   `json:"request_reference"`
	TaxpayerReference        string                   `json:"taxpayer_reference"`
	RegistrationReference    string                   `json:"registration_reference"`
	TaxType                  string                   `json:"tax_type"`
	Obligations              []NonFilerCaseObligation `json:"obligations"`
	CollectionActionsBlocked bool                     `json:"collection_actions_blocked"`
	RequestedOn              string                   `json:"requested_on"`
}

// Schema identifies NonFilerCaseRequested as a version 1 Filing payload.
func (NonFilerCaseRequested) Schema() domain.PayloadSchema {
	return domain.VersionOne(SchemaNonFilerCaseRequested)
}

// NonFilerCaseRequestInput is everything needed to build a case request.
type NonFilerCaseRequestInput struct {
	RequestReference         string
	TaxpayerReference        string
	RegistrationReference    string
	TaxType                  string
	Obligations              []NonFilerCaseObligation
	CollectionActionsBlocked bool
	RequestedOn              string
}

// BuildNonFilerCaseRequested builds and validates a version 1 case request.
func BuildNonFilerCaseRequested(in NonFilerCaseRequestInput) (NonFilerCaseRequested, error) {
	payload := NonFilerCaseRequested{
		SchemaID:                 SchemaNonFilerCaseRequested,
		SchemaVersion:            EnforcementSchemaVersion,
		RequestReference:         in.RequestReference,
		TaxpayerReference:        in.TaxpayerReference,
		RegistrationReference:    in.RegistrationReference,
		TaxType:                  in.TaxType,
		Obligations:              append([]NonFilerCaseObligation(nil), in.Obligations...),
		CollectionActionsBlocked: in.CollectionActionsBlocked,
		RequestedOn:              in.RequestedOn,
	}
	if err := payload.Validate(); err != nil {
		return NonFilerCaseRequested{}, err
	}
	return payload, nil
}

// Validate checks the version 1 non-filer case request payload.
func (p NonFilerCaseRequested) Validate() error {
	if err := checkHandoffSchema(SchemaNonFilerCaseRequested, p.SchemaID, p.SchemaVersion); err != nil {
		return err
	}
	if err := validateNonFilerRequestFields(p); err != nil {
		return err
	}
	return validateNonFilerObligations(p.Obligations)
}

func validateNonFilerRequestFields(p NonFilerCaseRequested) error {
	for _, value := range []string{
		p.RequestReference, p.TaxpayerReference, p.RegistrationReference,
		p.TaxType, p.RequestedOn,
	} {
		if blankContractValue(value) {
			return malformed("non-filer case request is missing a required field")
		}
	}
	if !validHandoffDay(p.RequestedOn) {
		return malformed("non-filer case request has invalid requested_on %q", p.RequestedOn)
	}
	return nil
}

func validateNonFilerObligations(obligations []NonFilerCaseObligation) error {
	if len(obligations) == 0 {
		return malformed("non-filer case request covers no obligations")
	}
	seen := make(map[string]bool, len(obligations))
	for _, obligation := range obligations {
		if err := validateNonFilerObligation(obligation); err != nil {
			return err
		}
		if seen[obligation.Reference] {
			return malformed("non-filer case request repeats obligation %q", obligation.Reference)
		}
		seen[obligation.Reference] = true
	}
	return nil
}

func validateNonFilerObligation(obligation NonFilerCaseObligation) error {
	if blankContractValue(obligation.Reference) {
		return malformed("non-filer obligation is missing its reference")
	}
	if !validHandoffDay(obligation.PeriodStart) || !validHandoffDay(obligation.PeriodEnd) ||
		obligation.PeriodEnd <= obligation.PeriodStart {
		return malformed("non-filer obligation %q has an invalid period", obligation.Reference)
	}
	if !validHandoffDay(obligation.DueDate) {
		return malformed("non-filer obligation %q has an invalid due date", obligation.Reference)
	}
	if obligation.DaysOverdue < 1 {
		return malformed("non-filer obligation %q has invalid days overdue %d",
			obligation.Reference, obligation.DaysOverdue)
	}
	return nil
}

// ReliefHoldPlaced is Enforcement's version 1 payload that places a relief
// hold.
type ReliefHoldPlaced struct {
	SchemaID              string    `json:"schema_id"`
	SchemaVersion         int       `json:"schema_version"`
	HoldReference         string    `json:"hold_reference"`
	RegistrationReference string    `json:"registration_reference,omitempty"`
	TaxpayerReference     string    `json:"taxpayer_reference,omitempty"`
	TaxType               string    `json:"tax_type,omitempty"`
	EffectiveAt           time.Time `json:"effective_at"`
}

// ReliefHoldLifted is Enforcement's version 1 payload that lifts a relief
// hold.
type ReliefHoldLifted struct {
	SchemaID              string    `json:"schema_id"`
	SchemaVersion         int       `json:"schema_version"`
	HoldReference         string    `json:"hold_reference"`
	RegistrationReference string    `json:"registration_reference,omitempty"`
	TaxpayerReference     string    `json:"taxpayer_reference,omitempty"`
	TaxType               string    `json:"tax_type,omitempty"`
	EffectiveAt           time.Time `json:"effective_at"`
}

// ReliefHoldInput is everything needed to build a relief hold payload. A
// hold targets either a registration or a taxpayer and tax type.
type ReliefHoldInput struct {
	HoldReference         string
	RegistrationReference string
	TaxpayerReference     string
	TaxType               string
	EffectiveAt           time.Time
}

// BuildReliefHoldPlaced builds and validates Enforcement's version 1 placed
// hold payload.
func BuildReliefHoldPlaced(in ReliefHoldInput) (ReliefHoldPlaced, error) {
	payload := ReliefHoldPlaced{
		SchemaID:              SchemaReliefHoldPlaced,
		SchemaVersion:         EnforcementSchemaVersion,
		HoldReference:         in.HoldReference,
		RegistrationReference: in.RegistrationReference,
		TaxpayerReference:     in.TaxpayerReference,
		TaxType:               in.TaxType,
		EffectiveAt:           in.EffectiveAt.UTC(),
	}
	if err := payload.Validate(); err != nil {
		return ReliefHoldPlaced{}, err
	}
	return payload, nil
}

// BuildReliefHoldLifted builds and validates Enforcement's version 1 lifted
// hold payload.
func BuildReliefHoldLifted(in ReliefHoldInput) (ReliefHoldLifted, error) {
	payload := ReliefHoldLifted{
		SchemaID:              SchemaReliefHoldLifted,
		SchemaVersion:         EnforcementSchemaVersion,
		HoldReference:         in.HoldReference,
		RegistrationReference: in.RegistrationReference,
		TaxpayerReference:     in.TaxpayerReference,
		TaxType:               in.TaxType,
		EffectiveAt:           in.EffectiveAt.UTC(),
	}
	if err := payload.Validate(); err != nil {
		return ReliefHoldLifted{}, err
	}
	return payload, nil
}

// Validate checks the version 1 placed hold payload.
func (p ReliefHoldPlaced) Validate() error {
	if err := checkHandoffSchema(SchemaReliefHoldPlaced, p.SchemaID, p.SchemaVersion); err != nil {
		return err
	}
	return validateReliefHold(p.HoldReference, p.RegistrationReference,
		p.TaxpayerReference, p.TaxType, p.EffectiveAt)
}

// Validate checks the version 1 lifted hold payload.
func (p ReliefHoldLifted) Validate() error {
	if err := checkHandoffSchema(SchemaReliefHoldLifted, p.SchemaID, p.SchemaVersion); err != nil {
		return err
	}
	return validateReliefHold(p.HoldReference, p.RegistrationReference,
		p.TaxpayerReference, p.TaxType, p.EffectiveAt)
}

func validateReliefHold(holdReference, registrationReference, taxpayerReference,
	taxType string, effectiveAt time.Time,
) error {
	if blankContractValue(holdReference) {
		return malformed("relief hold is missing hold_reference")
	}
	if err := validateReliefHoldTarget(registrationReference, taxpayerReference, taxType); err != nil {
		return err
	}
	if effectiveAt.IsZero() {
		return malformed("relief hold is missing effective_at")
	}
	if _, offset := effectiveAt.Zone(); offset != 0 {
		return malformed("relief hold effective_at is not in UTC")
	}
	return nil
}

func validateReliefHoldTarget(registrationReference, taxpayerReference, taxType string) error {
	registrationScoped := !blankContractValue(registrationReference)
	taxpayerScoped := !blankContractValue(taxpayerReference) || !blankContractValue(taxType)
	if registrationScoped {
		if taxpayerScoped {
			return malformed("relief hold names both a registration and a taxpayer scope")
		}
		return nil
	}
	if blankContractValue(taxpayerReference) {
		return malformed("relief hold is missing registration_reference or taxpayer_reference")
	}
	if blankContractValue(taxType) {
		return malformed("relief hold taxpayer scope is missing tax_type")
	}
	return nil
}

// ReadNonFilerCaseRequested decodes and validates one version 1 non-filer case
// request payload.
func ReadNonFilerCaseRequested(raw []byte) (NonFilerCaseRequested, error) {
	var payload NonFilerCaseRequested
	object, err := decodeHandoffPayload(raw, SchemaNonFilerCaseRequested, &payload, []string{
		"request_reference", contractTaxpayerReferenceField, contractRegistrationReferenceField,
		contractTaxTypeField, "obligations", "collection_actions_blocked", "requested_on",
	})
	if err != nil {
		return NonFilerCaseRequested{}, fmt.Errorf("read non-filer case requested: %w", err)
	}
	if err := requireNonFilerObligationFields(object["obligations"]); err != nil {
		return NonFilerCaseRequested{}, fmt.Errorf("read non-filer case requested: %w", err)
	}
	if err := payload.Validate(); err != nil {
		return NonFilerCaseRequested{}, fmt.Errorf("read non-filer case requested: %w", err)
	}
	return payload, nil
}

func requireNonFilerObligationFields(raw json.RawMessage) error {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil || len(items) == 0 {
		return malformed("obligations must be a non-empty array")
	}
	for _, item := range items {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(item, &fields); err != nil || fields == nil {
			return malformed("each obligation must be an object")
		}
		if err := requireObjectFields(fields, "obligation",
			"reference", "period_start", "period_end", "due_date", "days_overdue"); err != nil {
			return err
		}
	}
	return nil
}

func requireObjectFields(fields map[string]json.RawMessage, label string, names ...string) error {
	for _, name := range names {
		value, present := fields[name]
		if !present {
			return malformed("%s is missing %s", label, name)
		}
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return malformed("%s field %s must not be null", label, name)
		}
	}
	return nil
}

// ReadReliefHoldPlaced decodes and validates one version 1 placed hold
// payload.
func ReadReliefHoldPlaced(raw []byte) (ReliefHoldPlaced, error) {
	var payload ReliefHoldPlaced
	if err := decodeReliefHold(raw, SchemaReliefHoldPlaced, &payload); err != nil {
		return ReliefHoldPlaced{}, fmt.Errorf("read relief hold placed: %w", err)
	}
	if err := payload.Validate(); err != nil {
		return ReliefHoldPlaced{}, fmt.Errorf("read relief hold placed: %w", err)
	}
	return payload, nil
}

// ReadReliefHoldLifted decodes and validates one version 1 lifted hold
// payload.
func ReadReliefHoldLifted(raw []byte) (ReliefHoldLifted, error) {
	var payload ReliefHoldLifted
	if err := decodeReliefHold(raw, SchemaReliefHoldLifted, &payload); err != nil {
		return ReliefHoldLifted{}, fmt.Errorf("read relief hold lifted: %w", err)
	}
	if err := payload.Validate(); err != nil {
		return ReliefHoldLifted{}, fmt.Errorf("read relief hold lifted: %w", err)
	}
	return payload, nil
}

func decodeReliefHold(raw []byte, schemaID string, out any) error {
	object, err := decodeHandoffPayload(raw, schemaID, out,
		[]string{"hold_reference", "effective_at"})
	if err != nil {
		return err
	}
	return rejectNullReliefHoldScope(object)
}

func rejectNullReliefHoldScope(object map[string]json.RawMessage) error {
	for _, field := range []string{
		contractRegistrationReferenceField, contractTaxpayerReferenceField, contractTaxTypeField,
	} {
		value, present := object[field]
		if present && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return malformed("relief hold field %s must not be null", field)
		}
	}
	return nil
}

func blankContractValue(value string) bool {
	return strings.TrimSpace(value) == ""
}
