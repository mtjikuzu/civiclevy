package registration

import (
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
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

func resolveEffectiveDate(requested string, now time.Time, packs ...*countrypack.Pack) string {
	requested = strings.TrimSpace(requested)
	if requested != "" {
		return requested
	}
	var pack *countrypack.Pack
	if len(packs) > 0 {
		pack = packs[0]
	}
	return localDay(pack, now)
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
