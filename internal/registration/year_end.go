package registration

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

// The effective day belongs to the new schedule. Count calendar months
// between closing months, with a minimum of one for a same-month stub.
func transitionalPeriod(previous, next, effective string) (domain.YearEndPeriod, error) {
	day, err := time.Parse(time.DateOnly, effective)
	if err != nil {
		return domain.YearEndPeriod{}, err
	}
	oldYear, newYear := day.Year(), day.Year()
	monthDay := day.Format("01-02")
	if previous >= monthDay {
		oldYear--
	}
	if next < monthDay {
		newYear++
	}
	oldEnd, err := yearEndIn(oldYear, previous)
	if err != nil {
		return domain.YearEndPeriod{}, err
	}
	newEnd, err := yearEndIn(newYear, next)
	if err != nil {
		return domain.YearEndPeriod{}, err
	}
	months := (newEnd.Year()-oldEnd.Year())*int(time.December) + int(newEnd.Month()-oldEnd.Month())
	return domain.YearEndPeriod{Start: oldEnd.AddDate(0, 0, 1).Format(time.DateOnly), End: newEnd.Format(time.DateOnly), Months: max(1, months)}, nil
}

// A recurring leap day falls on February's last day in common years.
func yearEndIn(year int, monthDay string) (time.Time, error) {
	if monthDay == "02-29" {
		return time.Date(year, time.March, 0, 0, 0, 0, 0, time.UTC), nil
	}
	return time.Parse(time.DateOnly, fmt.Sprintf("%04d-%s", year, monthDay))
}

func (s *Service) checkYearEnd(ctx context.Context, tx pgx.Tx, app *Application, base party.Profile, effective string) error {
	previous, next := stringValue(base.FinancialYearEnd), stringValue(app.Profile.FinancialYearEnd)
	if previous == "" || next == "" || previous == next {
		return nil
	}
	period, err := transitionalPeriod(previous, next, effective)
	if err != nil {
		return err
	}
	limit := s.pack.ProfileFollowUp.MaxTransitionalMonths
	if period.Months > limit {
		return refuse(app.Reference, app.Office, validationError(issueList{{
			Pointer: countrypack.FieldProfileFinancialYearEnd, Reason: "year_end_period_too_long",
			Detail: fmt.Sprintf("Transitional period of %d months exceeds the maximum of %d months.", period.Months, limit),
		}}))
	}
	warnings, err := s.yearEndWarnings(ctx, tx, app.Party, period)
	if err != nil {
		return err
	}
	app.YearEndPeriod = &period
	app.Warnings = warnings
	return nil
}

func (s *Service) yearEndWarnings(ctx context.Context, tx pgx.Tx, partyRef string, period domain.YearEndPeriod) ([]string, error) {
	taxpayer, _, err := loadTaxpayerByParty(ctx, tx, partyRef)
	if err != nil {
		return nil, err
	}
	regs, err := loadTypeRegistrationsByTaxpayer(ctx, tx, taxpayer.Reference)
	if err != nil {
		return nil, err
	}
	active, open := false, false
	for _, tax := range s.pack.Taxes.Types {
		if tax.Eligibility != countrypack.TaxTypeIncome {
			continue
		}
		if slices.ContainsFunc(regs, func(r TypeRegistration) bool { return r.Type == tax.Code && r.State == TypeRegistrationStateActive }) {
			active = true
		}
		// Open obligations can be due after the new year end. Filter on the
		// period itself, without preparing returns or changing Filing state.
		items, err := s.loadOutstandingReturns(ctx, taxpayer.Reference, taxpayer.TIN, tax.Code, "9999-12-31")
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(items, func(item OutstandingReturn) bool {
			return item.PeriodEnd >= period.Start && item.PeriodStart <= period.End
		}) {
			open = true
		}
	}
	return periodWarnings(period.Months, s.pack.ProfileFollowUp.StandardYearMonths, active, open), nil
}

func periodWarnings(months, standard int, active, open bool) []string {
	var warnings []string
	switch {
	case months < standard:
		warnings = append(warnings, "short_period")
	case months > standard:
		warnings = append(warnings, "long_period")
	}
	if !active {
		warnings = append(warnings, "no_active_income_tax")
	}
	if open {
		warnings = append(warnings, "open_income_periods_replaced")
	}
	return warnings
}

// TEMPORARY cache probe: measures a change to this package.
