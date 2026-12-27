package registration

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func seedReservationTaxpayer(ctx context.Context, t *testing.T, tx pgx.Tx, reference, tin string) {
	t.Helper()
	_, err := tx.Exec(ctx,
		`INSERT INTO taxpayer (reference, party, tin, registered_on, status, created_at)
		 VALUES ($1, $2, $3, '2026-01-01', 'active', $4)`,
		reference, "party-"+reference, tin, fixedInstant)
	if err != nil {
		t.Fatalf("seed taxpayer %s: %v", reference, err)
	}
}

func TestReservationReserveAccountAndWholeTaxpayerConflicts(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)

	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		seedReservationTaxpayer(ctx, t, tx, "taxpayer-res-a", "RESA001")
		first := Reservation{
			Taxpayer: "taxpayer-res-a", Registration: "vat-1",
			HolderKind: ReservationHolderSuspension, HolderID: "susp-1",
		}
		if err := Reserve(ctx, tx, first, fixedInstant); err != nil {
			return err
		}
		// An independent account may still be reserved.
		second := Reservation{
			Taxpayer: "taxpayer-res-a", Registration: "payroll-1",
			HolderKind: ReservationHolderMaintenance, HolderID: "maint-1",
		}
		if err := Reserve(ctx, tx, second, fixedInstant); err != nil {
			return err
		}
		// A whole-taxpayer lock conflicts with both account locks.
		whole := Reservation{
			Taxpayer: "taxpayer-res-a", HolderKind: ReservationHolderTransfer, HolderID: "transfer-1",
		}
		err := Reserve(ctx, tx, whole, fixedInstant)
		var conflict *ReservationConflictError
		if !errors.As(err, &conflict) || conflict.ActiveID != "susp-1" ||
			!errors.Is(err, ErrReservationConflict) {
			return errors.New("whole-taxpayer reserve did not report the active holder")
		}
		// The same account cannot be reserved twice.
		dup := Reservation{
			Taxpayer: "taxpayer-res-a", Registration: "vat-1",
			HolderKind: ReservationHolderClosure, HolderID: "closure-1",
		}
		err = Reserve(ctx, tx, dup, fixedInstant)
		if !errors.As(err, &conflict) || conflict.ActiveID != "susp-1" {
			return errors.New("duplicate account reserve did not report the active holder")
		}
		active, found, err := ActiveReservation(ctx, tx, "taxpayer-res-a", "vat-1")
		if err != nil || !found || active.HolderID != "susp-1" {
			return errors.New("active reservation mismatch")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("reserve scenario: %v", err)
	}
}

func TestReservationReleaseIsIdempotentAndScopesByHolder(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)

	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		seedReservationTaxpayer(ctx, t, tx, "taxpayer-res-b", "RESB001")
		r := Reservation{
			Taxpayer: "taxpayer-res-b", HolderKind: ReservationHolderTransfer, HolderID: "holder-1",
		}
		if err := Reserve(ctx, tx, r, fixedInstant); err != nil {
			return err
		}
		if err := Release(ctx, tx, "taxpayer-res-b", "other-holder"); err != nil {
			return err
		}
		active, found, err := ActiveReservation(ctx, tx, "taxpayer-res-b", "")
		if err != nil || !found || active.HolderID != "holder-1" {
			return errors.New("wrong holder released the reservation")
		}
		if err := Release(ctx, tx, "taxpayer-res-b", "holder-1"); err != nil {
			return err
		}
		if err := Release(ctx, tx, "taxpayer-res-b", "holder-1"); err != nil {
			return err
		}
		if _, found, err := ActiveReservation(ctx, tx, "taxpayer-res-b", ""); err != nil || found {
			return errors.New("reservation still active after release")
		}
		return checkIncompleteReservationsRejected(ctx, tx, r.Taxpayer)
	})
	if err != nil {
		t.Fatalf("release scenario: %v", err)
	}
}

func checkIncompleteReservationsRejected(ctx context.Context, tx pgx.Tx, taxpayer string) error {
	if err := Reserve(ctx, tx, Reservation{Taxpayer: taxpayer}, fixedInstant); err == nil {
		return errors.New("reserve without holder id returned nil")
	}
	if err := Reserve(ctx, tx, Reservation{}, fixedInstant); err == nil {
		return errors.New("reserve without taxpayer returned nil")
	}
	return nil
}
