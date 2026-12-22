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

func TestE13wEvidenceSelectorsValidatedAtLoad(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		index        int
		field, value string
	}{
		{0, "outcome", TaxOutcomeDirectlyEligible}, {6, "outcome", "unknown"}, {6, "channel", "unknown"}, {6, "partyKind", "unknown"},
	} {
		_, err := loadMutated(t, func(m map[string]any) {
			cat := m["evidence"].(map[string]any)["catalogues"].([]any)[0].(map[string]any)
			cat["entries"].([]any)[tc.index].(map[string]any)[tc.field] = tc.value
		})
		if err == nil {
			t.Fatal(tc)
		}
	}
}

func TestE13wTaxEvidenceByFormOutcomeAndChannel(t *testing.T) {
	t.Parallel()
	p, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatal(err)
	}
	facts := TaxChoiceFacts{Today: p.ValidFrom, LegalForm: "exempt_body", Resident: true, EconomicActivity: true, AnnualTurnover: "500000.00", SkipStart: true}
	vat := TaxChoice{Type: TaxTypeVAT}
	decision := p.EvaluateTaxChoice(vat, facts)
	if len(decision.RequiredEvidence) != 2 || decision.RequiredEvidence[0][0] != "TURNOVERPROOF" || decision.RequiredEvidence[1][0] != "ACCREDITATION" {
		t.Fatal(decision)
	}
	facts.AnnualTurnover = "100000.00"
	facts.LegalForm = "company"
	cat := &p.Evidence.Catalogues[0]
	cat.Entries = append(cat.Entries, EvidenceRule{Action: TypeApplicationAction, PartyKind: "organisation", Channel: "assisted", TaxType: TaxTypeVAT, Outcome: TaxOutcomeVoluntaryOnly, Kinds: []string{"STATEMENT", "OTHERPROOF"}, Mandatory: new(true)})
	if got := p.EvaluateTaxChoice(vat, facts); len(got.RequiredEvidence) != 1 {
		t.Fatal(got)
	}
	if got := p.EvaluateTaxChoice(vat, facts, WithEvidenceChannel("assisted")); len(got.RequiredEvidence) != 2 || len(got.RequiredEvidence[1]) != 2 {
		t.Fatal(got)
	}
	facts.AnnualTurnover = "0.00"
	if got := p.EvaluateTaxChoice(vat, facts); got.RequiredEvidence == nil || len(got.RequiredEvidence) != 0 {
		t.Fatal(got)
	}
	if p.TaxEvidenceKind("INCORPORATION") || !p.TaxEvidenceKind("STATEMENT") {
		t.Fatal("invalid later evidence slot")
	}
}
