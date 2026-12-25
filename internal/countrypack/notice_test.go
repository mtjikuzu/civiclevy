package countrypack

import (
	"strings"
	"testing"
)

func TestE1fLoadRejectsUnknownNoticeField(t *testing.T) {
	t.Parallel()
	data := strings.Replace(string(validPackBytes(t)), "{phone}", "{unknown}", 1)
	if _, err := Load([]byte(data), testClock()); err == nil || !strings.Contains(err.Error(), "notices") {
		t.Fatalf("unknown field: %v", err)
	}
}

func TestNoticeRulesFailClosed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		key   string
		value any
	}{
		{"channel", "fax"}, {"language", "zz"}, {"version", 0}, {"effectiveFrom", "2026-02-30"}, {"effectiveUntil", "2025-01-01"}, {"body", "{phone"}, {"body", " "},
	} {
		_, err := loadMutated(t, func(m map[string]any) {
			family := obj(obj(m, noticeSetting), "registration_completed")
			arr(family, "templates")[0].(map[string]any)[tc.key] = tc.value
		})
		if err == nil {
			t.Errorf("accepted %s=%v", tc.key, tc.value)
		}
	}
	for _, change := range []func(map[string]any){
		func(m map[string]any) { delete(m, noticeSetting) },
		func(m map[string]any) { obj(m, noticeSetting)["*"] = map[string]any{} },
		func(m map[string]any) {
			obj(obj(m, noticeSetting), "registration_completed")["unmasked"] = []string{"identity"}
		},
		func(m map[string]any) {
			family := obj(obj(m, noticeSetting), "registration_completed")
			ts := arr(family, "templates")
			family["templates"] = append(ts, ts[0])
		},
	} {
		if _, err := loadMutated(t, change); err == nil {
			t.Error("accepted invalid notice family")
		}
	}
}

func TestNoticeHighestActiveVersionAndMaskedIdentifiers(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	family := pack.Notices["registration_completed"]
	newest := family.Templates[2]
	newest.EffectiveUntil = "2026-08-01"
	family.Templates = []NoticeTemplate{newest, family.Templates[0]}
	if family.Active("en", "2026-07-01")["email"].Version != 2 || family.Active("en", "2026-08-01")["email"].Version != 1 {
		t.Error("incorrect interval or version")
	}
	body := NoticeFamily{}.Render(NoticeTemplate{Body: "{reference} {tin} {phone} {email}"}, map[string]string{"reference": "{phone}", "tin": "01234", "phone": "12", "email": "a@example.test"})
	if body != "{phone} ****34 **** ****st" {
		t.Errorf("masked body %q", body)
	}
}

func TestE1gInvalidDeliveryPolicyRefusedAtLoad(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		key   string
		value int
	}{
		{"maxAttempts", 0}, {"windowHours", -1}, {"windowHours", 3000000}, {"backoffMinutes", 0}, {"backoffMinutes", 72 * 60},
	} {
		_, err := loadMutated(t, func(m map[string]any) { obj(m, "noticeDelivery")[tc.key] = tc.value })
		if err == nil || !strings.Contains(err.Error(), "noticeDelivery") {
			t.Errorf("%s=%d: %v", tc.key, tc.value, err)
		}
	}
}

func TestFilingReceiptFamilyAndNoTemplateInForceRefusesLoad(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	family, ok := pack.Notices["filing_receipt"]
	if !ok || len(family.Active("en", "2026-06-15")) == 0 {
		t.Fatalf("filing_receipt family = %+v, want an active email template", family)
	}
	future := func(m map[string]any) {
		family := obj(obj(m, noticeSetting), "filing_receipt")
		for _, raw := range arr(family, "templates") {
			raw.(map[string]any)["effectiveFrom"] = "2027-01-01"
		}
	}
	expired := func(m map[string]any) {
		family := obj(obj(m, noticeSetting), "filing_receipt")
		for _, raw := range arr(family, "templates") {
			raw.(map[string]any)["effectiveFrom"] = "2026-01-01"
			raw.(map[string]any)["effectiveUntil"] = "2026-01-02"
		}
	}
	missing := func(m map[string]any) {
		delete(obj(m, noticeSetting), "filing_receipt")
	}
	for name, mutate := range map[string]func(map[string]any){
		"future": future, "expired": expired, "missing": missing,
	} {
		_, err := loadMutated(t, mutate)
		if err == nil || !strings.Contains(err.Error(), "filing_receipt") {
			t.Errorf("%s filing_receipt templates: err = %v, want error naming filing_receipt", name, err)
		}
	}
}
