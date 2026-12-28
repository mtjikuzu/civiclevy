package accounting

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestPaymentClearedUnknownVersionIsRefusedWithoutPosting(t *testing.T) {
	t.Parallel()
	f := newReceiptFixture(t, func(context.Context, pgx.Tx, string, time.Time, InstructionRefused) error {
		return errors.New("unexpected payment refusal")
	})
	p := f.ClearedPayment("PAY-unknown-version", 150000)
	p["schema_version"] = 2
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
	f.checkRows(t, 1)
}
