package statistics

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/jobs"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Service reads aggregate data using the active pack catalogues.
type Service struct {
	db                       *store.Store
	clock                    clock.Clock
	pack                     *countrypack.Pack
	ageLabels                []string
	sizes, activities, taxes []string
}

// NewService builds the allowlists of exportable register codes.
func NewService(db *store.Store, pack *countrypack.Pack, c clock.Clock) *Service {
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

// ErrUnavailable means no complete snapshot meets the pack freshness limit.
var ErrUnavailable = errors.New("register statistics unavailable")

func (s *Service) maxAge() time.Duration {
	return time.Duration(s.pack.Scheduling.StatisticsMaxAgeMinutes) * time.Minute
}

// Export only reads the last committed report, including during a refresh.
func (s *Service) Export(ctx context.Context) (Report, error) {
	var r Report
	err := s.db.QueryRow(ctx, snapshotSQL).Scan(&r.Cutoff, &r.Totals)
	if errors.Is(err, pgx.ErrNoRows) {
		return Report{}, ErrUnavailable
	}
	if err != nil {
		return Report{}, err
	}
	r.Cutoff = r.Cutoff.UTC()
	age := s.clock.Now().Sub(r.Cutoff)
	if age < 0 || age >= s.maxAge() {
		return Report{}, ErrUnavailable
	}
	return r, nil
}

// RefreshInterval allows several attempts before the last report expires.
func (s *Service) RefreshInterval() time.Duration { return s.maxAge() / 4 }

// Refresh claims one reporting window across all service instances.
func (s *Service) Refresh(ctx context.Context) error {
	now := s.clock.Now().UTC()
	key := jobs.Key{Job: "register-statistics", Scope: "register", Window: now.Truncate(s.RefreshInterval())}
	lease, err := jobs.Claim(ctx, s.db, s.clock, key, now)
	if err != nil || lease == nil {
		return err
	}
	return lease.Run(ctx, func(ctx context.Context) error {
		return s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			// A retry reads a new MVCC snapshot. Date it at the scan, never at publication.
			cutoff := s.clock.Now().UTC()
			totals, err := s.aggregate(ctx, tx, cutoff)
			if err != nil {
				return err
			}
			if err = lease.Advance(ctx, tx); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, publishSQL, cutoff, totals)
			return err
		})
	})
}

func (s *Service) aggregate(ctx context.Context, tx pgx.Tx, cutoff time.Time) (Totals, error) {
	rows, err := tx.Query(ctx, aggregateSQL, s.sizes, s.activities, s.taxes,
		s.pack.Similarity.GenderCodes, cutoff.Format(time.DateOnly),
		s.pack.MaximumPlausibleAge, s.pack.AgeBandStarts, s.ageLabels)
	if err != nil {
		return Totals{}, err
	}
	defer rows.Close()
	r := Totals{Status: Counts{}, Segment: Breakdown{}, Activity: Breakdown{}, Residence: Breakdown{}, TaxType: Breakdown{},
		Gender: Breakdown{}, AgeBand: Breakdown{}}
	groups := map[string]Breakdown{"segment": r.Segment, "activity": r.Activity, "residence": r.Residence, "tax_type": r.TaxType,
		"gender": r.Gender, "age_band": r.AgeBand}
	reviews, checks := Counts{}, Counts{}
	var total int64
	for rows.Next() {
		var dimension, label, status string
		var n int64
		if err := rows.Scan(&dimension, &label, &status, &n); err != nil {
			return Totals{}, err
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
		return Totals{}, err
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
