package accounting

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const budgetKind = "revenue_budget"

func (issues *requestIssues) add(pointer string, reason domain.Code, detail string) {
	*issues = append(*issues, api.FieldError{Pointer: pointer, Reason: string(reason), Detail: detail})
}

type budgetDraft struct {
	Year     int          `json:"fiscal_year"`
	Replaces int          `json:"replaces_version,omitempty"`
	Lines    []budgetLine `json:"lines"`
}

type budgetLine struct {
	Month   string `json:"month"`
	TaxType string `json:"tax_type"`
	Account string `json:"ledger_account"`
	Office  string `json:"office"`
	Amount  string `json:"amount"`
}

// Canonicalise amounts before the maker sees the total used to select the
// approval schedule. The other line checks belong to submission.
func (b budgetDraft) amounts(pack *countrypack.Pack) ([]int64, int64, error) {
	var issues requestIssues
	total, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, 0)
	if err != nil {
		return nil, 0, err
	}
	amounts := make([]int64, len(b.Lines))
	for i, line := range b.Lines {
		amount, err := pack.Money(line.Amount)
		if err != nil {
			issues.add(fmt.Sprintf("/lines/%d/amount", i), domain.CodeInvalid, "Supply a nonnegative amount at the currency scale.")
			continue
		}
		total, err = total.Add(amount)
		if err != nil {
			issues.add("/lines", domain.CodeInvalid, "The budget total is too large.")
			break
		}
		amounts[i] = amount.MinorUnits()
		b.Lines[i].Amount = amount.String()
	}
	if len(issues) > 0 {
		return nil, 0, issues
	}
	return amounts, total.MinorUnits(), nil
}

func (b budgetDraft) validate(pack *countrypack.Pack, revenue map[string]bool) error {
	issues := b.headerIssues()
	offices := make(map[string]bool)
	for _, office := range pack.Offices {
		offices[office.Code] = true
	}
	seen := make(map[budgetLine]bool)
	for i, line := range b.Lines {
		path := fmt.Sprintf("/lines/%d", i)
		month, err := time.Parse("2006-01", line.Month)
		if err != nil || month.Year() < 1 || fiscalYear(month, pack.Accounting.Vouchers.FiscalYearStartMonth) != b.Year {
			issues.add(path+"/month", "month_outside_year", "Choose a month in this fiscal year.")
		}
		if !revenue[line.Account] {
			issues.add(path+"/ledger_account", "account_not_revenue", "Choose an active revenue account.")
		}
		if !pack.HasTaxType(line.TaxType) {
			issues.add(path+"/tax_type", domain.CodeInvalid, "Choose a configured tax type.")
		}
		if !offices[line.Office] {
			issues.add(path+"/office", domain.CodeInvalid, "Choose a configured revenue office.")
		}
		line.Amount = ""
		if seen[line] {
			issues.add(path, domain.CodeInvalid, "Duplicate month, tax type, account and office.")
		}
		seen[line] = true
	}
	if len(issues) > 0 {
		return issues
	}
	return nil
}

func (s *Requests) validateBudget(ctx context.Context, tx pgx.Tx, action RequestAction, b budgetDraft) error {
	revenue, err := revenueAccounts(ctx, tx)
	if err != nil {
		return err
	}
	if err := b.validate(s.pack, revenue); err != nil {
		return err
	}
	return checkBudgetBase(ctx, tx, action.Actor.Office, b)
}

func (s *Requests) approveBudget(ctx context.Context, tx pgx.Tx, action RequestAction, b budgetDraft) error {
	if err := s.validateBudget(ctx, tx, action, b); err != nil {
		return err
	}
	amounts, _, err := b.amounts(s.pack)
	if err != nil {
		return err
	}
	return saveBudget(ctx, tx, action.Request.ID, b, amounts)
}

type budgetInput struct {
	budgetDraft
	Reference string `json:"request_reference,omitempty"`
	Revision  int    `json:"revision,omitempty"`
}

func saveBudgetDraft(ctx context.Context, drafts *Drafts[budgetDraft], actor auth.Principal, correlation string, body budgetInput) (Request, error) {
	s := drafts.service
	c := requestChange{actor: actor, correlation: correlation, reference: body.Reference, revision: body.Revision}
	if err := s.authorize(actor, makeRequest); err != nil {
		return Request{}, s.refuse(ctx, c, err)
	}
	_, total, err := body.amounts(s.pack)
	if err != nil {
		return Request{}, s.refuse(ctx, c, err)
	}
	return drafts.save(ctx, c, Draft[budgetDraft]{Payload: body.budgetDraft, AmountMinor: total})
}

func (b budgetDraft) headerIssues() requestIssues {
	var issues requestIssues
	if b.Year < 1 || b.Year > 9999 {
		issues.add("/fiscal_year", domain.CodeInvalid, "Supply the fiscal ending year.")
	}
	if len(b.Lines) == 0 {
		issues.add("/lines", domain.CodeInvalid, "Supply at least one budget line.")
	}
	return issues
}
