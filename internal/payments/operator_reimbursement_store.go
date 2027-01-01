package payments

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	operatorReimbursementTable      = "payments.operator_reimbursement"
	operatorReimbursementClaimTable = "payments.operator_reimbursement_claim"
	operatorReimbursementColumns    = `reference,operator,submitted_by,payout_account_reference,
		total_minor,currency,fractional_digits,state,confirmed_at,revision,created_at`
	operatorReimbursementClaimColumns = `claim,amount_minor`
)

type operatorReimbursementQueryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func loadRefundOperatorForPrincipal(ctx context.Context, q operatorReimbursementQueryer,
	principal string,
) (storedRefundOperator, bool, error) {
	row, err := scanRefundOperator(q.QueryRow(ctx, `SELECT `+refundOperatorColumns+`
		FROM payments.refund_operator WHERE principal = $1
		ORDER BY created_at DESC, reference DESC LIMIT 1`, principal))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedRefundOperator{}, false, nil
	}
	if err != nil {
		return storedRefundOperator{}, false, err
	}
	return row, true, nil
}

func lockOperatorReimbursementClaims(ctx context.Context, tx pgx.Tx,
	refs []string,
) (map[string]storedTouristClaim, error) {
	sorted := slices.Clone(refs)
	slices.Sort(sorted)
	out := make(map[string]storedTouristClaim, len(sorted))
	for _, ref := range sorted {
		row, err := lockTouristClaim(ctx, tx, ref)
		if err != nil {
			return nil, err
		}
		out[ref] = row
	}
	return out, nil
}

func lockOperatorReimbursementDestination(ctx context.Context, tx pgx.Tx,
	reference string,
) (storedPayoutAccount, error) {
	return lockTouristPayoutDestinationAccount(ctx, tx, reference)
}

func insertOperatorReimbursement(ctx context.Context, tx pgx.Tx,
	row storedOperatorReimbursement,
) (string, error) {
	var reference string
	err := tx.QueryRow(ctx, `INSERT INTO `+operatorReimbursementTable+`
		(operator,submitted_by,payout_account_reference,total_minor,currency,
		 fractional_digits,state,revision,created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
		RETURNING reference`,
		row.Operator, row.SubmittedBy, row.PayoutAccountReference, row.TotalMinor,
		row.Currency, row.FractionalDigits, row.State, row.Revision, row.CreatedAt).
		Scan(&reference)
	return reference, err
}

func insertOperatorReimbursementClaims(ctx context.Context, tx pgx.Tx,
	reimbursement string, claims []storedOperatorReimbursementClaim,
) error {
	for index, claim := range claims {
		if _, err := tx.Exec(ctx, `INSERT INTO `+operatorReimbursementClaimTable+`
			(reimbursement,line_number,claim,amount_minor) VALUES ($1,$2,$3,$4)`,
			reimbursement, index+1, claim.Claim, claim.AmountMinor); err != nil {
			return err
		}
	}
	return nil
}

func operatorClaimReimbursed(ctx context.Context, q operatorReimbursementQueryer,
	claim string,
) (bool, error) {
	var exists bool
	err := q.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM `+operatorReimbursementClaimTable+` WHERE claim = $1)`, claim).Scan(&exists)
	return exists, err
}

func scanOperatorReimbursement(row pgx.Row) (storedOperatorReimbursement, error) {
	var out storedOperatorReimbursement
	err := row.Scan(&out.Reference, &out.Operator, &out.SubmittedBy,
		&out.PayoutAccountReference, &out.TotalMinor, &out.Currency,
		&out.FractionalDigits, &out.State, &out.ConfirmedAt, &out.Revision, &out.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedOperatorReimbursement{}, domain.ErrNotFound
	}
	if err != nil {
		return storedOperatorReimbursement{}, err
	}
	out.CreatedAt = out.CreatedAt.UTC()
	utcTime(&out.ConfirmedAt)
	return out, nil
}

func loadOperatorReimbursement(ctx context.Context, q operatorReimbursementQueryer,
	reference string, lock bool,
) (storedOperatorReimbursement, error) {
	query := `SELECT ` + operatorReimbursementColumns + ` FROM ` + operatorReimbursementTable +
		` WHERE reference = $1`
	if lock {
		query += ` FOR UPDATE`
	}
	return scanOperatorReimbursement(q.QueryRow(ctx, query, reference))
}

func loadOperatorReimbursementClaims(ctx context.Context, q operatorReimbursementQueryer,
	reimbursement string,
) ([]storedOperatorReimbursementClaim, error) {
	rows, err := q.Query(ctx, `SELECT `+operatorReimbursementClaimColumns+`
		FROM `+operatorReimbursementClaimTable+`
		WHERE reimbursement = $1 ORDER BY line_number`, reimbursement)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedOperatorReimbursementClaim, error) {
		var item storedOperatorReimbursementClaim
		err := row.Scan(&item.Claim, &item.AmountMinor)
		return item, err
	})
}

func operatorReimbursementBatchReference(ctx context.Context, q operatorReimbursementQueryer,
	reimbursement string,
) (string, error) {
	var reference string
	err := q.QueryRow(ctx, `SELECT batch_reference FROM `+payoutInstructionTable+`
		WHERE operator_reimbursement_reference = $1
		ORDER BY created_at, batch_reference LIMIT 1`, reimbursement).Scan(&reference)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return reference, err
}

func updateOperatorReimbursementConfirmed(ctx context.Context, tx pgx.Tx,
	before storedOperatorReimbursement, at time.Time,
) (storedOperatorReimbursement, error) {
	row, err := scanOperatorReimbursement(tx.QueryRow(ctx, `UPDATE `+operatorReimbursementTable+`
		SET state = $3, confirmed_at = $4, revision = revision + 1
		WHERE reference = $1 AND revision = $2 AND state = $5
		RETURNING `+operatorReimbursementColumns,
		before.Reference, before.Revision, OperatorReimbursementStateConfirmed,
		at, OperatorReimbursementStatePending))
	if errors.Is(err, domain.ErrNotFound) {
		return storedOperatorReimbursement{}, domain.ErrConflict
	}
	return row, err
}

// Report whether this transaction made the transition so a repeated bank
// report can distinguish a repair from a no-op.
func confirmOperatorReimbursement(ctx context.Context, tx pgx.Tx,
	pack *countrypack.Pack, writer *audit.Writer, reference string, at time.Time,
) (bool, error) {
	row, err := loadOperatorReimbursement(ctx, tx, reference, true)
	if err != nil {
		return false, err
	}
	if row.State == OperatorReimbursementStateConfirmed {
		return false, nil
	}
	if row.State != OperatorReimbursementStatePending || pack == nil || writer == nil {
		return false, domain.ErrUnavailable
	}
	err = payOperatorReimbursement(ctx, tx, pack, writer, row, at)
	return err == nil, err
}

func payOperatorReimbursement(ctx context.Context, tx pgx.Tx,
	pack *countrypack.Pack, writer *audit.Writer, row storedOperatorReimbursement, at time.Time,
) error {
	reference := row.Reference
	claims, err := loadOperatorReimbursementClaims(ctx, tx, reference)
	if err != nil {
		return err
	}
	paying, err := operatorReimbursementPayingAccount(pack)
	if err != nil {
		return err
	}
	for _, claim := range claims {
		input := reimbursedClaimConfirm{reimbursement: row, claim: claim, paying: paying, at: at}
		if err := confirmReimbursedClaim(ctx, tx, pack, writer, input); err != nil {
			return err
		}
	}
	after, err := updateOperatorReimbursementConfirmed(ctx, tx, row, at)
	if err != nil {
		return err
	}
	return writeOperatorReimbursementHistory(ctx, tx, writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: after.Reference, TargetKind: operatorReimbursementTargetKind,
			TargetRevision: after.Revision, PreviousRevision: row.Revision,
			Action: operatorReimbursementConfirmedAction, Actor: domain.PrincipalID(Source),
			Outcome: audit.OutcomeSuccess, PreviousState: row.State, NextState: after.State,
			ChangedFields: []string{fieldState, operatorReimbursementConfirmField, "revision"},
			Purpose:       operatorReimbursementPurpose, BasisReference: pack.Edition,
			Channel: audit.ChannelService, CorrelationReference: reference,
		},
		Before: row, After: after,
	})
}

type reimbursedClaimConfirm struct {
	reimbursement storedOperatorReimbursement
	claim         storedOperatorReimbursementClaim
	paying        string
	at            time.Time
}

func confirmReimbursedClaim(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	writer *audit.Writer, in reimbursedClaimConfirm,
) error {
	before, err := lockTouristClaim(ctx, tx, in.claim.Claim)
	if err != nil {
		return err
	}
	after, err := updateTouristClaim(ctx, tx, before, TouristClaimStatePaid, "")
	if err != nil {
		return err
	}
	money, err := domain.NewMoney(in.reimbursement.Currency, in.reimbursement.FractionalDigits,
		in.claim.AmountMinor)
	if err != nil {
		return domain.ErrUnavailable
	}
	view, err := touristClaimView(ctx, tx, after)
	if err != nil {
		return err
	}
	if err := appendTouristRefundPaid(ctx, tx, view, money.String(), in.paying, in.at); err != nil {
		return err
	}
	if err := appendTouristClaimPaidEvent(ctx, tx, view, money.String(), in.paying, in.at); err != nil {
		return err
	}
	return writeOperatorReimbursementHistory(ctx, tx, writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: after.Reference, TargetKind: touristClaimKind,
			TargetRevision: after.Revision, PreviousRevision: before.Revision,
			Action: touristPayoutPaidAction, Actor: domain.PrincipalID(Source),
			Outcome: audit.OutcomeSuccess, PreviousState: before.State, NextState: after.State,
			ChangedFields: []string{fieldState, operatorReimbursementPurpose},
			Purpose:       operatorReimbursementPurpose, BasisReference: pack.Edition,
			Channel: audit.ChannelService, CorrelationReference: in.reimbursement.Reference,
		},
		Before: before, After: after,
	})
}

func writeOperatorReimbursementHistory(ctx context.Context, tx pgx.Tx,
	writer *audit.Writer, change HistoryChange,
) error {
	return WriteHistory(ctx, tx, writer, change)
}
