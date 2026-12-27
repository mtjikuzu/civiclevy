package registration

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// BalanceQuery identifies one registration at the evaluation instant.
type BalanceQuery struct {
	Registration, TaxType, Currency string
	Cutoff                          time.Time
	FractionalDigits                int
}

func (s *Service) balanceQuery(registration, taxType string, now time.Time) BalanceQuery {
	q := BalanceQuery{Registration: registration, TaxType: taxType, Cutoff: now.UTC(), Currency: s.packCurrency()}
	if s.pack != nil {
		q.FractionalDigits = s.pack.FractionalDigits
	}
	return q
}

// TaxTypeBalance carries unsigned components. Kind gives the side of the net Amount.
// NotYetDue is the assessed tax posted but not yet due and not yet settled. It is
// outside Debit, Amount and Kind until its due date, and an empty value from a
// source that does not report it reads as zero.
type TaxTypeBalance struct {
	Registration      string    `json:"registration"`
	TaxType           string    `json:"tax_type"`
	Currency          string    `json:"currency"`
	Cutoff            time.Time `json:"cutoff"`
	SourceRevision    string    `json:"source_revision"`
	Debit             string    `json:"debit"`
	Credit            string    `json:"credit"`
	ReservedCredit    string    `json:"reserved_credit"`
	AvailableCredit   string    `json:"available_credit"`
	ActivePlan        string    `json:"active_plan,omitempty"`
	Amount            string    `json:"amount"`
	Kind              string    `json:"kind"`
	Unpaid            bool      `json:"unpaid,omitempty"`
	PaymentNoticeDate string    `json:"payment_notice_date,omitempty"`
	NotYetDue         string    `json:"not_yet_due"`
}

const (
	balanceUnavailable = "balance_unavailable"
	balanceIncomplete  = "balance_incomplete"
	balanceStale       = "balance_stale"
)

var (
	// ErrBalanceUnavailable reports that no balance evidence could be read.
	ErrBalanceUnavailable = errors.New(balanceUnavailable)
	// ErrBalanceIncomplete reports that the balance evidence cannot answer yet.
	ErrBalanceIncomplete = errors.New(balanceIncomplete)
	errStaleBalance      = errors.New(balanceStale)
)

// LocalBalanceAdapter answers from the dated snapshots the simulated
// Accounting module posts through the balance snapshot route. The latest post
// for a registration and currency supersedes earlier ones.
type LocalBalanceAdapter struct {
	store *store.Store
}

// NewLocalBalanceAdapter reads posted snapshots from st. Until Accounting
// posts one, every registration's balance is unavailable.
func NewLocalBalanceAdapter(st *store.Store) *LocalBalanceAdapter {
	return &LocalBalanceAdapter{store: st}
}

// Balance validates the latest posted snapshot against the query.
func (a *LocalBalanceAdapter) Balance(ctx context.Context, q BalanceQuery) (TaxTypeBalance, error) {
	if a == nil || a.store == nil {
		return TaxTypeBalance{}, ErrBalanceUnavailable
	}
	return a.balanceIn(ctx, a.store, q)
}

// balanceIn reads inside the caller's transaction so a clearance never needs a
// second pool connection while it holds one.
func (a *LocalBalanceAdapter) balanceIn(ctx context.Context, db store.DBTX, q BalanceQuery) (TaxTypeBalance, error) {
	if err := ctx.Err(); err != nil {
		return TaxTypeBalance{}, err
	}
	b, err := latestBalanceSnapshot(ctx, db, q.Registration, q.Currency, q.FractionalDigits)
	if errors.Is(err, pgx.ErrNoRows) {
		return TaxTypeBalance{}, ErrBalanceUnavailable
	}
	if err != nil {
		return TaxTypeBalance{}, err
	}
	return q.snapshot(b.TaxTypeBalance)
}

func (q BalanceQuery) incomplete(b TaxTypeBalance) bool {
	return strings.TrimSpace(q.Registration) == "" || strings.TrimSpace(q.Currency) == "" || strings.TrimSpace(q.TaxType) == "" ||
		q.Registration != b.Registration || q.Currency != b.Currency || q.TaxType != b.TaxType ||
		b.Cutoff.IsZero() || strings.TrimSpace(b.SourceRevision) == ""
}

func (q BalanceQuery) snapshot(b TaxTypeBalance) (TaxTypeBalance, error) {
	if q.incomplete(b) {
		return TaxTypeBalance{}, ErrBalanceIncomplete
	}
	if !q.covers(b.Cutoff) {
		return TaxTypeBalance{}, errStaleBalance
	}
	_, debit, dErr := domain.ParseMoneyInput(b.Debit, q.FractionalDigits)
	_, credit, cErr := domain.ParseMoneyInput(b.Credit, q.FractionalDigits)
	_, reserved, rErr := domain.ParseMoneyInput(b.ReservedCredit, q.FractionalDigits)
	var notYetDue int64
	var nErr error
	if strings.TrimSpace(b.NotYetDue) != "" {
		_, notYetDue, nErr = domain.ParseMoneyInput(b.NotYetDue, q.FractionalDigits)
	}
	if dErr != nil || cErr != nil || rErr != nil || nErr != nil {
		return TaxTypeBalance{}, ErrBalanceIncomplete
	}
	b.NotYetDue = q.decimal(notYetDue)
	// Both components are nonnegative int64 values, so their difference fits.
	net := debit - credit
	spendable := max(-net, 0)
	if reserved > spendable {
		return TaxTypeBalance{}, ErrBalanceIncomplete
	}
	return q.withTotals(b, net, spendable-reserved)
}

// covers applies the dated evidence rule: a snapshot counts only when its
// cutoff falls on the evaluation day and is not after the evaluation instant.
// The pack validator accepts only UTC, so the pack-local day is the UTC day.
func (q BalanceQuery) covers(cutoff time.Time) bool {
	return !cutoff.After(q.Cutoff) && suspensionToday(cutoff) == suspensionToday(q.Cutoff)
}

func (q BalanceQuery) withTotals(b TaxTypeBalance, net, free int64) (TaxTypeBalance, error) {
	kind := BalanceKindNone
	if net > 0 {
		kind = BalanceKindDebit
	} else if net < 0 {
		kind = BalanceKindCredit
	}
	amount := q.decimal(max(net, -net))
	available := q.decimal(free)
	if (b.Kind != "" && b.Kind != kind) || !q.matches(b.Amount, max(net, -net)) || !q.matches(b.AvailableCredit, free) {
		return TaxTypeBalance{}, ErrBalanceIncomplete
	}
	b.Kind, b.Amount, b.AvailableCredit = kind, amount, available
	return b, nil
}

func (q BalanceQuery) matches(text string, minor int64) bool {
	if text == "" {
		return true
	}
	_, v, err := domain.ParseMoneyInput(text, q.FractionalDigits)
	return err == nil && v == minor
}

func (q BalanceQuery) decimal(minor int64) string {
	digits := fmt.Sprintf("%0*d", q.FractionalDigits+1, minor)
	if q.FractionalDigits == 0 {
		return digits
	}
	point := len(digits) - q.FractionalDigits
	return digits[:point] + "." + digits[point:]
}

// Validate even a remote adapter's result before routing or clearing a balance.
// db is the caller's transaction; the local adapter reads through it.
func (s *Service) readBalance(ctx context.Context, db store.DBTX, q BalanceQuery) (TaxTypeBalance, error) {
	if s.balances == nil {
		return TaxTypeBalance{}, ErrBalanceUnavailable
	}
	var b TaxTypeBalance
	var err error
	if local, ok := s.balances.(*LocalBalanceAdapter); ok && db != nil {
		b, err = local.balanceIn(ctx, db, q)
	} else {
		b, err = s.balances.Balance(ctx, q)
	}
	if err != nil {
		return TaxTypeBalance{}, err
	}
	if b.Amount == "" || b.Kind == "" || b.AvailableCredit == "" {
		return TaxTypeBalance{}, ErrBalanceIncomplete
	}
	return q.snapshot(b)
}

func (q BalanceQuery) failure(err error) (map[string]any, string) {
	reason := balanceUnavailable
	if errors.Is(err, ErrBalanceIncomplete) {
		reason = balanceIncomplete
	}
	if errors.Is(err, errStaleBalance) {
		reason = balanceStale
	}
	detail := balanceIdentity(q.Registration, q.TaxType, q.Currency, q.Cutoff)
	detail[balanceReasonField] = reason
	return detail, reason
}

const (
	balanceReasonField       = "reason"
	balanceRegistrationField = "registration"
	balanceTaxTypeField      = "tax_type"
)

func balanceIdentity(registration, taxType, currency string, cutoff time.Time) map[string]any {
	return map[string]any{balanceRegistrationField: registration, balanceTaxTypeField: taxType, "currency": currency, "cutoff": cutoff}
}
