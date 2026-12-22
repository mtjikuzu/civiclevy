package statistics

import (
	"context"
	"fmt"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Service reads aggregate data using the active pack catalogues.
type Service struct {
	db                       store.DBTX
	clock                    clock.Clock
	pack                     *countrypack.Pack
	ageLabels                []string
	sizes, activities, taxes []string
}

// NewService builds the allowlists of exportable register codes.
func NewService(db store.DBTX, pack *countrypack.Pack, c clock.Clock) *Service {
	s := &Service{db: db, pack: pack, clock: c, sizes: []string{countrypack.SizeIndividual}}
	for i, start := range pack.AgeBandStarts {
		label := fmt.Sprintf("%d+", start)
		if i+1 < len(pack.AgeBandStarts) {
			label = fmt.Sprintf("%d-%d", start, pack.AgeBandStarts[i+1]-1)
		}
		s.ageLabels = append(s.ageLabels, label)
	}
	for _, band := range pack.Sizes.Turnover {
		s.sizes = append(s.sizes, band.Level)
	}
	for _, sector := range pack.Sectors {
		s.activities = append(s.activities, sector.Code)
	}
	for _, tax := range pack.Taxes.Types {
		s.taxes = append(s.taxes, tax.Code)
	}
	return s
}

// Export reads the verified register and independent review and check outcomes in one snapshot.
func (s *Service) Export(ctx context.Context) (Report, error) {
	rows, err := s.db.Query(ctx, aggregateSQL, s.sizes, s.activities, s.taxes,
		s.pack.Similarity.GenderCodes, s.clock.Now().UTC().Format(time.DateOnly),
		s.pack.MaximumPlausibleAge, s.pack.AgeBandStarts, s.ageLabels)
	if err != nil {
		return Report{}, err
	}
	defer rows.Close()
	r := Report{Status: Counts{}, Segment: Breakdown{}, Activity: Breakdown{}, Residence: Breakdown{}, TaxType: Breakdown{},
		Gender: Breakdown{}, AgeBand: Breakdown{}}
	groups := map[string]Breakdown{"segment": r.Segment, "activity": r.Activity, "residence": r.Residence, "tax_type": r.TaxType,
		"gender": r.Gender, "age_band": r.AgeBand}
	reviews, checks := Counts{}, Counts{}
	var total int64
	for rows.Next() {
		var dimension, label, status string
		var n int64
		if err := rows.Scan(&dimension, &label, &status, &n); err != nil {
			return Report{}, err
		}
		switch dimension {
		case "status":
			r.Status[status] = n
			total += n
		case "quarantine":
			r.Quarantined = n
		case "duplicate":
			reviews[status] = n
		case "check":
			checks[status] = n
		default:
			group := groups[dimension]
			if group[label] == nil {
				group[label] = Counts{}
			}
			group[label][status] = n
		}
	}
	if err := rows.Err(); err != nil {
		return Report{}, err
	}
	r.Diagnostics = Diagnostics{
		ActiveShare:         rate(r.Status["active"], total),
		DuplicatesCleared:   rate(reviews["distinct"], reviews["distinct"]+reviews["confirmed"]),
		DuplicatesConfirmed: reviews["confirmed"],
		DuplicatesOpen:      reviews["open"],
		ThirdPartyMatched:   rate(checks["passed"], checks["passed"]+checks["failed"]),
	}
	return r, nil
}
