package party

import (
	"fmt"
	"math/big"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	pointerGivenNames        = "/profile/given_names"
	pointerFamilyName        = "/profile/family_name"
	pointerGender            = "/profile/gender"
	pointerTradeNumber       = "/profile/trade_number"
	pointerVitalStatus       = "/profile/vital_status"
	pointerNationality       = "/profile/nationality"
	pointerEvidenceReference = "/profile/evidence/reference"

	pointerBirthDate        = "/profile/birth_date"
	pointerArrivalDate      = "/profile/arrival_date"
	pointerSelections       = "/selections"
	pointerResidenceStatus  = "/profile/residence_status"
	pointerSubtype          = "/profile/subtype"
	pointerLegalForm        = "/profile/legal_form"
	pointerLEI              = "/profile/lei"
	pointerAddress          = "/address"
	pointerFinancialYear    = "/profile/financial_year_end"
	pointerResidenceCountry = "/profile/residence_country"
	pointerCompanyNumber    = "/profile/company_number"
	pointerDocumentKind     = "/profile/identity/document_kind"
	pointerIssuingCountry   = "/profile/identity/issuing_country"
	pointerDocumentNumber   = "/profile/identity/document_number"
	pointerBankReference    = "/profile/bank_reference"
	reasonCalendarDate      = "must be a valid calendar date"
	reasonMonthAndDay       = "must be a valid month and day"
	reasonIdentifierFormat  = "must contain letters, digits, spaces or hyphens only"
	reasonCountryCode       = "must be a supported country code"
	reasonLightPath         = "not applicable to the light path"
)

func checkText(s *string, pointer string, limit int, required bool, out *issueList) bool {
	if s == nil {
		return false
	}
	value := *s
	if strings.TrimSpace(value) == "" {
		if required {
			out.add(pointer, "blank", "must not be blank")
		}
		return false
	}
	ok := true
	if hasControl(value) {
		out.add(pointer, "invalid_characters", "must not contain control characters")
		ok = false
	}
	if utf8.RuneCountInString(value) > limit {
		out.add(pointer, "too_long", fmt.Sprintf("must be at most %d characters", limit))
		ok = false
	}
	return ok
}

func hasControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func validateOptionalText(s *string, pointer string, limit int, out *issueList) {
	if s == nil {
		return
	}
	_ = checkText(s, pointer, limit, false, out)
}

func validatePastDate(s *string, pointer, today string, out *issueList) {
	if s == nil {
		return
	}
	if !validCalendarDate(*s) {
		out.add(pointer, "invalid_date", reasonCalendarDate)
		return
	}
	if *s > today {
		out.add(pointer, "future_date", "must not be in the future")
	}
}

func validateExpiryDate(s *string, pointer, today string, out *issueList) {
	if s == nil {
		return
	}
	if !validCalendarDate(*s) {
		out.add(pointer, "invalid_date", reasonCalendarDate)
		return
	}
	if *s < today {
		out.add(pointer, "expired", "must not be before today")
	}
}

func validCalendarDate(s string) bool {
	if len(s) != 10 {
		return false
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return false
	}
	return t.Format("2006-01-02") == s
}

const (
	pointerCompulsory               = "/compulsory"
	pointerCompulsorySource         = "/compulsory/source"
	pointerCompulsoryEvidence       = "/compulsory/evidence_reference"
	pointerCompulsoryStatutoryStart = "/compulsory/statutory_start"
	compulsorySourceLimit           = 64
)

// ParseCompulsoryRequest validates the compulsory source, evidence and
// statutory start date of an officer-initiated request.
func ParseCompulsoryRequest(input *CompulsoryRegistration, assisted bool, pack *countrypack.Pack, _ string) (*CompulsoryRegistration, []FieldIssue) {
	if input == nil {
		return nil, nil
	}
	issues := issueList{}
	if !assisted {
		issues.add(pointerCompulsory, "not_allowed", "compulsory registration requires an assisted officer request")
	}
	if pack == nil {
		issues.add(pointerCompulsory, "invalid", "compulsory registration requires the country pack")
		return nil, []FieldIssue(issues)
	}
	sourceValue := strings.TrimSpace(input.Source)
	switch {
	case sourceValue == "":
		issues.add(pointerCompulsorySource, "missing", "compulsory source is required")
	case utf8.RuneCountInString(sourceValue) > compulsorySourceLimit:
		issues.add(pointerCompulsorySource, "too_long", "compulsory source must be at most 64 characters")
	case !pack.HasCompulsorySource(sourceValue):
		issues.add(pointerCompulsorySource, "unknown_code", "must be a configured authority source")
	}
	evidence := strings.TrimSpace(input.EvidenceReference)
	switch {
	case evidence == "":
		issues.add(pointerCompulsoryEvidence, "missing", "compulsory evidence reference is required")
	case !validEvidenceToken(evidence, pack.Identity.EvidenceToken):
		issues.add(pointerCompulsoryEvidence, "invalid_format", "must be 8 to 32 letters or digits")
	}
	start := strings.TrimSpace(input.StatutoryStart)
	switch {
	case start == "":
		issues.add(pointerCompulsoryStatutoryStart, "missing", "statutory start date is required")
	case !validCalendarDate(start):
		issues.add(pointerCompulsoryStatutoryStart, "invalid_format", "must be a valid date in YYYY-MM-DD format")
	}
	if len(issues) > 0 {
		return nil, []FieldIssue(issues)
	}
	return &CompulsoryRegistration{Source: sourceValue, EvidenceReference: evidence, StatutoryStart: start}, nil
}

func validateResidence(p *Profile, pack *countrypack.Pack, out *issueList) {
	statusOK := checkText(p.ResidenceStatus, pointerResidenceStatus, 40, true, out)
	if statusOK {
		status := *p.ResidenceStatus
		if status != residenceResident && status != residenceNonResident {
			out.add(pointerResidenceStatus, "unknown_code", "must be resident or non_resident")
			statusOK = false
		}
	}
	countryOK := checkText(p.ResidenceCountry, pointerResidenceCountry, 40, true, out)
	if countryOK && !hasJurisdiction(pack, *p.ResidenceCountry) {
		out.add(pointerResidenceCountry, "unknown_code", reasonCountryCode)
		countryOK = false
	}
	if !statusOK || !countryOK {
		return
	}
	status := *p.ResidenceStatus
	country := *p.ResidenceCountry
	if status == residenceResident && country != countryHome {
		out.add(pointerResidenceCountry, "invalid_residence", "resident must reside in the home country")
	}
	if status == residenceNonResident && country == countryHome {
		out.add(pointerResidenceCountry, "invalid_residence", "non-resident must reside outside the home country")
	}
}

func validatePersonalName(name *string, pointer string, out *issueList) {
	if checkText(name, pointer, 160, true, out) && strings.ContainsFunc(*name, unicode.IsDigit) {
		out.add(pointer, "invalid_characters", "must not contain digits")
	}
}

func validateIndividual(p *Profile, pack *countrypack.Pack, today string, out *issueList) {
	validateMaritalDetails(p, pack, out)
	validatePersonalName(p.GivenNames, pointerGivenNames, out)
	validatePersonalName(p.FamilyName, pointerFamilyName, out)
	validatePastDate(p.BirthDate, pointerBirthDate, today, out)
	if p.ArrivalDate != nil {
		validatePastDate(p.ArrivalDate, pointerArrivalDate, today, out)
		if p.Nationality != nil && *p.Nationality == countryHome {
			out.add(pointerArrivalDate, "not_allowed", "arrival date applies only to non-nationals")
		}
		if p.BirthDate != nil && validCalendarDate(*p.BirthDate) && validCalendarDate(*p.ArrivalDate) && *p.ArrivalDate < *p.BirthDate {
			out.add(pointerArrivalDate, "invalid_date", "arrival date cannot precede birth date")
		}
	}
	if p.Nationality != nil {
		if checkText(p.Nationality, pointerNationality, 40, true, out) &&
			!hasJurisdiction(pack, *p.Nationality) {
			out.add(pointerNationality, "unknown_code", reasonCountryCode)
		}
	}
}

func validateSubtype(p *Profile, kind string, pack *countrypack.Pack, out *issueList) {
	if p.Subtype == nil {
		return
	}
	if !checkText(p.Subtype, pointerSubtype, 40, true, out) {
		return
	}
	subtype, found := pack.FindSubtype(*p.Subtype)
	if !found {
		out.add(pointerSubtype, "unknown_code", "must be a supported subtype")
		return
	}
	if subtype.Kind != kind {
		out.add(pointerSubtype, "not_allowed", "subtype is not valid for this party kind")
		return
	}
	if subtype.ResidenceStatus != "" && p.ResidenceStatus != nil && *p.ResidenceStatus != subtype.ResidenceStatus {
		out.add(pointerResidenceStatus, "invalid_residence", "residence status does not match the subtype")
	}
	if subtype.LegalForm == "" {
		return
	}
	if p.LegalForm == nil {
		form := subtype.LegalForm
		p.LegalForm = &form
		return
	}
	if strings.TrimSpace(*p.LegalForm) != subtype.LegalForm {
		out.add(pointerLegalForm, "not_allowed", "legal form does not match the subtype")
	}
}

func validateAccreditation(p *Profile, pack *countrypack.Pack, out *issueList) {
	if p.AccreditationNumber == nil && p.AccreditationValidFrom == nil &&
		p.AccreditationValidUntil == nil && p.ExemptionScope == nil {
		return
	}
	if !checkText(p.AccreditationNumber, "/profile/accreditation_number", 64, true, out) {
		return
	}
	fromOK := validateAccreditationDate(p.AccreditationValidFrom, "/profile/accreditation_valid_from", out)
	untilOK := validateAccreditationDate(p.AccreditationValidUntil, "/profile/accreditation_valid_until", out)
	if fromOK && untilOK && *p.AccreditationValidUntil <= *p.AccreditationValidFrom {
		out.add("/profile/accreditation_valid_until", "invalid_date", "must be after the validity start date")
	}
	scope := p.ExemptionScope
	if !checkText(scope, "/profile/exemption_scope", 40, true, out) {
		return
	}
	if p.Subtype == nil {
		out.add("/profile/subtype", "missing", "an accreditation requires a configured subtype")
		return
	}
	policy, found := pack.FindAccreditation(*p.Subtype)
	if !found {
		out.add("/profile/accreditation_number", "not_allowed", "subtype does not carry a pack exemption")
		return
	}
	if !policy.ScopeAllowed(*scope) {
		out.add("/profile/exemption_scope", "unknown_code", "must be an exemption scope configured for the subtype")
	}
}

func validateAccreditationDate(value *string, pointer string, out *issueList) bool {
	if value == nil {
		out.add(pointer, "missing", "accreditation validity date is required")
		return false
	}
	if !checkText(value, pointer, 10, true, out) {
		return false
	}
	if !validCalendarDate(*value) {
		out.add(pointer, "invalid_date", reasonCalendarDate)
		return false
	}
	return true
}

func validateTrustRoles(p *Profile, kind string, out *issueList) {
	if kind != kindOrganisation {
		return
	}
	validateOptionalText(p.Trustee, "/profile/trustee", 160, out)
	validateOptionalText(p.Beneficiary, "/profile/beneficiary", 160, out)
}

func validateTradeNumber(p *Profile, rules countrypack.SimilarityRules, out *issueList) {
	if p.TradeNumber == nil {
		return
	}
	number, err := normalizeIdentifier(*p.TradeNumber)
	if err != nil || len(number) < rules.TradeNumber.MinLength || len(number) > rules.TradeNumber.MaxLength {
		out.add(pointerTradeNumber, "invalid_format", "trade number does not match the country pack")
		return
	}
	p.TradeNumber = &number
}

func validateTradingNames(p *Profile, out *issueList) {
	seen := map[string]bool{}
	for i, raw := range p.TradingNames {
		pointer := fmt.Sprintf("/profile/trading_names/%d", i)
		value := raw
		if !checkText(&value, pointer, 160, true, out) {
			continue
		}
		normalized := strings.ToLower(strings.TrimSpace(value))
		if seen[normalized] {
			out.add(pointer, "duplicate", "trading name is listed more than once")
			continue
		}
		seen[normalized] = true
		p.TradingNames[i] = strings.TrimSpace(value)
	}
}

func validateBranches(p *Profile, pack *countrypack.Pack, out *issueList) {
	seen := map[string]bool{}
	for i := range p.Branches {
		validateBranch(&p.Branches[i], i, pack, seen, out)
	}
}

func validateBranch(b *Branch, index int, pack *countrypack.Pack, seen map[string]bool, out *issueList) {
	base := fmt.Sprintf("/profile/branches/%d", index)
	validateBranchAddress(b, base, pack, out)
	validateBranchFields(b, base, pack, out)
	if key, ok := branchAddressKey(b.Address); ok {
		if seen[key] {
			out.add(base+pointerAddress, "duplicate", "branch address is listed more than once")
			return
		}
		seen[key] = true
	}
}

func validateBranchAddress(b *Branch, base string, pack *countrypack.Pack, out *issueList) {
	if b.Address == nil {
		out.add(base+pointerAddress, "missing", "branch address is required")
		return
	}
	if b.Address.Use == nil {
		use := addressPhysical
		b.Address.Use = &use
	}
	validateAddressAt(b.Address, base+pointerAddress, pack, map[string]bool{}, out)
}

func validateBranchFields(b *Branch, base string, pack *countrypack.Pack, out *issueList) {
	validateDistrictCode(b.District, base+"/district", pack, out)
	checkText(b.Location, base+"/location", 160, true, out)
	checkText(b.Activity, base+"/activity", 160, true, out)
	validateBranchContact(b.Contact, base+"/contact", pack, out)
	validateBranchType(b.TypeReference, base+"/type_reference", pack, out)
}

func validateBranchContact(c *Contact, base string, pack *countrypack.Pack, out *issueList) {
	if c == nil {
		out.add(base, "missing", "branch contact is required")
		return
	}
	if c.Email != nil && checkText(c.Email, base+"/email", 160, true, out) && !validEmail(*c.Email) {
		out.add(base+"/email", "invalid_format", "must be one email address with no spaces")
	}
	if c.Phone != nil && checkText(c.Phone, base+"/phone", 40, true, out) && !validPhone(*c.Phone, pack.Contact.Phone) {
		out.add(base+"/phone", "invalid_format", "must match the phone format")
	}
	if missingText(c.Email) && missingText(c.Phone) {
		out.add(base, "missing", "branch contact email or phone is required")
	}
	validateOptionalText(c.Language, base+"/language", 40, out)
	validateOptionalText(c.Correspondence, base+"/correspondence", 40, out)
	validateOptionalText(c.Postal, base+"/postal", 40, out)
	validateOptionalText(c.CorrespondencePreference, base+"/correspondence_preference", 40, out)
	validateOptionalText(c.PostalPreference, base+"/postal_preference", 40, out)
}

func validateDistrictCode(district *string, pointer string, pack *countrypack.Pack, out *issueList) {
	if !checkText(district, pointer, 40, true, out) {
		return
	}
	for _, configured := range pack.Districts {
		if configured.Code == *district {
			return
		}
	}
	out.add(pointer, "unknown_code", "must be a configured district")
}

func validateBranchType(ref *string, pointer string, pack *countrypack.Pack, out *issueList) {
	if ref == nil {
		return
	}
	if !checkText(ref, pointer, 40, true, out) {
		return
	}
	if !pack.HasTaxType(*ref) {
		out.add(pointer, "unknown_code", "must be an enabled tax type")
	}
}

func branchAddressKey(a *Address) (string, bool) {
	if a == nil || a.FirstLine == nil || a.Country == nil {
		return "", false
	}
	parts := []string{strings.TrimSpace(strings.ToLower(*a.FirstLine))}
	if a.Locality != nil {
		parts = append(parts, strings.TrimSpace(strings.ToLower(*a.Locality)))
	}
	if a.PostalCode != nil {
		parts = append(parts, strings.TrimSpace(strings.ToLower(*a.PostalCode)))
	}
	parts = append(parts, strings.TrimSpace(strings.ToLower(*a.Country)))
	return strings.Join(parts, "|"), true
}

func validateRelationships(p *Profile, pack *countrypack.Pack, out *issueList) {
	seen := map[string]bool{}
	for i := range p.Relationships {
		validateRelationship(&p.Relationships[i], i, pack, seen, out)
	}
}

func validateRelationship(r *Relationship, index int, pack *countrypack.Pack, seen map[string]bool, out *issueList) {
	base := fmt.Sprintf("/profile/relationships/%d", index)
	r.Kind = strings.TrimSpace(r.Kind)
	r.Country = strings.TrimSpace(r.Country)
	if !pack.HasRelationshipKind(r.Kind) {
		out.add(base+"/kind", "unknown_code", "must be a configured relationship kind")
	}
	if !hasJurisdiction(pack, r.Country) {
		out.add(base+"/country", "unknown_code", reasonCountryCode)
	}
	validateRelationshipTIN(r, base+"/tin", out)
	validateRelationshipLEI(r, base+"/lei", pack, out)
	if !validCalendarDate(r.EffectiveStart) {
		out.add(base+"/effective_start", "invalid_date", "must be a valid date in YYYY-MM-DD format")
	}
	if r.EffectiveEnd != "" && (!validCalendarDate(r.EffectiveEnd) || r.EffectiveEnd <= r.EffectiveStart) {
		out.add(base+"/effective_end", "invalid_date", "must be after effective_start")
	}
	validateRelationshipPercent(r, base+"/ownership_percent", out)
	key := r.Kind + "|" + r.TIN + "|" + r.EffectiveStart
	if seen[key] {
		out.add(base, "duplicate", "relationship is listed more than once")
	}
	seen[key] = true
}

func validateRelationshipPercent(r *Relationship, pointer string, out *issueList) {
	if r.OwnershipPercent == "" {
		return
	}
	if r.Kind != "parent" {
		out.add(pointer, "not_allowed", "ownership_percent is only valid on parent relationships")
		return
	}
	parsed, err := domain.ParseDecimal(r.OwnershipPercent, 2)
	if err != nil || !parsed.IsPositive() {
		out.add(pointer, "invalid_percent", "must be a decimal greater than 0 and at most 100 with at most 2 fractional digits")
		return
	}
	value, ok := new(big.Rat).SetString(parsed.String())
	if !ok || value.Cmp(big.NewRat(100, 1)) > 0 {
		out.add(pointer, "invalid_percent", "must be a decimal greater than 0 and at most 100 with at most 2 fractional digits")
	}
}

func validateRelationshipTIN(r *Relationship, pointer string, out *issueList) {
	if !checkText(&r.TIN, pointer, 40, true, out) {
		return
	}
	normalized, err := normalizeIdentifier(r.TIN)
	if err != nil {
		out.add(pointer, "invalid_format", reasonIdentifierFormat)
		return
	}
	r.TIN = normalized
}

func validateRelationshipLEI(r *Relationship, pointer string, pack *countrypack.Pack, out *issueList) {
	if r.LEI == "" {
		return
	}
	if !checkText(&r.LEI, pointer, 40, true, out) {
		return
	}
	normalized, err := normalizeIdentifier(r.LEI)
	if err != nil {
		out.add(pointer, "invalid_format", reasonIdentifierFormat)
		return
	}
	r.LEI = normalized
	if !matchesFormat(pack.Identity.LEI, normalized) {
		out.add(pointer, "invalid_format", "does not match the LEI format")
		return
	}
	if !countrypack.ValidLEI(normalized) {
		out.add(pointer, "invalid_checksum", "must satisfy the ISO 17442 Mod 97-10 check digits")
	}
}

func validateFinancialYearEnd(p *Profile, out *issueList) {
	if p.FinancialYearEnd == nil {
		return
	}
	value := strings.TrimSpace(*p.FinancialYearEnd)
	if len(value) == 10 {
		date, err := time.Parse(time.DateOnly, value)
		if err != nil || date.Format(time.DateOnly) != value {
			out.add(pointerFinancialYear, "invalid_date", reasonMonthAndDay)
			return
		}
		value = date.Format("01-02")
	}
	if len(value) != 5 {
		out.add(pointerFinancialYear, "invalid_date", reasonMonthAndDay)
		return
	}
	date, err := time.Parse("01-02", value)
	if err != nil || date.Format("01-02") != value {
		out.add(pointerFinancialYear, "invalid_date", reasonMonthAndDay)
		return
	}
	*p.FinancialYearEnd = value
}

func validateOrganisation(p *Profile, pack *countrypack.Pack, today string, out *issueList) {
	checkText(p.RegisteredName, "/profile/registered_name", 160, true, out)
	validateOptionalText(p.TradingName, "/profile/trading_name", 160, out)
	validateLegalForm(p, pack, out)
	validateCompanyNumber(p, pack, out)
	validateLEI(p, pack, out)
	validatePastDate(p.IncorporationDate, "/profile/incorporation_date", today, out)
}

func validateLegalForm(p *Profile, pack *countrypack.Pack, out *issueList) {
	legalOK := checkText(p.LegalForm, pointerLegalForm, 40, true, out)
	countryOK := checkText(p.IncorporationCountry, "/profile/incorporation_country", 40, true, out)
	if countryOK && !hasJurisdiction(pack, *p.IncorporationCountry) {
		out.add("/profile/incorporation_country", "unknown_code", reasonCountryCode)
		countryOK = false
	}
	if !legalOK {
		return
	}
	form, found := findLegalForm(pack, *p.LegalForm)
	if !found {
		out.add(pointerLegalForm, "unknown_code", "must be a supported legal form")
		return
	}
	if countryOK && !containsString(form.Issuers, *p.IncorporationCountry) {
		out.add(pointerLegalForm, "unsupported", "legal form is not allowed in the incorporation country")
	}
}

func validateCompanyNumber(p *Profile, pack *countrypack.Pack, out *issueList) {
	if !checkText(p.CompanyNumber, pointerCompanyNumber, 40, true, out) {
		return
	}
	normalized, err := normalizeIdentifier(*p.CompanyNumber)
	if err != nil {
		out.add(pointerCompanyNumber, "invalid_format", reasonIdentifierFormat)
		return
	}
	*p.CompanyNumber = normalized
	if !matchesFormat(pack.Identity.CompanyNumber, normalized) {
		out.add(pointerCompanyNumber, "invalid_format", "does not match the company number format")
	}
}

func validateIdentity(p *Profile, pack *countrypack.Pack, today string, out *issueList) {
	if p.Identity == nil {
		return
	}
	id := p.Identity
	kind, kindFound := validateDocumentKind(id, pack, out)
	issuerOK := validateIssuingCountry(id, pack, kind, kindFound, out)
	if !validateNationalityDocument(p, pack, kind, kindFound, out) {
		validateResidenceIdentityRule(p, id, kind, kindFound, issuerOK, out)
	}
	validateDocumentNumber(id, kind, kindFound, out)
	validateDocumentExpiry(id, kind, kindFound, today, out)
}

func validateDocumentKind(id *Identity, pack *countrypack.Pack, out *issueList) (countrypack.DocumentKind, bool) {
	if !checkText(id.DocumentKind, pointerDocumentKind, 40, true, out) {
		return countrypack.DocumentKind{}, false
	}
	kind, found := findDocumentKind(pack, *id.DocumentKind)
	if !found {
		out.add(pointerDocumentKind, "unknown_code", "must be a supported document kind")
	}
	return kind, found
}

func validateIssuingCountry(id *Identity, pack *countrypack.Pack, kind countrypack.DocumentKind, kindFound bool, out *issueList) bool {
	if !checkText(id.IssuingCountry, pointerIssuingCountry, 40, true, out) {
		return false
	}
	if !hasJurisdiction(pack, *id.IssuingCountry) {
		out.add(pointerIssuingCountry, "unknown_code", reasonCountryCode)
		return false
	}
	if kindFound && !containsString(kind.Issuers, *id.IssuingCountry) {
		out.add(pointerIssuingCountry, "not_allowed", "issuer is not allowed for this document kind")
		return false
	}
	return true
}

func validateResidenceIdentityRule(p *Profile, id *Identity, kind countrypack.DocumentKind, kindFound, issuerOK bool, out *issueList) {
	if !kindFound || !issuerOK || p.ResidenceStatus == nil || *p.ResidenceStatus != residenceNonResident {
		return
	}
	if kind.Code != "passport" || id.IssuingCountry == nil || *id.IssuingCountry != "AWAY" {
		out.add(pointerDocumentKind, "not_allowed", "non-resident individual must use an AWAY passport")
	}
}

func validateDocumentNumber(id *Identity, kind countrypack.DocumentKind, kindFound bool, out *issueList) {
	if !checkText(id.DocumentNumber, pointerDocumentNumber, 40, true, out) {
		return
	}
	normalized, err := normalizeIdentifier(*id.DocumentNumber)
	if err != nil {
		out.add(pointerDocumentNumber, "invalid_format", reasonIdentifierFormat)
		return
	}
	*id.DocumentNumber = normalized
	if kindFound && !matchesFormat(kind.Format, normalized) {
		out.add(pointerDocumentNumber, "invalid_format", "does not match the document format")
	}
}

func validateDocumentExpiry(id *Identity, kind countrypack.DocumentKind, kindFound bool, today string, out *issueList) {
	if id.DocumentExpiry == nil {
		return
	}
	if kindFound && !kind.RequiresExpiry {
		out.add("/profile/identity/document_expiry", "not_allowed", "document kind has no expiry")
		return
	}
	validateExpiryDate(id.DocumentExpiry, "/profile/identity/document_expiry", today, out)
}

func validateEvidence(p *Profile, pack *countrypack.Pack, out *issueList) {
	if p.Evidence == nil || p.Evidence.Reference == nil {
		return
	}
	if !checkText(p.Evidence.Reference, pointerEvidenceReference, 160, true, out) {
		return
	}
	if !validEvidenceToken(*p.Evidence.Reference, pack.Identity.EvidenceToken) {
		out.add(pointerEvidenceReference, "invalid_format", "must be 8 to 32 letters or digits")
	}
}

func validEvidenceToken(s string, spec countrypack.LengthSpec) bool {
	if len(s) < spec.MinLength || len(s) > spec.MaxLength {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !isLetter(c) && !isDigit(c) {
			return false
		}
	}
	return true
}

func normalizeIdentifier(s string) (string, error) {
	return countrypack.NormalizeIdentifier(s)
}

func matchesFormat(format countrypack.FormatSpec, value string) bool {
	return format.Matches(value)
}

func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

func isLetter(c byte) bool {
	return c >= 'A' && c <= 'Z'
}

// ValidateAddress checks one proposed address against the pack address formats
// and subdivisions. It is used by relocation checks that validate an address
// outside a full profile snapshot.
func ValidateAddress(a Address, pack *countrypack.Pack) []FieldIssue {
	issues := issueList{}
	seen := map[string]bool{}
	validateAddress(&a, 0, pack, seen, &issues)
	return issueSlice(issues)
}

func validateAddresses(p *Profile, pack *countrypack.Pack, out *issueList) {
	seenUse := map[string]bool{}
	for i := range p.Addresses {
		validateAddress(&p.Addresses[i], i, pack, seenUse, out)
	}
}

func validateAddress(a *Address, index int, pack *countrypack.Pack, seenUse map[string]bool, out *issueList) {
	validateAddressAt(a, fmt.Sprintf("/profile/addresses/%d", index), pack, seenUse, out)
}

func validateAddressAt(a *Address, base string, pack *countrypack.Pack, seenUse map[string]bool, out *issueList) {
	if a.DistrictCode != nil {
		validateDistrictCode(a.DistrictCode, base+"/district_code", pack, out)
	}
	validateAddressUse(a.Use, base+"/use", seenUse, out)
	checkText(a.FirstLine, base+"/first_line", 160, true, out)
	validateOptionalText(a.SecondLine, base+"/second_line", 160, out)
	checkText(a.Locality, base+"/locality", 160, true, out)
	format, subdivisions, countryOK := validateAddressCountry(a.Country, base+"/country", pack, out)
	validateAddressRegion(a.Region, base+"/region", countryOK, format, subdivisions, out)
	validateAddressPostcode(a.PostalCode, base+"/postal_code", countryOK, format, out)
}

func validateAddressUse(use *string, pointer string, seen map[string]bool, out *issueList) {
	if !checkText(use, pointer, 40, true, out) {
		return
	}
	value := *use
	if value != addressPhysical && value != addressPostal {
		out.add(pointer, "unknown_code", "must be physical or postal")
		return
	}
	if seen[value] {
		out.add(pointer, "duplicate", "only one address of each use is allowed")
		return
	}
	seen[value] = true
}

func validateAddressCountry(country *string, pointer string, pack *countrypack.Pack, out *issueList) (countrypack.AddressFormat, []countrypack.Subdivision, bool) {
	if !checkText(country, pointer, 40, true, out) {
		return countrypack.AddressFormat{}, nil, false
	}
	countryValue := *country
	if !hasJurisdiction(pack, countryValue) {
		out.add(pointer, "unknown_code", reasonCountryCode)
		return countrypack.AddressFormat{}, nil, false
	}
	format, ok := pack.AddressFormats[countryValue]
	if !ok {
		out.add(pointer, "unknown_code", "country has no address format")
		return countrypack.AddressFormat{}, nil, false
	}
	j, _ := jurisdiction(pack, countryValue)
	return format, j.Subdivisions, true
}

func validateAddressRegion(region *string, pointer string, countryOK bool, format countrypack.AddressFormat, subdivisions []countrypack.Subdivision, out *issueList) {
	if region == nil {
		return
	}
	if !checkText(region, pointer, 40, true, out) || !countryOK {
		return
	}
	if format.RequireRegion && len(subdivisions) == 0 {
		return
	}
	if len(subdivisions) > 0 && !containsSubdivision(subdivisions, *region) {
		out.add(pointer, "unknown_code", "must be a supported subdivision")
	}
}

func containsSubdivision(subdivisions []countrypack.Subdivision, code string) bool {
	for _, s := range subdivisions {
		if s.Code == code {
			return true
		}
	}
	return false
}

func validateAddressPostcode(postalCode *string, pointer string, countryOK bool, format countrypack.AddressFormat, out *issueList) {
	if postalCode == nil {
		return
	}
	if !checkText(postalCode, pointer, 40, true, out) || !countryOK {
		return
	}
	if !matchesPostcode(format.Postcode, *postalCode) {
		out.add(pointer, "invalid_format", "does not match the postal code format")
	}
}

func matchesPostcode(spec countrypack.PostcodeSpec, value string) bool {
	if spec.Length > 0 && len(value) != spec.Length {
		return false
	}
	if spec.Length == 0 && (len(value) == 0 || len(value) > spec.MaxLength) {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch spec.Kind {
		case segmentDigits:
			if !isDigit(c) {
				return false
			}
		case segmentAlnum:
			if !isLetter(c) && !isDigit(c) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func validateContact(p *Profile, pack *countrypack.Pack, out *issueList) {
	if p.Contact == nil {
		return
	}
	c := p.Contact
	normalizeContact(c)
	if c.Email != nil && checkText(c.Email, "/profile/contact/email", 160, true, out) && !validEmail(*c.Email) {
		out.add("/profile/contact/email", "invalid_format", "must be one email address with no spaces")
	}
	if c.Phone != nil && checkText(c.Phone, "/profile/contact/phone", 40, true, out) && !validPhone(*c.Phone, pack.Contact.Phone) {
		out.add("/profile/contact/phone", "invalid_format", "must match the phone format")
	}
	validateOptionalText(c.Correspondence, "/profile/contact/correspondence", 40, out)
	validateOptionalText(c.Postal, "/profile/contact/postal", 40, out)
	validateOptionalText(c.CorrespondencePreference, "/profile/contact/correspondence_preference", 40, out)
	validateOptionalText(c.PostalPreference, "/profile/contact/postal_preference", 40, out)
	if missingText(c.Language) {
		language := pack.DefaultLanguage
		c.Language = &language
		return
	}
	if checkText(c.Language, "/profile/contact/language", 40, true, out) && !hasLanguage(pack, *c.Language) {
		out.add("/profile/contact/language", "unknown_code", "must be a supported language")
	}
}

func validatePreferenceFields(p *Profile, out *issueList) {
	validateOptionalText(p.CorrespondencePreference, "/profile/correspondence_preference", 40, out)
	validateOptionalText(p.PostalPreference, "/profile/postal_preference", 40, out)
}

func validEmail(s string) bool {
	if hasControl(s) || strings.ContainsAny(s, " \t\r\n") {
		return false
	}
	if strings.Count(s, "@") != 1 {
		return false
	}
	local, domainPart, _ := strings.Cut(s, "@")
	return local != "" && domainPart != ""
}

func validPhone(s string, spec countrypack.PhoneSpec) bool {
	if !strings.HasPrefix(s, spec.Prefix) {
		return false
	}
	rest := strings.TrimPrefix(s, spec.Prefix)
	if len(rest) < spec.MinDigits || len(rest) > spec.MaxDigits {
		return false
	}
	for i := 0; i < len(rest); i++ {
		if !isDigit(rest[i]) {
			return false
		}
	}
	return true
}

func validateEconomic(p *Profile, kind, purpose string, pack *countrypack.Pack, out *issueList) {
	if kind == kindOrganisation && p.EconomicActivity != nil && !*p.EconomicActivity {
		out.add("/profile/economic_activity", "must_be_true", "organisation must be economically active")
	}
	validateSectors(p, pack, out)
	if purpose == purposeLight {
		rejectLightFinancial(p, out)
	}
	validateMoneyFields(p, pack, out)
	validateEmployeeCount(p, out)
	if p.BankReference != nil {
		validateBankReference(p.BankReference, pointerBankReference, pack, out)
	}
}

func validateSectors(p *Profile, pack *countrypack.Pack, out *issueList) {
	seen := make(map[string]bool, len(p.SecondarySectors)+1)
	check := func(code, pointer string) {
		if !checkText(&code, pointer, 40, true, out) {
			return
		}
		switch {
		case seen[code]:
			out.add(pointer, "duplicate", "sector is already listed as primary or secondary")
		case !hasSector(pack, code):
			out.add(pointer, "unknown_code", "must be an enabled sector")
		default:
			seen[code] = true
		}
	}
	if p.PrimarySector != nil {
		check(*p.PrimarySector, "/profile/primary_sector")
	}
	for i, code := range p.SecondarySectors {
		check(code, fmt.Sprintf("/profile/secondary_sectors/%d", i))
	}
}

func rejectLightFinancial(p *Profile, out *issueList) {
	if p.AnnualTurnover != nil {
		out.add("/profile/annual_turnover", "not_allowed", reasonLightPath)
	}
	if p.EmployeeCount != nil {
		out.add("/profile/employee_count", "not_allowed", reasonLightPath)
	}
	if p.ExpectedRefund != nil {
		out.add("/profile/expected_refund", "not_allowed", reasonLightPath)
	}
	if p.BankReference != nil {
		out.add(pointerBankReference, "not_allowed", reasonLightPath)
	}
}

func validateMoneyFields(p *Profile, pack *countrypack.Pack, out *issueList) {
	validateMoneyValue(p.AnnualTurnover, "/profile/annual_turnover", pack.FractionalDigits, out)
	validateMoneyValue(p.ExpectedRefund, "/profile/expected_refund", pack.FractionalDigits, out)
	validateMoneyValue(p.DeclaredNetAssets, "/profile/declared_net_assets", pack.FractionalDigits, out)
}

func validateMoneyValue(decimal *domain.Decimal, pointer string, fracDigits int, out *issueList) {
	if decimal == nil {
		return
	}
	if _, _, err := domain.ParseMoneyInput(decimal.String(), fracDigits); err != nil {
		out.add(pointer, "invalid_money", "has excess precision or is out of range for the pack")
	}
}

func validateEmployeeCount(p *Profile, out *issueList) {
	if p.EmployeeCount != nil && *p.EmployeeCount < 0 {
		out.add("/profile/employee_count", "negative", "must be a nonnegative integer")
	}
}

func validateBankReference(token *string, pointer string, pack *countrypack.Pack, out *issueList) {
	if !checkText(token, pointer, 40, true, out) {
		return
	}
	normalized, err := normalizeIdentifier(*token)
	if err != nil {
		out.add(pointer, "invalid_format", reasonIdentifierFormat)
		return
	}
	*token = normalized
	if !matchesFormat(pack.Identity.BankToken, normalized) {
		out.add(pointer, "invalid_format", "does not match the bank token format")
	}
}

func validateLEI(p *Profile, pack *countrypack.Pack, out *issueList) {
	if p.LEI == nil {
		return
	}
	if !checkText(p.LEI, pointerLEI, 40, true, out) {
		return
	}
	normalized, err := normalizeIdentifier(*p.LEI)
	if err != nil {
		out.add(pointerLEI, "invalid_format", reasonIdentifierFormat)
		return
	}
	*p.LEI = normalized
	if !matchesFormat(pack.Identity.LEI, normalized) {
		out.add(pointerLEI, "invalid_format", "does not match the LEI format")
		return
	}
	if !countrypack.ValidLEI(normalized) {
		out.add(pointerLEI, "invalid_checksum", "must satisfy the ISO 17442 Mod 97-10 check digits")
	}
}

// A configured document rule takes precedence over the legacy residence default.
func validateNationalityDocument(p *Profile, pack *countrypack.Pack, kind countrypack.DocumentKind, known bool, out *issueList) bool {
	if p.Subtype == nil || !known {
		return false
	}
	sub, _ := pack.FindSubtype(*p.Subtype)
	if len(sub.DocumentKinds) == 0 {
		return false
	}
	// A partial draft may still select any kind allowed for at least one nationality.
	if p.Nationality == nil {
		for _, allowed := range sub.DocumentKinds {
			if slices.Contains(allowed, kind.Code) {
				return true
			}
		}
		out.add(pointerDocumentKind, "not_allowed", "document kind refused by rule "+sub.Code)
	} else {
		allowed, found := sub.DocumentKinds[*p.Nationality]
		if found && !slices.Contains(allowed, kind.Code) {
			out.add(pointerDocumentKind, "not_allowed", "document kind refused by rule "+sub.Code+"."+*p.Nationality)
		}
	}
	return true
}

const (
	pointerMaritalStatus = "/profile/marital_status"
	pointerSpouseName    = "/profile/spouse_name"
	pointerSpouseTIN     = "/profile/spouse_tin"
)

func invalidSpouseTIN() FieldIssue {
	return FieldIssue{Pointer: pointerSpouseTIN, Reason: "invalid_tin", Detail: "provide a valid individual TIN"}
}

func validateMaritalDetails(p *Profile, pack *countrypack.Pack, out *issueList) {
	if _, ok := pack.FindMaritalStatus(p.MaritalStatus); p.MaritalStatus != nil && !ok {
		out.add(pointerMaritalStatus, "unknown_code", "unsupported marital status")
	}
	checkText(p.SpouseName, pointerSpouseName, 160, true, out)
	if p.SpouseTIN != nil && !pack.TINRule().ValidTIN(*p.SpouseTIN) {
		*out = append(*out, invalidSpouseTIN())
	}
}
