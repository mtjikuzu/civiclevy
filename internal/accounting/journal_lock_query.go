package accounting

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// JournalLockQuery publishes whether a taxpayer has an open root journal
// request holding the journal lock, and which request it is.
type JournalLockQuery struct {
	Store *Store
	Pack  *countrypack.Pack
}

// JournalLockFacts is the taxpayer's current journal lock state. Request is
// empty when no open request holds the lock.
type JournalLockFacts struct {
	Taxpayer string `json:"taxpayer_reference"`
	Held     bool   `json:"journal_lock_held"`
	Request  string `json:"journal_lock_request,omitempty"`
}

// JournalLock reads the journal lock through the same query the officer
// journal and refund reservation use.
func (q JournalLockQuery) JournalLock(ctx context.Context, taxpayer string) (JournalLockFacts, error) {
	if q.Store == nil || q.Pack == nil || strings.TrimSpace(taxpayer) == "" {
		return JournalLockFacts{}, ErrBalanceUnavailable
	}
	var facts JournalLockFacts
	err := q.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		reference, err := openJournalRequest(ctx, tx, taxpayer, 0)
		if err != nil {
			return err
		}
		facts = JournalLockFacts{Taxpayer: taxpayer, Held: reference != "", Request: reference}
		return nil
	})
	if err != nil {
		return JournalLockFacts{}, balanceFailure(err)
	}
	return facts, nil
}
