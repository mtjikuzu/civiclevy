package enforcement

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// CaseObligation is one obligation covered by a non-filer case request.
type CaseObligation struct {
	Reference   string `json:"reference"`
	PeriodStart string `json:"period_start"`
	PeriodEnd   string `json:"period_end"`
	DueDate     string `json:"due_date"`
	DaysOverdue int    `json:"days_overdue"`
}

// CaseRequest is the received non-filer case request payload.
type CaseRequest struct {
	SchemaID                 string           `json:"schema_id"`
	SchemaVersion            int              `json:"schema_version"`
	RequestReference         string           `json:"request_reference"`
	TaxpayerReference        string           `json:"taxpayer_reference"`
	RegistrationReference    string           `json:"registration_reference"`
	TaxType                  string           `json:"tax_type"`
	Obligations              []CaseObligation `json:"obligations"`
	CollectionActionsBlocked bool             `json:"collection_actions_blocked"`
	RequestedOn              string           `json:"requested_on"`
}

// ReliefHoldPlaced is Enforcement's version 1 placed hold payload.
type ReliefHoldPlaced struct {
	SchemaID              string    `json:"schema_id"`
	SchemaVersion         int       `json:"schema_version"`
	HoldReference         string    `json:"hold_reference"`
	RegistrationReference string    `json:"registration_reference,omitempty"`
	TaxpayerReference     string    `json:"taxpayer_reference,omitempty"`
	TaxType               string    `json:"tax_type,omitempty"`
	EffectiveAt           time.Time `json:"effective_at"`
}

// Schema identifies ReliefHoldPlaced as a version 1 payload.
func (ReliefHoldPlaced) Schema() domain.PayloadSchema {
	return domain.VersionOne(SchemaReliefHoldPlaced)
}

// ReliefHoldLifted is Enforcement's version 1 lifted hold payload.
type ReliefHoldLifted struct {
	SchemaID              string    `json:"schema_id"`
	SchemaVersion         int       `json:"schema_version"`
	HoldReference         string    `json:"hold_reference"`
	RegistrationReference string    `json:"registration_reference,omitempty"`
	TaxpayerReference     string    `json:"taxpayer_reference,omitempty"`
	TaxType               string    `json:"tax_type,omitempty"`
	EffectiveAt           time.Time `json:"effective_at"`
}

// Schema identifies ReliefHoldLifted as a version 1 payload.
func (ReliefHoldLifted) Schema() domain.PayloadSchema {
	return domain.VersionOne(SchemaReliefHoldLifted)
}

// ReliefHoldInput is everything needed to place or lift a relief hold.
type ReliefHoldInput struct {
	HoldReference         string
	RegistrationReference string
	TaxpayerReference     string
	TaxType               string
	EffectiveAt           time.Time
}

func parseCaseRequest(payload []byte) (CaseRequest, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(payload, &object); err != nil || object == nil {
		return CaseRequest{}, malformed("case request payload must be a JSON object")
	}
	if err := checkMarker(object, SchemaNonFilerCaseRequested); err != nil {
		return CaseRequest{}, err
	}
	if err := requireCaseRequestFields(object); err != nil {
		return CaseRequest{}, err
	}
	var request CaseRequest
	if err := json.Unmarshal(payload, &request); err != nil {
		return CaseRequest{}, malformed("decode case request payload: %v", err)
	}
	if err := validateCaseRequest(request); err != nil {
		return CaseRequest{}, err
	}
	return request, nil
}

func requireCaseRequestFields(object map[string]json.RawMessage) error {
	if err := requireFields(object, "case request payload",
		"request_reference", "taxpayer_reference", "registration_reference",
		"tax_type", "obligations", "collection_actions_blocked", "requested_on"); err != nil {
		return err
	}
	var items []json.RawMessage
	if err := json.Unmarshal(object["obligations"], &items); err != nil || len(items) == 0 {
		return malformed("case request obligations must be a non-empty array")
	}
	for _, item := range items {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(item, &fields); err != nil || fields == nil {
			return malformed("each case request obligation must be an object")
		}
		if err := requireFields(fields, "case request obligation",
			"reference", "period_start", "period_end", "due_date", "days_overdue"); err != nil {
			return err
		}
	}
	return nil
}

func requireFields(fields map[string]json.RawMessage, label string, names ...string) error {
	for _, name := range names {
		value, present := fields[name]
		if !present {
			return malformed("%s is missing %s", label, name)
		}
		if strings.TrimSpace(string(value)) == "null" {
			return malformed("%s field %s must not be null", label, name)
		}
	}
	return nil
}

func checkMarker(object map[string]json.RawMessage, want string) error {
	id, version, err := decodeMarker(object)
	if err != nil {
		return err
	}
	if version == 0 {
		return malformed("payload is missing schema_version")
	}
	if version != SchemaVersion {
		return fmt.Errorf("%w: enforcement payload schema %q version %d",
			domain.ErrUnknownVersion, id, version)
	}
	if id != want {
		return malformed("enforcement payload schema_id %q, want %q", id, want)
	}
	return nil
}

func decodeMarker(object map[string]json.RawMessage) (string, int, error) {
	rawID, ok := object["schema_id"]
	if !ok {
		return "", 0, malformed("payload is missing schema_id")
	}
	var id string
	if err := json.Unmarshal(rawID, &id); err != nil || id == "" {
		return "", 0, malformed("payload schema_id is not a string")
	}
	rawVersion, ok := object["schema_version"]
	if !ok {
		return "", 0, malformed("payload is missing schema_version")
	}
	var version int
	if err := json.Unmarshal(rawVersion, &version); err != nil {
		return "", 0, malformed("payload schema_version is not an integer")
	}
	return id, version, nil
}

func validateCaseRequest(request CaseRequest) error {
	for _, value := range []string{
		request.RequestReference, request.TaxpayerReference,
		request.RegistrationReference, request.TaxType, request.RequestedOn,
	} {
		if blank(value) {
			return malformed("case request payload is missing a required field")
		}
	}
	if !validDay(request.RequestedOn) {
		return malformed("case request payload has invalid requested_on %q", request.RequestedOn)
	}
	if len(request.Obligations) == 0 {
		return malformed("case request payload covers no obligations")
	}
	seen := make(map[string]bool, len(request.Obligations))
	for _, obligation := range request.Obligations {
		if err := validateCaseObligation(obligation); err != nil {
			return err
		}
		if seen[obligation.Reference] {
			return malformed("case request payload repeats obligation %q", obligation.Reference)
		}
		seen[obligation.Reference] = true
	}
	return nil
}

func validateCaseObligation(obligation CaseObligation) error {
	if blank(obligation.Reference) {
		return malformed("case request obligation is missing its reference")
	}
	if !validDay(obligation.PeriodStart) || !validDay(obligation.PeriodEnd) ||
		obligation.PeriodEnd <= obligation.PeriodStart {
		return malformed("case request obligation %q has an invalid period", obligation.Reference)
	}
	if !validDay(obligation.DueDate) {
		return malformed("case request obligation %q has an invalid due date", obligation.Reference)
	}
	if obligation.DaysOverdue < 1 {
		return malformed("case request obligation %q has invalid days overdue %d",
			obligation.Reference, obligation.DaysOverdue)
	}
	return nil
}

func buildReliefHoldPlaced(in ReliefHoldInput) (ReliefHoldPlaced, error) {
	payload := ReliefHoldPlaced{
		SchemaID:              SchemaReliefHoldPlaced,
		SchemaVersion:         SchemaVersion,
		HoldReference:         in.HoldReference,
		RegistrationReference: in.RegistrationReference,
		TaxpayerReference:     in.TaxpayerReference,
		TaxType:               in.TaxType,
		EffectiveAt:           in.EffectiveAt.UTC(),
	}
	if err := validateReliefHold(payload.HoldReference, payload.RegistrationReference,
		payload.TaxpayerReference, payload.TaxType, payload.EffectiveAt); err != nil {
		return ReliefHoldPlaced{}, err
	}
	return payload, nil
}

func buildReliefHoldLifted(in ReliefHoldInput) (ReliefHoldLifted, error) {
	payload := ReliefHoldLifted{
		SchemaID:              SchemaReliefHoldLifted,
		SchemaVersion:         SchemaVersion,
		HoldReference:         in.HoldReference,
		RegistrationReference: in.RegistrationReference,
		TaxpayerReference:     in.TaxpayerReference,
		TaxType:               in.TaxType,
		EffectiveAt:           in.EffectiveAt.UTC(),
	}
	if err := validateReliefHold(payload.HoldReference, payload.RegistrationReference,
		payload.TaxpayerReference, payload.TaxType, payload.EffectiveAt); err != nil {
		return ReliefHoldLifted{}, err
	}
	return payload, nil
}

func validateReliefHold(holdReference, registrationReference, taxpayerReference,
	taxType string, effectiveAt time.Time,
) error {
	if blank(holdReference) {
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
	registrationScoped := !blank(registrationReference)
	taxpayerScoped := !blank(taxpayerReference) || !blank(taxType)
	if registrationScoped {
		if taxpayerScoped {
			return malformed("relief hold names both a registration and a taxpayer scope")
		}
		return nil
	}
	if blank(taxpayerReference) {
		return malformed("relief hold is missing registration_reference or taxpayer_reference")
	}
	if blank(taxType) {
		return malformed("relief hold taxpayer scope is missing tax_type")
	}
	return nil
}

func validDay(day string) bool {
	parsed, err := time.Parse("2006-01-02", day)
	return err == nil && parsed.Format("2006-01-02") == day
}

func blank(value string) bool {
	return strings.TrimSpace(value) == ""
}

func malformed(format string, args ...any) error {
	return fmt.Errorf("%w: %s", domain.ErrMalformedPayload, fmt.Sprintf(format, args...))
}
