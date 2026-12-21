package countrypack

import (
	"strings"
	"testing"
)

func TestPackConfiguresSuspensionThresholds(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	if got := pack.Scheduling.UnpostedReturnEscalationDays; got != 2 {
		t.Fatalf("unposted return escalation days = %d, want 2", got)
	}
	if got := pack.Scheduling.DebitBalanceEnforcementDays; got != 30 {
		t.Fatalf("debit balance enforcement days = %d, want 30", got)
	}
}

func TestPackRejectsMissingSuspensionThresholds(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"unpostedReturnEscalationDays", "debitBalanceEnforcementDays"} {
		for name, mutate := range map[string]func(map[string]any){
			"missing":  func(m map[string]any) { delete(obj(m, "scheduling"), key) },
			"zero":     func(m map[string]any) { set(obj(m, "scheduling"), key, 0) },
			"negative": func(m map[string]any) { set(obj(m, "scheduling"), key, -1) },
		} {
			t.Run(key+"/"+name, func(t *testing.T) {
				t.Parallel()
				_, err := loadMutated(t, mutate)
				if err == nil || !strings.Contains(err.Error(), "scheduling."+key) {
					t.Fatalf("Load error = %v, want validation error naming scheduling.%s", err, key)
				}
			})
		}
	}
}
