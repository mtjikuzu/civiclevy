package registration

import (
	"context"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type testPayoutAccount bool

func (verified testPayoutAccount) HasVerifiedPayoutAccount(context.Context, string) (bool, error) {
	return bool(verified), nil
}

var balanceSeeds atomic.Int64

// seededBalance is one dated balance the registry tests place in the stand-in
// ledger. Empty components are zero, an empty currency is the pack's, an empty
// cutoff is the service clock's now and an empty revision is a fresh one, so
// each seed supersedes the last. Set SourceRevision to name a revision.
type seededBalance struct {
	Currency          string
	Cutoff            time.Time
	SourceRevision    string
	Debit             string
	Credit            string
	ReservedCredit    string
	NotYetDue         string
	ActivePlan        string
	Unpaid            bool
	PaymentNoticeDate string
}

// Builders for the balances the tests place in the stand-in ledger.
func zeroBalance() seededBalance { return seededBalance{} }
func debitBalance(amount string) seededBalance {
	return seededBalance{Debit: amount}
}
func creditBalance(amount string) seededBalance {
	return seededBalance{Credit: amount}
}
func unpaidDebit(amount, noticeDate string) seededBalance {
	return seededBalance{Debit: amount, Unpaid: true, PaymentNoticeDate: noticeDate}
}

// seededLedger answers the registry's balance question from the balances a
// test seeded, the way the Accounting balance query answers it in the binary:
// the latest balance for a registration and currency, with the net, side and
// available credit derived from the components. A registration with nothing
// seeded is unavailable, as one with no ledger account is.
type seededLedger struct {
	mu     sync.Mutex
	latest map[string]seededBalance
}

func newSeededLedger() *seededLedger {
	return &seededLedger{latest: make(map[string]seededBalance)}
}

func (l *seededLedger) key(registration, currency string) string {
	return registration + "|" + currency
}

func (l *seededLedger) put(registration string, b seededBalance) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.latest[l.key(registration, b.Currency)] = b
}

func (l *seededLedger) get(registration, currency string) (seededBalance, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.latest[l.key(registration, currency)]
	return b, ok
}

// Balance implements BalancePort.
func (l *seededLedger) Balance(ctx context.Context, q BalanceQuery) (TaxTypeBalance, error) {
	if err := ctx.Err(); err != nil {
		return TaxTypeBalance{}, err
	}
	b, ok := l.get(q.Registration, q.Currency)
	if !ok {
		return TaxTypeBalance{}, ErrBalanceUnavailable
	}
	minor := func(text string) int64 {
		_, v, err := domain.ParseMoneyInput(text, q.FractionalDigits)
		if err != nil {
			return -1
		}
		return v
	}
	debit, credit, reserved, notYetDue := minor(b.Debit), minor(b.Credit), minor(b.ReservedCredit), minor(b.NotYetDue)
	if min(debit, credit, reserved, notYetDue) < 0 {
		return TaxTypeBalance{}, ErrBalanceIncomplete
	}
	net := debit - credit
	kind := BalanceKindNone
	if net > 0 {
		kind = BalanceKindDebit
	} else if net < 0 {
		kind = BalanceKindCredit
	}
	return TaxTypeBalance{
		Registration: q.Registration, TaxType: q.TaxType, Currency: q.Currency, Cutoff: b.Cutoff,
		SourceRevision: b.SourceRevision,
		Debit:          q.decimal(debit), Credit: q.decimal(credit), ReservedCredit: q.decimal(reserved),
		AvailableCredit: q.decimal(max(max(-net, 0)-reserved, 0)),
		ActivePlan:      b.ActivePlan, Amount: q.decimal(max(net, -net)), Kind: kind,
		Unpaid: b.Unpaid, PaymentNoticeDate: b.PaymentNoticeDate, NotYetDue: q.decimal(notYetDue),
	}, nil
}

// seedBalance places one dated balance in the stand-in ledger with its
// defaults filled in.
func seedBalance(t *testing.T, s *testServer, registration string, b seededBalance) {
	t.Helper()
	for _, field := range []*string{&b.Debit, &b.Credit, &b.ReservedCredit, &b.NotYetDue} {
		if *field == "" {
			*field = "0"
		}
	}
	if b.Currency == "" {
		b.Currency = s.pack.Currency
	}
	if b.Cutoff.IsZero() {
		b.Cutoff = s.svc.clock.Now().In(time.UTC)
	}
	if b.SourceRevision == "" {
		b.SourceRevision = "acct-" + strconv.FormatInt(balanceSeeds.Add(1), 10)
	}
	s.ledger.put(registration, b)
}

// seedZeroBalances seeds confirmed zero evidence for each registration at the
// service clock's now, as the ledger answers for an account with no balance.
func seedZeroBalances(t *testing.T, s *testServer, registrations ...string) {
	t.Helper()
	for _, registration := range registrations {
		seedBalance(t, s, registration, zeroBalance())
	}
}

func activeReferences(active map[string]TypeRegistration) []string {
	refs := make([]string, 0, len(active))
	for _, reg := range active {
		refs = append(refs, reg.Reference)
	}
	return refs
}

// refreshBalances seeds each registration's latest balance again with the same
// components at the service clock's now, as the ledger answers on a later day
// when nothing moved. Use it after moving the clock to a later day.
func refreshBalances(t *testing.T, s *testServer, registrations ...string) {
	t.Helper()
	for _, registration := range registrations {
		latest, ok := s.ledger.get(registration, s.pack.Currency)
		if !ok {
			t.Fatalf("no seeded balance for %s", registration)
		}
		latest.Cutoff, latest.SourceRevision = time.Time{}, ""
		seedBalance(t, s, registration, latest)
	}
}
