package countrypack

import (
	"strings"
	"testing"
)

func TestE11aPackLoadAndGrantErrorBranches(t *testing.T) {
	t.Parallel()
	if _, err := Load([]byte("not-json"), testClock()); err == nil {
		t.Fatal("Load malformed JSON = nil, want error")
	}
	if _, err := Load([]byte("{"), nil); err == nil {
		t.Fatal("Load malformed JSON with nil clock = nil, want error")
	}
	_, err := Load(append(validPackBytes(t), []byte(" {}")...), testClock())
	if err == nil || !strings.Contains(err.Error(), "multiple JSON values") {
		t.Fatalf("Load trailing JSON = %v, want multiple JSON values", err)
	}
	if _, err := Load(append(validPackBytes(t), []byte(" {")...), testClock()); err == nil {
		t.Fatal("Load malformed trailing JSON = nil, want error")
	}
	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("Load valid pack: %v", err)
	}
	enabled, ok := pack.GrantEnabled("Unknown Example")
	if enabled || ok {
		t.Fatalf("GrantEnabled(unknown) = %v, %v, want false, false", enabled, ok)
	}
}

func TestE11aPackRejectsInvalidCRSClassifications(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		set(m, "crsClassifications", []any{""})
	})
	assertNamedFailure(t, err, "crsClassifications", "")
	if err != nil && !strings.Contains(err.Error(), "missing code") {
		t.Fatalf("empty CRS classification error = %v, want missing code", err)
	}
	_, err = loadMutated(t, func(m map[string]any) {
		set(m, "crsClassifications", []any{"active_nfe", "active_nfe"})
	})
	assertNamedFailure(t, err, "crsClassifications", "")
	if err != nil && !strings.Contains(err.Error(), "duplicate code") {
		t.Fatalf("duplicate CRS classification error = %v, want duplicate code", err)
	}
}
