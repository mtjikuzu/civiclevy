package accounting

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const journalLockIndex = "one_open_journal_per_taxpayer"

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// openJournalRequest returns the reference of an open root journal-lock
// request for the taxpayer, ignoring the draft or sent-back request itself.
// Drafts are not open and system-spawned children do not take the lock.
func openJournalRequest(ctx context.Context, db rowQuerier, taxpayer string, excludeID int64) (string, error) {
	if taxpayer == "" {
		return "", nil
	}
	var reference string
	err := db.QueryRow(ctx, `SELECT request_reference FROM request
		WHERE taxpayer_reference=$1 AND parent_request_id IS NULL AND locks_taxpayer
		  AND state IN ('pending_approval', 'sent_back', 'approved') AND id<>$2
		ORDER BY id LIMIT 1`, taxpayer, excludeID).Scan(&reference)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return reference, err
}

func journalLockActive(openReference string) error {
	detail := "Another accounting request is open for this taxpayer."
	if openReference != "" {
		detail = "Request " + openReference + " is open for this taxpayer."
	}
	return domain.NewConflict(domain.ReasonJournalLockActive, "/taxpayer_reference", detail)
}

func journalLockViolation(err error) bool {
	e, ok := errors.AsType[*pgconn.PgError](err)
	return ok && e.ConstraintName == journalLockIndex
}

func journalLockUpdateError(taxpayer string, err error) error {
	if err != nil && journalLockViolation(err) {
		return &journalLockRace{taxpayer: taxpayer, cause: err}
	}
	return err
}

// journalLockRace carries the taxpayer whose second concurrent submission lost
// the unique index race, so the refusal can name the committed open request.
type journalLockRace struct {
	taxpayer string
	cause    error
}

func (e *journalLockRace) Error() string { return e.cause.Error() }
func (e *journalLockRace) Unwrap() error { return e.cause }

func (s *Requests) resolveJournalLockError(ctx context.Context, err error) error {
	race, ok := errors.AsType[*journalLockRace](err)
	if !ok {
		return err
	}
	ref, lookupErr := openJournalRequest(ctx, s.store, race.taxpayer, 0)
	if lookupErr != nil {
		ref = ""
	}
	return journalLockActive(ref)
}
