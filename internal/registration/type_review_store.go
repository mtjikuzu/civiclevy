package registration

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/approval"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type typeReviewTier struct {
	number int
	role   string
	final  bool
}

// The caller holds the registration row lock through the decision and transition.
func typeReviewVotes(ctx context.Context, tx pgx.Tx, ref string) ([]approval.Vote, error) {
	var held bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM legal_referral WHERE registration=$1 AND state='open')`, ref).Scan(&held); err != nil {
		return nil, err
	}
	if held {
		return nil, domain.NewConflict(domain.ReasonLegalAdviceRequired, pointerLegalReferral, "type registration has an open legal referral")
	}
	rows, err := tx.Query(ctx, `SELECT principal,reviewer_role FROM type_review_decision WHERE registration=$1 ORDER BY tier`, ref)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[approval.Vote])
}

func (tier typeReviewTier) record(ctx context.Context, tx pgx.Tx, ref string, principal domain.PrincipalID, decision, reason string, now time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO type_review_decision(registration,tier,reviewer_role,principal,decision,reason,recorded_at)
 VALUES($1,$2,$3,$4,$5,$6,$7)`, ref, tier.number, tier.role, principal, decision, reason, now)
	return err
}
