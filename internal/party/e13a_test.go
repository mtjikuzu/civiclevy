package party

import (
	"slices"
	"testing"
)

func TestE13aArrivalAndNationalitySchema(t *testing.T) {
	t.Parallel()
	pack := e12aPack(t)
	p := Profile{Subtype: stringPtrForTest("resident_individual"), Nationality: stringPtrForTest("AWAY"), BirthDate: stringPtrForTest("1990-01-01")}
	schema, missing := requirements(kindIndividual, "full", p, pack)
	if !schema.RequireArrival || !slices.Equal(schema.DocumentKinds["AWAY"], []string{"passport"}) || !e12aHasIssue(missing, pointerArrivalDate, "missing") {
		t.Fatal(schema, missing)
	}
	p.ArrivalDate = p.BirthDate
	missing, invalid := CheckCompleteness(kindIndividual, "full", p, pack, e12aToday)
	if len(invalid) != 0 || e12aHasIssue(missing, pointerArrivalDate, "missing") {
		t.Fatal(missing, invalid)
	}
	p.Nationality = stringPtrForTest("HOME")
	schema, _ = requirements(kindIndividual, "full", p, pack)
	if slices.Contains(schema.RequiredFields, pointerArrivalDate) || !slices.Equal(schema.DocumentKinds["HOME"], []string{"card"}) {
		t.Fatal(schema)
	}
	_, invalid = CheckCompleteness(kindIndividual, "full", p, pack, e12aToday)
	if !e12aHasIssue(invalid, pointerArrivalDate, "not_allowed") {
		t.Fatal(invalid)
	}
}

func TestE13aAccreditationOnlyRequiredForDiplomaticProfiles(t *testing.T) {
	t.Parallel()
	pack := e12aPack(t)
	for _, code := range []string{"mission", "embassy", "diplomat", "statutory_charity", "non_profit"} {
		sub, _ := pack.FindSubtype(code)
		missing, _ := CheckCompleteness(sub.Kind, "full", Profile{Subtype: &code}, pack, e12aToday)
		if e12aHasIssue(missing, "/profile/accreditation_number", "missing") != (code == "mission" || code == "embassy" || code == "diplomat") {
			t.Errorf("%s: %+v", code, missing)
		}
	}
}

func TestE13aDiplomatCardRefusedBeforeNationalityIsKnown(t *testing.T) {
	t.Parallel()
	pack := e12aPack(t)
	p := Profile{Subtype: stringPtrForTest("diplomat"), Identity: &Identity{DocumentKind: stringPtrForTest("card")}}
	if issues := ValidateProfile(kindIndividual, "full", &p, pack, e12aToday); !e12aHasIssue(issues, pointerDocumentKind, "not_allowed") {
		t.Fatal(issues)
	}
}

func TestE13aImmutableSubtypeCannotBeDroppedOnAmendment(t *testing.T) {
	t.Parallel()
	svc := Service{pack: e12aPack(t)}
	base := Profile{Subtype: stringPtrForTest("mission"), LegalForm: stringPtrForTest("mission")}
	for _, profile := range []Profile{{LegalForm: stringPtrForTest("company")}, {Subtype: base.Subtype, LegalForm: stringPtrForTest("private_company")}} {
		if issues := svc.amendmentIssues(base, profile); !e12aHasIssue(issues, pointerSubtype, "prohibited_legal_form_transition") {
			t.Fatal(issues)
		}
	}
	if issues := svc.amendmentIssues(base, base); len(issues) != 0 {
		t.Fatal(issues)
	}
}
