package accounting

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Versioned payload names in the Accounting catalogue.
const (
	SchemaLiabilityHandoffRequested    = "LiabilityHandoffRequested"
	SchemaLiabilityHandoffAcknowledged = "LiabilityHandoffAcknowledged"
	SchemaLiabilityHandoffRefused      = "LiabilityHandoffRefused"
)

// LiabilityHandoffRequested is Accounting's view of Filing's v1 instruction.
type LiabilityHandoffRequested struct {
	SchemaID         string                  `json:"schema_id"`
	SchemaVersion    int                     `json:"schema_version"`
	HandoffReference string                  `json:"handoff_reference"`
	Cause            string                  `json:"cause"`
	Entries          []LiabilityHandoffEntry `json:"entries"`
	RefundVerifyHold bool                    `json:"refund_verify_hold"`

	TaxpayerReference     string `json:"taxpayer_reference"`
	RegistrationReference string `json:"registration_reference"`
	TaxType               string `json:"tax_type"`
	ReturnReference       string `json:"return_reference"`
	ReturnType            string `json:"return_type"`
	PeriodStart           string `json:"period_start"`
	PeriodEnd             string `json:"period_end"`

	StatutoryDueDate string                   `json:"statutory_due_date"`
	DueDate          string                   `json:"due_date"`
	FirstFiledOn     string                   `json:"first_filed_on"`
	FiledOn          string                   `json:"filed_on"`
	FiledAt          time.Time                `json:"filed_at"`
	Lateness         LiabilityHandoffLateness `json:"lateness"`
}

// LiabilityHandoffEntry describes one movement in Filing's supplied order.
type LiabilityHandoffEntry struct {
	BusinessReference string `json:"business_reference"`
	Kind              string `json:"kind"`
	VersionNo         int    `json:"version_no"`
	Reverses          string `json:"reverses,omitempty"`
	Amount            string `json:"amount"`
	Currency          string `json:"currency"`
}

// LiabilityHandoffLateness records the facts supplied by Filing.
type LiabilityHandoffLateness struct {
	DaysLate              int  `json:"days_late"`
	LateFilingsInLookback int  `json:"late_filings_in_lookback"`
	Nil                   bool `json:"nil"`
	Deemed                bool `json:"deemed"`
}

// ReadLiabilityHandoffRequested checks the v1 wire format. Posting rules and
// pack-dependent validation belong to instruction intake.
func ReadLiabilityHandoffRequested(raw []byte) (LiabilityHandoffRequested, error) {
	// Check the marker before interpreting version-specific fields. Retain
	// the raw facts because zero and false are both valid in version one.
	var marker struct {
		domain.PayloadSchema
		Hold     *json.RawMessage `json:"refund_verify_hold"`
		Lateness json.RawMessage  `json:"lateness"`
	}
	if err := json.Unmarshal(raw, &marker); err != nil || marker.SchemaID == "" {
		return LiabilityHandoffRequested{}, fmt.Errorf("%w: missing or invalid handoff schema", domain.ErrMalformedPayload)
	}
	if err := marker.CheckSchema(SchemaLiabilityHandoffRequested); err != nil {
		return LiabilityHandoffRequested{}, fmt.Errorf("%w: %s version %d", err, marker.SchemaID, marker.SchemaVersion)
	}
	var request LiabilityHandoffRequested
	if err := json.Unmarshal(raw, &request); err != nil {
		return LiabilityHandoffRequested{}, fmt.Errorf("%w: decode handoff: %w", domain.ErrMalformedPayload, err)
	}
	if marker.Hold == nil {
		return LiabilityHandoffRequested{}, fmt.Errorf("%w: missing refund_verify_hold", domain.ErrMalformedPayload)
	}
	if err := request.checkFields(marker.Lateness); err != nil {
		return LiabilityHandoffRequested{}, err
	}
	return request, nil
}

func (r LiabilityHandoffRequested) checkFields(lateness json.RawMessage) error {
	for _, field := range []string{r.HandoffReference, r.Cause, r.TaxpayerReference, r.RegistrationReference,
		r.TaxType, r.ReturnReference, r.ReturnType, r.PeriodStart, r.PeriodEnd, r.DueDate,
		r.StatutoryDueDate, r.FiledOn, r.FirstFiledOn} {
		if strings.TrimSpace(field) == "" {
			return fmt.Errorf("%w: incomplete handoff", domain.ErrMalformedPayload)
		}
	}
	if r.FiledAt.IsZero() || len(r.Entries) == 0 {
		return fmt.Errorf("%w: handoff requires filed_at and entries", domain.ErrMalformedPayload)
	}
	for i, entry := range r.Entries {
		if !entry.validFor(r.ReturnReference) {
			return fmt.Errorf("%w: invalid handoff entry %d", domain.ErrMalformedPayload, i)
		}
	}
	return checkLateness(lateness)
}

func (e LiabilityHandoffEntry) validFor(returnRef string) bool {
	const maxWireScale = 9
	if _, err := domain.ParseDecimal(strings.TrimPrefix(e.Amount, "-"), maxWireScale); err != nil || strings.TrimSpace(e.Currency) == "" {
		return false
	}
	prefix := fmt.Sprintf("%s/v%d/", returnRef, e.VersionNo)
	if !validBusinessReference(e.BusinessReference) || !strings.HasPrefix(e.BusinessReference, prefix+e.Kind+"/") {
		return false
	}
	if e.Kind == "post" {
		return e.Reverses == ""
	}
	return validBusinessReference(e.Reverses) && strings.HasPrefix(e.Reverses, prefix+"post/")
}

func checkLateness(raw json.RawMessage) error {
	var fields map[string]*json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return fmt.Errorf("%w: missing handoff lateness", domain.ErrMalformedPayload)
	}
	for _, key := range []string{"days_late", "late_filings_in_lookback", "nil", "deemed"} {
		if fields[key] == nil {
			return fmt.Errorf("%w: handoff requires lateness.%s", domain.ErrMalformedPayload, key)
		}
	}
	return nil
}

// LiabilityHandoffAcknowledged identifies the single journal for every
// business reference applied in the handoff.
type LiabilityHandoffAcknowledged struct {
	SchemaID           string    `json:"schema_id"`
	SchemaVersion      int       `json:"schema_version"`
	HandoffReference   string    `json:"handoff_reference"`
	JournalReference   string    `json:"journal_reference"`
	BusinessReferences []string  `json:"business_references"`
	AcknowledgedAt     time.Time `json:"acknowledged_at"`
}

// Schema identifies the acknowledgement for the outbox.
func (LiabilityHandoffAcknowledged) Schema() domain.PayloadSchema {
	return domain.VersionOne(SchemaLiabilityHandoffAcknowledged)
}

// BuildLiabilityHandoffAcknowledged preserves the order of the applied entries.
func BuildLiabilityHandoffAcknowledged(handoff string, references []string, journal string, at time.Time) (LiabilityHandoffAcknowledged, error) {
	if strings.TrimSpace(handoff) == "" || strings.TrimSpace(journal) == "" || at.IsZero() || len(references) == 0 {
		return LiabilityHandoffAcknowledged{}, fmt.Errorf("%w: incomplete handoff acknowledgement", domain.ErrMalformedPayload)
	}
	seen := make(map[string]bool, len(references))
	for _, ref := range references {
		if seen[ref] || !validBusinessReference(ref) {
			return LiabilityHandoffAcknowledged{}, fmt.Errorf("%w: invalid or repeated business reference %q", domain.ErrMalformedPayload, ref)
		}
		seen[ref] = true
	}
	schema := domain.VersionOne(SchemaLiabilityHandoffAcknowledged)
	return LiabilityHandoffAcknowledged{
		SchemaID: schema.SchemaID, SchemaVersion: schema.SchemaVersion,
		HandoffReference: handoff, JournalReference: journal,
		BusinessReferences: slices.Clone(references), AcknowledgedAt: at.UTC(),
	}, nil
}

var businessReference = regexp.MustCompile(`^[^/ \t\r\n]+/v([1-9][0-9]*)/(post|reverse)/([1-9][0-9]*)$`)

func validBusinessReference(ref string) bool {
	parts := businessReference.FindStringSubmatch(ref)
	if parts == nil {
		return false
	}
	// Filing reads both numbers as positive Go ints.
	_, versionErr := strconv.Atoi(parts[1])
	_, sequenceErr := strconv.Atoi(parts[3])
	return versionErr == nil && sequenceErr == nil
}

// LiabilityHandoffRefused explains why the handoff could not be applied.
type LiabilityHandoffRefused struct {
	SchemaID         string `json:"schema_id"`
	SchemaVersion    int    `json:"schema_version"`
	HandoffReference string `json:"handoff_reference"`
	Reason           string `json:"reason"`
}

// Schema identifies the refusal for the outbox.
func (LiabilityHandoffRefused) Schema() domain.PayloadSchema {
	return domain.VersionOne(SchemaLiabilityHandoffRefused)
}

// BuildLiabilityHandoffRefused builds the v1 response for an unapplied handoff.
func BuildLiabilityHandoffRefused(handoff, reason string) (LiabilityHandoffRefused, error) {
	if strings.TrimSpace(handoff) == "" || strings.TrimSpace(reason) == "" {
		return LiabilityHandoffRefused{}, fmt.Errorf("%w: handoff refusal requires reference and reason", domain.ErrMalformedPayload)
	}
	schema := domain.VersionOne(SchemaLiabilityHandoffRefused)
	return LiabilityHandoffRefused{
		SchemaID: schema.SchemaID, SchemaVersion: schema.SchemaVersion,
		HandoffReference: handoff, Reason: reason,
	}, nil
}
