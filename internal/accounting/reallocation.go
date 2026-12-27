package accounting

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// An allocation is released by a new row without changing the original.
type excessComponent struct {
	component string
	excess    int64
}

type excessAllocation struct {
	id, creditID int64
	amount       int64
	policy       string
	effectiveOn  string
}

const allocationReversalKind = "allocation_reversal"

// releaseExcessAllocations returns money allocated beyond the assessed amount
// to its credit and runs the pack ordering over the account again. The caller
// holds the account lock and appends every entry to the same journal.
func (p journalPoster) releaseExcessAllocations(ctx context.Context, tx pgx.Tx, j postedJournal,
	resolved *resolvedJournal, liabilityID int64,
) error {
	var accountID int64
	var taxType string
	err := tx.QueryRow(ctx, `SELECT l.account_id, a.tax_type FROM liability l
		JOIN taxpayer_account a ON a.id=l.account_id WHERE l.id=$1`, liabilityID).Scan(&accountID, &taxType)
	if err != nil {
		return err
	}
	components, err := excessComponents(ctx, tx, liabilityID)
	if err != nil {
		return err
	}
	returned := make(map[int64]int64)
	for _, item := range components {
		rows, err := excessAllocations(ctx, tx, liabilityID, item.component, item.excess)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if err := p.reverseAllocation(ctx, tx, j, resolved, liabilityID, accountID, taxType, item.component, row); err != nil {
				return err
			}
			returned[row.creditID] += row.amount
		}
	}
	credits := make([]int64, 0, len(returned))
	for creditID := range returned {
		credits = append(credits, creditID)
	}
	slices.Sort(credits)
	for _, creditID := range credits {
		if err := p.reallocateReturnedCredit(ctx, tx, j, resolved, accountID, taxType, creditID, returned[creditID]); err != nil {
			return err
		}
	}
	return nil
}

func excessComponents(ctx context.Context, tx pgx.Tx, liabilityID int64) ([]excessComponent, error) {
	rows, err := tx.Query(ctx, `SELECT component, credit_minor-debit_minor
		FROM liability_balance WHERE liability_id=$1 AND credit_minor>debit_minor
		ORDER BY component`, liabilityID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (excessComponent, error) {
		var c excessComponent
		err := row.Scan(&c.component, &c.excess)
		return c, err
	})
}

// Reverse the newest rows first until the excess is covered. A row is always
// released in full so every reversal names its original allocation once; the
// ordering that follows decides where the returned money lands.
func excessAllocations(ctx context.Context, tx pgx.Tx, liabilityID int64, component string, excess int64) ([]excessAllocation, error) {
	rows, err := tx.Query(ctx, `SELECT a.id, a.credit_id, a.amount_minor, a.policy::text, e.effective_on::text
		FROM allocation a JOIN ledger_entry e ON e.id=a.entry_id
		WHERE a.liability_id=$1 AND a.component=$2 AND a.reverses_allocation_id IS NULL
		  AND NOT EXISTS (SELECT 1 FROM allocation r WHERE r.reverses_allocation_id=a.id)
		ORDER BY a.id DESC`, liabilityID, component)
	if err != nil {
		return nil, err
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (excessAllocation, error) {
		var a excessAllocation
		err := row.Scan(&a.id, &a.creditID, &a.amount, &a.policy, &a.effectiveOn)
		return a, err
	})
	if err != nil {
		return nil, err
	}
	var selected []excessAllocation
	var released int64
	for _, candidate := range candidates {
		if released >= excess {
			break
		}
		selected = append(selected, candidate)
		released += candidate.amount
	}
	return selected, nil
}

func (p journalPoster) reverseAllocation(ctx context.Context, tx pgx.Tx, j postedJournal, resolved *resolvedJournal,
	liabilityID, accountID int64, taxType, component string, row excessAllocation,
) error {
	amount, err := domain.NewMoney(p.pack.Currency, p.pack.FractionalDigits, row.amount)
	if err != nil {
		return err
	}
	entryID, rules, err := p.appendEntry(ctx, tx, j.ID, resolved.day, postingEntry{
		MovementInstruction: MovementInstruction{Kind: allocationReversalKind, Source: accountingSource},
		BusinessReference:   fmt.Sprintf("allocation/reversal/%d", row.id),
		EffectiveOn:         row.effectiveOn,
		Parts: []postingPart{{
			Amount: amount, TaxType: taxType, Component: component,
			Debit:  postingTarget{AccountID: accountID, LiabilityID: liabilityID},
			Credit: postingTarget{AccountID: accountID, CreditID: row.creditID},
		}},
	})
	if err != nil {
		return err
	}
	resolved.rules = append(resolved.rules, rules...)
	_, err = tx.Exec(ctx, `INSERT INTO allocation
		(entry_id,credit_id,liability_id,component,amount_minor,policy,reverses_allocation_id)
		VALUES ($1,$2,$3,$4,$5,$6::jsonb,$7)`,
		entryID, row.creditID, liabilityID, component, row.amount, row.policy, row.id)
	return err
}

func (p journalPoster) reallocateReturnedCredit(ctx context.Context, tx pgx.Tx, j postedJournal, resolved *resolvedJournal,
	accountID int64, taxType string, creditID, minor int64,
) error {
	var effective string
	if err := tx.QueryRow(ctx, `SELECT effective_on::text FROM credit WHERE id=$1`, creditID).Scan(&effective); err != nil {
		return err
	}
	amount, err := domain.NewMoney(p.pack.Currency, p.pack.FractionalDigits, minor)
	if err != nil {
		return err
	}
	post := allocationPosting{
		poster: p, tx: tx, journal: j, day: resolved.day, effective: effective,
		reference: fmt.Sprintf("allocation/CR-%d/%s", creditID, j.Reference),
		grant: postingPart{Amount: amount, TaxType: taxType,
			Credit: postingTarget{AccountID: accountID, CreditID: creditID}},
	}
	if err := post.post(ctx); err != nil {
		return err
	}
	resolved.rules = append(resolved.rules, post.rules...)
	return nil
}
