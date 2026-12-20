package countrypack

import "testing"

func TestE6dDefaultPackConfiguresDiscoverySources(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("Load default pack: %v", err)
	}
	if pack.Discovery.MaterialityThreshold != "10000.00" || pack.Discovery.DefaultSource != "vendor" {
		t.Fatalf("discovery defaults = %q/%q, want 10000.00/vendor",
			pack.Discovery.MaterialityThreshold, pack.Discovery.DefaultSource)
	}
	want := []string{"vendor", "importer", "company", "mobile_money", "payment_gateway", "digital_platform", "land", "vehicle"}
	if len(pack.Discovery.Sources) != len(want) {
		t.Fatalf("discovery sources = %d, want %d", len(pack.Discovery.Sources), len(want))
	}
	for i, code := range want {
		if pack.Discovery.Sources[i].Code != code || pack.Discovery.Sources[i].Label == "" {
			t.Fatalf("discovery source %d = %+v, want code %q with label", i, pack.Discovery.Sources[i], code)
		}
	}
	if _, err := pack.MoneyMinor(pack.Discovery.MaterialityThreshold); err != nil {
		t.Fatalf("configured materiality threshold is not money: %v", err)
	}
}

func TestE6dPackRejectsInvalidDiscoverySettings(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	cases := []struct {
		name    string
		setting string
		mutate  func(m map[string]any)
	}{
		{name: "invalid threshold", setting: "discovery.materialityThreshold", mutate: func(m map[string]any) {
			set(obj(m, "discovery"), "materialityThreshold", "not-money")
		}},
		{name: "missing sources", setting: "discovery.sources", mutate: func(m map[string]any) {
			set(obj(m, "discovery"), "sources", []any{})
		}},
		{name: "incomplete source", setting: "discovery.sources", mutate: func(m map[string]any) {
			set(obj(m, "discovery"), "sources", []any{map[string]any{"code": "land", "label": ""}})
		}},
		{name: "duplicate source", setting: "discovery.sources", mutate: func(m map[string]any) {
			set(obj(m, "discovery"), "sources", []any{
				map[string]any{"code": "land", "label": "Land registry"},
				map[string]any{"code": "land", "label": "Land again"},
			})
		}},
		{name: "unknown default source", setting: "discovery.defaultSource", mutate: func(m map[string]any) {
			set(obj(m, "discovery"), "defaultSource", "unknown")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, tc.setting, "")
		})
	}
}

func TestE6dPackAcceptsConfiguredDiscoverySettings(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	pack, err := loadMutated(t, func(m map[string]any) {
		discovery := obj(m, "discovery")
		set(discovery, "materialityThreshold", "25000.50")
		set(discovery, "defaultSource", "land")
		set(discovery, "sources", []any{
			map[string]any{"code": "land", "label": "Land registry"},
		})
	})
	if err != nil {
		t.Fatalf("Load custom discovery settings: %v", err)
	}
	if pack.Discovery.MaterialityThreshold != "25000.50" || pack.Discovery.DefaultSource != "land" ||
		len(pack.Discovery.Sources) != 1 {
		t.Fatalf("custom discovery = %+v", pack.Discovery)
	}
}
