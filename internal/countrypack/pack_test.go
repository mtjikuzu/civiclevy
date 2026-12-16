package countrypack

import (
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

// TestR2aActiveEditionAndChoicesReadable proves the demo pack loads, exposes
// its active edition and returns the safe public choices.
func TestR2aActiveEditionAndChoicesReadable(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("Load valid pack = %v, want nil", err)
	}
	if pack.Edition != "EXAMPLE-1" {
		t.Fatalf("edition = %q, want EXAMPLE-1", pack.Edition)
	}

	public := pack.Public()
	if public.Edition != "EXAMPLE-1" {
		t.Fatalf("public edition = %q, want EXAMPLE-1", public.Edition)
	}
	if public.Name != "Republic of Example" {
		t.Fatalf("public name = %q, want Republic of Example", public.Name)
	}

	wantCodes := map[string]func() []Choice{
		"languages":  func() []Choice { return public.Languages },
		"legalForms": func() []Choice { return public.LegalForms },
		"sectors":    func() []Choice { return public.Sectors },
		"taxTypes":   func() []Choice { return public.TaxTypes },
	}
	for name, get := range wantCodes {
		if len(get()) == 0 {
			t.Fatalf("%s choices are empty", name)
		}
	}

	if got := findCode(public.Sectors, "4690"); got != "General wholesale" {
		t.Fatalf("sector 4690 label = %q, want General wholesale", got)
	}
	if got := findCode(public.LegalForms, "company"); got != "Company" {
		t.Fatalf("legal form company label = %q, want Company", got)
	}
	if len(public.DocumentKinds) != 2 {
		t.Fatalf("document kinds = %d, want 2", len(public.DocumentKinds))
	}
	if public.DefaultLanguage != "en" {
		t.Fatalf("default language = %q, want en", public.DefaultLanguage)
	}
}

func findCode(choices []Choice, code string) string {
	for _, c := range choices {
		if c.Code == code {
			return c.Label
		}
	}
	return ""
}

// TestR2aRepeatedSectorFailsNamingSetting proves a duplicate sector code stops
// startup and names the setting without exposing the value.
func TestR2aRepeatedSectorFailsNamingSetting(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	_, err := loadMutated(t, func(m map[string]any) {
		set(m, "sectors", append(arr(m, "sectors"), map[string]any{
			"code": "4690", "label": "Duplicate",
		}))
	})
	assertNamedFailure(t, err, "sectors", "4690")
}

// TestR2aUnsupportedCountryMappingFailsNamingSetting proves an identity issuer
// referencing an unknown jurisdiction stops startup.
func TestR2aUnsupportedCountryMappingFailsNamingSetting(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	_, err := loadMutated(t, func(m map[string]any) {
		identity := obj(m, "identity")
		kinds := arr(identity, "documentKinds")
		card := kinds[0].(map[string]any)
		set(card, "issuers", []any{"ZZ"})
	})
	assertNamedFailure(t, err, "country mapping", "ZZ")
}

// TestR2aAbsentDefaultLanguageFailsNamingSetting proves a default language
// that is not in the catalogue stops startup.
func TestR2aAbsentDefaultLanguageFailsNamingSetting(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	_, err := loadMutated(t, func(m map[string]any) {
		set(m, "defaultLanguage", "fr")
	})
	assertNamedFailure(t, err, "defaultLanguage", "fr")
}

// TestR2bMisorderedSizeThresholdsFails proves unordered size thresholds stop
// startup.
func TestR2bMisorderedSizeThresholdsFails(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	_, err := loadMutated(t, func(m map[string]any) {
		sizes := obj(m, "sizes")
		turnover := arr(sizes, "turnover")
		first := turnover[0].(map[string]any)
		set(first, "from", "10000000.00")
	})
	assertNamedFailure(t, err, "sizes", "")
}

// TestR2bInvalidWeightCountFails proves a wrong number of TIN weights stops
// startup.
func TestR2bInvalidWeightCountFails(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	_, err := loadMutated(t, func(m map[string]any) {
		tin := obj(m, "tin")
		set(tin, "weights", []any{9, 8, 7, 6, 5, 4, 3})
	})
	assertNamedFailure(t, err, "tin.weights", "")
}

// TestR2bOverlappingGrantsFails proves two grants sharing a recipient and
// purpose with overlapping windows stop startup.
func TestR2bOverlappingGrantsFails(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	_, err := loadMutated(t, func(m map[string]any) {
		grants := arr(m, "grants")
		second := grants[1].(map[string]any)
		set(second, "recipient", "civil")
		set(second, "purpose", "verify individual")
	})
	assertNamedFailure(t, err, "grants", "")
}

// TestR2bDisabledGrantStartsWithExchangeDisabled proves a disabled grant is
// valid configuration and leaves the remaining exchanges enabled.
func TestR2bDisabledGrantStartsWithExchangeDisabled(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	pack, err := loadMutated(t, func(m map[string]any) {
		grants := arr(m, "grants")
		first := grants[0].(map[string]any)
		set(first, "enabled", false)
	})
	if err != nil {
		t.Fatalf("Load pack with one disabled grant = %v, want nil", err)
	}

	enabled, ok := pack.GrantEnabled("Example 1")
	if !ok {
		t.Fatal("GrantEnabled(Example 1) not found")
	}
	if enabled {
		t.Fatal("Example 1 grant is enabled, want disabled")
	}

	enabled, ok = pack.GrantEnabled("Example 2")
	if !ok || !enabled {
		t.Fatalf("Example 2 grant enabled = %v ok = %v, want true true", enabled, ok)
	}
}

// TestInactiveEditionFails proves an edition outside its validity window stops
// startup, using an injected clock.
func TestInactiveEditionFails(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	future := clock.NewFixedClock(time.Date(2036, 1, 2, 0, 0, 0, 0, time.UTC))
	if _, err := Load(validPackBytes(t), future); err == nil {
		t.Fatal("Load with future clock = nil, want inactive edition error")
	} else if !strings.Contains(err.Error(), "edition") || !strings.Contains(err.Error(), "inactive") {
		t.Fatalf("error = %q, want inactive edition", err)
	}
}

// assertNamedFailure asserts err is non-nil, names the setting and, when
// notValue is non-empty, does not expose it.
func assertNamedFailure(t *testing.T, err error, setting, notValue string) {
	t.Helper()
	if err == nil {
		t.Fatalf("load = nil, want error naming %q", setting)
	}
	if !strings.Contains(err.Error(), setting) {
		t.Fatalf("error %q does not name setting %q", err, setting)
	}
	if notValue != "" && strings.Contains(err.Error(), notValue) {
		t.Fatalf("error %q exposes value %q", err, notValue)
	}
}
