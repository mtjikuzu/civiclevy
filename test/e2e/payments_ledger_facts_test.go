package e2e

import (
	"context"
	"errors"
	"sync"
	"time"

	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

// ledgerFactsMode says how the wrapped ledger facts port answers.
type ledgerFactsMode int

const (
	// ledgerFactsOpen passes every read to the real ledger.
	ledgerFactsOpen ledgerFactsMode = iota
	// ledgerFactsFailing answers every balance and credit read with an error.
	ledgerFactsFailing
	// ledgerFactsEmpty answers every balance and credit read with an empty
	// answer and no error.
	ledgerFactsEmpty
)

var errLedgerFactsDown = errors.New("ledger facts unavailable")

// toggleLedgerFacts wraps the ledger facts port the refund claim routes read,
// so a journey can make it fail or answer empty for one attempt and restore
// it for the next.
type toggleLedgerFacts struct {
	paymentsmodule.LedgerFacts
	mu   sync.RWMutex
	mode ledgerFactsMode
}

func (f *toggleLedgerFacts) SetMode(mode ledgerFactsMode) {
	f.mu.Lock()
	f.mode = mode
	f.mu.Unlock()
}

func (f *toggleLedgerFacts) current() ledgerFactsMode {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.mode
}

func (f *toggleLedgerFacts) RefundableBalance(ctx context.Context, taxpayer string,
	cutoff time.Time,
) (paymentsmodule.RefundableBalance, error) {
	switch f.current() {
	case ledgerFactsFailing:
		return paymentsmodule.RefundableBalance{}, errLedgerFactsDown
	case ledgerFactsEmpty:
		return paymentsmodule.RefundableBalance{}, nil
	}
	return f.LedgerFacts.RefundableBalance(ctx, taxpayer, cutoff)
}

func (f *toggleLedgerFacts) ReservableCredit(ctx context.Context, account string,
) (paymentsmodule.ReservableCredit, error) {
	switch f.current() {
	case ledgerFactsFailing:
		return paymentsmodule.ReservableCredit{}, errLedgerFactsDown
	case ledgerFactsEmpty:
		return paymentsmodule.ReservableCredit{}, nil
	}
	return f.LedgerFacts.ReservableCredit(ctx, account)
}
