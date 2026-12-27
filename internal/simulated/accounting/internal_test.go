package accounting

import (
	"strings"
	"testing"
)

func TestInternalRefusalAndDigestErrors(t *testing.T) {
	t.Parallel()
	if got := (&refusalError{reason: "changed"}).Error(); !strings.Contains(got, "changed") {
		t.Fatalf("refusal error = %q, want reason", got)
	}
	if _, err := digestPayload([]byte(`{`)); err == nil {
		t.Fatal("digestPayload malformed = nil, want error")
	}
}
