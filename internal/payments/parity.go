package payments

import (
	"cmp"
	"slices"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	parityEqual       = "equal"
	parityDifferent   = "different"
	parityTarget      = "payment_parity_check"
	parityAlertAction = "ledger_parity_alert_raised"
)

// ParityCheck compares net receipts on one value day. A reversal and its
// original receipt share a reference but are distinct pieces of evidence.
type ParityCheck struct {
	Day                string                     `json:"day"`
	BankAccount        string                     `json:"bank_account"`
	Currency           string                     `json:"currency"`
	State              string                     `json:"state"`
	Payments           ReceiptTotal               `json:"payments"`
	Ledger             ReceiptTotal               `json:"ledger"`
	Difference         string                     `json:"difference"`
	ReferencesCompared bool                       `json:"references_compared"`
	PaymentsOnly       []ReceiptEvidenceReference `json:"payments_only"`
	LedgerOnly         []ReceiptEvidenceReference `json:"ledger_only"`
	CheckedAt          time.Time                  `json:"checked_at"`
}

type parityParts struct {
	received, reversed int
	netMinor           int64
}

func validParityTotals(pack *countrypack.Pack, q ReceiptQuery, totals ReceiptTotals) bool {
	return totals.Source == q.Source && totals.BankAccount == q.BankAccount &&
		totals.FromOn == q.FromOn && totals.ToOn == q.ToOn && totals.Currency == pack.Currency &&
		totals.Received.Count >= 0 && totals.Reversed.Count >= 0
}

func compareTotals(pack *countrypack.Pack, q ReceiptQuery, parts parityParts, totals ReceiptTotals) (ParityCheck, error) {
	if !validParityTotals(pack, q, totals) {
		return ParityCheck{}, domain.ErrUnavailable
	}
	_, gross, err := domain.ParseMoneyInput(totals.Received.Sum, pack.FractionalDigits)
	if err != nil {
		return ParityCheck{}, err
	}
	_, reversed, err := domain.ParseMoneyInput(totals.Reversed.Sum, pack.FractionalDigits)
	if err != nil {
		return ParityCheck{}, err
	}
	local, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, parts.netMinor)
	if err != nil {
		return ParityCheck{}, err
	}
	ledger, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, gross-reversed)
	if err != nil {
		return ParityCheck{}, err
	}
	delta, err := local.Sub(ledger)
	if err != nil {
		return ParityCheck{}, err
	}
	check := ParityCheck{
		Day: q.FromOn, BankAccount: q.BankAccount, Currency: pack.Currency, State: parityEqual,
		Payments:   ReceiptTotal{Count: parts.received - parts.reversed, Sum: local.String()},
		Ledger:     ReceiptTotal{Count: totals.Received.Count - totals.Reversed.Count, Sum: ledger.String()},
		Difference: delta.String(), PaymentsOnly: []ReceiptEvidenceReference{}, LedgerOnly: []ReceiptEvidenceReference{},
	}
	if check.Payments != check.Ledger {
		check.State = parityDifferent
	}
	return check, nil
}

type evidenceSet map[ReceiptEvidenceReference]struct{}

func (s evidenceSet) except(other evidenceSet) []ReceiptEvidenceReference {
	out := make([]ReceiptEvidenceReference, 0)
	for ref := range s {
		if _, ok := other[ref]; !ok {
			out = append(out, ref)
		}
	}
	slices.SortFunc(out, func(a, b ReceiptEvidenceReference) int {
		return cmp.Or(cmp.Compare(a.Reference, b.Reference), cmp.Compare(a.Kind, b.Kind))
	})
	return out
}

func (c *ParityCheck) compareEvidence(local, ledger evidenceSet) {
	c.ReferencesCompared = true
	c.PaymentsOnly = local.except(ledger)
	c.LedgerOnly = ledger.except(local)
	if len(c.PaymentsOnly)+len(c.LedgerOnly) > 0 {
		c.State = parityDifferent
	}
}
