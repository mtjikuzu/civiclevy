package party

import (
	"strconv"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// CheckCompleteness validates the stored snapshot and lists every required
// field that is still missing. It never issues an identity.
func CheckCompleteness(kind, purpose string, profile Profile, pack *countrypack.Pack, today string) ([]FieldIssue, []FieldIssue) {
	invalid := issueList{}
	normalized := profile
	validationPurpose := ValidationPurpose(purpose)
	validateProfile(kind, validationPurpose, &normalized, pack, today, &invalid)

	missing := issueList{}
	required := subtypeRequired(normalized, kind, pack)
	switch kind {
	case kindIndividual:
		missingIndividual(&normalized, required, &missing)
	case kindOrganisation:
		missingOrganisation(&normalized, required, &missing)
	}
	missingShared(&normalized, validationPurpose, pack, &missing)
	return issueSlice(missing), issueSlice(invalid)
}

// subtypeRequired returns the configured required pointers for the profile's
// declared subtype, or nil when no valid subtype applies.
func subtypeRequired(p Profile, kind string, pack *countrypack.Pack) map[string]bool {
	if p.Subtype == nil {
		return nil
	}
	subtype, found := pack.FindSubtype(*p.Subtype)
	if !found || subtype.Kind != kind {
		return nil
	}
	required := make(map[string]bool, len(subtype.RequiredFields))
	for _, pointer := range subtype.RequiredFields {
		required[pointer] = true
	}
	return required
}

func requiresField(required map[string]bool, pointer string, fallback bool) bool {
	if required == nil {
		return fallback
	}
	return required[pointer]
}

func issueSlice(list issueList) []FieldIssue {
	if len(list) == 0 {
		return []FieldIssue{}
	}
	return []FieldIssue(list)
}

func addMissing(out *issueList, pointer, detail string) {
	out.add(pointer, "missing", detail)
}

func missingIndividual(p *Profile, required map[string]bool, out *issueList) {
	if requiresField(required, "/profile/given_names", true) && missingText(p.GivenNames) {
		addMissing(out, "/profile/given_names", "given names are required")
	}
	if requiresField(required, "/profile/family_name", true) && missingText(p.FamilyName) {
		addMissing(out, "/profile/family_name", "family name is required")
	}
	if requiresField(required, "/profile/birth_date", true) && missingText(p.BirthDate) {
		addMissing(out, "/profile/birth_date", "birth date is required")
	}
	missingIdentity(p.Identity, out)
}

func missingIdentity(id *Identity, out *issueList) {
	if id == nil {
		addMissing(out, "/profile/identity/document_kind", "document kind is required")
		addMissing(out, "/profile/identity/issuing_country", "issuing country is required")
		addMissing(out, "/profile/identity/document_number", "document number is required")
		return
	}
	if missingText(id.DocumentKind) {
		addMissing(out, "/profile/identity/document_kind", "document kind is required")
	}
	if missingText(id.IssuingCountry) {
		addMissing(out, "/profile/identity/issuing_country", "issuing country is required")
	}
	if missingText(id.DocumentNumber) {
		addMissing(out, "/profile/identity/document_number", "document number is required")
	}
	if id.DocumentKind != nil && *id.DocumentKind == "passport" && missingText(id.DocumentExpiry) {
		addMissing(out, "/profile/identity/document_expiry", "passport expiry is required")
	}
}

func missingOrganisation(p *Profile, required map[string]bool, out *issueList) {
	if requiresField(required, "/profile/registered_name", true) && missingText(p.RegisteredName) {
		addMissing(out, "/profile/registered_name", "official registered name is required")
	}
	if requiresField(required, "/profile/legal_form", true) && missingText(p.LegalForm) {
		addMissing(out, "/profile/legal_form", "legal form is required")
	}
	if requiresField(required, "/profile/incorporation_country", true) && missingText(p.IncorporationCountry) {
		addMissing(out, "/profile/incorporation_country", "incorporation country is required")
	}
	if requiresField(required, "/profile/company_number", true) && missingText(p.CompanyNumber) {
		addMissing(out, "/profile/company_number", "company number is required")
	}
	if requiresField(required, "/profile/incorporation_date", true) && missingText(p.IncorporationDate) {
		addMissing(out, "/profile/incorporation_date", "incorporation date is required")
	}
	missingOrgOptional(p, required, out)
}

func missingOrgOptional(p *Profile, required map[string]bool, out *issueList) {
	for _, item := range []struct {
		pointer string
		value   *string
		detail  string
	}{
		{"/profile/financial_year_end", p.FinancialYearEnd, "financial year end is required"},
		{"/profile/trustee", p.Trustee, "trustee is required"},
		{"/profile/beneficiary", p.Beneficiary, "beneficiary is required"},
	} {
		if requiresField(required, item.pointer, false) && missingText(item.value) {
			addMissing(out, item.pointer, item.detail)
		}
	}
}

func missingShared(p *Profile, purpose string, pack *countrypack.Pack, out *issueList) {
	if missingText(p.ResidenceStatus) {
		addMissing(out, "/profile/residence_status", "residence status is required")
	}
	if missingText(p.ResidenceCountry) {
		addMissing(out, "/profile/residence_country", "residence country is required")
	}
	if p.Evidence == nil || missingText(p.Evidence.Reference) {
		addMissing(out, "/profile/evidence/reference", "evidence reference is required")
	}
	missingAddresses(p.Addresses, pack, out)
	missingContact(p.Contact, out)
	missingActivity(p, purpose, out)
}

func missingAddresses(addresses []Address, pack *countrypack.Pack, out *issueList) {
	physicalFound := false
	for i := range addresses {
		a := &addresses[i]
		if a.Use != nil && *a.Use == addressPhysical {
			physicalFound = true
		}
		checkAddressFields(i, a, pack, out)
	}
	if !physicalFound {
		addMissing(out, "/profile/addresses", "physical address is required")
	}
}

func checkAddressFields(i int, a *Address, pack *countrypack.Pack, out *issueList) {
	base := "/profile/addresses/" + strconv.Itoa(i)
	if missingText(a.Use) {
		addMissing(out, base+"/use", "address use is required")
	}
	if missingText(a.FirstLine) {
		addMissing(out, base+"/first_line", "address first line is required")
	}
	if missingText(a.Locality) {
		addMissing(out, base+"/locality", "address locality is required")
	}
	if missingText(a.Country) {
		addMissing(out, base+"/country", "address country is required")
		return
	}
	format, subdivisions, ok := addressRules(pack, *a.Country)
	if !ok {
		return
	}
	if format.RequireRegion && len(subdivisions) > 0 && missingText(a.Region) {
		addMissing(out, base+"/region", "region is required for this country")
	}
	if format.Postcode.Length > 0 && missingText(a.PostalCode) {
		addMissing(out, base+"/postal_code", "postal code is required for this country")
	}
}

func addressRules(pack *countrypack.Pack, country string) (countrypack.AddressFormat, []countrypack.Subdivision, bool) {
	format, ok := pack.AddressFormats[country]
	if !ok {
		return countrypack.AddressFormat{}, nil, false
	}
	j, ok := jurisdiction(pack, country)
	if !ok {
		return format, nil, true
	}
	return format, j.Subdivisions, true
}

func missingContact(c *Contact, out *issueList) {
	if c == nil {
		addMissing(out, "/profile/contact", "contact email or phone is required")
		return
	}
	if missingText(c.Email) && missingText(c.Phone) {
		addMissing(out, "/profile/contact", "contact email or phone is required")
	}
	if missingText(c.Language) {
		addMissing(out, "/profile/contact/language", "contact language is required")
	}
}

func missingActivity(p *Profile, purpose string, out *issueList) {
	if p.EconomicActivity == nil {
		addMissing(out, "/profile/economic_activity", "economic activity flag is required")
	} else if *p.EconomicActivity && missingText(p.PrimarySector) {
		addMissing(out, "/profile/primary_sector", "primary sector is required for economic activity")
	}
	if p.ImportIntent == nil {
		addMissing(out, "/profile/import_intent", "import intent flag is required")
	}
	if p.ExportIntent == nil {
		addMissing(out, "/profile/export_intent", "export intent flag is required")
	}
	missingFinancial(p, purpose, out)
}

func missingFinancial(p *Profile, purpose string, out *issueList) {
	if purpose != "full" {
		return
	}
	if p.AnnualTurnover == nil {
		addMissing(out, "/profile/annual_turnover", "annual turnover is required")
	}
	if p.EmployeeCount == nil {
		addMissing(out, "/profile/employee_count", "employee count is required")
	}
	if p.ExpectedRefund == nil {
		addMissing(out, "/profile/expected_refund", "expected refund is required")
		return
	}
	if p.ExpectedRefund.IsPositive() && missingText(p.BankReference) {
		addMissing(out, "/profile/bank_reference", "bank reference is required for a positive expected refund")
	}
}
