package payments

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	cardReceiptTable = "payments.tourist_payout"
	cardReceiptIndex = "payments.tourist_payout_card_evidence_idx"

	// cardReceiptErrorGroups and cardReceiptErrorClaims bound how much of the
	// list a startup error carries. The preflight command prints all of it.
	cardReceiptErrorGroups = 5
	cardReceiptErrorClaims = 5

	// CardReceiptGuide names the runbook that explains how to reconcile a
	// duplicate card receipt.
	CardReceiptGuide = "docs/payments.md#upgrading-a-database-with-a-duplicate-card-receipt"
)

// DuplicateCardPayout is one card payout that shares its receipt digest with
// at least one other card payout.
type DuplicateCardPayout struct {
	Claim       string
	AmountMinor int64
	State       string
	RecordedBy  string
	RecordedAt  time.Time
}

// DuplicateCardReceipt is a receipt digest recorded on more than one card
// payout, with its payouts in recording order.
type DuplicateCardReceipt struct {
	EvidenceSHA256 string
	Payouts        []DuplicateCardPayout
}

// DuplicateCardReceiptsError reports that the unique card receipt index
// cannot be built because existing card payouts share a receipt digest.
type DuplicateCardReceiptsError struct {
	Receipts []DuplicateCardReceipt
}

// Error names the receipts and points to the reconciliation steps.
func (e *DuplicateCardReceiptsError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "payments upgrade blocked: %d card receipt digest(s) are recorded on more than one card payout",
		len(e.Receipts))
	for i, receipt := range e.Receipts {
		if i == cardReceiptErrorGroups {
			fmt.Fprintf(&b, "; and %d more", len(e.Receipts)-i)
			break
		}
		claims := make([]string, 0, len(receipt.Payouts))
		for j, payout := range receipt.Payouts {
			if j == cardReceiptErrorClaims {
				claims = append(claims, fmt.Sprintf("and %d more", len(receipt.Payouts)-j))
				break
			}
			claims = append(claims, payout.Claim)
		}
		fmt.Fprintf(&b, "; %s on claims %s", receipt.EvidenceSHA256, strings.Join(claims, ", "))
	}
	fmt.Fprintf(&b, ". Reconcile them as described in %s, then start the service again. "+
		"Run `civiclevy upgrade-preflight` for the full list", CardReceiptGuide)
	return b.String()
}

// CheckCardReceipts refuses an upgrade that the card receipt index would
// reject. It only reads, and returns nil when the Payments tables are not
// there yet or the index is already in place. Store.Init runs it before the
// pending migrations, so a blocked upgrade changes nothing.
func CheckCardReceipts(ctx context.Context, db *sql.DB) error {
	receipts, err := FindDuplicateCardReceipts(ctx, db)
	if err != nil {
		return err
	}
	if len(receipts) > 0 {
		return &DuplicateCardReceiptsError{Receipts: receipts}
	}
	return nil
}

// FindDuplicateCardReceipts lists every receipt digest shared by card
// payouts that the unique card receipt index would reject. It returns nothing
// when the index already exists, because the database then holds no such
// duplicate, and when the payout table has not been created.
func FindDuplicateCardReceipts(ctx context.Context, db *sql.DB) ([]DuplicateCardReceipt, error) {
	var pending bool
	err := db.QueryRowContext(ctx,
		`SELECT to_regclass($1) IS NOT NULL AND to_regclass($2) IS NULL`,
		cardReceiptTable, cardReceiptIndex).Scan(&pending)
	if err != nil {
		return nil, fmt.Errorf("inspect card receipt index: %w", err)
	}
	if !pending {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `
		SELECT evidence_sha256, claim, amount_minor, state, recorded_by, recorded_at
		FROM payments.tourist_payout
		WHERE mode = 'card' AND evidence_sha256 IN (
			SELECT evidence_sha256 FROM payments.tourist_payout
			WHERE mode = 'card' GROUP BY evidence_sha256 HAVING count(*) > 1)
		ORDER BY evidence_sha256, recorded_at, claim`)
	if err != nil {
		return nil, fmt.Errorf("list duplicate card receipts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var receipts []DuplicateCardReceipt
	for rows.Next() {
		var digest string
		var payout DuplicateCardPayout
		if err := rows.Scan(&digest, &payout.Claim, &payout.AmountMinor, &payout.State,
			&payout.RecordedBy, &payout.RecordedAt); err != nil {
			return nil, fmt.Errorf("read duplicate card receipt: %w", err)
		}
		if n := len(receipts); n == 0 || receipts[n-1].EvidenceSHA256 != digest {
			receipts = append(receipts, DuplicateCardReceipt{EvidenceSHA256: digest})
		}
		last := &receipts[len(receipts)-1]
		last.Payouts = append(last.Payouts, payout)
	}
	if err := rows.Err(); err != nil {
		return nil, errors.Join(errors.New("read duplicate card receipts"), err)
	}
	return receipts, nil
}
