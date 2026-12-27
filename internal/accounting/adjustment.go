package accounting

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	adjustmentKind = "adjustment"
	debitSide      = "debit"
	creditSide     = "credit"
)

type adjustment struct {
	Account string `json:"account_reference"`
	adjustmentForm
}

type adjustmentForm struct {
	YearEnd  *string          `json:"year_end_adjustment,omitempty"`
	Reason   string           `json:"reason_code"`
	Evidence string           `json:"evidence_sha256"`
	Lines    []adjustmentLine `json:"lines"`
}

type adjustmentLine struct {
	Code      string `json:"ledger_account"`
	Side      string `json:"side"`
	Amount    string `json:"amount"`
	Liability string `json:"liability_reference,omitempty"`
	Credit    string `json:"credit_reference,omitempty"`
}

// Drafts can be incomplete. Only a validated total can reach approval.
func (a adjustment) debits(pack *countrypack.Pack) int64 {
	var total int64
	for _, l := range a.Lines {
		if l.Side != debitSide {
			continue
		}
		_, minor, err := domain.ParseMoneyInput(l.Amount, pack.FractionalDigits)
		if err != nil || minor > math.MaxInt64-total {
			return 0
		}
		total += minor
	}
	return total
}

func (a adjustment) issues(pack *countrypack.Pack) requestIssues {
	var issues requestIssues
	if !slices.Contains(pack.Accounting.AdjustmentReasons, a.Reason) {
		issues = append(issues, api.FieldError{Pointer: "/reason_code", Reason: "reason_code_unknown", Detail: "Select an adjustment reason from the current pack."})
	}
	return checkEvidence(issues, a.Evidence)
}

func checkEvidence(issues requestIssues, evidence string) requestIssues {
	if b, err := hex.DecodeString(evidence); err != nil || len(b) != sha256.Size {
		issues = append(issues, api.FieldError{Pointer: "/evidence_sha256", Reason: "evidence_required", Detail: "Supply the SHA-256 hash of the evidence document."})
	}
	return issues
}

type manualJournal struct {
	reason, evidence string
	yearEndPeriod    string
	accountID        int64
	lines, credits   []postingLine
	debit, credit    int64
}

func (p *manualJournal) add(l postingLine, path string) *api.FieldError {
	var total *int64
	var lines *[]postingLine
	switch l.side {
	case debitSide:
		total, lines = &p.debit, &p.lines
	case creditSide:
		total, lines = &p.credit, &p.credits
	default:
		return &api.FieldError{Pointer: path + "/side", Reason: string(domain.CodeInvalid), Detail: "Specify debit or credit."}
	}
	if l.minor <= 0 || l.minor > math.MaxInt64-*total {
		return &api.FieldError{Pointer: path + "/amount", Reason: string(domain.CodeInvalid), Detail: "Supply a positive amount within the ledger scale and range."}
	}
	*total += l.minor
	*lines = append(*lines, l)
	return nil
}

func (s *Requests) validateAdjustment(ctx context.Context, tx pgx.Tx, action RequestAction, a adjustment) error {
	_, err := s.resolveAdjustment(ctx, tx, action, a)
	return err
}

func (s *Requests) resolveAdjustment(ctx context.Context, tx pgx.Tx, action RequestAction, a adjustment) (manualJournal, error) {
	account, err := s.adjustmentAccount(ctx, tx, a.Account, action.Actor.Office)
	if err != nil {
		return manualJournal{}, err
	}
	if account.taxpayer != action.Request.Taxpayer {
		return manualJournal{}, domain.ErrNotFound
	}
	targets, err := account.targets(ctx, tx, a.Lines)
	if err != nil {
		return manualJournal{}, err
	}
	plan := manualJournal{accountID: account.id, reason: a.Reason, evidence: a.Evidence}
	plan.yearEndPeriod, err = adjustmentPeriod(ctx, tx, a.YearEnd)
	if err != nil {
		return manualJournal{}, err
	}
	issues := a.issues(s.pack)
	for i, l := range a.Lines {
		path := fmt.Sprintf("/lines/%d", i)
		line, issue := l.resolve(s.pack, targets[i], path)
		if issue == nil {
			issue = plan.add(line, path)
		}
		if issue != nil {
			issues = append(issues, *issue)
		}
	}
	// Preserve the maker's order within each side.
	plan.lines = append(plan.lines, plan.credits...)
	if len(plan.lines) == len(a.Lines) && (plan.debit == 0 || plan.debit != plan.credit || !s.matchesAmount(plan.debit, action.Request.Amount)) {
		issues = append(issues, unbalancedJournal())
	}
	if len(issues) > 0 {
		return manualJournal{}, issues
	}
	return plan, nil
}

func unbalancedJournal() api.FieldError {
	return api.FieldError{Pointer: "/lines", Reason: "journal_unbalanced", Detail: "Debits and credits must have the same positive total."}
}

func (s *Requests) matchesAmount(minor int64, amount string) bool {
	expected, err := s.pack.MoneyMinor(amount)
	return err == nil && expected == minor
}

func (l adjustmentLine) resolve(pack *countrypack.Pack, t adjustmentTarget, path string) (postingLine, *api.FieldError) {
	if !t.manual || t.component == "SUSPS" || slices.ContainsFunc(pack.Accounting.BankAccounts, func(b countrypack.BankAccount) bool { return b.ChartAccount == l.Code }) {
		return postingLine{}, &api.FieldError{Pointer: path + "/ledger_account", Reason: "account_not_manual", Detail: "Choose an active chart leaf open to manual posting."}
	}
	if !t.matches(l) {
		return postingLine{}, &api.FieldError{Pointer: path, Reason: string(domain.CodeInvalid), Detail: "Name exactly one existing liability or credit on a taxpayer line and neither on a general line."}
	}
	_, minor, err := domain.ParseMoneyInput(l.Amount, pack.FractionalDigits)
	if err != nil {
		minor = 0
	}
	return postingLine{postingTarget: t.postingTarget, code: l.Code, side: l.Side, component: t.component, taxType: t.taxType, minor: minor}, nil
}
