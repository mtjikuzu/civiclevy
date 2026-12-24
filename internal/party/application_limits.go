package party

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type openApplicationError struct{ reference string }

func (e *openApplicationError) Error() string {
	return "full application " + e.reference + " is already open"
}
func (e *openApplicationError) Unwrap() error { return domain.ErrConflict }

// Conflict names the one-open-full-application rule without exposing another
// applicant's data.
func (e *openApplicationError) Conflict() domain.ConflictInfo {
	return domain.ConflictInfo{Pointer: "/application", Reason: domain.ReasonApplicationAlreadyOpen, Detail: "an open full application already exists"}
}

type rateLimitError struct {
	retryAt time.Time
	detail  string
}

func (e *rateLimitError) Error() string { return e.detail }

// CheckFullOpeningTx serializes creation and reopening of rejected applications.
// Read in a separate statement after locking so a waiter sees the previous commit.
func CheckFullOpeningTx(ctx context.Context, tx pgx.Tx, owner string) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "full-application|"+owner); err != nil {
		return err
	}
	var ref string
	err := tx.QueryRow(ctx, `SELECT reference FROM party_application
WHERE owner=$1 AND source='self_service' AND purpose='full'
AND state IN ('draft','submitted','held','returned')
ORDER BY created_at DESC, reference LIMIT 1`, owner).Scan(&ref)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return &openApplicationError{reference: ref}
}

func (s *Service) checkFullCreate(ctx context.Context, tx pgx.Tx, d Draft) error {
	if err := CheckFullOpeningTx(ctx, tx, d.Owner); err != nil {
		return err
	}
	limits := s.pack.ApplicationCreates
	window := time.Duration(limits.WindowMinutes) * time.Minute
	// The Nth newest create determines when a slot opens, even after a pack
	// change lowers the limit. Closed applications still count.
	var created time.Time
	err := tx.QueryRow(ctx, `SELECT created_at FROM party_application
WHERE owner=$1 AND source='self_service' AND purpose='full' AND created_at > $2
ORDER BY created_at DESC LIMIT 1 OFFSET $3`, d.Owner, d.CreatedAt.Add(-window), limits.Maximum-1).Scan(&created)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return &rateLimitError{retryAt: created.Add(window), detail: "full application create limit reached"}
}
