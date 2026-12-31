package accounting

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type adjustmentAccount struct {
	id                int64
	taxpayer, taxType string
}

func (s *Requests) adjustmentAccount(ctx context.Context, tx pgx.Tx, ref string, office auth.Office) (adjustmentAccount, error) {
	var a adjustmentAccount
	err := tx.QueryRow(ctx, `SELECT a.id,a.taxpayer_reference,a.tax_type FROM taxpayer_account a
			JOIN registration_view v USING(registration_reference,taxpayer_reference,tax_type)
			WHERE a.account_reference=$1 AND v.office=$2 AND a.currency=$3 FOR SHARE OF v`, ref, office, s.pack.Currency).Scan(&a.id, &a.taxpayer, &a.taxType)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, domain.ErrNotFound
	}
	return a, err
}

func (s *Requests) adjustmentDraft(ctx context.Context, tx pgx.Tx, c requestChange) (Request, error) {
	a, err := s.adjustmentAccount(ctx, tx, c.account, c.actor.Office)
	if err != nil {
		return Request{}, err
	}
	if c.reference == "" {
		return Request{Kind: adjustmentKind, Taxpayer: a.taxpayer}, nil
	}
	r, err := s.getRequest(ctx, tx, c.actor, c.reference, makeRequest)
	if err != nil {
		return Request{}, err
	}
	var saved adjustment
	if r.Kind != adjustmentKind || r.Taxpayer != a.taxpayer || json.Unmarshal(r.Payload, &saved) != nil || saved.Account != c.account {
		return Request{}, domain.ErrNotFound
	}
	return r, nil
}

type adjustmentTarget struct {
	postingTarget
	manual             bool
	component, taxType string
}

func (t adjustmentTarget) matches(l adjustmentLine) bool {
	if t.AccountID == 0 {
		return l.Liability == "" && l.Credit == ""
	}
	if l.Liability != "" {
		return l.Credit == "" && t.LiabilityID != 0
	}
	return t.CreditID != 0
}

// Lock the selected chart leaves and resolve every target in the same snapshot.
// Credit ownership comes from the account's posted credit lines.
func (a adjustmentAccount) targets(ctx context.Context, tx pgx.Tx, lines []adjustmentLine) ([]adjustmentTarget, error) {
	if len(lines) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `WITH draft AS (
			SELECT line,n FROM jsonb_array_elements($2::jsonb) WITH ORDINALITY AS input(line,n)
		), chart AS (
			SELECT code,component,taxpayer_level FROM ledger_account
			WHERE active AND leaf AND manual_allowed AND code IN (SELECT line->>'ledger_account' FROM draft) FOR SHARE
		), credits AS (
			SELECT DISTINCT l.credit_id, c.credit_reference FROM ledger_line l
			JOIN credit c ON c.id=l.credit_id WHERE l.account_id=$1 AND l.credit_id IS NOT NULL
		)
		SELECT c.code IS NOT NULL,coalesce(c.component,''),coalesce(c.taxpayer_level,false),
			coalesce(l.id,0),coalesce(cr.credit_id,0)
		FROM draft
		LEFT JOIN chart c ON c.code=line->>'ledger_account'
		LEFT JOIN liability l ON l.account_id=$1 AND l.liability_reference=line->>'liability_reference'
		LEFT JOIN credits cr ON cr.credit_reference=line->>'credit_reference'
		ORDER BY n`, a.id, lines)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (adjustmentTarget, error) {
		var t adjustmentTarget
		var taxpayer bool
		err := row.Scan(&t.manual, &t.component, &taxpayer, &t.LiabilityID, &t.CreditID)
		if taxpayer {
			t.AccountID, t.taxType = a.id, a.taxType
		}
		return t, err
	})
}
