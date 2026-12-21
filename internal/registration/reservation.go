package registration

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Reservation holder kinds identify which workflow owns a shared reservation.
const (
	ReservationHolderMaintenance    = "maintenance"
	ReservationHolderDocumentChange = "document_change"
	ReservationHolderTypeEdit       = "type_edit"
	ReservationHolderSuspension     = "suspension"
	ReservationHolderClosure        = "closure"
	ReservationHolderTransfer       = "transfer"
)

// Reservation is one shared lock on a taxpayer, either whole-taxpayer when
// Registration is empty or limited to one account registration.
type Reservation struct {
	Taxpayer     string
	Registration string
	HolderKind   string
	HolderID     string
}

// ErrReservationConflict reports that another active workflow already holds a
// conflicting reservation.
var ErrReservationConflict = domain.NewError(domain.CodeConflict, "taxpayer reservation conflict")

// ReservationConflictError carries the active reservation holder that blocked
// a new reservation. It unwraps to a conflict domain error.
type ReservationConflictError struct {
	HolderKind string
	ActiveID   string
	Taxpayer   string
}

func (e *ReservationConflictError) Error() string {
	return "reservation held by " + e.HolderKind + " " + e.ActiveID
}

func (e *ReservationConflictError) Unwrap() error {
	return ErrReservationConflict
}

// Reserve acquires a shared reservation inside the caller's transaction. It
// serializes reservation decisions per taxpayer with a transaction advisory
// lock, rejects any conflicting whole-taxpayer or account reservation with a
// ReservationConflictError carrying the active holder ID, and inserts the new
// reservation.
func Reserve(ctx context.Context, db store.DBTX, r Reservation, now time.Time) error {
	if r.Taxpayer == "" || r.HolderID == "" || r.HolderKind == "" {
		return fmt.Errorf("reservation requires taxpayer, holder id and kind")
	}
	if _, err := db.Exec(ctx,
		`SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, r.Taxpayer,
	); err != nil {
		return fmt.Errorf("lock reservation scope: %w", err)
	}
	active, found, err := findConflictingReservation(ctx, db, r.Taxpayer, r.Registration)
	if err != nil {
		return err
	}
	if found {
		return active
	}
	_, err = db.Exec(ctx,
		`INSERT INTO registration_reservation (taxpayer, registration, holder_kind, holder_id, created_at)
		 VALUES ($1, NULLIF($2, ''), $3, $4, $5)`,
		r.Taxpayer, r.Registration, r.HolderKind, r.HolderID, now.UTC(),
	)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			active, found, loadErr := findConflictingReservation(ctx, db, r.Taxpayer, r.Registration)
			if loadErr != nil {
				return loadErr
			}
			if found {
				return active
			}
			return &ReservationConflictError{Taxpayer: r.Taxpayer}
		}
		return fmt.Errorf("reserve taxpayer: %w", err)
	}
	return nil
}

// findConflictingReservation returns the active reservation that blocks a new
// reservation for the taxpayer and registration scope. A whole-taxpayer lock
// conflicts with every account lock and vice versa.
func findConflictingReservation(ctx context.Context, db store.DBTX, taxpayer, registration string) (*ReservationConflictError, bool, error) {
	query := `SELECT holder_kind, holder_id FROM registration_reservation
	          WHERE taxpayer = $1 AND (registration IS NULL OR $2 = '' OR registration = $2)
	          ORDER BY (registration IS NULL) DESC, created_at LIMIT 1`
	var kind, holder string
	err := db.QueryRow(ctx, query, taxpayer, registration).Scan(&kind, &holder)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("load active reservation: %w", err)
	}
	return &ReservationConflictError{HolderKind: kind, ActiveID: holder, Taxpayer: taxpayer}, true, nil
}

// Release deletes the reservation owned by holderID for the taxpayer. It is
// idempotent: a final outcome with no matching row succeeds.
func Release(ctx context.Context, db store.DBTX, taxpayer, holderID string) error {
	if _, err := db.Exec(ctx,
		`DELETE FROM registration_reservation WHERE taxpayer = $1 AND holder_id = $2`,
		taxpayer, holderID,
	); err != nil {
		return fmt.Errorf("release taxpayer reservation: %w", err)
	}
	return nil
}

// rekeyReservationHolder moves an active reservation to a new holder id inside
// the caller's transaction without changing its scope.
func rekeyReservationHolder(ctx context.Context, db store.DBTX, oldHolderID, newHolderID string) error {
	if oldHolderID == "" || newHolderID == "" || oldHolderID == newHolderID {
		return nil
	}
	_, err := db.Exec(ctx,
		`UPDATE registration_reservation SET holder_id = $2 WHERE holder_id = $1`,
		oldHolderID, newHolderID,
	)
	if err != nil {
		return fmt.Errorf("rekey taxpayer reservation: %w", err)
	}
	return nil
}

// ReserveScoped acquires a reservation and maps any conflict to the active
// holder's refusal with its ID, keeping the existing transaction.
func reserveConflict(cause error) error {
	var conflict *ReservationConflictError
	if errors.As(cause, &conflict) {
		return conflict
	}
	return cause
}

// releaseReservationByHolder releases a reservation using only the holder id.
func releaseReservationByHolder(ctx context.Context, db store.DBTX, holderID string) error {
	if _, err := db.Exec(ctx,
		`DELETE FROM registration_reservation WHERE holder_id = $1`, holderID,
	); err != nil {
		return fmt.Errorf("release taxpayer reservation: %w", err)
	}
	return nil
}

// ActiveReservation returns the active holder for a taxpayer scope, if any.
func ActiveReservation(ctx context.Context, db store.DBTX, taxpayer, registration string) (Reservation, bool, error) {
	var r Reservation
	err := db.QueryRow(ctx,
		`SELECT taxpayer, COALESCE(registration, ''), holder_kind, holder_id
		 FROM registration_reservation
		 WHERE taxpayer = $1 AND (registration IS NULL OR $2 = '' OR registration = $2)
		 ORDER BY (registration IS NULL) DESC, created_at LIMIT 1`,
		taxpayer, registration,
	).Scan(&r.Taxpayer, &r.Registration, &r.HolderKind, &r.HolderID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Reservation{}, false, nil
	}
	if err != nil {
		return Reservation{}, false, fmt.Errorf("load active reservation: %w", err)
	}
	return r, true, nil
}
