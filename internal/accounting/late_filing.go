package accounting

import (
	"context"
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
	posted                int64
	isNil, deemed         bool
}

func readStandingAssessment(ctx context.Context, tx pgx.Tx, liabilityID int64) (standingAssessment, bool, error) {
	var a standingAssessment
	var found bool
	err := tx.QueryRow(ctx, `WITH standing AS (
		SELECT a.amount_minor, a.filed_on, a.first_filed_on,
			a.days_late, a.late_filings_in_lookback, a.nil, a.deemed
		FROM assessment a JOIN ledger_entry e ON e.id=a.entry_id
		WHERE a.liability_id=$1
		  AND NOT EXISTS (SELECT 1 FROM ledger_entry r WHERE r.reverses_entry_id=e.id)
		ORDER BY a.entry_id DESC LIMIT 1
	)
	SELECT s.amount_minor IS NOT NULL,
		coalesce(s.amount_minor,0), coalesce(s.filed_on,'0001-01-01'::date),
		coalesce(s.first_filed_on,'0001-01-01'::date),
		coalesce(s.days_late,0), coalesce(s.late_filings_in_lookback,0),
		coalesce(s.nil,false), coalesce(s.deemed,false),
		(SELECT coalesce(sum(posted_minor),0) FROM charge
		 WHERE liability_id=$1 AND component=$2)
	FROM (SELECT 1) one LEFT JOIN standing s ON true`,
		liabilityID, lateFilingComponent).
		Scan(&found, &a.amountMinor, &a.filedOn, &a.firstFiledOn,
			&a.daysLate, &a.priorLate, &a.isNil, &a.deemed, &a.posted)
	if err != nil {
		return standingAssessment{}, false, err
	}
	return a, found, nil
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
	liability assessedLiability, request LiabilityHandoffRequested, silent bool,
) error {
	standing, found, err := readStandingAssessment(ctx, tx, liability.id)
	if err != nil {
		return err
	}
	req, result, err := lateFilingCharge(p.pack, standing, found, request.DueDate)
	if err != nil {
		return err
	}
	if !result.Relieved && req.Due.MinorUnits() == standing.posted {
		return nil
	}
	if result.Relieved && standing.posted == 0 {
		return p.recordLateFilingRelief(ctx, tx, liability.id, req)
	}
	req.LiabilityReference = liability.reference
	req.silent = silent
	entryID, err := p.service.PostCharge(ctx, tx, req)
	if err != nil {
		return err
	}
	if !result.Relieved || entryID != 0 {
		return nil
	}
	return p.recordLateFilingRelief(ctx, tx, liability.id, req)
}

func (p journalPoster) recordLateFilingRelief(ctx context.Context, tx pgx.Tx,
	liabilityID int64, req ChargeRequest,
) error {
	_, err := tx.Exec(ctx, `INSERT INTO charge
		(liability_id,component,covers_from,covers_to,basis_minor,due_minor,posted_minor,capped,relieved)
		VALUES ($1,$2,$3::text::date,$4::text::date,$5,0,0,false,true)
		ON CONFLICT (liability_id, component) WHERE relieved DO NOTHING`,
		liabilityID, req.Component, req.CoversFrom, req.CoversTo, req.Basis.MinorUnits())
	return err
}
