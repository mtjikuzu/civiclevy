package accounting

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type waiverTarget struct {
	postingTarget
	account, taxpayer, taxType string
}

func (s *Requests) waiverTarget(ctx context.Context, tx pgx.Tx, ref string, office auth.Office) (waiverTarget, error) {
	var t waiverTarget
	err := tx.QueryRow(ctx, `SELECT l.id,a.id,a.account_reference,a.taxpayer_reference,a.tax_type
		FROM liability l JOIN taxpayer_account a ON a.id=l.account_id
		JOIN registration_view v USING(registration_reference,taxpayer_reference,tax_type)
		WHERE l.liability_reference=$1 AND v.office=$2 AND a.currency=$3
		FOR SHARE OF v FOR NO KEY UPDATE OF a`, ref, office, s.pack.Currency).
		Scan(&t.LiabilityID, &t.AccountID, &t.account, &t.taxpayer, &t.taxType)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, domain.ErrNotFound
	}
	return t, err
}

// Read in a fresh snapshot after taking the account lock. The projection
// includes payments and prior waivers, unlike the cumulative charge amount.
func (t waiverTarget) openMinor(ctx context.Context, tx pgx.Tx, component string) (int64, error) {
	var open int64
	err := tx.QueryRow(ctx, `SELECT greatest(debit_minor-credit_minor,0)
		FROM liability_balance WHERE liability_id=$1 AND component=$2`, t.LiabilityID, component).Scan(&open)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return open, err
}

func (s *Requests) waiverDraft(ctx context.Context, tx pgx.Tx, c *requestChange) (Request, error) {
	var current Request
	if c.reference != "" {
		r, err := s.getRequest(ctx, tx, c.actor, c.reference, makeRequest)
		if err != nil {
			return Request{}, err
		}
		var saved waiver
		if r.Kind != waiverKind || json.Unmarshal(r.Payload, &saved) != nil || saved.Liability != c.liability {
			return Request{}, domain.ErrNotFound
		}
		current = r
	}
	t, err := s.waiverTarget(ctx, tx, c.liability, c.actor.Office)
	if err != nil || c.payload == nil { // Replay access check has no draft body.
		return Request{}, err
	}
	current.Kind, current.Taxpayer = waiverKind, t.taxpayer
	var w waiver
	if err := json.Unmarshal(c.payload, &w); err != nil {
		return Request{}, err
	}
	open, err := t.openMinor(ctx, tx, w.Component)
	if err != nil {
		return Request{}, err
	}
	basis, err := domain.NewMoney(s.pack.Currency, s.pack.FractionalDigits, open)
	if err != nil {
		return Request{}, err
	}
	w.Account, w.Open = t.account, basis.String()
	// Incomplete drafts are allowed. Report field errors at submission.
	amount, _ := w.amount(s.pack)
	c.amount = amount.MinorUnits()
	c.payload, err = json.Marshal(w)
	return current, err
}
