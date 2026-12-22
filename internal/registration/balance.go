package registration

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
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
}

const (
	balanceUnavailable = "balance_unavailable"
	balanceIncomplete  = "balance_incomplete"
	balanceStale       = "balance_stale"
)

var (
	errMissingBalance    = errors.New(balanceUnavailable)
	errIncompleteBalance = errors.New(balanceIncomplete)
	errStaleBalance      = errors.New(balanceStale)
)

type balanceKey struct{ registration, currency string }

// LocalBalanceAdapter holds the latest synthetic snapshot per account.
type LocalBalanceAdapter struct {
	mu       sync.RWMutex
	balances map[balanceKey]TaxTypeBalance
}

// NewLocalBalanceAdapter starts with no confirmed balances.
func NewLocalBalanceAdapter() *LocalBalanceAdapter { return &LocalBalanceAdapter{} }

// SeedBalance supplies explicit debit, credit and reservation components.
func (a *LocalBalanceAdapter) SeedBalance(b TaxTypeBalance) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.balances == nil {
		a.balances = make(map[balanceKey]TaxTypeBalance)
	}
	a.balances[balanceKey{b.Registration, b.Currency}] = b
}

// ClearBalance withdraws evidence for one account.
func (a *LocalBalanceAdapter) ClearBalance(registration, currency string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.balances, balanceKey{registration, currency})
}

// Balance validates the requested snapshot and derives its net and available amounts.
func (a *LocalBalanceAdapter) Balance(ctx context.Context, q BalanceQuery) (TaxTypeBalance, error) {
	if err := ctx.Err(); err != nil {
		return TaxTypeBalance{}, err
	}
	a.mu.RLock()
	b, ok := a.balances[balanceKey{q.Registration, q.Currency}]
	a.mu.RUnlock()
	if !ok {
		return TaxTypeBalance{}, errMissingBalance
	}
	return q.snapshot(b)
}

func (q BalanceQuery) incomplete(b TaxTypeBalance) bool {
	return strings.TrimSpace(q.Registration) == "" || strings.TrimSpace(q.Currency) == "" || strings.TrimSpace(q.TaxType) == "" ||
		q.Registration != b.Registration || q.Currency != b.Currency || q.TaxType != b.TaxType ||
		b.Cutoff.IsZero() || strings.TrimSpace(b.SourceRevision) == ""
}

func (q BalanceQuery) snapshot(b TaxTypeBalance) (TaxTypeBalance, error) {
	if q.incomplete(b) {
		return TaxTypeBalance{}, errIncompleteBalance
	}
	if !q.Cutoff.Equal(b.Cutoff) {
		return TaxTypeBalance{}, errStaleBalance
	}
	_, debit, dErr := domain.ParseMoneyInput(b.Debit, q.FractionalDigits)
	_, credit, cErr := domain.ParseMoneyInput(b.Credit, q.FractionalDigits)
	_, reserved, rErr := domain.ParseMoneyInput(b.ReservedCredit, q.FractionalDigits)
	if dErr != nil || cErr != nil || rErr != nil {
		return TaxTypeBalance{}, errIncompleteBalance
	}
	// Both components are nonnegative int64 values, so their difference fits.
	net := debit - credit
	spendable := max(-net, 0)
	if reserved > spendable {
		return TaxTypeBalance{}, errIncompleteBalance
	}
	return q.withTotals(b, net, spendable-reserved)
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
		return TaxTypeBalance{}, errIncompleteBalance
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
func (s *Service) readBalance(ctx context.Context, q BalanceQuery) (TaxTypeBalance, error) {
	if s.balances == nil {
		return TaxTypeBalance{}, errMissingBalance
	}
	b, err := s.balances.Balance(ctx, q)
	if err != nil {
		return TaxTypeBalance{}, err
	}
	if b.Amount == "" || b.Kind == "" || b.AvailableCredit == "" {
		return TaxTypeBalance{}, errIncompleteBalance
	}
	return q.snapshot(b)
}

func (q BalanceQuery) failure(err error) (map[string]any, string) {
	reason := balanceUnavailable
	if errors.Is(err, errIncompleteBalance) {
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
