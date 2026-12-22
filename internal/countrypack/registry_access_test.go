package countrypack

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRegistryAccessPackValidation(t *testing.T) {
	t.Parallel()
	for _, change := range []func(*RegistryAccess){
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
