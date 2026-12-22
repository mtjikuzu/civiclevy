package registration

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type typeReviewTier struct {
	number int
	role   string
	final  bool
}

// The caller holds the registration row lock through the decision and transition.
func nextTypeReview(ctx context.Context, tx pgx.Tx, reg TypeRegistration, actor domain.PrincipalID) (typeReviewTier, error) {
	var completed int
	var participated, held bool
	err := tx.QueryRow(ctx, `SELECT count(*),coalesce(bool_or(principal=$2),false),
 EXISTS (SELECT FROM legal_referral WHERE registration=$1 AND state='open')
 FROM type_review_decision WHERE registration=$1`, reg.Reference, actor).Scan(&completed, &participated, &held)
	if err != nil {
		return typeReviewTier{}, err
	}
	if reg.State != TypeRegistrationStatePending || held || completed >= len(reg.reviewChain) {
		return typeReviewTier{}, ErrStateConflict
	}
	if participated {
		return typeReviewTier{}, domain.ErrForbidden
	}
	return typeReviewTier{number: completed + 1, role: reg.reviewChain[completed], final: completed+1 == len(reg.reviewChain)}, nil
}

func (tier typeReviewTier) record(ctx context.Context, tx pgx.Tx, ref string, principal domain.PrincipalID, decision, reason string, now time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO type_review_decision(registration,tier,reviewer_role,principal,decision,reason,recorded_at)
 VALUES($1,$2,$3,$4,$5,$6,$7)`, ref, tier.number, tier.role, principal, decision, reason, now)
	return err
}
