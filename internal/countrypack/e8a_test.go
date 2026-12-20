package countrypack

import (
	"strings"
	"testing"
)

func TestE8aPackRejectsUnsupportedLicenceFormat(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		kinds := arr(obj(m, "mandates"), "kinds")
		set(kinds[0].(map[string]any), "licenceFormat", "PR_0001")
	})
	if err == nil || !strings.Contains(err.Error(), "mandates.kinds") {
		t.Fatalf("bad licence format error = %v, want mandates.kinds", err)
	}
}

func TestE8aParseLicenceFormatAndMandateKind(t *testing.T) {
	t.Parallel()
	format, err := ParseLicenceFormat("PR-######")
	if err != nil {
		t.Fatalf("ParseLicenceFormat = %v", err)
	}
	if !format.Matches("PR-000001") || format.Matches("PR-00001") || format.Matches("PX-000001") {
		t.Fatal("parsed licence format did not match only the configured shape")
	}
	plain, err := ParseLicenceFormat("AO-01")
	if err != nil || !plain.Matches("AO-01") || plain.Matches("AO-02") {
		t.Fatalf("literal licence format = %+v, %v", plain, err)
	}
	if _, err := ParseLicenceFormat(""); err == nil {
		t.Fatal("empty licence format accepted")
	}
	if _, err := ParseLicenceFormat("PR_0001"); err == nil {
		t.Fatal("unsupported licence format character accepted")
	}
	pack := &Pack{Mandates: Mandates{Kinds: []MandateKind{
		{Code: "tax_practitioner", LicenceFormat: "PR-######"},
	}}}
	kind, ok := pack.MandateKind("tax_practitioner")
	if !ok || kind.Code != "tax_practitioner" {
		t.Fatalf("MandateKind = %+v, %v", kind, ok)
	}
	if _, ok := pack.MandateKind("unknown"); ok {
		t.Fatal("unknown mandate kind reported found")
	}
	if _, ok := (*Pack)(nil).MandateKind("tax_practitioner"); ok {
		t.Fatal("nil pack reported a mandate kind")
	}
}
