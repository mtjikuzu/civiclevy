package accounting

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	ledgerVoucherKind = "ledger_voucher"
	transferVoucher   = "transfer"
	receiptVoucher    = "receipt"
	paymentVoucher    = "payment"
)

type ledgerVoucher struct {
	YearEnd *string       `json:"year_end_adjustment,omitempty"`
	Type    string        `json:"type"`
	Lines   []voucherLine `json:"lines"`
}

type voucherLine struct {
	LedgerAccount string `json:"ledger_account"`
	Side          string `json:"side"`
	Amount        string `json:"amount"`
}

func voucherTypeMismatch() error {
	return requestIssues{{Pointer: "/type", Reason: "voucher_type_mismatch", Detail: "Choose the voucher type that matches the cash lines."}}
}

// enableLedgerVouchers registers a single request kind with three distinct
// numbering series. The pack determines their letters and approval schedule.
func (s *Requests) enableLedgerVouchers(movements *Service) error {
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
		Validate: func(ctx context.Context, tx pgx.Tx, action RequestAction, v ledgerVoucher) error {
			_, err := s.voucherLines(ctx, tx, action, v)
			return err
		},
		VoucherType: func(v ledgerVoucher) (string, error) { return "ledger_" + v.Type, nil },
		Post:        movements.postLedgerVoucher,
	})
	if err != nil {
		return err
	}
	s.ledgerVouchers = drafts
	return nil
}

// A maker may save an imbalance for correction before submission. Use the
// same side, precision and overflow checks for drafts and approved lines.
func (v ledgerVoucher) plan(pack *countrypack.Pack) (manualJournal, error) {
	var plan manualJournal
	var issues requestIssues
	for i, l := range v.Lines {
		_, minor, err := domain.ParseMoneyInput(l.Amount, pack.FractionalDigits)
		if err != nil {
			minor = 0
		}
		line := postingLine{code: l.LedgerAccount, side: l.Side, minor: minor}
		if issue := plan.add(line, fmt.Sprintf("/lines/%d", i)); issue != nil {
			issues = append(issues, *issue)
		}
	}
	if len(issues) > 0 {
		return manualJournal{}, issues
	}
	plan.lines = append(plan.lines, plan.credits...)
	return plan, nil
}

func (v ledgerVoucher) draft(pack *countrypack.Pack) (Draft[ledgerVoucher], error) {
	switch v.Type {
	case transferVoucher, receiptVoucher, paymentVoucher:
	default:
		return Draft[ledgerVoucher]{}, voucherTypeMismatch()
	}
	if v.Lines == nil {
		return Draft[ledgerVoucher]{}, requestIssues{unbalancedJournal()}
	}
	plan, err := v.plan(pack)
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
	return Draft[ledgerVoucher]{Payload: v, AmountMinor: plan.debit}, nil
}

func (s *Requests) voucherLines(ctx context.Context, tx pgx.Tx, action RequestAction, v ledgerVoucher) (manualJournal, error) {
	plan, err := v.plan(s.pack)
	if err != nil {
		return manualJournal{}, err
	}
	if plan.debit == 0 || plan.debit != plan.credit || !s.matchesAmount(plan.debit, action.Request.Amount) {
		return manualJournal{}, requestIssues{unbalancedJournal()}
	}
	plan.yearEndPeriod, err = adjustmentPeriod(ctx, tx, v.YearEnd)
	if err != nil {
		return manualJournal{}, err
	}
	accounts, err := voucherAccounts(ctx, tx, plan.lines)
	if err != nil {
		return manualJournal{}, err
	}
	banks := make(map[string]string)
	for _, bank := range s.pack.Accounting.BankAccounts {
		banks[bank.ChartAccount] = bank.Code
	}
	var issues requestIssues
	for i, l := range plan.lines {
		plan.lines[i].bank = banks[l.code]
		if issue := checkVoucherAccount(i, accounts[l.code], plan.lines[i].bank); issue != nil {
			issues = append(issues, *issue)
		}
	}
	if len(issues) > 0 {
		return manualJournal{}, issues
	}
	if !v.matchesCash(plan.lines) {
		return manualJournal{}, voucherTypeMismatch()
	}
	return plan, nil
}

func checkVoucherAccount(index int, account ledgerAccount, bank string) *api.FieldError {
	pointer := fmt.Sprintf("/lines/%d/ledger_account", index)
	switch {
	case !account.Active || !account.Leaf:
		return &api.FieldError{Pointer: pointer, Reason: "account_not_leaf", Detail: "Choose an active leaf account."}
	case account.TaxpayerLevel:
		return &api.FieldError{Pointer: pointer, Reason: "account_is_taxpayer_level", Detail: "Choose a general ledger account."}
	// The bank catalogue opens cash accounts to vouchers only. They remain
	// closed to ordinary manual adjustments.
	case !account.ManualAllowed && bank == "":
		return &api.FieldError{Pointer: pointer, Reason: "account_not_manual", Detail: "Choose an account open to manual posting."}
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
