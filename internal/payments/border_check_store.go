package payments

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	fieldState      = "state"
	fieldReason     = "reason"
	revisionPointer = "/revision"
	selectPrefix    = "SELECT "

	touristClaimColumns = `reference, state, to_char(planned_departure,'YYYY-MM-DD'),
		payout_mode, currency, fractional_digits, verification_code_hash, issued_at, revision, reason,
		operator_principal,payout_attempt`

	borderCheckColumns = `reference, claim, officer, residency_rule, state, reason,
		inspection_officer, opened_at, decided_at, revision`
)

type storedTouristClaim struct {
	Reference         string
	State             string
	PlannedDeparture  string
	PayoutMode        string
	Currency          string
	FractionalDigits  int
	CodeHash          string
	IssuedAt          time.Time
	Revision          int
	Reason            string
	OperatorPrincipal string
	PayoutAttempt     int
}

type storedBorderCheck struct {
	Reference         string
	Claim             string
	Officer           string
	ResidencyRule     string
	State             string
	Reason            string
	InspectionOfficer string
	OpenedAt          time.Time
	DecidedAt         *time.Time
	Revision          int
}

type claimInvoiceTotals struct {
	TotalSpendMinor    int64
	EarliestInvoiceDay string
	LatestInvoiceDay   string
}

func scanStoredTouristClaim(row pgx.Row) (storedTouristClaim, error) {
	var claim storedTouristClaim
	err := row.Scan(&claim.Reference, &claim.State, &claim.PlannedDeparture,
		&claim.PayoutMode, &claim.Currency, &claim.FractionalDigits, &claim.CodeHash,
		&claim.IssuedAt, &claim.Revision, &claim.Reason, &claim.OperatorPrincipal, &claim.PayoutAttempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedTouristClaim{}, domain.ErrNotFound
	}
	return claim, err
}

func lockTouristClaim(ctx context.Context, tx pgx.Tx, reference string) (storedTouristClaim, error) {
	return scanStoredTouristClaim(tx.QueryRow(ctx,
		selectPrefix+touristClaimColumns+` FROM payments.tourist_claim WHERE reference = $1 FOR UPDATE`, reference))
}

func updateTouristClaim(ctx context.Context, tx pgx.Tx, before storedTouristClaim,
	next, reason string,
) (storedTouristClaim, error) {
	if !touristClaimCanMove(before.State, next) {
		return storedTouristClaim{}, domain.NewConflict(domain.ReasonInvalidState, borderStatePointer,
			"The claim cannot move to that state.")
	}
	row, err := scanStoredTouristClaim(tx.QueryRow(ctx,
		`UPDATE payments.tourist_claim SET state = $3, reason = $4, revision = revision + 1,
		    payout_attempt = payout_attempt + CASE WHEN state IN ('paid','payout_queued') AND $3='exit_validated' THEN 1 ELSE 0 END
		 WHERE reference = $1 AND revision = $2
		 RETURNING `+touristClaimColumns, before.Reference, before.Revision, next, reason))
	if errors.Is(err, domain.ErrNotFound) {
		return storedTouristClaim{}, domain.NewConflict(domain.ReasonStaleRevision, revisionPointer,
			"The claim changed before this update committed.")
	}
	return row, err
}

func readClaimInvoiceTotals(ctx context.Context, tx pgx.Tx, claim string) (claimInvoiceTotals, error) {
	var totals claimInvoiceTotals
	err := tx.QueryRow(ctx, `SELECT COALESCE(sum(spend_minor), 0),
		COALESCE(to_char(min(invoice_day), 'YYYY-MM-DD'), ''),
		COALESCE(to_char(max(invoice_day), 'YYYY-MM-DD'), '')
		FROM payments.tourist_invoice WHERE claim = $1`, claim).
		Scan(&totals.TotalSpendMinor, &totals.EarliestInvoiceDay, &totals.LatestInvoiceDay)
	return totals, err
}

func newBorderCheckReference() string {
	return "bordercheck-" + strings.ToLower(rand.Text())
}

func scanBorderCheck(row pgx.Row) (storedBorderCheck, error) {
	var check storedBorderCheck
	err := row.Scan(&check.Reference, &check.Claim, &check.Officer, &check.ResidencyRule,
		&check.State, &check.Reason, &check.InspectionOfficer, &check.OpenedAt,
		&check.DecidedAt, &check.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedBorderCheck{}, domain.ErrNotFound
	}
	return check, err
}

func insertBorderCheck(ctx context.Context, tx pgx.Tx, check storedBorderCheck) error {
	_, err := tx.Exec(ctx, `INSERT INTO payments.border_check
		(reference, claim, officer, residency_rule, state, reason, inspection_officer,
		 opened_at, decided_at, revision)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		check.Reference, check.Claim, check.Officer, check.ResidencyRule, check.State,
		check.Reason, check.InspectionOfficer, check.OpenedAt, check.DecidedAt, check.Revision)
	return err
}

func lockBorderCheck(ctx context.Context, tx pgx.Tx, claim string) (storedBorderCheck, error) {
	return scanBorderCheck(tx.QueryRow(ctx,
		selectPrefix+borderCheckColumns+` FROM payments.border_check WHERE claim = $1 FOR UPDATE`, claim))
}

func decideBorderCheck(ctx context.Context, tx pgx.Tx, before storedBorderCheck,
	state, reason, officer string, at time.Time,
) error {
	_, err := scanBorderCheck(tx.QueryRow(ctx,
		`UPDATE payments.border_check
		 SET state = $3, reason = $4, inspection_officer = $5, decided_at = $6, revision = revision + 1
		 WHERE reference = $1 AND revision = $2
		 RETURNING `+borderCheckColumns,
		before.Reference, before.Revision, state, reason, officer, at))
	if errors.Is(err, domain.ErrNotFound) {
		return domain.NewConflict(domain.ReasonStaleRevision, revisionPointer,
			"The border check changed before this update committed.")
	}
	return err
}

func lockExpiredTouristClaim(ctx context.Context, tx pgx.Tx, cutoff, after string) (storedTouristClaim, bool, error) {
	row, err := scanStoredTouristClaim(tx.QueryRow(ctx,
		selectPrefix+touristClaimColumns+` FROM payments.tourist_claim c
		 WHERE c.reference > $1
		   AND c.state IN ('issued', 'at_border', 'inspection_required')
		   AND EXISTS (SELECT 1 FROM payments.tourist_invoice i
		               WHERE i.claim = c.reference AND i.invoice_day < $2::date)
		 ORDER BY c.reference LIMIT 1 FOR UPDATE`, after, cutoff))
	if errors.Is(err, domain.ErrNotFound) {
		return storedTouristClaim{}, false, nil
	}
	return row, err == nil, err
}

func expireBorderCheck(ctx context.Context, tx pgx.Tx, claim string) error {
	_, err := tx.Exec(ctx, `UPDATE payments.border_check
		SET state = 'expired', revision = revision + 1
		WHERE claim = $1 AND state = 'inspection_required'`, claim)
	return err
}

func touristClaimView(ctx context.Context, tx pgx.Tx, row storedTouristClaim) (TouristClaim, error) {
	invoices, err := readTouristInvoices(ctx, tx, row.Reference, row.Currency, row.FractionalDigits)
	if err != nil {
		return TouristClaim{}, err
	}
	return TouristClaim{
		Reference: row.Reference, State: row.State, PlannedDeparture: row.PlannedDeparture,
		PayoutMode: row.PayoutMode, Currency: row.Currency, Invoices: invoices,
		IssuedAt: row.IssuedAt, Revision: row.Revision, Reason: row.Reason,
	}, nil
}
