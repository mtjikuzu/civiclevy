package accounting

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

var handoffAmountPattern = regexp.MustCompile(`^-?[0-9]{1,14}(\.[0-9]{1,9})?$`)

const (
	entryKindPost    = "post"
	entryKindReverse = "reverse"
)

// HandoffEntry is one ordered posting or reversal in a received handoff.
type HandoffEntry struct {
	Kind              string `json:"kind"`
	BusinessReference string `json:"business_reference"`
	VersionNo         int    `json:"version_no"`
	Amount            string `json:"amount"`
	Currency          string `json:"currency"`
	Reverses          string `json:"reverses,omitempty"`
}

// HandoffLateness carries filing lateness facts.
type HandoffLateness struct {
	DaysLate              int  `json:"days_late"`
	Nil                   bool `json:"nil"`
	Deemed                bool `json:"deemed"`
	LateFilingsInLookback int  `json:"late_filings_in_lookback"`
}

// HandoffRequest is the received liability handoff payload accounting applies.
type HandoffRequest struct {
	SchemaID              string          `json:"schema_id"`
	SchemaVersion         int             `json:"schema_version"`
	HandoffReference      string          `json:"handoff_reference"`
	RegistrationReference string          `json:"registration_reference"`
	TaxpayerReference     string          `json:"taxpayer_reference"`
	TaxType               string          `json:"tax_type"`
	ReturnReference       string          `json:"return_reference"`
	ReturnType            string          `json:"return_type"`
	PeriodStart           string          `json:"period_start"`
	PeriodEnd             string          `json:"period_end"`
	Cause                 string          `json:"cause"`
	Entries               []HandoffEntry  `json:"entries"`
	DueDate               string          `json:"due_date"`
	StatutoryDueDate      string          `json:"statutory_due_date"`
	FiledAt               time.Time       `json:"filed_at"`
	FiledOn               string          `json:"filed_on"`
	FirstFiledOn          string          `json:"first_filed_on"`
	Lateness              HandoffLateness `json:"lateness"`
	RefundVerifyHold      bool            `json:"refund_verify_hold"`
}

// LiabilityHandoffAcknowledged is accounting's version 1 acknowledgement.
type LiabilityHandoffAcknowledged struct {
	SchemaID           string    `json:"schema_id"`
	SchemaVersion      int       `json:"schema_version"`
	HandoffReference   string    `json:"handoff_reference"`
	BusinessReferences []string  `json:"business_references"`
	JournalReference   string    `json:"journal_reference"`
	AcknowledgedAt     time.Time `json:"acknowledged_at"`
}

// Schema identifies the acknowledgement as a version 1 payload.
func (LiabilityHandoffAcknowledged) Schema() domain.PayloadSchema {
	return domain.VersionOne(SchemaLiabilityHandoffAcknowledged)
}

// LiabilityHandoffRefused is accounting's version 1 refusal.
type LiabilityHandoffRefused struct {
	SchemaID         string `json:"schema_id"`
	SchemaVersion    int    `json:"schema_version"`
	HandoffReference string `json:"handoff_reference"`
	Reason           string `json:"reason"`
}

// Schema identifies the refusal as a version 1 payload.
func (LiabilityHandoffRefused) Schema() domain.PayloadSchema {
	return domain.VersionOne(SchemaLiabilityHandoffRefused)
}

func buildAcknowledged(handoffReference string, businessReferences []string, journalReference string, at time.Time) LiabilityHandoffAcknowledged {
	return LiabilityHandoffAcknowledged{
		SchemaID:           SchemaLiabilityHandoffAcknowledged,
		SchemaVersion:      SchemaVersion,
		HandoffReference:   handoffReference,
		BusinessReferences: append([]string(nil), businessReferences...),
		JournalReference:   journalReference,
		AcknowledgedAt:     at.UTC(),
	}
}

func buildRefused(handoffReference, reason string) LiabilityHandoffRefused {
	return LiabilityHandoffRefused{
		SchemaID:         SchemaLiabilityHandoffRefused,
		SchemaVersion:    SchemaVersion,
		HandoffReference: handoffReference,
		Reason:           reason,
	}
}

func parseHandoff(payload []byte) (HandoffRequest, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(payload, &object); err != nil || object == nil {
		return HandoffRequest{}, malformed("handoff payload must be a JSON object")
	}
	if err := checkHandoffMarker(object); err != nil {
		return HandoffRequest{}, err
	}
	var handoff HandoffRequest
	if err := json.Unmarshal(payload, &handoff); err != nil {
		return HandoffRequest{}, malformed("decode handoff payload: %v", err)
	}
	if err := validateHandoff(handoff); err != nil {
		return HandoffRequest{}, err
	}
	return handoff, nil
}

func checkHandoffMarker(object map[string]json.RawMessage) error {
	rawID, ok := object["schema_id"]
	if !ok {
		return malformed("handoff payload is missing schema_id")
	}
	var id string
	if err := json.Unmarshal(rawID, &id); err != nil || id == "" {
		return malformed("handoff payload schema_id is not a string")
	}
	rawVersion, ok := object["schema_version"]
	if !ok {
		return malformed("handoff payload is missing schema_version")
	}
	var version int
	if err := json.Unmarshal(rawVersion, &version); err != nil {
		return malformed("handoff payload schema_version is not an integer")
	}
	if version != SchemaVersion {
		return fmt.Errorf("%w: handoff payload schema %q version %d",
			domain.ErrUnknownVersion, id, version)
	}
	if id != SchemaLiabilityHandoffRequested {
		return malformed("handoff payload schema_id %q, want %q", id, SchemaLiabilityHandoffRequested)
	}
	return nil
}

func validateHandoff(handoff HandoffRequest) error {
	for label, value := range map[string]string{
		"handoff_reference":      handoff.HandoffReference,
		"registration_reference": handoff.RegistrationReference,
		"taxpayer_reference":     handoff.TaxpayerReference,
		"tax_type":               handoff.TaxType,
		"return_reference":       handoff.ReturnReference,
		"return_type":            handoff.ReturnType,
		"period_start":           handoff.PeriodStart,
		"period_end":             handoff.PeriodEnd,
		"cause":                  handoff.Cause,
		"due_date":               handoff.DueDate,
		"statutory_due_date":     handoff.StatutoryDueDate,
		"filed_on":               handoff.FiledOn,
		"first_filed_on":         handoff.FirstFiledOn,
	} {
		if strings.TrimSpace(value) == "" {
			return malformed("handoff payload is missing %s", label)
		}
	}
	if handoff.FiledAt.IsZero() {
		return malformed("handoff payload is missing filed_at")
	}
	if handoff.Lateness.DaysLate < 0 || handoff.Lateness.LateFilingsInLookback < 0 {
		return malformed("handoff payload has a negative lateness count")
	}
	if len(handoff.Entries) == 0 {
		return malformed("handoff payload has no entries")
	}
	return validateHandoffEntries(handoff.Entries)
}

func validateHandoffEntries(entries []HandoffEntry) error {
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if err := validateHandoffEntry(entry); err != nil {
			return err
		}
		if seen[entry.BusinessReference] {
			return malformed("handoff payload repeats business reference %q", entry.BusinessReference)
		}
		seen[entry.BusinessReference] = true
	}
	return nil
}

func validateHandoffEntry(entry HandoffEntry) error {
	if entry.Kind != entryKindPost && entry.Kind != entryKindReverse {
		return malformed("handoff entry has unknown kind %q", entry.Kind)
	}
	if strings.TrimSpace(entry.BusinessReference) == "" {
		return malformed("handoff entry is missing business_reference")
	}
	if entry.VersionNo < 1 {
		return malformed("handoff entry has invalid version %d", entry.VersionNo)
	}
	if !handoffAmountPattern.MatchString(entry.Amount) {
		return malformed("handoff entry has invalid amount %q", entry.Amount)
	}
	if strings.TrimSpace(entry.Currency) == "" {
		return malformed("handoff entry is missing currency")
	}
	if entry.Kind == entryKindPost && entry.Reverses != "" {
		return malformed("post entry %q must not name a reversed posting", entry.BusinessReference)
	}
	if entry.Kind == entryKindReverse && (entry.Reverses == "" || entry.Reverses == entry.BusinessReference) {
		return malformed("reverse entry %q names no valid earlier posting", entry.BusinessReference)
	}
	return nil
}

// digestPayload returns a stable digest over the payload object independent of
// key order and whitespace, using json.Number to preserve numeric spelling.
func digestPayload(payload []byte) (string, error) {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return "", malformed("decode handoff payload digest: %v", err)
	}
	canonical, err := json.Marshal(value)
	if err != nil {
		return "", malformed("encode handoff payload digest: %v", err)
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

func businessReferences(handoff HandoffRequest) []string {
	refs := make([]string, 0, len(handoff.Entries))
	for _, entry := range handoff.Entries {
		refs = append(refs, entry.BusinessReference)
	}
	return refs
}

func malformed(format string, args ...any) error {
	return fmt.Errorf("%w: %s", domain.ErrMalformedPayload, fmt.Sprintf(format, args...))
}
