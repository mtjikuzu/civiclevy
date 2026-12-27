package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type writeOffTarget struct {
	postingTarget
	account, taxpayer, taxType string
}

func (s *Requests) writeOffTarget(ctx context.Context, tx pgx.Tx, ref string, office auth.Office) (writeOffTarget, error) {
	var t writeOffTarget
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

type openComponent struct {
	component string
	minor     int64
}

// Written-off debt has no open amount on the projection, so open components
// are the ones this write-off clears.
func (t writeOffTarget) openComponents(ctx context.Context, tx pgx.Tx) ([]openComponent, error) {
	rows, err := tx.Query(ctx, `SELECT component, (debit_minor-credit_minor)::bigint
		FROM liability_balance WHERE liability_id=$1 AND debit_minor>credit_minor
		ORDER BY component`, t.LiabilityID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (openComponent, error) {
		var c openComponent
		err := row.Scan(&c.component, &c.minor)
		return c, err
	})
}

func liabilityUnderActiveHold(ctx context.Context, tx pgx.Tx, accountID, liabilityID int64, at time.Time) (bool, error) {
	var held bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT FROM hold h
		WHERE h.account_id=$1 AND (h.liability_id IS NULL OR h.liability_id=$2)
			AND h.state='active' AND h.effective_from <= $3
			AND (h.effective_to IS NULL OR h.effective_to > $3))`,
		accountID, liabilityID, at).Scan(&held)
	return held, err
}

func (s *Requests) writeOffDraft(ctx context.Context, tx pgx.Tx, c *requestChange) (Request, error) {
	current, err := s.existingWriteOffDraft(ctx, tx, c)
	if err != nil {
		return Request{}, err
	}
	if c.kind == reinstatementKind {
		t, err := s.lockWriteOff(ctx, tx, c.writeOff, c.actor.Office)
		if err != nil || c.payload == nil {
			return Request{}, err
		}
		current.Kind, current.Taxpayer = reinstatementKind, t.taxpayer
		c.amount = t.amount
		c.payload, err = json.Marshal(t.payload)
		return current, err
	}
	t, err := s.writeOffTarget(ctx, tx, c.liability, c.actor.Office)
	if err != nil || c.payload == nil { // Replay access check has no draft body.
		return Request{}, err
	}
	current.Kind, current.Taxpayer = writeOffKind, t.taxpayer
	var w writeOff
	if err := json.Unmarshal(c.payload, &w); err != nil {
		return Request{}, err
	}
	components, err := t.openComponents(ctx, tx)
	if err != nil {
		return Request{}, err
	}
	var total int64
	for _, component := range components {
		total += component.minor
	}
	basis, err := domain.NewMoney(s.pack.Currency, s.pack.FractionalDigits, total)
	if err != nil {
		return Request{}, err
	}
	w.Account, w.Open = t.account, basis.String()
	c.amount = total
	c.payload, err = json.Marshal(w)
	return current, err
}

func (s *Requests) existingWriteOffDraft(ctx context.Context, tx pgx.Tx, c *requestChange) (Request, error) {
	if c.reference == "" {
		return Request{}, nil
	}
	r, err := s.getRequest(ctx, tx, c.actor, c.reference, makeRequest)
	if err != nil {
		return Request{}, err
	}
	var saved writeOff
	if r.Kind != c.kind || json.Unmarshal(r.Payload, &saved) != nil || saved.Reference != c.writeOff ||
		(c.kind == writeOffKind && saved.Liability != c.liability) {
		return Request{}, domain.ErrNotFound
	}
	return r, nil
}
