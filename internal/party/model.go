// Package party captures individual and organisation draft applications with
// scoped ownership, validation against the country pack, shared history,
// optimistic revision checking and retry receipts.
package party

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// State is the lifecycle state of a captured draft.
type State string

// StateDraft is the only lifecycle state in R3: drafts can be saved and
// revised but are not submitted or decided.
const StateDraft State = "draft"

const (
	stateSubmitted = "submitted"
	stateHeld      = "held"
	stateCompleted = "completed"
)

// PurposeProgramme is an evidence draft for a taxpayer programme.
const PurposeProgramme = "programme"

// StateProgramme locks an evidence draft during review and after approval.
const StateProgramme State = "programme"

const (
	kindIndividual       = "individual"
	kindOrganisation     = "organisation"
	purposeFull          = "full"
	purposeLight         = "light"
	residenceResident    = "resident"
	residenceNonResident = "non_resident"
	countryHome          = "HOME"
	addressPhysical      = "physical"
	addressPostal        = "postal"
	segmentDigits        = "digits"
	segmentLetters       = "letters"
	segmentAlnum         = "alnum"
	sourceSelfService    = "self_service"
	sourceAssisted       = "assisted"
)

// FieldIssue is one validation or completeness finding. Pointer is a JSON
// Pointer into the draft request or response.
type FieldIssue struct {
	Pointer string `json:"pointer"`
	Reason  string `json:"reason"`
	Detail  string `json:"detail"`
}

// ValidationError carries one or more field issues and maps to HTTP 422.
type ValidationError struct {
	Issues []FieldIssue
}

// Error implements the error interface.
func (e *ValidationError) Error() string {
	return "validation failed"
}

type issueList []FieldIssue

func (l *issueList) add(pointer, reason, detail string) {
	*l = append(*l, FieldIssue{Pointer: pointer, Reason: reason, Detail: detail})
}

// Identity is an individual's primary identity document.
type Identity struct {
	DocumentKind   *string `json:"document_kind,omitempty"`
	IssuingCountry *string `json:"issuing_country,omitempty"`
	DocumentNumber *string `json:"document_number,omitempty"`
	DocumentExpiry *string `json:"document_expiry,omitempty"`
}

// Evidence holds the synthetic proof token for the primary evidence kind.
type Evidence struct {
	Reference *string `json:"reference,omitempty"`
}

// GeoPoint is an optional geographic coordinate attached to an address.
type GeoPoint struct {
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
}

// Address is one physical or postal address in a snapshot.
type Address struct {
	DistrictCode *string   `json:"district_code,omitempty"`
	Use          *string   `json:"use,omitempty"`
	FirstLine    *string   `json:"first_line,omitempty"`
	SecondLine   *string   `json:"second_line,omitempty"`
	Locality     *string   `json:"locality,omitempty"`
	Region       *string   `json:"region,omitempty"`
	PostalCode   *string   `json:"postal_code,omitempty"`
	Country      *string   `json:"country,omitempty"`
	GeoPoint     *GeoPoint `json:"geo_point,omitempty"`
}

// Branch is one physical operating outlet recorded under the party's single
// TIN. The branch keeps its own address, pack district, location, activity,
// contact and optional tax type reference.
type Branch struct {
	Reference             string   `json:"reference,omitempty"`
	Name                  string   `json:"name,omitempty"`
	EstablishmentCategory *string  `json:"establishment_category,omitempty"`
	Main                  bool     `json:"main"`
	OpeningDate           string   `json:"opening_date,omitempty"`
	ClosingDate           string   `json:"closing_date,omitempty"`
	ClosingReason         string   `json:"closing_reason,omitempty"`
	ReopeningReason       string   `json:"reopening_reason,omitempty"`
	Address               *Address `json:"address,omitempty"`
	District              *string  `json:"district,omitempty"`
	Location              *string  `json:"location,omitempty"`
	Activity              *string  `json:"activity,omitempty"`
	Contact               *Contact `json:"contact,omitempty"`
	TypeReference         *string  `json:"type_reference,omitempty"`
}

// TaxResidency is one dated foreign tax residency with its TIN. EffectiveStart
// is an inclusive day and EffectiveEnd an exclusive day; an empty end is open.
type TaxResidency struct {
	Country        string `json:"country"`
	TIN            string `json:"tin"`
	EffectiveStart string `json:"effective_start"`
	EffectiveEnd   string `json:"effective_end,omitempty"`
}

// Relationship is one dated head office, parent, subsidiary or VAT group link
// recorded on an approved profile revision. A foreign counterparty keeps its
// pack jurisdiction, identifier and optional LEI without creating a local
// taxpayer.
type Relationship struct {
	Kind             string `json:"kind"`
	Country          string `json:"country"`
	TIN              string `json:"tin"`
	LEI              string `json:"lei,omitempty"`
	EffectiveStart   string `json:"effective_start"`
	EffectiveEnd     string `json:"effective_end,omitempty"`
	OwnershipPercent string `json:"ownership_percent,omitempty"`
}

// Contact holds the primary contact channel, language and delivery
// preferences.
type Contact struct {
	Email                    *string `json:"email,omitempty"`
	Phone                    *string `json:"phone,omitempty"`
	Language                 *string `json:"language,omitempty"`
	Correspondence           *string `json:"correspondence,omitempty"`
	Postal                   *string `json:"postal,omitempty"`
	CorrespondencePreference *string `json:"correspondence_preference,omitempty"`
	PostalPreference         *string `json:"postal_preference,omitempty"`
}

// Profile is the stored proposed party snapshot. Money fields use the exact
// decimal type so values survive storage and JSON without floating point.
type Profile struct {
	// SimplifiedVATOnly comes from the original registration, never from editable fields.
	SimplifiedVATOnly bool `json:"-"`

	eidHash         string           `json:"-"`
	Gender          *string          `json:"gender,omitempty"`
	VitalStatus     *string          `json:"vital_status,omitempty"`
	DeclaredSize    *string          `json:"declared_size,omitempty"`
	ownership       []OwnershipParty `json:"-"`
	OwnershipCipher []byte           `json:"-"`

	GivenNames               *string         `json:"given_names,omitempty"`
	MaritalStatus            *string         `json:"marital_status,omitempty"`
	SpouseName               *string         `json:"spouse_name,omitempty"`
	SpouseTIN                *string         `json:"spouse_tin,omitempty"`
	FamilyName               *string         `json:"family_name,omitempty"`
	TradeNumber              *string         `json:"trade_number,omitempty"`
	BirthDate                *string         `json:"birth_date,omitempty"`
	Nationality              *string         `json:"nationality,omitempty"`
	ArrivalDate              *string         `json:"arrival_date,omitempty"`
	RegisteredName           *string         `json:"registered_name,omitempty"`
	TradingName              *string         `json:"trading_name,omitempty"`
	TradingNames             []string        `json:"trading_names,omitempty"`
	Branches                 []Branch        `json:"branches,omitempty"`
	Relationships            []Relationship  `json:"relationships,omitempty"`
	TaxResidencies           []TaxResidency  `json:"tax_residencies,omitempty"`
	CRSClassification        *string         `json:"crs_classification,omitempty"`
	LegalForm                *string         `json:"legal_form,omitempty"`
	IncorporationCountry     *string         `json:"incorporation_country,omitempty"`
	CompanyNumber            *string         `json:"company_number,omitempty"`
	IncorporationDate        *string         `json:"incorporation_date,omitempty"`
	ResidenceStatus          *string         `json:"residence_status,omitempty"`
	ResidenceCountry         *string         `json:"residence_country,omitempty"`
	Identity                 *Identity       `json:"identity,omitempty"`
	Evidence                 *Evidence       `json:"evidence,omitempty"`
	Addresses                []Address       `json:"addresses,omitempty"`
	Contact                  *Contact        `json:"contact,omitempty"`
	EconomicActivity         *bool           `json:"economic_activity,omitempty"`
	PrimarySector            *string         `json:"primary_sector,omitempty"`
	SecondarySectors         []string        `json:"secondary_sectors,omitempty"`
	AnnualTurnover           *domain.Decimal `json:"annual_turnover,omitempty"`
	EmployeeCount            *int            `json:"employee_count,omitempty"`
	ImportIntent             *bool           `json:"import_intent,omitempty"`
	ExportIntent             *bool           `json:"export_intent,omitempty"`
	ExpectedRefund           *domain.Decimal `json:"expected_refund,omitempty"`
	DeclaredNetAssets        *domain.Decimal `json:"declared_net_assets,omitempty"`
	InformalActivity         *bool           `json:"informal_activity,omitempty"`
	DigitalVAT               *DigitalVAT     `json:"digital_vat,omitempty"`
	BankReference            *string         `json:"bank_reference,omitempty"`
	LEI                      *string         `json:"lei,omitempty"`
	FinancialYearEnd         *string         `json:"financial_year_end,omitempty"`
	Subtype                  *string         `json:"subtype,omitempty"`
	AccreditationNumber      *string         `json:"accreditation_number,omitempty"`
	AccreditationValidFrom   *string         `json:"accreditation_valid_from,omitempty"`
	AccreditationValidUntil  *string         `json:"accreditation_valid_until,omitempty"`
	ExemptionScope           *string         `json:"exemption_scope,omitempty"`
	Trustee                  *string         `json:"trustee,omitempty"`
	Beneficiary              *string         `json:"beneficiary,omitempty"`
	CorrespondencePreference *string         `json:"correspondence_preference,omitempty"`
	PostalPreference         *string         `json:"postal_preference,omitempty"`
}

// profileInput is the JSON request shape before money strings are parsed into
// exact decimals, so an invalid amount becomes a field issue rather than a
// malformed-body rejection.
type profileInput struct {
	Gender       *string          `json:"gender"`
	VitalStatus  *string          `json:"vital_status"`
	DeclaredSize *string          `json:"declared_size"`
	Ownership    []OwnershipParty `json:"ownership"`

	GivenNames               *string        `json:"given_names"`
	MaritalStatus            *string        `json:"marital_status"`
	SpouseName               *string        `json:"spouse_name"`
	SpouseTIN                *string        `json:"spouse_tin"`
	FamilyName               *string        `json:"family_name"`
	TradeNumber              *string        `json:"trade_number,omitempty"`
	BirthDate                *string        `json:"birth_date"`
	Nationality              *string        `json:"nationality"`
	ArrivalDate              *string        `json:"arrival_date"`
	RegisteredName           *string        `json:"registered_name"`
	TradingName              *string        `json:"trading_name"`
	TradingNames             []string       `json:"trading_names"`
	Branches                 []Branch       `json:"branches"`
	Relationships            []Relationship `json:"relationships"`
	TaxResidencies           []TaxResidency `json:"tax_residencies"`
	CRSClassification        *string        `json:"crs_classification"`
	LegalForm                *string        `json:"legal_form"`
	IncorporationCountry     *string        `json:"incorporation_country"`
	CompanyNumber            *string        `json:"company_number"`
	IncorporationDate        *string        `json:"incorporation_date"`
	ResidenceStatus          *string        `json:"residence_status"`
	ResidenceCountry         *string        `json:"residence_country"`
	Identity                 *Identity      `json:"identity"`
	Evidence                 *Evidence      `json:"evidence"`
	Addresses                []Address      `json:"addresses"`
	Contact                  *Contact       `json:"contact"`
	EconomicActivity         *bool          `json:"economic_activity"`
	PrimarySector            *string        `json:"primary_sector"`
	SecondarySectors         []string       `json:"secondary_sectors"`
	AnnualTurnover           *string        `json:"annual_turnover"`
	EmployeeCount            *int           `json:"employee_count"`
	ImportIntent             *bool          `json:"import_intent"`
	ExportIntent             *bool          `json:"export_intent"`
	ExpectedRefund           *string        `json:"expected_refund"`
	DeclaredNetAssets        *string        `json:"declared_net_assets"`
	InformalActivity         *bool          `json:"informal_activity"`
	DigitalVAT               *DigitalVAT    `json:"digital_vat"`
	BankReference            *string        `json:"bank_reference"`
	LEI                      *string        `json:"lei"`
	FinancialYearEnd         *string        `json:"financial_year_end"`
	Subtype                  *string        `json:"subtype"`
	AccreditationNumber      *string        `json:"accreditation_number"`
	AccreditationValidFrom   *string        `json:"accreditation_valid_from"`
	AccreditationValidUntil  *string        `json:"accreditation_valid_until"`
	ExemptionScope           *string        `json:"exemption_scope"`
	Trustee                  *string        `json:"trustee"`
	Beneficiary              *string        `json:"beneficiary"`
	CorrespondencePreference *string        `json:"correspondence_preference"`
	PostalPreference         *string        `json:"postal_preference"`
}

func (in *profileInput) toProfile(pack *countrypack.Pack, out *issueList) Profile {
	p := Profile{
		ownership:                in.Ownership,
		DeclaredSize:             in.DeclaredSize,
		GivenNames:               in.GivenNames,
		MaritalStatus:            in.MaritalStatus,
		SpouseName:               in.SpouseName,
		SpouseTIN:                in.SpouseTIN,
		FamilyName:               in.FamilyName,
		TradeNumber:              in.TradeNumber,
		BirthDate:                in.BirthDate,
		Gender:                   in.Gender,
		VitalStatus:              in.VitalStatus,
		Nationality:              in.Nationality,
		ArrivalDate:              in.ArrivalDate,
		RegisteredName:           in.RegisteredName,
		TradingName:              in.TradingName,
		TradingNames:             in.TradingNames,
		Branches:                 in.Branches,
		Relationships:            in.Relationships,
		TaxResidencies:           in.TaxResidencies,
		CRSClassification:        in.CRSClassification,
		LegalForm:                in.LegalForm,
		IncorporationCountry:     in.IncorporationCountry,
		CompanyNumber:            in.CompanyNumber,
		IncorporationDate:        in.IncorporationDate,
		ResidenceStatus:          in.ResidenceStatus,
		ResidenceCountry:         in.ResidenceCountry,
		Identity:                 in.Identity,
		Evidence:                 in.Evidence,
		Addresses:                in.Addresses,
		Contact:                  in.Contact,
		EconomicActivity:         in.EconomicActivity,
		PrimarySector:            in.PrimarySector,
		SecondarySectors:         in.SecondarySectors,
		EmployeeCount:            in.EmployeeCount,
		ImportIntent:             in.ImportIntent,
		ExportIntent:             in.ExportIntent,
		InformalActivity:         in.InformalActivity,
		DigitalVAT:               in.DigitalVAT,
		BankReference:            in.BankReference,
		LEI:                      in.LEI,
		FinancialYearEnd:         in.FinancialYearEnd,
		Subtype:                  in.Subtype,
		AccreditationNumber:      in.AccreditationNumber,
		AccreditationValidFrom:   in.AccreditationValidFrom,
		AccreditationValidUntil:  in.AccreditationValidUntil,
		ExemptionScope:           in.ExemptionScope,
		Trustee:                  in.Trustee,
		Beneficiary:              in.Beneficiary,
		CorrespondencePreference: in.CorrespondencePreference,
		PostalPreference:         in.PostalPreference,
	}
	p.AnnualTurnover = parseMoneyInput(in.AnnualTurnover, "/profile/annual_turnover", pack.FractionalDigits, out)
	p.ExpectedRefund = parseMoneyInput(in.ExpectedRefund, "/profile/expected_refund", pack.FractionalDigits, out)
	p.DeclaredNetAssets = parseMoneyInput(in.DeclaredNetAssets, "/profile/declared_net_assets", pack.FractionalDigits, out)
	return p
}

// ParseProfile decodes raw profile JSON into a Profile, parsing money fields
// as strings so invalid amounts become field issues rather than decode errors.
func ParseProfile(raw json.RawMessage, pack *countrypack.Pack) (Profile, []FieldIssue) {
	issues := issueList{}
	var in profileInput
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		issues.add("/profile", "invalid", "profile must be a JSON object with known fields")
		return Profile{}, issueSlice(issues)
	}
	return in.toProfile(pack, &issues), issueSlice(issues)
}

// ValidateProfile checks a profile against the pack and returns every field
// issue. It may normalise stored values such as document numbers in place.
func ValidateProfile(kind, purpose string, p *Profile, pack *countrypack.Pack, today string) []FieldIssue {
	issues := issueList{}
	validateProfile(kind, purpose, p, pack, today, &issues)
	return issueSlice(issues)
}

func parseMoneyInput(raw *string, pointer string, fracDigits int, out *issueList) *domain.Decimal {
	if raw == nil {
		return nil
	}
	parsed, _, err := domain.ParseMoneyInput(*raw, fracDigits)
	if err != nil {
		out.add(pointer, "invalid_money", fmt.Sprintf(
			"must fit in minor units and have at most 14 whole digits and %d fractional digits without a sign", fracDigits))
		return nil
	}
	return &parsed
}

func validateProfile(kind, purpose string, p *Profile, pack *countrypack.Pack, now string, out *issueList) {
	switch kind {
	case kindIndividual:
		if p.ownership != nil || len(p.OwnershipCipher) > 0 {
			out.add("/profile/ownership", "not_allowed", "only organisations may declare ownership")
		}
		rejectOrganisationFields(p, out)
	case kindOrganisation:
		rejectIndividualFields(p, out)
	}
	if !p.VerifiedEID() {
		rejectField(p.VitalStatus, pointerVitalStatus, "unverified profile", out)
	} else {
		checkText(p.Gender, pointerGender, 40, true, out)
		checkText(p.VitalStatus, pointerVitalStatus, 40, true, out)
	}
	validateResidence(p, pack, out)
	switch kind {
	case kindIndividual:
		validateIndividual(p, pack, now, out)
		if !p.VerifiedEID() && p.Gender != nil && !slices.Contains(pack.Similarity.GenderCodes, *p.Gender) {
			out.add(pointerGender, "unknown_code", "unknown gender code")
		}
		validateIdentity(p, pack, now, out)
	case kindOrganisation:
		validateOrganisation(p, pack, now, out)
		validateTradeNumber(p, pack.Similarity, out)
	}
	validateEvidence(p, pack, out)
	validateAddresses(p, pack, out)
	if p.DeclaredSize != nil && !countrypack.ValidDeclaredSize(*p.DeclaredSize) {
		out.add("/profile/declared_size", "unknown_code", "unknown declared size")
	}
	validateContact(p, pack, out)
	validatePreferenceFields(p, out)
	validateFinancialYearEnd(p, out)
	validateSubtype(p, kind, pack, out)
	validateAccreditation(p, pack, out)
	validateTrustRoles(p, kind, out)
	validateTradingNames(p, out)
	validateBranches(p, pack, out)
	validateEstablishments(p.Branches, purpose, pack, out)
	validateRelationships(p, pack, out)
	validateTaxResidencies(p, pack, out)
	validateCRSClassification(p, kind, pack, out)
	validateEconomic(p, kind, ValidationPurpose(purpose), pack, out)
	validateDigitalVAT(p, kind, ValidationPurpose(purpose), pack, out)
}

func rejectOrganisationFields(p *Profile, out *issueList) {
	rejectField(p.TradeNumber, pointerTradeNumber, "individual", out)
	rejectField(p.RegisteredName, "/profile/registered_name", "individual", out)
	rejectField(p.TradingName, "/profile/trading_name", "individual", out)
	rejectField(p.LegalForm, "/profile/legal_form", "individual", out)
	rejectField(p.IncorporationCountry, "/profile/incorporation_country", "individual", out)
	rejectField(p.CompanyNumber, "/profile/company_number", "individual", out)
	rejectField(p.IncorporationDate, "/profile/incorporation_date", "individual", out)
	rejectField(p.LEI, pointerLEI, "individual", out)
	rejectField(p.Trustee, "/profile/trustee", "individual", out)
	rejectField(p.Beneficiary, "/profile/beneficiary", "individual", out)
}

func rejectIndividualFields(p *Profile, out *issueList) {
	rejectField(p.Gender, pointerGender, "organisation", out)
	rejectField(p.MaritalStatus, pointerMaritalStatus, "organisation", out)
	rejectField(p.SpouseName, pointerSpouseName, "organisation", out)
	rejectField(p.SpouseTIN, pointerSpouseTIN, "organisation", out)
	rejectField(p.GivenNames, pointerGivenNames, "organisation", out)
	rejectField(p.FamilyName, pointerFamilyName, "organisation", out)
	rejectField(p.BirthDate, pointerBirthDate, "organisation", out)
	rejectField(p.ArrivalDate, pointerArrivalDate, "organisation", out)
	rejectField(p.Nationality, pointerNationality, "organisation", out)
	if p.Identity != nil {
		out.add("/profile/identity", "not_allowed", "identity document is not valid for an organisation")
	}
}

func rejectField(field *string, pointer, kind string, out *issueList) {
	if field != nil {
		out.add(pointer, "not_allowed", "field is not valid for an "+kind)
	}
}

func changedProfileFields(oldProfile, newProfile Profile) []string {
	oldMap := profileFieldMap(oldProfile)
	newMap := profileFieldMap(newProfile)
	keys := make(map[string]struct{}, len(oldMap)+len(newMap))
	for k := range oldMap {
		keys[k] = struct{}{}
	}
	for k := range newMap {
		keys[k] = struct{}{}
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	changed := make([]string, 0)
	for _, k := range sorted {
		if string(oldMap[k]) != string(newMap[k]) {
			changed = append(changed, k)
		}
	}
	return changed
}

func profileFieldMap(p Profile) map[string]json.RawMessage {
	data, _ := p.StoredJSON()
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(data, &fields)
	return fields
}

// RevisedOffice keeps existing party bindings and previously submitted
// applications in their assigned office, including reopened corrections.
func (d Draft) RevisedOffice(pack *countrypack.Pack, profile Profile, changed []string) (string, []string) {
	if d.Source != sourceSelfService || d.State != string(StateDraft) || d.SubmittedAt != nil || d.SubjectParty != "" {
		return d.Office, changed
	}
	facts := profile.RoutingFacts(pack, d.Kind)
	if d.Profile.RoutingFacts(pack, d.Kind) == facts {
		return d.Office, changed
	}
	office := pack.RouteApplication(facts, "").Office
	if office != d.Office {
		changed = append(changed, "office")
	}
	return office, changed
}

func physicalAddress(profile Profile) *Address {
	for i, a := range profile.Addresses {
		if a.Use != nil && *a.Use == addressPhysical {
			return &profile.Addresses[i]
		}
	}
	return nil
}

// RoutingFacts uses the first physical address. Explicit codes take precedence
// over polygon lookup when an address also carries coordinates.
func (p Profile) RoutingFacts(pack *countrypack.Pack, kind string) countrypack.RoutingFacts {
	f := countrypack.RoutingFacts{PartyKind: kind, DeclaredSize: profileString(p.DeclaredSize)}
	address := physicalAddress(p)
	if address == nil {
		return f
	}
	f.Region = profileString(address.Region)
	f.DistrictCode = profileString(address.DistrictCode)
	if f.DistrictCode == "" && address.GeoPoint != nil {
		if district, found := pack.DistrictForPoint(countrypack.Point(*address.GeoPoint)); found {
			f.DistrictCode = district.Code
		}
	}
	return f
}

func draftOffice(pack *countrypack.Pack, profile Profile, kind, source, makerOffice string) string {
	// The maker must be able to finish capture before routing at submission.
	if source == sourceAssisted {
		return makerOffice
	}
	return pack.RouteApplication(profile.RoutingFacts(pack, kind), "").Office
}

func hasJurisdiction(pack *countrypack.Pack, code string) bool {
	for _, j := range pack.Jurisdictions {
		if j.Code == code {
			return true
		}
	}
	return false
}

func jurisdiction(pack *countrypack.Pack, code string) (countrypack.Jurisdiction, bool) {
	for _, j := range pack.Jurisdictions {
		if j.Code == code {
			return j, true
		}
	}
	return countrypack.Jurisdiction{}, false
}

func findDocumentKind(pack *countrypack.Pack, code string) (countrypack.DocumentKind, bool) {
	for _, d := range pack.Identity.DocumentKinds {
		if d.Code == code {
			return d, true
		}
	}
	return countrypack.DocumentKind{}, false
}

func findLegalForm(pack *countrypack.Pack, code string) (countrypack.LegalForm, bool) {
	for _, f := range pack.LegalForms {
		if f.Code == code {
			return f, true
		}
	}
	return countrypack.LegalForm{}, false
}

func hasSector(pack *countrypack.Pack, code string) bool {
	for _, s := range pack.Sectors {
		if s.Code == code {
			return true
		}
	}
	return false
}

func hasLanguage(pack *countrypack.Pack, code string) bool {
	for _, l := range pack.Languages {
		if l.Code == code {
			return true
		}
	}
	return false
}

func hasOffice(pack *countrypack.Pack, code string) bool {
	for _, o := range pack.Offices {
		if o.Code == code {
			return true
		}
	}
	return false
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func missingText(s *string) bool {
	return s == nil || strings.TrimSpace(*s) == ""
}
