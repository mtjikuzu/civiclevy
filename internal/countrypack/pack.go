package countrypack

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"path"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack/celguard"
)

// SeniorReviewRules sets justification lengths and dual sign-off by application purpose.
type SeniorReviewRules struct {
	Minimum     int             `json:"minimum"`
	Maximum     int             `json:"maximum"`
	DualSignOff map[string]bool `json:"dualSignOff"`
}

// Pack is one validated, immutable country pack. It carries every setting from
// section 4 so later decisions can record the edition and evaluate rules.
type Pack struct {
	SeniorReview      SeniorReviewRules           `json:"seniorReview"`
	ApprovalSchedules map[string]ApprovalSchedule `json:"approvalSchedules,omitempty"`
	Evidence          EvidenceRules               `json:"evidence"`
	Filing            FilingPolicy                `json:"filing"`
	Accounting        AccountingPolicy            `json:"accounting"`
	RegistryAccess    RegistryAccess              `json:"registryAccess"`
	AccountBinding    struct {
		Maximum       int `json:"maximum"`
		WindowMinutes int `json:"windowMinutes"`
		CodeMinutes   int `json:"codeMinutes"`
	} `json:"accountBinding"`
	QualityRecordCap   int `json:"qualityRecordCap"`
	ApplicationCreates struct {
		Maximum       int `json:"maximum"`
		WindowMinutes int `json:"windowMinutes"`
	} `json:"applicationCreates"`

	Name       string            `json:"name"`
	Edition    string            `json:"edition"`
	ValidFrom  string            `json:"validFrom"`
	ValidUntil string            `json:"validUntil"`
	Timezone   string            `json:"timezone"`
	Calendar   StatutoryCalendar `json:"calendar"`

	Currency         string                  `json:"currency"`
	FractionalDigits int                     `json:"fractionalDigits"`
	Rounding         string                  `json:"rounding"`
	DefaultLanguage  string                  `json:"defaultLanguage"`
	Languages        []Language              `json:"languages"`
	NoticeDelivery   NoticeDeliveryPolicy    `json:"noticeDelivery"`
	Notices          map[string]NoticeFamily `json:"notices"`

	Jurisdictions     []Jurisdiction `json:"jurisdictions"`
	Offices           []Office       `json:"offices"`
	Routing           Routing        `json:"routing"`
	Districts         []District     `json:"districts,omitempty"`
	Roles             []Role         `json:"roles"`
	RelationshipKinds []string       `json:"relationshipKinds,omitempty"`

	// Permissions maps operations to role codes. Missing operations grant nothing.
	Permissions map[string][]string `json:"permissions,omitempty"`

	Identity                       Identity                 `json:"identity"`
	LegalForms                     []LegalForm              `json:"legalForms"`
	OwnershipByForm                map[string]OwnershipRule `json:"ownershipByForm"`
	LegalFormTransitions           []LegalFormTransition    `json:"legalFormTransitions,omitempty"`
	DigitalVATDomesticRequirements []string                 `json:"digitalVatDomesticRequirements"`
	MaritalStatuses                []MaritalStatus          `json:"maritalStatuses"`
	MinimumAge                     int                      `json:"minimumAge"`
	AgeBandStarts                  []int                    `json:"ageBandStarts"`
	MaximumPlausibleAge            int                      `json:"maximumPlausibleAge"`
	RequireSubtype                 map[string]bool          `json:"requireSubtype,omitempty"`
	Subtypes                       []Subtype                `json:"subtypes,omitempty"`
	Accreditations                 []AccreditationPolicy    `json:"accreditations,omitempty"`
	Sectors                        []Sector                 `json:"sectors"`

	Programmes map[string]ProgrammePolicy `json:"programmes,omitempty"`

	AddressFormats map[string]AddressFormat `json:"addressFormats"`

	Contact Contact `json:"contact"`

	EmergencyContactChanges EmergencyContactChanges `json:"emergencyContactChanges,omitempty"`

	LegalReferralFields []string             `json:"legalReferralFields,omitempty"`
	ProfileChangeTiers  ProfileChangeTiers   `json:"profileChangeTiers"`
	ProfileFollowUp     ProfileFollowUpRules `json:"profileFollowUp,omitempty"`

	TIN TIN `json:"tin"`

	Similarity     SimilarityRules `json:"similarity"`
	NameComparison NameComparison  `json:"nameComparison"`

	Pass Pass `json:"pass"`

	SecondaryIdentifiers map[string]SecondaryKind `json:"secondaryIdentifiers,omitempty"`
	CustomsHoldSeconds   int                      `json:"customsHoldSeconds"`
	CustomsTraderCodes   CustomsTraderCodes       `json:"customsTraderCodes,omitempty"`

	PhysicalArchive PhysicalArchive `json:"physicalArchive,omitempty"`

	Scheduling Scheduling `json:"scheduling"`

	Suspension Suspension `json:"suspension"`

	Deregistration Deregistration `json:"deregistration"`

	Taxes Taxes `json:"taxes"`

	Sizes Sizes `json:"sizes"`

	ServiceGroups ServiceGroups `json:"serviceGroups"`

	Checks Checks `json:"checks"`

	Risk Risk `json:"risk"`

	Delivery Delivery `json:"delivery"`

	Grants []Grant `json:"grants"`

	ResidencyCountries      []string `json:"residencyCountries"`
	EstablishmentCategories []string `json:"establishmentCategories,omitempty"`
	CRSClassifications      []string `json:"crsClassifications,omitempty"`

	Mandates Mandates `json:"mandates"`

	ControllingPersons ControllingPersons `json:"controllingPersons"`

	PublicLookup PublicLookup `json:"publicLookup"`

	Lifecycle Lifecycle `json:"lifecycle"`

	Processing Processing `json:"processing"`

	Discovery Discovery `json:"discovery"`

	Compulsory CompulsoryPolicy `json:"compulsory"`

	Credential CredentialPolicy `json:"credential"`

	Inputs []celguard.Input `json:"inputs,omitempty"`
	Guards []celguard.Guard `json:"guards,omitempty"`
}

// Load parses and validates a pack. A pack that fails validation returns an
// error naming the offending setting without exposing its value. c supplies
// the instant used to check that the edition is active. Form definition files
// named by the pack are read from the embedded packs directory.
func Load(data []byte, c clock.Clock) (*Pack, error) {
	return loadPack(data, packsFS, "packs", c)
}

// LoadWithFS parses and validates a pack file from fsys at filePath. Relative
// form definition paths in the pack resolve from filePath's directory.
func LoadWithFS(fsys fs.FS, filePath string, c clock.Clock) (*Pack, error) {
	if fsys == nil {
		return nil, fmt.Errorf("pack: missing file system")
	}
	data, err := fs.ReadFile(fsys, filePath)
	if err != nil {
		return nil, fmt.Errorf("pack: read settings: %w", err)
	}
	return loadPack(data, fsys, path.Dir(filePath), c)
}

func loadPack(data []byte, fsys fs.FS, baseDir string, c clock.Clock) (*Pack, error) {
	if c == nil {
		c = clock.RealClock{}
	}

	p, err := parsePack(data, fsys, baseDir)
	if err != nil {
		return nil, err
	}
	if err := p.validate(c.Now()); err != nil {
		return nil, err
	}

	return p.compile()
}

// parsePack decodes a pack and reads its form definitions. It does not
// validate or compile guards so callers can cache a validated template.
func parsePack(data []byte, fsys fs.FS, baseDir string) (*Pack, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	var p Pack
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("pack: invalid settings: %w", err)
	}
	if err := checkTrailingJSON(dec); err != nil {
		return nil, fmt.Errorf("pack: invalid settings: %w", err)
	}

	if err := p.loadDefinitions(fsys, baseDir); err != nil {
		return nil, err
	}

	p.shareCalendar()
	return &p, nil
}

// compile builds the CEL guards for a validated pack.
func (p *Pack) compile() (*Pack, error) {
	guards, err := celguard.Compile(p.Inputs, p.Guards)
	if err != nil {
		return nil, fmt.Errorf("pack %s: %w", p.Name, err)
	}
	p.Guards = guards
	return p, nil
}

// checkTrailingJSON rejects content after the first JSON value.
func checkTrailingJSON(dec *json.Decoder) error {
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return fmt.Errorf("multiple JSON values")
		}
		return err
	}
	return nil
}

// SuspensionReason returns the configured reason-coded suspension policy for
// code. The second result is false when the reason is not configured.
func (p *Pack) SuspensionReason(code string) (SuspensionReason, bool) {
	if p == nil {
		return SuspensionReason{}, false
	}
	for _, reason := range p.Suspension.Reasons {
		if reason.Code == code {
			return reason, true
		}
	}
	return SuspensionReason{}, false
}

// Choice is a safe catalogue entry exposed to self-service.
type Choice struct {
	Code  string `json:"code"`
	Label string `json:"label"`
}

// DocumentChoice is a safe identity document entry exposed to self-service.
type DocumentChoice struct {
	Code           string   `json:"code"`
	Label          string   `json:"label"`
	Issuers        []string `json:"issuers"`
	RequiresExpiry bool     `json:"requiresExpiry"`
}

// PublicChoices is the safe, public subset of a pack. It never carries private
// rule details such as weights, thresholds, grants or routing.
type PublicChoices struct {
	Name              string           `json:"name"`
	Edition           string           `json:"edition"`
	ValidFrom         string           `json:"validFrom"`
	ValidUntil        string           `json:"validUntil"`
	DefaultLanguage   string           `json:"defaultLanguage"`
	Languages         []Choice         `json:"languages"`
	PartyKinds        []Choice         `json:"partyKinds"`
	ResidenceStatuses []Choice         `json:"residenceStatuses"`
	LegalForms        []Choice         `json:"legalForms"`
	Sectors           []Choice         `json:"sectors"`
	DocumentKinds     []DocumentChoice `json:"documentKinds"`
	TaxTypes          []Choice         `json:"taxTypes"`
}

// EmergencyContactChangesEnabled reports whether the pack permits verified
// emergency phone and email updates while another maintenance request is
// open. An absent or defaulted option is disabled.
func (p *Pack) EmergencyContactChangesEnabled() bool {
	return p != nil && p.EmergencyContactChanges.Enabled
}

// CustomsTraderCodesEnabled reports whether the pack enables separate customs
// trader codes. An absent or disabled setting keeps the permanent TIN as the
// default Trader ID.
func (p *Pack) CustomsTraderCodesEnabled() bool {
	return p != nil && p.CustomsTraderCodes.Enabled
}

// PhysicalArchiveEnabled reports whether the pack enables optional paper archive
// barcode receipt tracking on transfer history. An absent or disabled setting
// denies archive receipt recording without affecting the digital handover.
func (p *Pack) PhysicalArchiveEnabled() bool {
	return p != nil && p.PhysicalArchive.Enabled
}

// HasRelationshipKind reports whether the pack configures a relationship kind.
func (p *Pack) HasRelationshipKind(kind string) bool {
	if p == nil {
		return false
	}
	for _, configured := range p.RelationshipKinds {
		if configured == kind {
			return true
		}
	}
	return false
}

// MandateKind returns the configured representative kind for code. The second
// result is false when the kind is not configured by the pack.
func (p *Pack) MandateKind(code string) (MandateKind, bool) {
	if p == nil {
		return MandateKind{}, false
	}
	for _, kind := range p.Mandates.Kinds {
		if kind.Code == code {
			return kind, true
		}
	}
	return MandateKind{}, false
}

// GrantEnabled reports whether the grant named by instrument is enabled. The
// second result is false when no such grant exists.
func (p *Pack) GrantEnabled(instrument string) (bool, bool) {
	for _, g := range p.Grants {
		if g.Instrument == instrument {
			return g.Enabled, true
		}
	}
	return false, false
}

// Public returns the safe self-service choices for p.
func (p *Pack) Public() PublicChoices {
	pc := PublicChoices{
		Name:            p.Name,
		Edition:         p.Edition,
		ValidFrom:       p.ValidFrom,
		ValidUntil:      p.ValidUntil,
		DefaultLanguage: p.DefaultLanguage,
		PartyKinds: []Choice{
			{Code: PartyKindIndividual, Label: "Individual"},
			{Code: PartyKindOrganisation, Label: "Organisation"},
		},
		ResidenceStatuses: []Choice{
			{Code: "resident", Label: "Resident"},
			{Code: "non_resident", Label: "Non-resident"},
		},
	}

	for _, l := range p.Languages {
		pc.Languages = append(pc.Languages, Choice(l))
	}
	for _, f := range p.LegalForms {
		pc.LegalForms = append(pc.LegalForms, Choice{Code: f.Code, Label: f.Label})
	}
	for _, s := range p.Sectors {
		pc.Sectors = append(pc.Sectors, Choice(s))
	}
	for _, d := range p.Identity.DocumentKinds {
		pc.DocumentKinds = append(pc.DocumentKinds, DocumentChoice{
			Code:           d.Code,
			Label:          d.Label,
			Issuers:        d.Issuers,
			RequiresExpiry: d.RequiresExpiry,
		})
	}
	for _, t := range p.Taxes.Types {
		pc.TaxTypes = append(pc.TaxTypes, Choice{Code: t.Code, Label: t.Label})
	}
	return pc
}
