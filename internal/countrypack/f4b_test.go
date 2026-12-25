package countrypack

import (
	"slices"
	"testing"
)

func TestF4bPackMandateActionsIncludeFilingActions(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load default pack: %v", err)
	}
	for _, action := range []string{"file_return", "request_extension", "read_obligations"} {
		if !slices.Contains(pack.Mandates.Actions, action) {
			t.Errorf("mandates.actions missing %q", action)
		}
	}
	practitioner, ok := pack.MandateKind("tax_practitioner")
	if !ok {
		t.Fatal("tax_practitioner kind missing")
	}
	for _, action := range []string{"file_return", "request_extension", "read_obligations", "file_vat_return"} {
		if !slices.Contains(practitioner.Actions, action) {
			t.Errorf("tax_practitioner actions missing %q", action)
		}
	}
}
