package countrypack

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestLoadRequiresAccounting(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) { delete(m, "accounting") })
	if err == nil || !strings.Contains(err.Error(), "accounting.chart") {
		t.Fatalf("missing chart: got %v", err)
	}
}

const (
	vatType           = "vat"
	interestComponent = "INTRES"
	collectionBank    = "collections"
)

func TestLoadNamesPostingRuleAndNonLeafAccount(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		rules := arr(obj(m, "accounting"), "postingRules")
		rules[0].(map[string]any)["debit"] = "1000"
	})
	for _, want := range []string{"postingRules", "assess-tax", "1000", "leaf"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("want %q in error, got %v", want, err)
		}
	}
}

func TestLoadRejectsEquallySpecificPostingRules(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		accounting := obj(m, "accounting")
		rules := arr(accounting, "postingRules")
		for _, id := range []string{"first", "second"} {
			rules = append(rules, PostingRule{
				ID: id, PostingKey: PostingKey{Kind: assessmentKind, TaxType: vatType},
				Debit: "1100", Credit: "4100",
			})
		}
		accounting["postingRules"] = rules
	})
	if err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("expected ambiguity, got %v", err)
	}
}

func TestReferencePostingRulesCoverEveryKindAndTaxType(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	leaves := map[string]bool{}
	for _, a := range p.Accounting.Chart {
		leaves[a.Code] = a.Leaf && a.Active
	}
	for _, kind := range movementKinds {
		for _, tax := range p.Taxes.Types {
			key := PostingKey{Kind: kind, TaxType: tax.Code}
			rule, err := p.ResolvePostingRule(key, p.ValidFrom)
			if err != nil || !leaves[rule.Debit] || !leaves[rule.Credit] {
				t.Errorf("%+v: got %+v, %v", key, rule, err)
			}
		}
	}
}

func TestChartAcceptsNineLevelsInAnyOrder(t *testing.T) {
	t.Parallel()
	var chart []ChartAccount
	parent := ""
	for level := 1; level <= 10; level++ {
		a := ChartAccount{
			Code: strconv.Itoa(level), Level: level, Parent: parent, Name: "Example",
			Class: "asset", GFSCode: "6", NormalSide: normalDebit, Active: true,
		}
		chart = append(chart, a)
		parent = a.Code
	}
	if _, err := checkChart(chart); err == nil {
		t.Fatal("accepted ten levels")
	}
	chart = chart[:9]
	slices.Reverse(chart)
	if _, err := checkChart(chart); err != nil || !chart[0].Leaf || chart[1].Leaf {
		t.Fatalf("expected only the ninth level to be a leaf: %+v, %v", chart, err)
	}
}

func TestAccountingRejectsInvalidSettings(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	const unknown = "unknown"
	for _, tc := range []struct {
		name   string
		change func(*AccountingPolicy)
		want   string
	}{
		{"missing suspense age", func(a *AccountingPolicy) { a.Suspense.AlertAfterDays = 0 }, "alertAfterDays"},
		{"missing reasons", func(a *AccountingPolicy) { a.AdjustmentReasons = nil }, "adjustmentReasons"},
		{"duplicate reasons", func(a *AccountingPolicy) { a.AdjustmentReasons = []string{"correction", "correction"} }, "adjustmentReasons"},
		{"duplicate account", func(a *AccountingPolicy) { a.Chart[1].Code = a.Chart[0].Code }, chartSetting},
		{"unknown parent", func(a *AccountingPolicy) { a.Chart[1].Parent = unknown }, chartSetting},
		{"cycle", func(a *AccountingPolicy) { a.Chart[1].Parent = a.Chart[1].Code }, chartSetting},
		{"second root", func(a *AccountingPolicy) { a.Chart[1].Level, a.Chart[1].Parent = 1, "" }, chartSetting},
		{"class", func(a *AccountingPolicy) { a.Chart[1].Class = unknown }, chartSetting},
		{"statistics", func(a *AccountingPolicy) { a.Chart[1].GFSCode = " " }, chartSetting},
		{"side", func(a *AccountingPolicy) { a.Chart[1].NormalSide = unknown }, chartSetting},
		{"component", func(a *AccountingPolicy) { a.Chart[1].Component = unknown }, chartSetting},
		{"missing banks", func(a *AccountingPolicy) { a.BankAccounts = nil }, banksSetting},
		{"duplicate bank", func(a *AccountingPolicy) { a.BankAccounts[1].Code = a.BankAccounts[0].Code }, banksSetting},
		{"bank purpose", func(a *AccountingPolicy) { a.BankAccounts[0].Purpose = unknown }, banksSetting},
		{"bank format", func(a *AccountingPolicy) { a.BankAccounts[0].StatementFormat = "" }, banksSetting},
		{"bank format unknown", func(a *AccountingPolicy) { a.BankAccounts[0].StatementFormat = "json" }, banksSetting},
		{"bank link", func(a *AccountingPolicy) { a.BankAccounts[0].ChartAccount = unknown }, banksSetting},
		{"inactive cash", func(a *AccountingPolicy) { a.Chart[2].Active = false }, banksSetting},
		{"missing rule", func(a *AccountingPolicy) { a.PostingRules = a.PostingRules[1:] }, assessmentKind},
		{"missing credit assessment", func(a *AccountingPolicy) {
			a.PostingRules = slices.DeleteFunc(a.PostingRules, func(r PostingRule) bool { return r.CreditAssessment })
		}, assessmentKind},
		{"duplicate ID", func(a *AccountingPolicy) { a.PostingRules[1].ID = a.PostingRules[0].ID }, rulesSetting},
		{"kind", func(a *AccountingPolicy) { a.PostingRules[0].Kind = unknown }, rulesSetting},
		{"tax", func(a *AccountingPolicy) { a.PostingRules[0].TaxType = unknown }, rulesSetting},
		{"rule bank", func(a *AccountingPolicy) { a.PostingRules[0].BankAccount = unknown }, rulesSetting},
		{"credit", func(a *AccountingPolicy) { a.PostingRules[0].Credit = unknown }, rulesSetting},
		{"invalid window", func(a *AccountingPolicy) { a.PostingRules[0].Until = p.ValidFrom }, rulesSetting},
		{"last day gap", func(a *AccountingPolicy) { a.PostingRules[0].Until = p.ValidUntil }, p.ValidUntil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			q := *p
			q.Accounting.Chart = slices.Clone(p.Accounting.Chart)
			q.Accounting.BankAccounts = slices.Clone(p.Accounting.BankAccounts)
			q.Accounting.PostingRules = slices.Clone(p.Accounting.PostingRules)
			tc.change(&q.Accounting)
			if err := q.checkAccounting(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
		})
	}
}

func TestReferencePackUsesSupportedStatementFormats(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	foundMT940 := false
	for _, bank := range p.Accounting.BankAccounts {
		if !validStatementFormat(bank.StatementFormat) {
			t.Fatalf("bank %s statement format = %q", bank.Code, bank.StatementFormat)
		}
		foundMT940 = foundMT940 || bank.StatementFormat == "mt940"
	}
	if !foundMT940 {
		t.Fatal("reference pack has no MT940 bank account")
	}
	for _, format := range []string{"csv", "camt", "camt052", "camt053", "camt054", "mt940"} {
		if !validStatementFormat(format) {
			t.Fatalf("supported format %q was refused", format)
		}
	}
}

func TestPostingRuleSelectorsAndDateBoundaries(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	key := PostingKey{Kind: assessmentKind, TaxType: vatType, Component: interestComponent, BankAccount: collectionBank}
	base := p.Accounting.PostingRules[0]
	byTax, byBank, both, all := base, base, base, base
	byTax.ID, byTax.TaxType = "tax", key.TaxType
	byBank.ID, byBank.BankAccount = "bank", key.BankAccount
	both.ID, both.TaxType, both.BankAccount = "both", key.TaxType, key.BankAccount
	all.ID, all.PostingKey = "all", key
	all.From, all.Until = "2027-01-01", "2027-02-01"
	p.Accounting.PostingRules = append(p.Accounting.PostingRules, byTax, byBank, all)
	if err := p.checkAccounting(); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("expected overlapping tax and bank selectors to tie, got %v", err)
	}
	p.Accounting.PostingRules = append(p.Accounting.PostingRules, both)
	if err := p.checkAccounting(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		day  string
		want string
	}{
		{p.ValidFrom, both.ID}, {all.From, all.ID}, {all.Until, both.ID}, {p.ValidUntil, both.ID},
	} {
		got, err := p.ResolvePostingRule(key, tc.day)
		if err != nil || got.ID != tc.want {
			t.Errorf("%s: want %s, got %+v, %v", tc.day, tc.want, got, err)
		}
	}
	if _, err := p.ResolvePostingRule(key, "2025-12-31"); !errors.Is(err, ErrMissingPolicy) {
		t.Fatalf("outside edition: %v", err)
	}
}

func TestAccountingFiscalMonthMustBeInCalendar(t *testing.T) {
	t.Parallel()
	for _, month := range []int{0, 13} {
		_, err := loadMutated(t, func(m map[string]any) {
			obj(obj(m, "accounting"), "vouchers")["fiscalYearStartMonth"] = month
		})
		if err == nil || !strings.Contains(err.Error(), "accounting.vouchers.fiscalYearStartMonth") {
			t.Errorf("month %d: got %v", month, err)
		}
	}
}

func TestAccountingRequiresVoucherTypesByKind(t *testing.T) {
	t.Parallel()
	for _, types := range []map[string]string{
		nil, {"": "CJ"}, {"test": "cj"}, {"test": "C"}, {"test": "CJ0"}, {"test": "A!"},
	} {
		_, err := loadMutated(t, func(m map[string]any) {
			obj(obj(m, "accounting"), "vouchers")["types"] = types
		})
		if err == nil || !strings.Contains(err.Error(), "accounting.vouchers.types") {
			t.Errorf("types %v: got %v", types, err)
		}
	}
}

func TestAccountingExtensionBounds(t *testing.T) {
	t.Parallel()
	for _, policy := range []ExtensionPolicy{{}, {3, []int{100, 50, 25}}, {2, []int{100}}, {2, []int{100, 0}}, {1, []int{101}}} {
		_, err := loadMutated(t, func(m map[string]any) { obj(m, "accounting")["extensions"] = policy })
		if err == nil || !strings.Contains(err.Error(), "accounting.extensions") {
			t.Fatalf("policy %+v: %v", policy, err)
		}
	}
}

func TestAccountingLockKinds(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	if !p.Accounting.Locks.Covers("adjustment") || !p.Accounting.Locks.Covers("credit_reallocation") ||
		p.Accounting.Locks.Covers("payment_extension") || p.Accounting.Locks.Covers("ledger_voucher") {
		t.Fatalf("reference locks policy = %v", p.Accounting.Locks.OneOpenJournalPerTaxpayer)
	}
	for name, mutate := range map[string]func(map[string]any){
		"missing": func(m map[string]any) { delete(obj(m, "accounting"), "locks") },
		"empty": func(m map[string]any) {
			obj(m, "accounting")["locks"] = map[string]any{"oneOpenJournalPerTaxpayer": []string{}}
		},
		"duplicate": func(m map[string]any) {
			obj(m, "accounting")["locks"] = map[string]any{"oneOpenJournalPerTaxpayer": []string{"adjustment", "adjustment"}}
		},
		"format": func(m map[string]any) {
			obj(m, "accounting")["locks"] = map[string]any{"oneOpenJournalPerTaxpayer": []string{"Adjustment"}}
		},
	} {
		_, err := loadMutated(t, mutate)
		if err == nil || !strings.Contains(err.Error(), "accounting.locks.oneOpenJournalPerTaxpayer") {
			t.Errorf("%s: got %v", name, err)
		}
	}
}
