package accounting

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type reallocationAccount struct {
	id       int64
	taxpayer string
}

func (s *Requests) reallocationTarget(ctx context.Context, tx pgx.Tx, reference string) (reallocationAccount, error) {
	var target reallocationAccount
	err := tx.QueryRow(ctx, `SELECT id,taxpayer_reference FROM taxpayer_account
		WHERE account_reference=$1 AND currency=$2`, reference, s.pack.Currency).Scan(&target.id, &target.taxpayer)
	return target, err
}

func sourceCreditTotals(ctx context.Context, tx pgx.Tx, accountID int64, excludeGenerated bool) (int64, int64, error) {
	var unspent, reserved int64
	err := tx.QueryRow(ctx, `SELECT coalesce(sum(b.granted_minor-b.spent_minor),0)::bigint,
		coalesce(sum(b.reserved_minor),0)::bigint
		FROM credit c JOIN credit_balance b ON b.credit_id=c.id
		WHERE c.account_id=$1 AND (NOT $2 OR NOT c.swept)`, accountID, excludeGenerated).Scan(&unspent, &reserved)
	return unspent, reserved, err
}

func (s *Requests) creditReallocationDraft(ctx context.Context, tx pgx.Tx, c requestChange) (Request, error) {
	account, err := s.adjustmentAccount(ctx, tx, c.account, c.actor.Office)
	if err != nil {
		return Request{}, err
	}
	if c.reference == "" {
		return Request{Kind: creditReallocationKind, Taxpayer: account.taxpayer}, nil
	}
	r, err := s.getRequest(ctx, tx, c.actor, c.reference, makeRequest)
	if err != nil {
		return Request{}, err
	}
	var saved creditReallocation
	if r.Kind != creditReallocationKind || r.Taxpayer != account.taxpayer ||
		json.Unmarshal(r.Payload, &saved) != nil || saved.Account != c.account {
		return Request{}, domain.ErrNotFound
	}
	return r, nil
}
