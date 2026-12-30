// Package countrypack loads, validates and exposes the active country pack.
// The pack is the only place country-specific policy lives: editions,
// catalogues, thresholds, identifier formats, grants and calendars are all
// data, never Go code. A pack that fails validation prevents startup.
package countrypack

// Language is one supported language with its pack label.
type Language struct {
	Code  string `json:"code"`
	Label string `json:"label"`
}

// Subdivision is a fictional local subdivision. It carries no asserted ISO
// 3166-2 code in the reference pack.
type Subdivision struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

// Jurisdiction is a local issuer alias. CountryCode is the ISO 3166-1 alpha-2
// code used for real exchanges, or empty while the alias asserts no ISO
// assignment.
type Jurisdiction struct {
	Code         string        `json:"code"`
	Name         string        `json:"name"`
	CountryCode  string        `json:"countryCode"`
	Subdivisions []Subdivision `json:"subdivisions"`
}

// Office is a staff office in the pack's routing vocabulary.
type Office struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

// Role is a permission set in the pack vocabulary.
type Role struct {
	Code  string `json:"code"`
	Label string `json:"label"`
}

// Routing assigns applications. HomeSouth remains for post-registration transfers.
type Routing struct {
	Default   string        `json:"default"`
	HomeSouth string        `json:"homeSouth"`
	Rules     []RoutingRule `json:"rules"`
}

// Segment is one fixed identifier segment: a run of letters, digits, mixed
// letters-or-digits, or a literal.
type Segment struct {
	Kind    string `json:"kind"`
	Length  int    `json:"length"`
	Literal string `json:"literal,omitempty"`
}

// FormatSpec is a fixed identifier format made of ordered segments.
type FormatSpec struct {
	Segments []Segment `json:"segments"`
}

// LengthSpec bounds a variable-length token.
type LengthSpec struct {
	MinLength int `json:"minLength"`
	MaxLength int `json:"maxLength"`
}

// DocumentKind is an allowed identity document and its issuing jurisdictions.
type DocumentKind struct {
	Code           string     `json:"code"`
	Label          string     `json:"label"`
	Format         FormatSpec `json:"format"`
	Issuers        []string   `json:"issuers"`
	RequiresExpiry bool       `json:"requiresExpiry"`
}

// Identity holds the party evidence catalogue and token formats.
type Identity struct {
	EIDReference  string         `json:"eidReference"`
	DocumentKinds []DocumentKind `json:"documentKinds"`
	EvidenceToken LengthSpec     `json:"evidenceToken"`
	CompanyNumber FormatSpec     `json:"companyNumber"`
	BankToken     FormatSpec     `json:"bankToken"`
	LEI           FormatSpec     `json:"lei"`
}

// LegalForm is an allowed incorporation form with an optional ISO 20275
// crosswalk.
type LegalForm struct {
	Code     string   `json:"code"`
	Label    string   `json:"label"`
	ISO20275 string   `json:"iso20275"`
	Issuers  []string `json:"issuers"`
}

// Subtype is one configured taxpayer subtype within an existing party kind.
// LegalForm links an organisation subtype to its incorporation form, and
// RequiredFields lists the profile pointers checked for submission.
type Subtype struct {
	MandatoryTaxTypes []string            `json:"mandatoryTaxTypes,omitempty"`
	SizeBounds        *SizeBounds         `json:"sizeBounds,omitempty"`
	AllowsMinors      bool                `json:"allowsMinors,omitempty"`
	Immutable         bool                `json:"immutable,omitempty"`
	DocumentKinds     map[string][]string `json:"documentKinds,omitempty"`
	RequireArrival    bool                `json:"requireArrival,omitempty"`
	Code              string              `json:"code"`
	Label             string              `json:"label"`
	Kind              string              `json:"kind"`
	LegalForm         string              `json:"legalForm,omitempty"`
	ResidenceStatus   string              `json:"residenceStatus,omitempty"`
	RequiredFields    []string            `json:"requiredFields,omitempty"`
}

// Sector is an enabled ISIC Rev.4 class or local equivalent.
type Sector struct {
	Code  string `json:"code"`
	Label string `json:"label"`
}

// PostcodeSpec describes one jurisdiction's postcode rule.
type PostcodeSpec struct {
	Kind      string `json:"kind"`
	Length    int    `json:"length"`
	MaxLength int    `json:"maxLength"`
}

// AddressFormat describes region and postcode requirements per jurisdiction.
type AddressFormat struct {
	RequireRegion bool         `json:"requireRegion"`
	Postcode      PostcodeSpec `json:"postcode"`
}

// PhoneSpec describes the accepted phone format.
type PhoneSpec struct {
	Prefix    string `json:"prefix"`
	MinDigits int    `json:"minDigits"`
	MaxDigits int    `json:"maxDigits"`
}

// Contact requirement choices in a country pack.
const (
	ContactEmail  = "email"
	ContactPhone  = "phone"
	ContactBoth   = "both"
	ContactEither = "either"
)

// Contact holds the contact-channel rules.
type Contact struct {
	Required        string    `json:"required"`
	EmailUniqueness string    `json:"emailUniqueness"`
	PhoneUniqueness string    `json:"phoneUniqueness"`
	Phone           PhoneSpec `json:"phone"`
}

// EmergencyContactChanges is the pack permission for verified emergency phone
// and email updates while another maintenance request is open. An absent or
// disabled setting denies the exception.
type EmergencyContactChanges struct {
	Enabled bool `json:"enabled"`
}

// ProfileChangeTiers classifies editable profile field paths into verification
// tiers. Paths match an exact change or a descendant change.
type ProfileChangeTiers struct {
	Tier1 []string `json:"tier1"`
	Tier2 []string `json:"tier2"`
	Tier3 []string `json:"tier3"`
}

// TIN describes the permanent identifier format and check algorithm.
type TIN struct {
	DisplayPattern string `json:"displayPattern,omitempty"`
	SerialDigits   int    `json:"serialDigits"`
	MinSerial      int64  `json:"minSerial"`
	MaxSerial      int64  `json:"maxSerial"`
	Algorithm      string `json:"algorithm"`
	Weights        []int  `json:"weights"`
}

// SimilarityRules configures optional profile fields and percentage-point weights.
type SimilarityRules struct {
	GenderCodes      []string   `json:"genderCodes"`
	TradeNumber      LengthSpec `json:"tradeNumber"`
	SimilarityWeight int        `json:"similarityWeight"`
	PhoneticWeight   int        `json:"phoneticWeight"`
	BirthDateWeight  int        `json:"birthDateWeight"`
	GenderWeight     int        `json:"genderWeight"`
	NumberWeight     int        `json:"numberWeight"`
}

// NameComparison holds the name normalisation and similarity thresholds. The
// advisory threshold admits a comparison for review and the blocking threshold
// holds the application until cleared. The advisory threshold must be lower.
type NameComparison struct {
	MinLengthForEdit  int `json:"minLengthForEdit"`
	AdvisoryThreshold int `json:"advisoryThreshold"`
	BlockThreshold    int `json:"blockThreshold"`
}

// Pass describes the temporary customs pass format.
type Pass struct {
	Prefix       string `json:"prefix"`
	SerialDigits int    `json:"serialDigits"`
	ValidDays    int    `json:"validDays"`
}

// CustomsTraderCodes configures an optional separate domestic customs code
// format. When disabled the permanent TIN remains the default Trader ID.
type CustomsTraderCodes struct {
	Enabled bool       `json:"enabled"`
	Format  FormatSpec `json:"format,omitempty"`
}

// PhysicalArchive configures optional non-blocking paper archive tracking on
// transfer history. When disabled no archive barcode receipt can be recorded.
type PhysicalArchive struct {
	Enabled bool       `json:"enabled"`
	Format  FormatSpec `json:"format,omitempty"`
}

// Scheduling holds the daily job and dormancy policy.
type Scheduling struct {
	DailyRunAt                  string `json:"dailyRunAt"`
	StatisticsMaxAgeMinutes     int    `json:"statisticsMaxAgeMinutes"`
	DormancyDays                int    `json:"dormancyDays"`
	CatchUpOnStartup            bool   `json:"catchUpOnStartup"`
	TaskNoticeSLADays           int    `json:"taskNoticeSlaDays"`
	SuspensionReminderDays      int    `json:"suspensionReminderDays"`
	SuspensionCancelDays        int    `json:"suspensionCancelDays"`
	SuspensionExpiryWarningDays int    `json:"suspensionExpiryWarningDays"`
	// UnpostedReturnEscalationDays is the number of business days an unposted
	// return may wait before it escalates to the processing manager.
	UnpostedReturnEscalationDays int `json:"unpostedReturnEscalationDays"`
	// DebitBalanceEnforcementDays is the number of calendar days after the
	// payment notice before an unpaid debit requires an enforcement task.
	DebitBalanceEnforcementDays int `json:"debitBalanceEnforcementDays"`
}

// SuspensionReason is one reason-coded suspension with its maximum duration
// and whether an extension requires fresh evidence.
type SuspensionReason struct {
	Code             string `json:"code"`
	Label            string `json:"label"`
	MaxMonths        int    `json:"maxMonths"`
	RequiresEvidence bool   `json:"requiresEvidence"`
}

// Suspension holds reason-coded suspension policy.
type Suspension struct {
	Reasons []SuspensionReason `json:"reasons"`
}

// Deregistration holds terminal deregistration clearance policy thresholds.
type Deregistration struct {
	BalanceTolerance string `json:"balanceTolerance,omitempty"`
	RetentionYears   int    `json:"retentionYears,omitempty"`
}

// CompulsoryPolicy lists the statutory authority sources that may prove a
// compulsory registration without the taxpayer's consent.
type CompulsoryPolicy struct {
	Sources []Choice `json:"sources"`
}

// HasCompulsorySource reports whether code is a configured authority source.
func (p *Pack) HasCompulsorySource(code string) bool {
	if p == nil {
		return false
	}
	for _, source := range p.Compulsory.Sources {
		if source.Code == code {
			return true
		}
	}
	return false
}

// TaxType is one enabled tax type in the pack catalogue.
type TaxType struct {
	ReviewChain      []string        `json:"reviewChain,omitempty"`
	Scheduled        bool            `json:"scheduled,omitempty"`
	Frequency        string          `json:"frequency,omitempty"`
	IncomeStart      string          `json:"incomeStart,omitempty"`
	VATStartMonths   *int            `json:"vatStartMonths,omitempty"`
	StartAlignment   string          `json:"startAlignment,omitempty"`
	BackdateDays     int             `json:"backdateDays,omitempty"`
	StartHorizonDays *int            `json:"startHorizonDays,omitempty"`
	Income           *IncomeRules    `json:"income,omitempty"`
	Payroll          *PayrollRules   `json:"payroll,omitempty"`
	FINPrefix        string          `json:"finPrefix,omitempty"`
	BranchAccounts   bool            `json:"branchAccounts,omitempty"`
	Eligibility      string          `json:"eligibility"`
	IndividualOnly   bool            `json:"individualOnly,omitempty"`
	Provisional      bool            `json:"provisional"`
	Companions       []string        `json:"companions"`
	IndependentMoves []string        `json:"independentMoves"`
	Prerequisites    []string        `json:"prerequisites"`
	FrequencyGuard   *FrequencyGuard `json:"frequencyGuard,omitempty"`
	Code             string          `json:"code"`
	Label            string          `json:"label"`
	// LegalForms limits the type to the listed legal forms. Empty means every
	// legal form in the pack may hold the type.
	LegalForms []string `json:"legalForms,omitempty"`
}

// VAT holds the stretch VAT filing settings.
type VAT struct {
	Thresholds         DatedTable[VATThresholds] `json:"thresholds,omitempty"`
	Edition            string                    `json:"edition"`
	Rate               int                       `json:"rate"`
	VoluntaryFrom      string                    `json:"voluntaryFrom"`
	DirectFrom         string                    `json:"directFrom"`
	DueDay             int                       `json:"dueDay"`
	Frequency          string                    `json:"frequency,omitempty"`
	FrequencyGuard     *FrequencyGuard           `json:"frequencyGuard,omitempty"`
	FinalReturnDueDays int                       `json:"finalReturnDueDays,omitempty"`
}

// Taxes holds the tax catalogue and its shared horizon.
type Taxes struct {
	DefaultReviewChain    []string  `json:"defaultReviewChain"`
	FiscalYearEnd         string    `json:"fiscalYearEnd"`
	CustomsLookbackMonths int       `json:"customsLookbackMonths"`
	ImportType            string    `json:"importType"`
	RefundTypes           []string  `json:"refundTypes"`
	StartHorizonDays      int       `json:"startHorizonDays"`
	Types                 []TaxType `json:"types"`
	VAT                   VAT       `json:"vat"`
}

// TurnoverBand is one size-band lower boundary. Money values are decimal
// strings in pack units and are ordered strictly ascending.
type TurnoverBand struct {
	Level string `json:"level"`
	From  string `json:"from"`
}

// Sizes holds the size segmentation thresholds and floor boosts.
type Sizes struct {
	HysteresisYears   int            `json:"hysteresisYears"`
	FactFloors        []FactFloor    `json:"factFloors,omitempty"`
	Turnover          []TurnoverBand `json:"turnover"`
	ImporterMinimum   string         `json:"importerMinimum"`
	Sector4690Minimum string         `json:"sector4690Minimum"`
}

// ServiceGroups holds the service-group routing thresholds.
type ServiceGroups struct {
	HNWIAssetThreshold string `json:"hnwiAssetThreshold"`
}

// Checks holds the required-check timeout and retry policy.
type Checks struct {
	CompanyEntrySeconds int   `json:"companyEntrySeconds"`
	TimeoutSeconds      int   `json:"timeoutSeconds"`
	AttemptsPerCycle    int   `json:"attemptsPerCycle"`
	RetryDelaySeconds   []int `json:"retryDelaySeconds"`
}

// Risk holds the risk-rule windows and thresholds.
type Risk struct {
	Scoring               RiskScoring `json:"scoring"`
	NewImporterWindowDays int         `json:"newImporterWindowDays"`
	RefundFlagThreshold   string      `json:"refundFlagThreshold"`
	ShellAgeDays          int         `json:"shellAgeDays"`
}

// CredentialPolicy configures W3C Verifiable Credential 2.0 issuance and the
// public offline verification key. Key material is synthetic and local.
type CredentialPolicy struct {
	Validity                        map[string]CredentialValidity `json:"validity,omitempty"`
	IdentityReminderDays            []int                         `json:"identityReminderDays,omitempty"`
	DeregistrationTypes             []string                      `json:"deregistrationTypes"`
	DeregistrationSerialPrefix      string                        `json:"deregistrationSerialPrefix"`
	NoticeTypes                     []string                      `json:"noticeTypes"`
	NoticeSerialPrefix              string                        `json:"noticeSerialPrefix"`
	StatusListURL                   string                        `json:"statusListURL"`
	Issuer                          string                        `json:"issuer"`
	Contexts                        []string                      `json:"contexts"`
	RegistrationTypes               []string                      `json:"registrationTypes"`
	TaxTypeTypes                    []string                      `json:"taxTypeTypes"`
	RegistrationSerialPrefix        string                        `json:"registrationSerialPrefix"`
	TaxTypeSerialPrefix             string                        `json:"taxTypeSerialPrefix"`
	KeyID                           string                        `json:"keyId"`
	PublicKey                       string                        `json:"publicKey"`
	SigningSeed                     string                        `json:"signingSeed"`
	RefundTypes                     []string                      `json:"refundTypes"`
	RefundSerialPrefix              string                        `json:"refundSerialPrefix"`
	FactOfFilingReceiptTypes        []string                      `json:"factOfFilingReceiptTypes"`
	FactOfFilingReceiptSerialPrefix string                        `json:"factOfFilingReceiptSerialPrefix"`
	FilingReceiptTypes              []string                      `json:"filingReceiptTypes"`
	FilingReceiptSerialPrefix       string                        `json:"filingReceiptSerialPrefix"`
	PaymentReceiptTypes             []string                      `json:"paymentReceiptTypes"`
	PaymentReceiptSerialPrefix      string                        `json:"paymentReceiptSerialPrefix"`
}

// Delivery holds the joint delivery retry policy.
type Delivery struct {
	RetryDelaySeconds  []int `json:"retryDelaySeconds"`
	RepeatDelaySeconds int   `json:"repeatDelaySeconds"`
}

// Grant is one sharing basis. ValidFrom and ValidUntil are an inclusive start
// and exclusive end. A disabled grant is valid configuration: its exchange is
// withheld.
type Grant struct {
	Instrument string   `json:"instrument"`
	Recipient  string   `json:"recipient"`
	Purpose    string   `json:"purpose"`
	ValidFrom  string   `json:"validFrom"`
	ValidUntil string   `json:"validUntil"`
	Fields     []string `json:"fields"`
	Enabled    bool     `json:"enabled"`
}

// MandateKind is one representative kind.
type MandateKind struct {
	Code                     string   `json:"code"`
	Label                    string   `json:"label"`
	Actions                  []string `json:"actions"`
	LicenceFormat            string   `json:"licenceFormat"`
	OrganisationOnly         bool     `json:"organisationOnly"`
	RepresentativeIndividual bool     `json:"representativeIndividual"`
	MaxAcceptedPerClient     int      `json:"maxAcceptedPerClient"`
}

// Mandates holds the representative-mandate policy.
type Mandates struct {
	BrokerKind                   string        `json:"brokerKind"`
	WalkInIdentityProofs         int           `json:"walkInIdentityProofs"`
	WalkInAttorneyProofs         int           `json:"walkInAttorneyProofs"`
	MaxAcceptedPerRepresentative int           `json:"maxAcceptedPerRepresentative"`
	MaxValidDays                 int           `json:"maxValidDays"`
	Actions                      []string      `json:"actions"`
	Kinds                        []MandateKind `json:"kinds"`
}

// ControllingPersons holds the beneficial-owner threshold and bases.
type ControllingPersons struct {
	ThresholdPercent int      `json:"thresholdPercent"`
	Bases            []string `json:"bases"`
}

// PublicLookup holds the unauthenticated TIN-validity policy.
type PublicLookup struct {
	Enabled            bool   `json:"enabled"`
	PerClientPerMinute int    `json:"perClientPerMinute"`
	OverallPerMinute   int    `json:"overallPerMinute"`
	Basis              string `json:"basis"`
}

// Lifecycle holds the organisation lifecycle stretch switches.
type Lifecycle struct {
	Liquidation bool `json:"liquidation"`
	Merger      bool `json:"merger"`
}

// Processing holds application processing clock policy.
type Processing struct {
	Deadlines               RegistrationDeadlines `json:"deadlines"`
	CaptureDays             int                   `json:"captureDays"`
	DigitalVatDeadlineHours int                   `json:"digitalVatDeadlineHours"`
}

// DiscoverySource is one configured third-party discovery source.
type DiscoverySource struct {
	Code  string `json:"code"`
	Label string `json:"label"`
}

// Discovery holds the configured discovery sources and materiality threshold.
type Discovery struct {
	MaterialityThreshold string            `json:"materialityThreshold"`
	DefaultSource        string            `json:"defaultSource"`
	Sources              []DiscoverySource `json:"sources"`
}
