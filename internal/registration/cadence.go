package registration

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

// filingPeriodBounds returns the inclusive start and exclusive end of the
// period containing day. Calendar months stand alone. Longer periods divide
// the fiscal year, preserving month ends across short months and leap years.
func filingPeriodBounds(day, frequency, yearEnd string) (string, string, error) {
	months, valid := countrypack.CadenceMonths(frequency)
	if !valid {
		return "", "", fmt.Errorf("unknown filing cadence %q", frequency)
	}
	if months == 0 {
		return "", "", nil
	}
	if months == 1 {
		return monthlyPeriodBounds(day)
	}
	year, err := transitionalPeriod(yearEnd, yearEnd, day)
	if err != nil {
		return "", "", err
	}
	end, _ := parseDay(year.End)
	start := year.Start
	for offset := months - int(time.December); offset <= 0; offset += months {
		boundary := fiscalBoundary(end, offset).Format(time.DateOnly)
		if day < boundary {
			return start, boundary, nil
		}
		start = boundary
	}
	return "", "", fmt.Errorf("date outside filing year: %s", day)
}

func fiscalBoundary(end time.Time, offset int) time.Time {
	last := time.Date(end.Year(), end.Month()+time.Month(offset)+1, 0, 0, 0, 0, 0, time.UTC)
	if end.AddDate(0, 0, 1).Day() == 1 || end.Day() >= last.Day() {
		return last.AddDate(0, 0, 1)
	}
	return time.Date(last.Year(), last.Month(), end.Day()+1, 0, 0, 0, 0, time.UTC)
}

func (s *Service) prepareCadence(ctx context.Context, tx pgx.Tx, reg *TypeRegistration, day string) ([]party.FieldIssue, error) {
	frequency, configured, err := s.activationCadence(ctx, tx, *reg, day)
	if err != nil {
		return nil, err
	}
	if !configured {
		return []party.FieldIssue{{Reason: missingFilingCadence}}, nil
	}
	reg.Frequency = frequency
	return nil, nil
}

func (s *Service) activationCadence(ctx context.Context, tx pgx.Tx, reg TypeRegistration, day string) (string, bool, error) {
	if reg.Dormant || reg.Exempt {
		return "", true, nil
	}
	reg.Frequency = ""
	if err := projectFrequency(ctx, tx, &reg, day); err != nil {
		return "", false, err
	}
	if reg.Frequency != "" {
		months, ok := countrypack.CadenceMonths(reg.Frequency)
		if months == 0 {
			return "", ok, nil
		}
		return reg.Frequency, true, nil
	}
	frequency, ok := s.pack.ActivationCadence(reg.Type)
	return frequency, ok, nil
}

func (s *Service) firstFilingPeriod(ctx context.Context, tx pgx.Tx, reg *TypeRegistration, day string) error {
	if reg.Frequency == "" {
		return nil
	}
	yearEnd, err := s.registrationYearEnd(ctx, tx, *reg)
	if err != nil {
		return err
	}
	_, next, err := filingPeriodBounds(day, reg.Frequency, yearEnd)
	if err != nil {
		return err
	}
	reg.FirstPeriodStart = day
	reg.FirstPeriodEnd, err = addCalendarDays(next, -1)
	return err
}

const missingFilingCadence = "missing_filing_cadence"

// A missed daily run starts on catch-up. A policy repair resumes the
// activation that already ran and recorded a block on an earlier day.
func cadenceActivationDay(ctx context.Context, tx pgx.Tx, reg TypeRegistration, day string) (string, error) {
	if reg.Compulsory != nil {
		return reg.Compulsory.StatutoryStart, nil
	}
	if reg.EffectiveStart == "" || reg.EffectiveStart == day {
		return day, nil
	}
	return firstCadenceBlockDay(ctx, tx, reg.Reference, day)
}

func (s *Service) registrationYearEnd(ctx context.Context, tx pgx.Tx, reg TypeRegistration) (string, error) {
	if tax, _ := s.pack.TaxDefinition(reg.Type); tax.Eligibility == countrypack.TaxTypeIncome {
		return s.filingYearEnd(ctx, tx, reg.Taxpayer)
	}
	return s.pack.Taxes.FiscalYearEnd, nil
}
