package countrypack

import "testing"

func TestE15dCatalogueNumericOrderAndValidation(t *testing.T) {
	t.Parallel()
	p, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatal(err)
	}
	c := p.Evidence.Catalogues[0]
	newer := c
	newer.Version = "1.10"
	p.Evidence.Catalogues = []EvidenceCatalogue{newer, c}
	if got, err := p.CurrentEvidenceCatalogue(); err != nil || got.Version != "1.10" {
		t.Fatal(got, err)
	}
	for _, v := range []string{"1.9", "1.09", "1", "1.bad", "-1.2", "1.2.3"} {
		p.Evidence.Catalogues[0].Version = v
		if _, err := p.CurrentEvidenceCatalogue(); err == nil {
			t.Errorf("accepted %q", v)
		}
	}
}

func TestE15dRejectMalformedCatalogueAtLoad(t *testing.T) {
	t.Parallel()
	for field, value := range map[string]any{"channel": "unknown", "legalForm": "unknown", "partyKind": "individual", "taxType": "none", "account": "new_account", "fieldPath": "/profile/a", "ground": "closure", "action": "bad", "kinds": []string{"PROOFONE", "PROOFONE"}, "mandatory": nil} {
		_, err := loadMutated(t, func(m map[string]any) {
			cat := m["evidence"].(map[string]any)["catalogues"].([]any)[0].(map[string]any)
			cat["entries"].([]any)[0].(map[string]any)[field] = value
		})
		if err == nil {
			t.Errorf("accepted bad %s", field)
		}
	}
	for _, cats := range []any{nil, []EvidenceCatalogue{{Version: "1.0"}}} {
		if _, err := loadMutated(t, func(m map[string]any) { m["evidence"].(map[string]any)["catalogues"] = cats }); err == nil {
			t.Fatal("accepted absent or empty catalogue")
		}
	}
}

func TestE15dRejectImpossibleSelectors(t *testing.T) {
	t.Parallel()
	p, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatal(err)
	}
	r := EvidenceRule{PartyKind: "individual", Channel: "assisted", Action: "closure", Ground: "death", Mandatory: new(true), Kinds: []string{"INVALID"}}
	if r.validFor(p) {
		t.Fatal("invalid ground kind")
	}
	r.Ground = "other"
	if r.validAction() {
		t.Fatal("unknown ground")
	}
	r.Ground = ""
	r.Action = "registration"
	r.PartyKind = "unknown"
	if r.validFor(p) {
		t.Fatal("unknown party")
	}
	r.PartyKind = "organisation"
	if r.validFor(p) {
		t.Fatal("unusable attachment reference")
	}
}
