package payments

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	refundFundingTable      = "payments.refund_funding"
	refundFundingClaimTable = "payments.refund_funding_claim"
)

func lockFundingClaims(ctx context.Context, tx pgx.Tx, refs []string) (map[string]RefundClaim, error) {
	sorted := slices.Clone(refs)
	slices.Sort(sorted)
	claims := make(map[string]RefundClaim, len(sorted))
	for _, ref := range sorted {
		claim, err := lockRefundClaim(ctx, tx, ref)
		if errors.Is(err, domain.ErrNotFound) {
			claims[ref] = RefundClaim{}
			continue
		}
		if err != nil {
			return nil, err
		}
		claims[ref] = claim
	}
	return claims, nil
}

func actorDecidedRefundClaim(ctx context.Context, db store.DBTX, actor domain.PrincipalID,
	refs []string,
) (bool, error) {
	var conflict bool
	err := db.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM payments.approval
		WHERE target_kind=$1 AND target_reference = ANY($2) AND maker=$3
		UNION ALL
		SELECT 1 FROM payments.refund_claim_decision
		WHERE claim_reference = ANY($2) AND actor=$3
	)`, refundApprovalKind, refs, string(actor)).Scan(&conflict)
	return conflict, err
}

func insertRefundFunding(ctx context.Context, db store.DBTX, row storedRefundFunding) (string, error) {
	var reference string
	err := db.QueryRow(ctx, `INSERT INTO `+refundFundingTable+`
		(reference,total_minor,currency,fractional_digits,recorded_by,recorded_at)
		VALUES ('FND-' || nextval('payments.refund_funding_reference_seq'),$1,$2,$3,$4,$5)
		RETURNING reference`,
		row.TotalMinor, row.Currency, row.FractionalDigits, row.RecordedBy, row.RecordedAt).Scan(&reference)
	return reference, err
}

func insertRefundFundingClaims(ctx context.Context, db store.DBTX, reference string, claims []RefundClaim) error {
	for i, claim := range claims {
		_, err := db.Exec(ctx, `INSERT INTO `+refundFundingClaimTable+`
			(funding_reference,line_number,claim_reference,amount_minor) VALUES ($1,$2,$3,$4)`,
			reference, i+1, claim.Reference, *claim.residualMinor)
		if err != nil {
			return err
		}
	}
	return nil
}

func queueFundedClaim(ctx context.Context, db store.DBTX, claim RefundClaim) (RefundClaim, error) {
	tag, err := db.Exec(ctx, `UPDATE payments.refund_claim SET state=$2, revision=revision+1
		WHERE reference=$1 AND state=$3 AND revision=$4`,
		claim.Reference, RefundClaimStateQueued, RefundClaimStateAwaitingFunding, claim.Revision)
	if err == nil && tag.RowsAffected() != 1 {
		return RefundClaim{}, domain.ErrConflict
	}
	if err != nil {
		return RefundClaim{}, err
	}
	after := claim
	after.State, after.Revision = RefundClaimStateQueued, claim.Revision+1
	return after, nil
}

func listRefundFundings(ctx context.Context, db store.DBTX) ([]storedRefundFunding, error) {
	rows, err := db.Query(ctx, `SELECT f.reference, f.total_minor, f.currency, f.fractional_digits,
		f.recorded_by, f.recorded_at,
		COALESCE(array_agg(c.claim_reference ORDER BY c.line_number)
			FILTER (WHERE c.claim_reference IS NOT NULL), '{}'::text[])
		FROM `+refundFundingTable+` f
		LEFT JOIN `+refundFundingClaimTable+` c ON c.funding_reference = f.reference
		GROUP BY f.reference, f.total_minor, f.currency, f.fractional_digits, f.recorded_by, f.recorded_at
		ORDER BY f.recorded_at DESC, f.reference DESC`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedRefundFunding, error) {
		var item storedRefundFunding
		if err := row.Scan(&item.Reference, &item.TotalMinor, &item.Currency, &item.FractionalDigits,
			&item.RecordedBy, &item.RecordedAt, &item.Claims); err != nil {
			return item, err
		}
		item.RecordedAt = item.RecordedAt.UTC()
		return item, nil
	})
}
