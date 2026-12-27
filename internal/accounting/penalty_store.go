package accounting

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type penaltyTarget struct {
	postingTarget
	account, liability, taxpayer, taxType string
}

// The two reference namespaces are disjoint. Look up the account by its
// unique key even when the officer supplied a liability reference.
func (s *Requests) penaltyTarget(ctx context.Context, tx pgx.Tx, ref string, office auth.Office) (penaltyTarget, error) {
	var t penaltyTarget
	err := tx.QueryRow(ctx, `SELECT a.id,coalesce(l.id,0),a.account_reference,coalesce(l.liability_reference,''),a.taxpayer_reference,a.tax_type
        FROM taxpayer_account a JOIN registration_view v USING(registration_reference,taxpayer_reference,tax_type)
        LEFT JOIN liability l ON l.liability_reference=$1 AND l.account_id=a.id
        WHERE a.id=coalesce((SELECT account_id FROM liability WHERE liability_reference=$1),
                            (SELECT id FROM taxpayer_account WHERE account_reference=$1))
        AND v.office=$2 AND a.currency=$3 FOR SHARE OF v`, ref, office, s.pack.Currency).
		Scan(&t.AccountID, &t.LiabilityID, &t.account, &t.liability, &t.taxpayer, &t.taxType)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, domain.ErrNotFound
	}
	return t, err
}

// Bind both references from the route under the registration lock. The
// account in the saved payload also scopes detail, work and evidence reads.
func (s *Requests) penaltyDraft(ctx context.Context, tx pgx.Tx, c *requestChange) (Request, error) {
	var p penaltyImposition
	if c.payload != nil {
		if err := json.Unmarshal(c.payload, &p); err != nil {
			return Request{}, err
		}
	}
	target, err := s.penaltyTarget(ctx, tx, c.liability, c.actor.Office)
	if err != nil {
		return Request{}, err
	}
	p.Account, p.Liability = target.account, target.liability
	c.payload, err = json.Marshal(p)
	if err != nil || c.reference == "" {
		return Request{Kind: penaltyKind, Taxpayer: target.taxpayer}, err
	}
	r, err := s.getRequest(ctx, tx, c.actor, c.reference, makeRequest)
	if err != nil {
		return Request{}, err
	}
	var saved penaltyImposition
	if r.Kind != penaltyKind || r.Taxpayer != target.taxpayer || json.Unmarshal(r.Payload, &saved) != nil || saved.Account != p.Account || saved.Liability != p.Liability {
		return Request{}, domain.ErrNotFound
	}
	return r, nil
}

// A one-off account charge has its own one-day liability, due on imposition.
func createOneOffLiability(ctx context.Context, tx pgx.Tx, target *postingTarget, origin, ref, day string) (string, error) {
	var liability string
	err := tx.QueryRow(ctx, `INSERT INTO liability(account_id,origin,origin_reference,period_start,period_end,settlement)
        VALUES ($1,$2,$3,$4::text::date,$4::text::date+1,'open')
        RETURNING id,liability_reference`, target.AccountID, origin, ref, day).Scan(&target.LiabilityID, &liability)
	return liability, err
}
