package accounting

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestPaymentClearedVersionsAcceptedAndUnknownRefused(t *testing.T) {
	t.Parallel()
	f := newReceiptFixture(t, func(context.Context, pgx.Tx, string, time.Time, InstructionRefused) error {
		return errors.New("unexpected payment refusal")
	})
	p := f.ClearedPayment("PAY-unknown-version", 150000)
	p["schema_version"] = 3
	if err := f.deliver(t, "unknown-version", p); !errors.Is(err, domain.ErrUnknownVersion) {
		t.Fatalf("unknown version = %v", err)
	}
	f.checkRows(t, 0)
	var outbox int
	if err := f.st.QueryRow(t.Context(), `SELECT count(*) FROM outbox`).Scan(&outbox); err != nil || outbox != 0 {
		t.Fatalf("outbox events = %d, err=%v", outbox, err)
	}
	p["schema_version"] = 1
	if err := f.deliver(t, "version-one", p); err != nil {
		t.Fatalf("version 1 = %v", err)
	}
	second := f.ClearedPayment("PAY-version-two", 150000)
	second["schema_version"] = 2
	second["bank_entry_reference"] = "ENTRY-2"
	if err := f.deliver(t, "version-two", second); err != nil {
		t.Fatalf("version 2 = %v", err)
	}
	var receipts, applied, references int
	err := f.st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM receipt),
		(SELECT count(*) FROM instruction),
		(SELECT count(*) FROM cash_reference
		 WHERE bank_reference = 'ENTRY-2' AND added_by = 'urn:civiclevy:payments')`).
		Scan(&receipts, &applied, &references)
	if err != nil || receipts != 2 || applied != 2 || references != 1 {
		t.Fatalf("receipts=%d applied=%d references=%d, err=%v", receipts, applied, references, err)
	}
}
