package registration

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/protected"
)

const (
	// ActionProfileIntervalRecorded records that an approved profile revision
	// was indexed by effective date and recording time. The entry carries field
	// identifiers and timing metadata only, never protected field values.
	ActionProfileIntervalRecorded = "profile_interval_recorded"

	purposeProfileIntervals = "profile_effective_intervals"
	targetKindProfile       = "party_profile"
)

// EffectiveProfile is the profile snapshot effective on a date, read with an
// optional recording cutoff.
type EffectiveProfile struct {
	Party         string        `json:"party"`
	Revision      int           `json:"revision"`
	EffectiveDate string        `json:"effective_date"`
	RecordedAt    time.Time     `json:"recorded_at"`
	Profile       party.Profile `json:"profile"`
}

// ProfileFieldFact is one indexed protected field change. Values stay sealed
// at rest and redact themselves when formatted or logged.
type ProfileFieldFact struct {
	Party         string          `json:"party"`
	Revision      int             `json:"revision"`
	FieldPath     string          `json:"field_path"`
	EffectiveDate string          `json:"effective_date"`
	RecordedAt    time.Time       `json:"recorded_at"`
	Application   string          `json:"application,omitempty"`
	ChangeSet     string          `json:"change_set,omitempty"`
	Before        protected.Value `json:"before"`
	After         protected.Value `json:"after"`
}

func (f ProfileFieldFact) safeText() string {
	return "ProfileFieldFact{party:" + f.Party + ", revision:" + fmt.Sprintf("%d", f.Revision) +
		", field_path:" + f.FieldPath + ", effective_date:" + f.EffectiveDate +
		", recorded_at:" + f.RecordedAt.UTC().Format(time.RFC3339) +
		", before:" + redactedFieldChange + ", after:" + redactedFieldChange + "}"
}

// String returns a redacted representation.
func (f ProfileFieldFact) String() string {
	return f.safeText()
}

// Format redacts protected values for every fmt verb.
func (f ProfileFieldFact) Format(state fmt.State, _ rune) {
	_, _ = io.WriteString(state, f.safeText())
}

// GoString returns a redacted Go-syntax representation for %#v.
func (f ProfileFieldFact) GoString() string {
	return f.safeText()
}

// LogValue redacts protected values for slog.
func (f ProfileFieldFact) LogValue() slog.Value {
	return slog.StringValue(f.safeText())
}

type profileIntervalRecordInput struct {
	Party         string
	Revision      int
	Application   string
	ChangeSet     string
	EffectiveDate string
	RecordedAt    time.Time
	Actor         domain.PrincipalID
	Office        string
	RequestID     string
	Reason        string
}

type storedFieldFactRow struct {
	Party         string
	Revision      int
	FieldPath     string
	EffectiveDate string
	RecordedAt    time.Time
	Application   string
	ChangeSet     string
	BeforeCipher  []byte
	AfterCipher   []byte
}

func resolveEffectiveDate(requested string, now time.Time) string {
	requested = strings.TrimSpace(requested)
	if requested != "" {
		return requested
	}
	return now.UTC().Format(time.DateOnly)
}

func profileRevisionFieldChanges(previous *party.Profile, next party.Profile) ([]fieldDifference, error) {
	if previous != nil {
		return diffProfileValues(*previous, next)
	}
	fields, err := flattenProfile(next)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(fields))
	for path := range fields {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	changes := make([]fieldDifference, 0, len(paths))
	for _, path := range paths {
		changes = append(changes, fieldDifference{
			FieldPath: path,
			Before:    json.RawMessage("null"),
			After:     fields[path],
		})
	}
	return changes, nil
}

func validateProfileEffectiveDate(day string) error {
	if !validDay(strings.TrimSpace(day)) {
		return domain.NewError(domain.CodeInvalid, "effective_date must be a date in YYYY-MM-DD format")
	}
	return nil
}
