package countrypack

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/approval"
)

func TestReferenceWriteOffTiersAndChains(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"W1": false, "W2": false, "W3": true, "W4": true}
	if len(p.Accounting.WriteOffs.Tiers) != len(want) {
		t.Fatalf("tiers = %+v", p.Accounting.WriteOffs.Tiers)
	}
	for tier, extinguishes := range want {
		policy, ok := p.Accounting.WriteOffs.Tiers[tier]
		if !ok || policy.Extinguishes != extinguishes || policy.StatuteBarYears < 1 {
			t.Fatalf("tier %s = %+v, %t", tier, policy, ok)
		}
		review, err := p.WriteOffApproval(tier)
		if err != nil || len(review.Schedule.Chain) == 0 || review.Schedule.Bands != nil {
			t.Fatalf("tier %s approval = %+v, %v", tier, review, err)
		}
	}
	chief := p.Accounting.WriteOffs.Tiers["W4"].Chain
	if !slices.ContainsFunc(chief, func(level approval.Level) bool { return level.Role == "chief_accountant" }) {
		t.Fatalf("W4 chain = %+v", chief)
	}
	w1 := p.Accounting.WriteOffs.Tiers["W1"].Chain
	if slices.ContainsFunc(w1, func(level approval.Level) bool { return level.Role == "chief_accountant" }) {
		t.Fatalf("W1 chain = %+v", w1)
	}
	if _, err := p.WriteOffApproval("W9"); err == nil {
		t.Fatal("unknown tier accepted")
	}
}

func TestWriteOffLimitationYearsUsesLongestTier(t *testing.T) {
	t.Parallel()
	p, err := loadMutated(t, func(m map[string]any) {
		tiers := obj(obj(obj(m, "accounting"), "writeOffs"), "tiers")
		for tier, raw := range tiers {
			raw.(map[string]any)["statuteBarYears"] = map[string]int{"W1": 4, "W2": 7, "W3": 5, "W4": 6}[tier]
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Accounting.WriteOffs.LimitationYears(); got != 7 {
		t.Fatalf("limitation years = %d, want 7", got)
	}
}

func TestWriteOffPackValidation(t *testing.T) {
	t.Parallel()
	const validTiers = `{"tiers":{
		"W1":{"extinguishes":false,"statuteBarYears":6,"chain":[{"role":"accounting_supervisor","minimum":1}]},
		"W2":{"extinguishes":false,"statuteBarYears":10,"chain":[{"role":"accounting_supervisor","minimum":1}]},
		"W3":{"extinguishes":true,"statuteBarYears":10,"chain":[{"role":"accounting_supervisor","minimum":1},{"role":"chief_accountant","minimum":1}]},
		"W4":{"extinguishes":true,"statuteBarYears":10,"chain":[{"role":"accounting_supervisor","minimum":1},{"role":"chief_accountant","minimum":1}]}}}`
	for name, writeOffs := range map[string]string{
		"missing tier": `{"tiers":{"W1":{"extinguishes":false,"statuteBarYears":6,"chain":[{"role":"accounting_supervisor","minimum":1}]}}}`,
		"unknown tier": strings.Replace(validTiers, `"W1"`, `"W5"`, 1),
		"negative bar": strings.Replace(validTiers, `"statuteBarYears":6`, `"statuteBarYears":-1`, 1),
		"empty chain":  strings.Replace(validTiers, `"chain":[{"role":"accounting_supervisor","minimum":1}]}`, `"chain":[]}`, 1),
		"wrong role":   strings.Replace(validTiers, `"role":"accounting_supervisor"`, `"role":"accounting_officer"`, 1),
		"unknown role": strings.Replace(validTiers, `"role":"chief_accountant"`, `"role":"unknown"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) {
				m["accounting"].(map[string]any)["writeOffs"] = json.RawMessage(writeOffs)
			})
			if err == nil || !strings.Contains(err.Error(), "accounting.writeOffs") {
				t.Fatalf("load error = %v", err)
			}
		})
	}
	t.Run("missing voucher type", func(t *testing.T) {
		t.Parallel()
		_, err := loadMutated(t, func(m map[string]any) {
			types := obj(obj(obj(m, "accounting"), "vouchers"), "types")
			delete(types, "write_off_w1")
		})
		if err == nil || !strings.Contains(err.Error(), "accounting.writeOffs.W1") {
			t.Fatalf("load error = %v", err)
		}
	})
}
