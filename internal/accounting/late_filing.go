package accounting

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/charge"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	lateFilingComponent = "LFPEN"
	lateFilingPolicy    = "late_filing"
)

type standingAssessment struct {
	amountMinor           int64
	filedOn, firstFiledOn time.Time
	daysLate, priorLate   int
	isNil, deemed         bool
}

func readStandingAssessment(ctx context.Context, tx pgx.Tx, liabilityID int64) (standingAssessment, bool, error) {
	var a standingAssessment
	err := tx.QueryRow(ctx, `SELECT a.amount_minor, a.filed_on, a.first_filed_on,
		a.days_late, a.late_filings_in_lookback, a.nil, a.deemed
		FROM assessment a JOIN ledger_entry e ON e.id=a.entry_id
		WHERE a.liability_id=$1
		  AND NOT EXISTS (SELECT 1 FROM ledger_entry r WHERE r.reverses_entry_id=e.id)
		ORDER BY a.entry_id DESC LIMIT 1`, liabilityID).
		Scan(&a.amountMinor, &a.filedOn, &a.firstFiledOn, &a.daysLate, &a.priorLate, &a.isNil, &a.deemed)
	if errors.Is(err, pgx.ErrNoRows) {
		return standingAssessment{}, false, nil
	}
	if err != nil {
		return standingAssessment{}, false, err
	}
	return a, true, nil
}

// A filed return closes its late period on the pinned first filing day; a
// deemed assessment is dated on its deemed day.
func (a standingAssessment) filingDay() time.Time {
	if a.deemed {
		return a.filedOn
	}
	return a.firstFiledOn
}

func lateFilingCharge(pack *countrypack.Pack, standing standingAssessment,
	found bool, fallbackDay string,
) (ChargeRequest, charge.Result, error) {
	zero, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, 0)
	if err != nil {
		return ChargeRequest{}, charge.Result{}, err
	}
	req := ChargeRequest{Component: lateFilingComponent, CoversFrom: fallbackDay, CoversTo: fallbackDay,
		Basis: zero, Due: zero}
	result := charge.Result{Amount: zero}
	if !found {
		return req, result, nil
	}
	tax := standing.amountMinor
	if standing.isNil || tax < 0 {
		tax = 0
	}
	if req.Basis, err = domain.NewMoney(pack.Currency, pack.FractionalDigits, tax); err != nil {
		return ChargeRequest{}, charge.Result{}, err
	}
	day := standing.filingDay()
	req.CoversFrom, req.CoversTo = day.Format(time.DateOnly), day.Format(time.DateOnly)
	if standing.daysLate > 0 {
		req.CoversFrom = day.AddDate(0, 0, 1-standing.daysLate).Format(time.DateOnly)
		if result, err = CalculatePenalty(pack, lateFilingPolicy, charge.Facts{
			From: req.CoversFrom, Through: req.CoversTo, TaxMinor: tax, PriorLateFilings: standing.priorLate,
		}); err != nil {
			return ChargeRequest{}, charge.Result{}, err
		}
	}
	req.Due, req.Capped = result.Amount, result.Capped
	return req, result, nil
}

func (p journalPoster) postLateFilingPenalty(ctx context.Context, tx pgx.Tx,
	liability assessedLiability, request LiabilityHandoffRequested,
) error {
	standing, found, err := readStandingAssessment(ctx, tx, liability.id)
	if err != nil {
		return err
	}
	req, result, err := lateFilingCharge(p.pack, standing, found, request.DueDate)
	if err != nil {
		return err
	}
	req.LiabilityReference = liability.reference
	entryID, err := p.service.PostCharge(ctx, tx, req)
	if err != nil {
		return err
	}
	if !result.Relieved || entryID != 0 {
		return nil
	}
	_, err = tx.Exec(ctx, `INSERT INTO charge
		(liability_id,component,covers_from,covers_to,basis_minor,due_minor,posted_minor,capped,relieved)
		VALUES ($1,$2,$3::text::date,$4::text::date,$5,0,0,false,true)
		ON CONFLICT (liability_id, component) WHERE relieved DO NOTHING`,
		liability.id, req.Component, req.CoversFrom, req.CoversTo, req.Basis.MinorUnits())
	return err
}
