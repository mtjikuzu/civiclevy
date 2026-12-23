package wiring

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/taxpayer"
)

func TestTaxpayerAllocatorWiresRegistrationSeam(t *testing.T) {
	t.Parallel()
	instant := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(instant)
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	st := storetest.New(t)
	svc := taxpayer.NewService(st, pack, audit.NewWriter(c), c)
	alloc := taxpayerAllocator{svc: svc}
	var rec registration.TINRecord
	err = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var allocErr error
		rec, allocErr = alloc.ReserveTx(ctx, tx, registration.TINAllocation{
			Party: "party-wired", Actor: domain.PrincipalID("principal-service"),
			Office: "A", RequestID: "req-wired",
		})
		return allocErr
	})
	if err != nil {
		t.Fatalf("taxpayerAllocator.ReserveTx error = %v", err)
	}
	if rec.TIN != "000000012" || rec.Party != "party-wired" || rec.Status != taxpayer.StatusActive ||
		rec.RegisteredOn != "2026-12-15" || rec.Reference == "" || !rec.CreatedAt.Equal(instant) {
		t.Fatalf("allocated record = %+v", rec)
	}
	var count int64
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM taxpayer WHERE tin = $1`, rec.TIN).Scan(&count); err != nil {
		t.Fatalf("fresh taxpayer count: %v", err)
	}
	if count != 1 {
		t.Fatalf("fresh taxpayer rows = %d, want 1", count)
	}
	if _, err := alloc.ReserveTx(t.Context(), nil, registration.TINAllocation{Party: " "}); err == nil {
		t.Fatal("allocator with blank party = nil, want validation error")
	}
}
