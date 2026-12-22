package party

import (
	"slices"
	"strconv"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// CheckCompleteness validates the stored snapshot and lists every required
// field that is still missing. It never issues an identity.
func CheckCompleteness(kind, purpose string, profile Profile, pack *countrypack.Pack, today string) ([]FieldIssue, []FieldIssue) {
	missing, invalid, _ := checkCompleteness(kind, purpose, profile, pack, today)
	return missing, invalid
}

func checkCompleteness(kind, purpose string, profile Profile, pack *countrypack.Pack, today string) ([]FieldIssue, []FieldIssue, []FieldIssue) {
	invalid := issueList{}
	normalized := profile
	validationPurpose := ValidationPurpose(purpose)
	validateProfile(kind, validationPurpose, &normalized, pack, today, &invalid)

	_, missing := requirements(kind, purpose, normalized, pack)
	age := checkAge(kind, normalized, pack, today)
	invalid = append(invalid, age.invalid...)
	return issueSlice(missing), issueSlice(invalid), age.warnings
}

type ageIssues struct {
	invalid, warnings issueList
}

// Age is measured in completed calendar years. Invalid and future dates
// already have their own field errors from profile validation.
func checkAge(kind string, profile Profile, pack *countrypack.Pack, today string) ageIssues {
	var issues ageIssues
	if kind != kindIndividual || profile.BirthDate == nil {
		return issues
	}
	birth, err := time.Parse(time.DateOnly, *profile.BirthDate)
	if err != nil {
		return issues
	}
	asOf, err := time.Parse(time.DateOnly, today)
	if err != nil || birth.After(asOf) {
		return issues
	}
	age := asOf.Year() - birth.Year()
	if birth.AddDate(age, 0, 0).After(asOf) {
		age--
	}
	if age > pack.MaximumPlausibleAge {
		issues.warnings.add(pointerBirthDate, "above_plausible_age", "age exceeds the maximum plausible age")
	}
	if age < pack.MinimumAge {
		if profile.Subtype != nil {
			sub, found := pack.FindSubtype(*profile.Subtype)
			if found && sub.Kind == kind && sub.AllowsMinors {
				return issues
			}
		}
		issues.invalid.add(pointerBirthDate, "below_minimum_age", "applicant is below the minimum age for submission")
	}
	return issues
}

// OpeningSchema describes the current profile, including fields already supplied.
type OpeningSchema struct {
	ReadOnlyFields       []string            `json:"read_only_fields,omitempty"`
	IdentityReviewWaived bool                `json:"identity_review_waived,omitempty"`
	RequiredFields       []string            `json:"required_fields"`
	SubtypeRequired      bool                `json:"subtype_required"`
	DocumentKinds        map[string][]string `json:"document_kinds_by_nationality,omitempty"`
	RequireArrival       bool                `json:"arrival_required_for_non_nationals"`
	ExemptionScopes      []string            `json:"exemption_scopes,omitempty"`
}

type fieldRequirements struct {
	OpeningSchema
	missing issueList
}

func (r *fieldRequirements) require(pointer, detail string, missing bool) {
	r.RequiredFields = append(r.RequiredFields, pointer)
	if missing {
		r.missing.add(pointer, "missing", detail)
	}
}

func requirements(kind, purpose string, p Profile, pack *countrypack.Pack) (OpeningSchema, issueList) {
	var r fieldRequirements
	r.SubtypeRequired = pack.RequireSubtype[kind]
	if r.SubtypeRequired {
		r.require(pointerSubtype, "subtype is required", missingText(p.Subtype))
	}
	fields := defaultFields(kind)
	if p.Subtype != nil {
		if sub, ok := pack.FindSubtype(*p.Subtype); ok && sub.Kind == kind {
			fields = sub.RequiredFields
			r.DocumentKinds = sub.DocumentKinds
			r.RequireArrival = sub.RequireArrival
			policy, _ := pack.FindAccreditation(sub.Code)
			r.ExemptionScopes = policy.ExemptionScopes
		}
	}
	values := profileRequirements(p)
	for _, field := range fields {
		if len(p.OwnershipCipher) > 0 && (field == "/profile/trustee" || field == "/profile/beneficiary") {
			continue
		}
		item := values[field]
		r.require(field, item.detail, missingText(item.value))
	}
	if kind == kindIndividual {
		r.individual(p, pack)
	}
	r.shared(&p, ValidationPurpose(purpose), pack)
	return r.OpeningSchema, r.missing
}

func (r *fieldRequirements) individual(p Profile, pack *countrypack.Pack) {
	r.identity(p.Identity, pack)
	if status, _ := pack.FindMaritalStatus(p.MaritalStatus); status.RequiresSpouse {
		r.require(pointerSpouseName, "spouse name is required", missingText(p.SpouseName))
	}
	if r.RequireArrival && !missingText(p.Nationality) && *p.Nationality != countryHome {
		r.require(pointerArrivalDate, "arrival date is required for non-nationals", missingText(p.ArrivalDate))
	}
}

func defaultFields(kind string) []string {
	switch kind {
	case kindIndividual:
		return []string{pointerGivenNames, pointerFamilyName, pointerBirthDate}
	case kindOrganisation:
		return []string{"/profile/registered_name", pointerLegalForm, "/profile/incorporation_country", pointerCompanyNumber, "/profile/incorporation_date"}
	}
	return nil
}

// RequiresCompanyNumber determines whether company registry verification applies.
func RequiresCompanyNumber(p Profile, pack *countrypack.Pack) bool {
	if p.Subtype == nil {
		return true
	}
	sub, ok := pack.FindSubtype(*p.Subtype)
	return !ok || sub.Kind != kindOrganisation || slices.Contains(sub.RequiredFields, pointerCompanyNumber)
}

type requirement struct {
	value  *string
	detail string
}

func profileRequirements(p Profile) map[string]requirement {
	return map[string]requirement{
		pointerGivenNames:                    {p.GivenNames, "given names are required"},
		pointerFamilyName:                    {p.FamilyName, "family name is required"},
		pointerBirthDate:                     {p.BirthDate, "birth date is required"},
		pointerNationality:                   {p.Nationality, "nationality is required"},
		"/profile/registered_name":           {p.RegisteredName, "official registered name is required"},
		"/profile/trading_name":              {p.TradingName, "trading name is required"},
		pointerLegalForm:                     {p.LegalForm, "legal form is required"},
		"/profile/incorporation_country":     {p.IncorporationCountry, "incorporation country is required"},
		pointerCompanyNumber:                 {p.CompanyNumber, "company number is required"},
		"/profile/incorporation_date":        {p.IncorporationDate, "incorporation date is required"},
		pointerFinancialYear:                 {p.FinancialYearEnd, "financial year end is required"},
		"/profile/trustee":                   {p.Trustee, "trustee is required"},
		"/profile/beneficiary":               {p.Beneficiary, "beneficiary is required"},
		"/profile/accreditation_number":      {p.AccreditationNumber, "Foreign Affairs accreditation number is required"},
		"/profile/accreditation_valid_from":  {p.AccreditationValidFrom, "accreditation validity start is required"},
		"/profile/accreditation_valid_until": {p.AccreditationValidUntil, "accreditation validity end is required"},
		"/profile/exemption_scope":           {p.ExemptionScope, "exemption scope is required"},
	}
}

func issueSlice(list issueList) []FieldIssue {
	if len(list) == 0 {
		return []FieldIssue{}
	}
	return []FieldIssue(list)
}

func (r *fieldRequirements) identity(id *Identity, pack *countrypack.Pack) {
	if id == nil {
		id = &Identity{}
	}
	r.require(pointerDocumentKind, "document kind is required", missingText(id.DocumentKind))
	r.require("/profile/identity/issuing_country", "issuing country is required", missingText(id.IssuingCountry))
	r.require(pointerDocumentNumber, "document number is required", missingText(id.DocumentNumber))
	if id.DocumentKind != nil {
		kind, ok := findDocumentKind(pack, *id.DocumentKind)
		if ok && kind.RequiresExpiry {
			r.require("/profile/identity/document_expiry", "document expiry is required", missingText(id.DocumentExpiry))
		}
	}
}

func (r *fieldRequirements) shared(p *Profile, purpose string, pack *countrypack.Pack) {
	r.require("/profile/residence_status", "residence status is required", missingText(p.ResidenceStatus))
	r.require("/profile/residence_country", "residence country is required", missingText(p.ResidenceCountry))
	if p.VerifiedEID() {
		r.IdentityReviewWaived = true
		for _, field := range p.lockedClaims(*p) {
			r.ReadOnlyFields = append(r.ReadOnlyFields, field.pointer)
		}
	} else {
		r.require(pointerEvidenceReference, "evidence reference is required", p.Evidence == nil || missingText(p.Evidence.Reference))
	}
	if purpose == PurposeDigitalVAT {
		for i := range p.Addresses {
			r.checkAddressFields(i, &p.Addresses[i], pack)
		}
		r.digitalVAT(p, pack)
		r.contact(p.Contact, pack.Contact.Required)
		return
	}
	r.addresses(p.Addresses, pack)
	r.contact(p.Contact, pack.Contact.Required)
	r.activity(p, purpose)
}

func (r *fieldRequirements) addresses(addresses []Address, pack *countrypack.Pack) {
	physicalFound := false
	for i := range addresses {
		a := &addresses[i]
		if a.Use != nil && *a.Use == addressPhysical {
			physicalFound = true
		}
		r.checkAddressFields(i, a, pack)
	}
	r.require("/profile/addresses", "physical address is required", !physicalFound)
}

func (r *fieldRequirements) checkAddressFields(i int, a *Address, pack *countrypack.Pack) {
	base := "/profile/addresses/" + strconv.Itoa(i)
	r.require(base+"/use", "address use is required", missingText(a.Use))
	r.require(base+"/first_line", "address first line is required", missingText(a.FirstLine))
	r.require(base+"/locality", "address locality is required", missingText(a.Locality))
	r.require(base+"/country", "address country is required", missingText(a.Country))
	if missingText(a.Country) {
		return
	}
	format, subdivisions, ok := addressRules(pack, *a.Country)
	if !ok {
		return
	}
	if format.RequireRegion && len(subdivisions) > 0 {
		r.require(base+"/region", "region is required for this country", missingText(a.Region))
	}
	if format.Postcode.Length > 0 {
		r.require(base+"/postal_code", "postal code is required for this country", missingText(a.PostalCode))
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

func (r *fieldRequirements) contact(c *Contact, required string) {
	if c == nil {
		c = &Contact{}
	}
	if required == countrypack.ContactEmail || required == countrypack.ContactBoth {
		r.require("/profile/contact/email", "email is required", missingText(c.Email))
	}
	if required == countrypack.ContactPhone || required == countrypack.ContactBoth {
		r.require("/profile/contact/phone", "phone is required", missingText(c.Phone))
	}
	if required == countrypack.ContactEither {
		r.require("/profile/contact", "contact email or phone is required", missingText(c.Email) && missingText(c.Phone))
	}
	r.require("/profile/contact/language", "contact language is required", missingText(c.Language))
}

func (r *fieldRequirements) activity(p *Profile, purpose string) {
	r.require("/profile/economic_activity", "economic activity flag is required", p.EconomicActivity == nil)
	if p.EconomicActivity != nil && *p.EconomicActivity {
		r.require("/profile/primary_sector", "primary sector is required for economic activity", missingText(p.PrimarySector))
	}
	r.require("/profile/import_intent", "import intent flag is required", p.ImportIntent == nil)
	r.require("/profile/export_intent", "export intent flag is required", p.ExportIntent == nil)
	r.financial(p, purpose)
}

func (r *fieldRequirements) financial(p *Profile, purpose string) {
	if purpose != "full" {
		return
	}
	r.require("/profile/annual_turnover", "annual turnover is required", p.AnnualTurnover == nil)
	r.require("/profile/employee_count", "employee count is required", p.EmployeeCount == nil)
	r.require("/profile/expected_refund", "expected refund is required", p.ExpectedRefund == nil)
	if p.ExpectedRefund == nil {
		return
	}
	if p.ExpectedRefund.IsPositive() {
		r.require("/profile/bank_reference", "bank reference is required for a positive expected refund", missingText(p.BankReference))
	}
}
