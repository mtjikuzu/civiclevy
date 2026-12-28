package countrypack

import (
	"slices"
	"strings"
	"testing"
)

const disputeHold = "dispute"

func TestReferenceSetOffPolicy(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	s := p.Accounting.SetOff
	if !s.MandatoryBeforeRefund || !slices.Equal(s.AccountOrder, []string{TaxTypeIncome, TaxTypeVAT, TaxTypePAYE, TaxTypeCustomsExcise}) ||
		!slices.Contains(s.ExcludedHolds, disputeHold) || s.SkipStatuteBarred || s.Order != setOffOrderAccount ||
		s.EffectiveOrder() != setOffOrderAccount {
		t.Fatalf("unexpected set-off policy: %+v", s)
	}
}

func TestSetOffPolicyDefaultsKeepAccountOrder(t *testing.T) {
	t.Parallel()
	p, err := loadMutated(t, func(m map[string]any) {
		setOff := obj(obj(m, "accounting"), "setOff")
		delete(setOff, "order")
		delete(setOff, "skipStatuteBarred")
	})
	if err != nil {
		t.Fatalf("load pack without optional set-off settings: %v", err)
	}
	s := p.Accounting.SetOff
	if s.Order != "" || s.SkipStatuteBarred || s.EffectiveOrder() != setOffOrderAccount {
		t.Fatalf("defaults changed set-off behaviour: %+v", s)
	}
}

func TestLoadRejectsInvalidSetOffPolicy(t *testing.T) {
	t.Parallel()
	const order = "accountOrder"
	const excluded = "excludedHolds"
	for _, tc := range []struct {
		field string
		value any
	}{
		{"mandatoryBeforeRefund", false},
		{"clearingAccount", "2100"},
		{"clearingAccount", "unknown"},
		{order, []string{TaxTypeVAT}},
		{order, []string{TaxTypeVAT, TaxTypeVAT, TaxTypePAYE, TaxTypeCustomsExcise}},
		{order, []string{TaxTypeVAT, "unknown", TaxTypePAYE, TaxTypeCustomsExcise}},
		{excluded, nil},
		{excluded, []string{"unknown"}},
		{excluded, []string{disputeHold, disputeHold}},
		{"order", "newest_first"},
	} {
		_, err := loadMutated(t, func(m map[string]any) {
			obj(obj(m, "accounting"), "setOff")[tc.field] = tc.value
		})
		if err == nil || !strings.Contains(err.Error(), "accounting.setOff."+tc.field) {
			t.Errorf("%s = %v: got %v", tc.field, tc.value, err)
		}
	}
}

func TestSetOffPolicyAcceptsOldestDueFirst(t *testing.T) {
	t.Parallel()
	p, err := loadMutated(t, func(m map[string]any) {
		setOff := obj(obj(m, "accounting"), "setOff")
		setOff["order"] = setOffOrderOldestDueFirst
		setOff["skipStatuteBarred"] = true
	})
	if err != nil {
		t.Fatal(err)
	}
	s := p.Accounting.SetOff
	if s.EffectiveOrder() != setOffOrderOldestDueFirst || !s.SkipStatuteBarred {
		t.Fatalf("set-off policy = %+v", s)
	}
}
