package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // registers the pgx database/sql driver

	"github.com/mtjikuzu/civiclevy/internal/payments"
)

// upgradePreflight reads DATABASE_URL and lists what would stop the pending
// migrations, without changing anything. It returns a
// *payments.DuplicateCardReceiptsError after printing the full list when the
// upgrade is blocked.
func upgradePreflight(ctx context.Context, getenv func(string) string, out io.Writer) error {
	url := envOr(getenv, "DATABASE_URL", "")
	if url == "" {
		return errors.New("DATABASE_URL is required")
	}
	db, err := sql.Open("pgx", url)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	receipts, err := payments.FindDuplicateCardReceipts(ctx, db)
	if err != nil {
		return err
	}
	if len(receipts) == 0 {
		_, err = io.WriteString(out, "upgrade preflight: no blockers found\n")
		return err
	}
	if err := writeDuplicateCardReceipts(out, receipts); err != nil {
		return err
	}
	return &payments.DuplicateCardReceiptsError{Receipts: receipts}
}

func writeDuplicateCardReceipts(out io.Writer, receipts []payments.DuplicateCardReceipt) error {
	if _, err := fmt.Fprintf(out, "upgrade preflight: blocked by %d card receipt digest(s) recorded on more than one card payout\n",
		len(receipts)); err != nil {
		return err
	}
	for _, receipt := range receipts {
		if _, err := fmt.Fprintf(out, "receipt %s\n", receipt.EvidenceSHA256); err != nil {
			return err
		}
		for _, payout := range receipt.Payouts {
			if _, err := fmt.Fprintf(out, "  claim %s  amount_minor %d  state %s  recorded_by %s  recorded_at %s\n",
				payout.Claim, payout.AmountMinor, payout.State, payout.RecordedBy,
				payout.RecordedAt.UTC().Format(time.RFC3339)); err != nil {
				return err
			}
		}
	}
	_, err := fmt.Fprintf(out, "Reconcile each receipt as described in %s, then run this command again.\n",
		payments.CardReceiptGuide)
	return err
}
