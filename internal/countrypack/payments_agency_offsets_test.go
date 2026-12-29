package countrypack

import (
	"slices"
	"strings"
	"testing"
)

func TestReferencePackAgencyOffsetsSwitchOff(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	if p.AgencyOffsetsEnabled() {
		t.Fatal("reference pack enables agency offsets")
	}
	want := []string{"example_agency", "sample_agency"}
	if got := p.AgencyOffsetOrder(); !slices.Equal(got, want) {
		t.Fatalf("agency order = %v, want %v", got, want)
	}
	if !p.HasAgencyOffsetAgency("example_agency") || p.HasAgencyOffsetAgency("unknown_agency") {
		t.Fatal("agency membership does not follow the pack order")
	}
	var missing *Pack
	if missing.AgencyOffsetsEnabled() || missing.AgencyOffsetOrder() != nil ||
		missing.HasAgencyOffsetAgency("example_agency") {
		t.Fatal("nil pack exposed agency offsets")
	}
}

func TestAgencyOffsetsPolicyValidationAndAliases(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		mutate  func(map[string]any)
		wantErr string
	}{
		{"enabled", func(m map[string]any) {
			agencyOffsetsPolicy(m)["enabled"] = true
		}, ""},
		{"absent", func(m map[string]any) {
			delete(obj(obj(m, "payments"), "refunds"), "agencyOffsets")
		}, ""},
		{"order alias", func(m map[string]any) {
			policy := agencyOffsetsPolicy(m)
			policy["order"] = policy["agencyOrder"]
			delete(policy, "agencyOrder")
		}, ""},
		{"agencies alias", func(m map[string]any) {
			policy := agencyOffsetsPolicy(m)
			policy["agencies"] = policy["agencyOrder"]
			delete(policy, "agencyOrder")
		}, ""},
		{"enabled without order", func(m map[string]any) {
			delete(agencyOffsetsPolicy(m), "agencyOrder")
			agencyOffsetsPolicy(m)["enabled"] = true
		}, "payments.refunds.agencyOffsets.agencyOrder"},
		{"unknown agency", func(m map[string]any) {
			agencyOffsetsPolicy(m)["agencyOrder"] = []any{"example_agency", "unknown_agency"}
		}, "payments.refunds.agencyOffsets.agencyOrder"},
		{"duplicate agency", func(m map[string]any) {
			agencyOffsetsPolicy(m)["agencyOrder"] = []any{"example_agency", "example_agency"}
		}, "payments.refunds.agencyOffsets.agencyOrder"},
		{"blank agency", func(m map[string]any) {
			agencyOffsetsPolicy(m)["agencyOrder"] = []any{" "}
		}, "payments.refunds.agencyOffsets.agencyOrder"},
		{"ambiguous order", func(m map[string]any) {
			policy := agencyOffsetsPolicy(m)
			policy["order"] = policy["agencyOrder"]
		}, "pack: invalid settings"},
		{"unknown field", func(m map[string]any) {
			agencyOffsetsPolicy(m)["extra"] = true
		}, "pack: invalid settings"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, err := loadMutated(t, tc.mutate)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("load = %v", err)
				}
				if tc.name == "enabled" && !p.AgencyOffsetsEnabled() {
					t.Fatal("enabled policy not reported")
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("load error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func agencyOffsetsPolicy(m map[string]any) map[string]any {
	return obj(obj(obj(m, "payments"), "refunds"), "agencyOffsets")
}
