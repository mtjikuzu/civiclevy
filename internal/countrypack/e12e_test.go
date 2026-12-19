package countrypack

import (
	"testing"
)

func TestE12eCustomsTraderCodesConfiguration(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("Load reference pack = %v", err)
	}
	if pack.CustomsTraderCodesEnabled() || pack.SeparateCustomsCodesEnabled() {
		t.Fatal("reference pack separate customs codes = enabled, want disabled")
	}
	absent, err := loadMutated(t, func(m map[string]any) {
		delete(m, "customsTraderCodes")
	})
	if err != nil {
		t.Fatalf("Load pack without customsTraderCodes = %v, want nil", err)
	}
	if absent.CustomsTraderCodesEnabled() || absent.SeparateCustomsCodesEnabled() {
		t.Fatal("absent customs trader codes = enabled, want disabled")
	}
	enabled, err := loadMutated(t, func(m map[string]any) {
		set(m, "customsTraderCodes", map[string]any{
			"enabled": true,
			"format": map[string]any{"segments": []any{
				map[string]any{"kind": "letters", "length": 2},
				map[string]any{"kind": "digits", "length": 6},
			}},
		})
	})
	if err != nil {
		t.Fatalf("Load enabled customs trader codes = %v, want nil", err)
	}
	if !enabled.CustomsTraderCodesEnabled() || !enabled.SeparateCustomsCodesEnabled() {
		t.Fatal("enabled customs trader codes = disabled, want enabled")
	}
	var nilPack *Pack
	if nilPack.CustomsTraderCodesEnabled() || nilPack.SeparateCustomsCodesEnabled() {
		t.Fatal("nil pack customs trader codes = enabled, want disabled")
	}
	_, err = loadMutated(t, func(m map[string]any) {
		set(m, "customsTraderCodes", map[string]any{"enabled": true, "format": map[string]any{}})
	})
	assertNamedFailure(t, err, "customsTraderCodes.format", "")
	_, err = loadMutated(t, func(m map[string]any) {
		set(m, "customsTraderCodes", map[string]any{"enabled": true, "format": map[string]any{
			"segments": []any{map[string]any{"kind": "bogus", "length": 2}},
		}})
	})
	assertNamedFailure(t, err, "customsTraderCodes.format", "")
	if !enabled.CustomsTraderCodes.Format.Matches("CC000001") ||
		enabled.CustomsTraderCodes.Format.Matches("CC00001") {
		t.Fatal("customs trader code format matching does not follow the pack segments")
	}
	normalized, err := NormalizeIdentifier("cc-000 001")
	if err != nil || normalized != "CC000001" {
		t.Fatalf("NormalizeIdentifier = %q, %v", normalized, err)
	}
	if _, err := NormalizeIdentifier("CC/000001"); err == nil {
		t.Fatal("NormalizeIdentifier accepted an unsupported separator")
	}
}
