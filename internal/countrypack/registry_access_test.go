package countrypack

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRegistryAccessPackValidation(t *testing.T) {
	t.Parallel()
	for _, change := range []func(*RegistryAccess){
		func(a *RegistryAccess) { a.EmergencyMinutes = 0 },
		func(a *RegistryAccess) { a.EmergencyMinutes = 1 << 60 },
		func(a *RegistryAccess) { a.SecurityRecipient = "invalid" },
		func(a *RegistryAccess) { delete(a.Unmask, "identity") },
		func(a *RegistryAccess) { a.Unmask["name"] = "unknown" },
		func(a *RegistryAccess) { a.Unmask["name"] = "applicant" },
		func(a *RegistryAccess) { a.RegionalSegments = nil },
		func(a *RegistryAccess) { a.RegionalSegments = []string{"unknown"} },
		func(a *RegistryAccess) { a.RegionalSegments = []string{SizeSmall, SizeSmall} },
	} {
		var pack Pack
		if err := json.Unmarshal(validPackBytes(t), &pack); err != nil {
			t.Fatal(err)
		}
		change(&pack.RegistryAccess)
		raw, err := json.Marshal(pack)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = Load(raw, testClock()); err == nil || !strings.Contains(err.Error(), "registryAccess") {
			t.Fatalf("invalid access policy: %v", err)
		}
	}
}

func TestRegistryScopeDefaultsAndExplicitAssignments(t *testing.T) {
	t.Parallel()
	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		office, segment     string
		districts, segments []string
		want                bool
	}{
		{"A", SizeSmall, nil, nil, true},
		{"A", SizeLarge, nil, nil, false},
		{"A", SizeLarge, []string{"DIST-A"}, []string{SizeLarge}, true},
		{"A", SizeLarge, []string{"DIST-B"}, []string{SizeLarge}, false},
		{"B", "", nil, []string{}, false},
		{"B", "", []string{}, nil, false},
		{"unconfigured", "", nil, nil, false},
	} {
		if got := pack.CoversAssignment(tc.office, tc.segment, tc.districts, tc.segments); got != tc.want {
			t.Errorf("scope %+v got %v", tc, got)
		}
	}
}
