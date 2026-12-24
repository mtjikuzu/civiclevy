package countrypack

import "testing"

func TestF2fReferencePackDeclaresExtensions(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	got := pack.Filing.Extensions
	if got.MaxPerObligation != 1 || got.Days != 30 || got.MinDaysBeforeDue != 5 || got.AllowAfterDue {
		t.Fatalf("filing.extensions = %+v, want one 30 day extension with 5 days notice and no late request", got)
	}
}

func TestF2fInvalidExtensionsRefuseLoad(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		setting string
		mutate  func(map[string]any)
	}{
		{name: "missing extensions", setting: "filing.extensions", mutate: func(m map[string]any) {
			delete(obj(m, "filing"), "extensions")
		}},
		{name: "zero maximum", setting: "filing.extensions.maxPerObligation", mutate: func(m map[string]any) {
			set(obj(obj(m, "filing"), "extensions"), "maxPerObligation", 0)
		}},
		{name: "negative maximum", setting: "filing.extensions.maxPerObligation", mutate: func(m map[string]any) {
			set(obj(obj(m, "filing"), "extensions"), "maxPerObligation", -1)
		}},
		{name: "maximum too large", setting: "filing.extensions.maxPerObligation", mutate: func(m map[string]any) {
			set(obj(obj(m, "filing"), "extensions"), "maxPerObligation", 101)
		}},
		{name: "zero days", setting: "filing.extensions.days", mutate: func(m map[string]any) {
			set(obj(obj(m, "filing"), "extensions"), "days", 0)
		}},
		{name: "days too large", setting: "filing.extensions.days", mutate: func(m map[string]any) {
			set(obj(obj(m, "filing"), "extensions"), "days", 367)
		}},
		{name: "negative notice", setting: "filing.extensions.minDaysBeforeDue", mutate: func(m map[string]any) {
			set(obj(obj(m, "filing"), "extensions"), "minDaysBeforeDue", -1)
		}},
		{name: "notice too long", setting: "filing.extensions.minDaysBeforeDue", mutate: func(m map[string]any) {
			set(obj(obj(m, "filing"), "extensions"), "minDaysBeforeDue", 367)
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
