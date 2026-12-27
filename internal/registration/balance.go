package registration

import (
	"context"
	"errors"
	"fmt"
	"strings"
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
// Both days are UTC calendar days, not the pack's local day. The pack
// validator accepts any IANA zone, so for a pack outside UTC this can differ
// from the statutory day. docs/accounting.md (UTC day boundary) records that
// as a registry follow-up.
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

// readBalance validates the port's answer before routing or clearing a balance.
func (s *Service) readBalance(ctx context.Context, q BalanceQuery) (TaxTypeBalance, error) {
	if s.balances == nil {
		return TaxTypeBalance{}, ErrBalanceUnavailable
	}
	b, err := s.balances.Balance(ctx, q)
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
