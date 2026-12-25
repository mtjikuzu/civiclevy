package countrypack

import (
	"strings"
	"testing"
)

func TestF6dReferencePackCaseGranularity(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	if got := pack.Filing.NonFilers.CaseGranularity; got != CaseGranularityOnePerPeriod {
		t.Fatalf("case granularity = %q, want %q", got, CaseGranularityOnePerPeriod)
	}
}

func TestF6dPackAcceptsBothCaseGranularitiesAndRefusesUnknown(t *testing.T) {
	t.Parallel()
	for _, value := range []string{
		CaseGranularityOnePerPeriod,
		CaseGranularityConsolidatedPerRegistration,
	} {
		pack, err := loadMutated(t, func(m map[string]any) {
			set(obj(obj(m, "filing"), "nonFilers"), "caseGranularity", value)
		})
		if err != nil {
			t.Fatalf("Load case granularity %q: %v", value, err)
		}
		if pack.Filing.NonFilers.CaseGranularity != value {
			t.Fatalf("case granularity = %q, want %q", pack.Filing.NonFilers.CaseGranularity, value)
		}
	}
	for _, value := range []any{"", "per_taxpayer"} {
		_, err := loadMutated(t, func(m map[string]any) {
			set(obj(obj(m, "filing"), "nonFilers"), "caseGranularity", value)
		})
		if err == nil || !strings.Contains(err.Error(), "filing.nonFilers.caseGranularity") {
			t.Fatalf("Load case granularity %v error = %v, want validation error", value, err)
		}
	}
}
