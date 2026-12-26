package accounting

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	ledgerVoucherKind = "ledger_voucher"
	transferVoucher   = "transfer"
	receiptVoucher    = "receipt"
	paymentVoucher    = "payment"
	debitSide         = "debit"
	creditSide        = "credit"
)

type ledgerVoucher struct {
	Type  string        `json:"type"`
	Lines []voucherLine `json:"lines"`
}

type voucherLine struct {
	LedgerAccount string `json:"ledger_account"`
	Side          string `json:"side"`
	Amount        string `json:"amount"`
}

type requestIssue struct {
	pointer string
	reason  domain.Code
	detail  string
}

func (i *requestIssue) Error() string       { return i.detail }
func (i *requestIssue) Reason() domain.Code { return i.reason }

func voucherTypeMismatch() error {
	return &requestIssue{"/type", "voucher_type_mismatch", "Choose the voucher type that matches the cash lines."}
}

// EnableLedgerVouchers registers a single request kind with three distinct
// numbering series. The pack determines their letters and approval schedule.
func (s *Requests) EnableLedgerVouchers() error {
	seen := make(map[string]bool)
	for _, typ := range []string{transferVoucher, receiptVoucher, paymentVoucher} {
		code := s.pack.Accounting.Vouchers.Types["ledger_"+typ]
		if code == "" || seen[code] {
			return errors.New("missing or duplicate ledger voucher series")
		}
		seen[code] = true
	}
	drafts, err := RegisterRequestKind(s, RequestKind[ledgerVoucher]{
		Name: ledgerVoucherKind, Permission: makeRequest,
		Validate: func(ctx context.Context, tx pgx.Tx, v ledgerVoucher) error {
			_, err := s.voucherLines(ctx, tx, v)
			return err
		},
		VoucherType: func(v ledgerVoucher) (string, error) { return "ledger_" + v.Type, nil },
		Post:        s.postLedgerVoucher,
	})
	if err != nil {
		return err
	}
	s.ledgerVouchers = drafts
	return nil
}

// Resolve amounts in minor units, preserving input order on each side.
// A maker can save an imbalance for correction before submission.
func (v ledgerVoucher) amounts(pack *countrypack.Pack) ([]postingLine, int64, int64, error) {
	lines := make([]postingLine, len(v.Lines))
	totals := map[string]int64{}
	for i, l := range v.Lines {
		if l.Side != debitSide && l.Side != creditSide {
			return nil, 0, 0, &requestIssue{fmt.Sprintf("/lines/%d/side", i), domain.CodeInvalid, "Choose debit or credit."}
		}
		minor, err := pack.MoneyMinor(l.Amount)
		if err != nil || minor <= 0 || minor > math.MaxInt64-totals[l.Side] {
			return nil, 0, 0, &requestIssue{fmt.Sprintf("/lines/%d/amount", i), domain.CodeInvalid, "Supply a positive amount within the ledger scale and range."}
		}
		totals[l.Side] += minor
		lines[i] = postingLine{code: l.LedgerAccount, side: l.Side, minor: minor}
	}
	return lines, totals[debitSide], totals[creditSide], nil
}

func (v ledgerVoucher) draft(pack *countrypack.Pack) (Draft[ledgerVoucher], error) {
	switch v.Type {
	case transferVoucher, receiptVoucher, paymentVoucher:
	default:
		return Draft[ledgerVoucher]{}, voucherTypeMismatch()
	}
	if v.Lines == nil {
		return Draft[ledgerVoucher]{}, &requestIssue{"/lines", "journal_unbalanced", "Supply the voucher lines."}
	}
	_, debits, _, err := v.amounts(pack)
	if err != nil {
		return Draft[ledgerVoucher]{}, err
	}
	slices.SortStableFunc(v.Lines, func(a, b voucherLine) int {
		if a.Side == b.Side {
			return 0
		}
		if a.Side == debitSide {
			return -1
		}
		return 1
	})
	return Draft[ledgerVoucher]{Payload: v, AmountMinor: debits}, nil
}

func (s *Requests) voucherLines(ctx context.Context, tx pgx.Tx, v ledgerVoucher) ([]postingLine, error) {
	lines, debits, credits, err := v.amounts(s.pack)
	if err != nil {
		return nil, err
	}
	if debits == 0 || debits != credits {
		return nil, &requestIssue{"/lines", "journal_unbalanced", "Debits and credits must have equal positive totals."}
	}
	accounts, err := voucherAccounts(ctx, tx, lines)
	if err != nil {
		return nil, err
	}
	banks := make(map[string]string)
	for _, bank := range s.pack.Accounting.BankAccounts {
		banks[bank.ChartAccount] = bank.Code
	}
	for i, l := range lines {
		lines[i].bank = banks[l.code]
		if err := checkVoucherAccount(i, accounts[l.code], lines[i].bank); err != nil {
			return nil, err
		}
	}
	if !v.matchesCash(lines) {
		return nil, voucherTypeMismatch()
	}
	return lines, nil
}

func checkVoucherAccount(index int, account ledgerAccount, bank string) error {
	pointer := fmt.Sprintf("/lines/%d/ledger_account", index)
	switch {
	case !account.Active || !account.Leaf:
		return &requestIssue{pointer, "account_not_leaf", "Choose an active leaf account."}
	case account.TaxpayerLevel:
		return &requestIssue{pointer, "account_is_taxpayer_level", "Choose a general ledger account."}
	// The bank catalogue opens cash accounts to vouchers only. They remain
	// closed to ordinary manual adjustments.
	case !account.ManualAllowed && bank == "":
		return &requestIssue{pointer, "account_not_manual", "Choose an account open to manual posting."}
	}
	return nil
}

func (v ledgerVoucher) matchesCash(lines []postingLine) bool {
	cash := make(map[string]bool)
	var debit, credit bool
	for _, l := range lines {
		if l.bank == "" {
			continue
		}
		cash[l.code] = true
		debit = debit || l.side == debitSide
		credit = credit || l.side == creditSide
	}
	switch v.Type {
	case receiptVoucher:
		return debit
	case paymentVoucher:
		return credit
	case transferVoucher:
		return len(cash) == 0 || len(cash) == 2 && debit && credit
	}
	return false
}
