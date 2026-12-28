package countrypack

import (
	"encoding/hex"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/text/language"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	fieldTIN                  = "tin"
	reasonSerialPrefix        = "unrecognised serial prefix"
	unknownOfficeReason       = "reference to an unknown office"
	reasonMissingCode         = "missing code"
	reasonDuplicateCode       = "duplicate code"
	settingDiscoverySources   = "discovery.sources"
	settingTaxTypes           = "taxes.types"
	settingMandatesKinds      = "mandates.kinds"
	reasonUnorderedThresholds = "unordered thresholds"
	reasonInvalidThreshold    = "invalid threshold"
	settingSuspensionReasons  = "suspension.reasons"
	profilePrefix             = "/profile/"
	reasonInvalidFieldPath    = "invalid field path"
	reasonInvalidDate         = "invalid date"
	settingDocumentKinds      = "identity.documentKinds"
	reasonInconsistentFormat  = "inconsistent format"
	reasonImpossibleRange     = "impossible range"
	settingTinWeights         = "tin.weights"
	settingSizesTurnover      = "sizes.turnover"
	reasonUnknownSizeLevel    = "unknown size level"
)

// invalid builds a validation error that names a setting path and a reason,
// never the offending value.
func invalid(setting, reason string) error {
	return fmt.Errorf("pack %s: %s", setting, reason)
}

var editionPattern = regexp.MustCompile(`^[A-Z][A-Z0-9-]*$`)

// validate runs every startup gate in order and returns the first failure.
func (p *Pack) validate(now time.Time) error {
	return p.runChecks(&now)
}

// validateStatic runs every startup gate that does not depend on the current
// instant. The embedded pack uses it once to cache its validated template;
// each Default call still checks the clock-dependent edition and notice gates.
func (p *Pack) validateStatic() error {
	return p.runChecks(nil)
}

func (p *Pack) runChecks(now *time.Time) error {
	checks := []func() error{p.checkIdentity}
	if now != nil {
		checks = append(checks, func() error { return p.checkEditionActive(*now) })
	}
	checks = append(checks, p.checkCalendarAndUnits, p.checkLanguages)
	if now != nil {
		checks = append(checks, func() error { return p.checkNotices(*now) })
	}
	checks = append(checks,
		p.checkCatalogues,
		p.checkPermissions,
		p.checkApprovalSchedules,
		p.checkRegistryAccess,
		p.checkCrossReferences,
		p.checkLegalFormRules,
		p.checkOwnershipRules,
		p.checkAgeBounds,
		p.checkMaritalStatuses,
		p.checkSubtypes,
		p.checkTaxPolicies,
		p.checkReviewChains,
		p.checkDigitalVAT,
		p.checkRefundTypes,
		p.checkAccreditations,
		p.checkFormats,
		p.checkProgrammes,
		p.checkEvidence,
		p.checkCustomsHoldDeadline,
		p.checkCustomsTraderCodes,
		p.checkSecondaryIdentifiers,
		p.checkPhysicalArchive,
		p.checkTIN,
		p.checkNameComparison,
		p.checkSimilarity,
		p.checkRanges,
		p.checkThresholds,
		p.checkSizeRules,
		p.checkProfileChangeTiers,
		p.checkLegalReferralFields,
		p.checkProfileFollowUp,
		p.checkDistricts,
		p.checkGrants,
		p.checkProcessing,
		p.checkDiscovery,
		p.checkCredential,
		p.checkCredentialValidity,
		p.checkFiling,
		p.checkAccounting,
	)
	for _, check := range checks {
		if err := check(); err != nil {
			return err
		}
	}
	if err := checkChecksum(p.TIN); err != nil {
		return err
	}
	return nil
}

func (p *Pack) checkIdentity() error {
	if p.Name == "" {
		return invalid("name", "missing country name")
	}
	if p.Edition == "" {
		return invalid("edition", "missing edition")
	}
	if !editionPattern.MatchString(p.Edition) {
		return invalid("edition", "unrecognised edition")
	}
	return nil
}

func (p *Pack) checkEditionActive(now time.Time) error {
	from, err := parsePackDate(p.ValidFrom)
	if err != nil {
		return invalid("validFrom", reasonInvalidDate)
	}
	until, err := parsePackDate(p.ValidUntil)
	if err != nil {
		return invalid("validUntil", reasonInvalidDate)
	}
	if !until.After(from) {
		return invalid("validUntil", "must be after validFrom")
	}
	exclusiveEnd := until.AddDate(0, 0, 1)
	if now.Before(from) || !now.Before(exclusiveEnd) {
		return invalid("edition", "inactive edition")
	}
	return nil
}

func (p *Pack) checkCalendarAndUnits() error {
	if err := p.Calendar.validate(); err != nil {
		return err
	}
	if strings.TrimSpace(p.Timezone) == "" {
		return invalid("timezone", "missing timezone")
	}
	if _, err := time.LoadLocation(p.Timezone); err != nil {
		return invalid("timezone", "unsupported timezone")
	}
	if strings.TrimSpace(p.Currency) == "" {
		return invalid("currency", "missing currency")
	}
	if p.FractionalDigits < 0 || p.FractionalDigits > 8 {
		return invalid("fractionalDigits", "unsupported fractional digits")
	}
	if !domain.SupportsMoneyRounding(p.Rounding) {
		return invalid("rounding", "must be "+domain.HalfUp+" or "+domain.HalfEven)
	}
	return nil
}

func (p *Pack) checkLanguages() error {
	if len(p.Languages) == 0 {
		return invalid("languages", "missing languages")
	}
	seen := map[string]bool{}
	for _, l := range p.Languages {
		if l.Code == "" {
			return invalid("languages", reasonMissingCode)
		}
		if l.Label == "" {
			return invalid("languages", "missing label")
		}
		if seen[l.Code] {
			return invalid("languages", reasonDuplicateCode)
		}
		seen[l.Code] = true
	}
	if p.DefaultLanguage == "" {
		return invalid("defaultLanguage", "missing default language")
	}
	if !seen[p.DefaultLanguage] {
		return invalid("defaultLanguage", "absent default language")
	}
	return nil
}

// checkCatalogues rejects duplicate codes, empty entries and invalid codes in
// every catalogue the pack defines.
func (p *Pack) checkCatalogues() error {
	if err := p.checkCatalogueUniqueness(); err != nil {
		return err
	}
	if len(p.Offices) == 0 {
		return invalid("offices", "missing offices")
	}
	if len(p.Sectors) == 0 {
		return invalid("sectors", "missing sectors")
	}
	for _, s := range p.Sectors {
		if !isISICCode(s.Code) {
			return invalid("sectors", "invalid activity code")
		}
	}
	if len(p.Identity.DocumentKinds) == 0 {
		return invalid(settingDocumentKinds, "missing document kinds")
	}
	if len(p.Taxes.Types) == 0 {
		return invalid(settingTaxTypes, "missing tax types")
	}
	if len(p.Compulsory.Sources) == 0 {
		return invalid("compulsory.sources", "missing authority sources")
	}
	return nil
}

func (p *Pack) checkCatalogueUniqueness() error {
	if err := unique("offices", p.Offices, func(o Office) string { return o.Code }); err != nil {
		return err
	}
	if err := unique("roles", p.Roles, func(r Role) string { return r.Code }); err != nil {
		return err
	}
	if err := unique("sectors", p.Sectors, func(s Sector) string { return s.Code }); err != nil {
		return err
	}
	if err := unique("legalForms", p.LegalForms, func(f LegalForm) string { return f.Code }); err != nil {
		return err
	}
	if err := unique("subtypes", p.Subtypes, func(s Subtype) string { return s.Code }); err != nil {
		return err
	}
	if err := unique("jurisdictions", p.Jurisdictions, func(j Jurisdiction) string { return j.Code }); err != nil {
		return err
	}
	if err := unique(settingDocumentKinds, p.Identity.DocumentKinds, func(d DocumentKind) string { return d.Code }); err != nil {
		return err
	}
	if err := unique(settingTaxTypes, p.Taxes.Types, func(t TaxType) string { return t.Code }); err != nil {
		return err
	}
	if err := unique(settingMandatesKinds, p.Mandates.Kinds, func(k MandateKind) string { return k.Code }); err != nil {
		return err
	}
	if err := unique("grants", p.Grants, func(g Grant) string { return g.Instrument }); err != nil {
		return err
	}
	if err := unique("compulsory.sources", p.Compulsory.Sources, func(c Choice) string { return c.Code }); err != nil {
		return err
	}
	return nil
}

func isISICCode(code string) bool {
	if len(code) != 4 {
		return false
	}
	for _, c := range code {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// unique reports a duplicate code in a catalogue.
func unique[T any](setting string, items []T, code func(T) string) error {
	seen := map[string]bool{}
	for _, it := range items {
		c := code(it)
		if c == "" {
			return invalid(setting, reasonMissingCode)
		}
		if seen[c] {
			return invalid(setting, reasonDuplicateCode)
		}
		seen[c] = true
	}
	return nil
}

// checkCrossReferences resolves every reference into the pack's own
// catalogues and jurisdictions.
func (p *Pack) checkCrossReferences() error {
	jurisdictions := p.jurisdictionSet()
	if err := checkIssuerReferences(jurisdictions, p.Identity.DocumentKinds, p.LegalForms); err != nil {
		return err
	}
	for code := range p.AddressFormats {
		if !jurisdictions[code] {
			return invalid("country mapping", "reference to an unknown country")
		}
	}
	if err := p.checkRoutingReferences(); err != nil {
		return err
	}
	if err := p.checkMandateActions(); err != nil {
		return err
	}
	if err := p.checkPublicLookupBasis(); err != nil {
		return err
	}
	if err := p.checkResidencyCountries(); err != nil {
		return err
	}
	if err := p.checkCRSClassifications(); err != nil {
		return err
	}
	return unique("establishmentCategories", p.EstablishmentCategories, func(code string) string {
		if !lowerCodePattern.MatchString(code) {
			return ""
		}
		return code
	})
}

func (p *Pack) checkResidencyCountries() error {
	const field = "residencyCountries"
	if len(p.ResidencyCountries) == 0 {
		return invalid(field, reasonMissingCode)
	}
	seen := map[string]bool{}
	for _, code := range p.ResidencyCountries {
		region, err := language.ParseRegion(code)
		if err != nil || len(code) != 2 || region.String() != code || !region.IsCountry() || region.IsPrivateUse() || region.M49() == 0 {
			return invalid(field, "invalid ISO alpha-2 code")
		}
		if seen[code] {
			return invalid(field, reasonDuplicateCode)
		}
		seen[code] = true
	}
	return nil
}

func (p *Pack) checkCRSClassifications() error {
	seen := map[string]bool{}
	for _, code := range p.CRSClassifications {
		if code == "" {
			return invalid("crsClassifications", reasonMissingCode)
		}
		switch code {
		case "financial_institution", "active_nfe", "passive_nfe":
		default:
			return invalid("crsClassifications", "unknown classification")
		}
		if seen[code] {
			return invalid("crsClassifications", reasonDuplicateCode)
		}
		seen[code] = true
	}
	return nil
}

func (p *Pack) jurisdictionSet() map[string]bool {
	set := map[string]bool{}
	for _, j := range p.Jurisdictions {
		set[j.Code] = true
	}
	return set
}

func checkIssuerReferences(jurisdictions map[string]bool, kinds []DocumentKind, forms []LegalForm) error {
	for _, d := range kinds {
		if err := checkIssuerList(jurisdictions, d.Issuers, settingDocumentKinds); err != nil {
			return err
		}
	}
	for _, f := range forms {
		if err := checkIssuerList(jurisdictions, f.Issuers, "legalForms"); err != nil {
			return err
		}
	}
	return nil
}

func checkIssuerList(jurisdictions map[string]bool, issuers []string, setting string) error {
	if len(issuers) == 0 {
		return invalid(setting, "missing issuer")
	}
	for _, issuer := range issuers {
		if !jurisdictions[issuer] {
			return invalid("country mapping", "reference to an unknown country")
		}
	}
	return nil
}

func (p *Pack) checkRoutingReferences() error {
	offices := map[string]bool{}
	for _, o := range p.Offices {
		offices[o.Code] = true
	}
	if !offices[p.Routing.Default] {
		return invalid("routing.default", unknownOfficeReason)
	}
	if !offices[p.Routing.HomeSouth] {
		return invalid("routing.homeSouth", unknownOfficeReason)
	}
	return p.checkRoutingRules()
}

func (p *Pack) checkCustomsExchange() error {
	kind, ok := p.MandateKind(p.Mandates.BrokerKind)
	if !ok || kind.LicenceFormat == "" || !slices.Contains(kind.Actions, "request_tax_type") {
		return invalid("mandates.brokerKind", "requires a licensed representative with tax type request authority")
	}
	tiers := p.Risk.Scoring.TrustedTrader
	if len(tiers) == 0 {
		return invalid("risk.scoring.trustedTrader", reasonImpossibleRange)
	}
	for tier, weight := range tiers {
		if tier == "" || strings.TrimSpace(tier) != tier || weight > 0 || weight < math.MinInt32 {
			return invalid("risk.scoring.trustedTrader", reasonImpossibleRange)
		}
	}
	return nil
}

func (p *Pack) checkMandateActions() error {
	knownActions := map[string]bool{}
	for _, a := range p.Mandates.Actions {
		if a == "" {
			return invalid("mandates.actions", "missing action")
		}
		knownActions[a] = true
	}
	for _, k := range p.Mandates.Kinds {
		if err := checkMandateKind(k, knownActions); err != nil {
			return err
		}
	}
	return nil
}

func checkMandateKind(k MandateKind, knownActions map[string]bool) error {
	for _, action := range k.Actions {
		if !knownActions[action] {
			return invalid(settingMandatesKinds, "names an unknown action")
		}
	}
	if k.LicenceFormat != "" {
		if _, err := ParseLicenceFormat(k.LicenceFormat); err != nil {
			return invalid(settingMandatesKinds, "unsupported licence format")
		}
	}
	if k.MaxAcceptedPerClient <= 0 {
		return invalid(settingMandatesKinds, "nonpositive per-client cap")
	}
	return nil
}

func (p *Pack) checkPublicLookupBasis() error {
	if !p.PublicLookup.Enabled {
		return nil
	}
	if _, ok := p.ValidityGrant(); !ok {
		return invalid("publicLookup.basis", "expected a public TIN validity grant covering the number, status, names, dates and consultation proof")
	}
	return nil
}

// ValidityGrant requires explicit permission for the full public projection.
func (p *Pack) ValidityGrant() (Grant, bool) {
	for _, g := range p.Grants {
		if g.Instrument != p.PublicLookup.Basis || g.Recipient != "public" || g.Purpose != "TIN validity" {
			continue
		}
		for _, field := range []string{"active_indication", "vat_registration_indication", "public_display_name", "status", "effective_date", "cessation_date", fieldTIN, "answer_time", "consultation_reference"} {
			if !slices.Contains(g.Fields, field) {
				return Grant{}, false
			}
		}
		return g, true
	}
	return Grant{}, false
}

// checkFormats validates identifier formats and rejects overlapping
// identifier spaces within one issuer.
func (p *Pack) checkFormats() error {
	if err := p.checkIdentityFormats(); err != nil {
		return err
	}
	return checkDocumentKindFormats(p.Identity.DocumentKinds)
}

func (p *Pack) checkIdentityFormats() error {
	if p.Identity.EIDReference != "hmac-sha256" && p.Identity.EIDReference != "disabled" {
		return invalid("identity.eidReference", "must be disabled or hmac-sha256")
	}
	if err := checkLengthSpec("identity.evidenceToken", p.Identity.EvidenceToken); err != nil {
		return err
	}
	if err := checkFormat("identity.companyNumber", p.Identity.CompanyNumber, "digits"); err != nil {
		return err
	}
	if err := checkFormat("identity.bankToken", p.Identity.BankToken, "alnum"); err != nil {
		return err
	}
	return checkFormat("identity.lei", p.Identity.LEI, "alnum")
}

func checkDocumentKindFormats(kinds []DocumentKind) error {
	seen := map[string][]FormatSpec{}
	for _, d := range kinds {
		if err := checkFormat(settingDocumentKinds, d.Format, ""); err != nil {
			return err
		}
		for _, issuer := range d.Issuers {
			for _, existing := range seen[issuer] {
				if formatEqual(existing, d.Format) {
					return invalid(settingDocumentKinds, "overlapping identifier spaces")
				}
			}
			seen[issuer] = append(seen[issuer], d.Format)
		}
	}
	return nil
}

func (p *Pack) checkCustomsHoldDeadline() error {
	if seconds := p.CustomsHoldSeconds; seconds <= 0 || int64(seconds) > math.MaxInt64/int64(time.Second) {
		return invalid("customsHoldSeconds", reasonImpossibleRange)
	}
	return nil
}

func (p *Pack) checkCustomsTraderCodes() error {
	cfg := p.CustomsTraderCodes
	if !cfg.Enabled && len(cfg.Format.Segments) == 0 {
		return nil
	}
	return checkFormat("customsTraderCodes.format", cfg.Format, "")
}

func (p *Pack) checkPhysicalArchive() error {
	cfg := p.PhysicalArchive
	if !cfg.Enabled && len(cfg.Format.Segments) == 0 {
		return nil
	}
	return checkFormat("physicalArchive.format", cfg.Format, "")
}

func checkLengthSpec(setting string, spec LengthSpec) error {
	if spec.MinLength <= 0 || spec.MaxLength <= 0 {
		return invalid(setting, "impossible length range")
	}
	if spec.MinLength > spec.MaxLength {
		return invalid(setting, "impossible length range")
	}
	return nil
}

func checkFormat(setting string, format FormatSpec, requireKind string) error {
	if len(format.Segments) == 0 {
		return invalid(setting, "missing format")
	}
	for _, seg := range format.Segments {
		switch seg.Kind {
		case segmentKindLetters, segmentKindDigits, segmentKindAlnum:
			if seg.Length <= 0 {
				return invalid(setting, reasonInconsistentFormat)
			}
		case segmentKindLiteral:
			if seg.Literal == "" {
				return invalid(setting, reasonInconsistentFormat)
			}
		default:
			return invalid(setting, "unsupported format")
		}
		if requireKind != "" && seg.Kind != requireKind {
			return invalid(setting, reasonInconsistentFormat)
		}
	}
	return nil
}

func formatEqual(a, b FormatSpec) bool {
	if len(a.Segments) != len(b.Segments) {
		return false
	}
	for i := range a.Segments {
		if a.Segments[i] != b.Segments[i] {
			return false
		}
	}
	return true
}

// checkTIN validates the identifier algorithm, weights and serial range.
func (p *Pack) checkTIN() error {
	return validateTINConfig(p.TIN)
}

func validateTINConfig(cfg TIN) error {
	if err := checkDisplayPattern(cfg); err != nil {
		return err
	}
	if cfg.SerialDigits <= 0 {
		return invalid("tin.serialDigits", reasonImpossibleRange)
	}
	if cfg.MinSerial < 1 || cfg.MaxSerial < cfg.MinSerial {
		return invalid("tin", "impossible serial range")
	}
	if len(strconv.FormatInt(cfg.MaxSerial, 10)) > cfg.SerialDigits {
		return invalid("tin", "serial range exceeds width")
	}
	switch cfg.Algorithm {
	case AlgorithmMod11:
		if len(cfg.Weights) != cfg.SerialDigits {
			return invalid(settingTinWeights, "wrong weight count")
		}
		for _, w := range cfg.Weights {
			if w <= 0 {
				return invalid(settingTinWeights, "nonpositive weight")
			}
		}
	case AlgorithmLuhn, AlgorithmMod97:
		if len(cfg.Weights) != 0 {
			return invalid(settingTinWeights, "weights supplied for an algorithm that takes none")
		}
	default:
		return invalid("tin.algorithm", "unknown check algorithm")
	}
	return nil
}

func (p *Pack) checkSimilarity() error {
	r := p.Similarity
	const codes = "similarity.genderCodes"
	if len(r.GenderCodes) == 0 {
		return invalid(codes, reasonMissingCode)
	}
	if err := unique(codes, r.GenderCodes, strings.TrimSpace); err != nil {
		return err
	}
	for _, code := range r.GenderCodes {
		if strings.TrimSpace(code) != code {
			return invalid(codes, "unexpected whitespace")
		}
	}
	for _, weight := range []int{r.SimilarityWeight, r.PhoneticWeight, r.BirthDateWeight, r.GenderWeight, r.NumberWeight} {
		if weight < 0 || weight > 100 {
			return invalid("similarity", reasonImpossibleRange)
		}
	}
	if r.SimilarityWeight+r.PhoneticWeight == 0 || max(r.BirthDateWeight+r.GenderWeight, r.NumberWeight) >= p.NameComparison.AdvisoryThreshold {
		return invalid("similarity", reasonImpossibleRange)
	}
	return checkLengthSpec("similarity.tradeNumber", r.TradeNumber)
}

func (p *Pack) checkNameComparison() error {
	if p.NameComparison.MinLengthForEdit <= 0 {
		return invalid("nameComparison.minLengthForEdit", reasonImpossibleRange)
	}
	advisory := p.NameComparison.AdvisoryThreshold
	blocking := p.NameComparison.BlockThreshold
	if advisory <= 0 || advisory > 100 {
		return invalid("nameComparison.advisoryThreshold", reasonImpossibleRange)
	}
	if blocking <= 0 || blocking > 100 {
		return invalid("nameComparison.blockThreshold", reasonImpossibleRange)
	}
	if advisory >= blocking {
		return invalid("nameComparison", reasonUnorderedThresholds)
	}
	return nil
}

// checkRanges validates every numeric range and count.
func (p *Pack) checkRanges() error {
	checks := []func() error{
		p.checkContactRange,
		p.checkPassRange,
		p.checkQualityCap,
		p.checkSeniorReview,
		p.checkApplicationCreates,
		p.checkAccountBinding,
		p.checkSchedulingRange,
		p.checkSuspensionRange,
		p.checkDeregistrationRange,
		p.checkTaxesRange,
		p.checkChecksRange,
		p.checkRiskRange,
		p.checkDeliveryRange,
		p.checkMandatesRange,
		p.checkCustomsExchange,
		p.checkControllingRange,
		p.checkPublicLookupRange,
	}
	for _, check := range checks {
		if err := check(); err != nil {
			return err
		}
	}
	return nil
}

func (p *Pack) checkContactRange() error {
	switch p.Contact.Required {
	case ContactEmail, ContactPhone, ContactEither, ContactBoth:
	default:
		return invalid("contact.required", "expected email, phone, either or both")
	}
	for _, mode := range []*string{&p.Contact.EmailUniqueness, &p.Contact.PhoneUniqueness} {
		switch *mode {
		case "":
			*mode = "advisory"
		case "off", "advisory", "blocking":
		default:
			return invalid("contact", "unknown uniqueness mode")
		}
	}
	if p.Contact.Phone.Prefix == "" {
		return invalid("contact.phone", "missing prefix")
	}
	if p.Contact.Phone.MinDigits <= 0 || p.Contact.Phone.MaxDigits < p.Contact.Phone.MinDigits {
		return invalid("contact.phone", reasonImpossibleRange)
	}
	return nil
}

func (p *Pack) checkSeniorReview() error {
	r := p.SeniorReview
	if r.Minimum < 1 || r.Maximum < r.Minimum || r.DualSignOff == nil {
		return invalid("seniorReview", reasonImpossibleRange)
	}
	for purpose := range r.DualSignOff {
		switch purpose {
		case "full", "light", "profile_amendment", "conversion", "digital_vat", "programme":
		default:
			return invalid("seniorReview.dualSignOff", "unknown application purpose")
		}
	}
	return nil
}

func (p *Pack) checkQualityCap() error {
	if p.QualityRecordCap <= 0 || p.QualityRecordCap == math.MaxInt {
		return invalid("qualityRecordCap", reasonInvalidThreshold)
	}
	return nil
}

func (p *Pack) checkApplicationCreates() error {
	if p.ApplicationCreates.Maximum <= 0 {
		return invalid("applicationCreates.maximum", reasonInvalidThreshold)
	}
	if minutes := p.ApplicationCreates.WindowMinutes; minutes <= 0 || int64(minutes) > int64(math.MaxInt64/time.Minute) {
		return invalid("applicationCreates.windowMinutes", reasonImpossibleRange)
	}
	return nil
}

func (p *Pack) checkPassRange() error {
	// Permanent identifiers are numeric. Reserve an alphabetic namespace
	// and keep the full range plus its exhaustion marker within bigint.
	if p.Pass.Prefix == "" || strings.Trim(p.Pass.Prefix, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz") != "" {
		return invalid("pass.prefix", "expected alphabetic prefix")
	}
	if p.Pass.SerialDigits <= 0 || p.Pass.SerialDigits > 18 || p.Pass.ValidDays <= 0 {
		return invalid("pass", reasonImpossibleRange)
	}
	return nil
}

func (p *Pack) checkSchedulingRange() error {
	if minutes := p.Scheduling.StatisticsMaxAgeMinutes; minutes <= 0 || int64(minutes) > math.MaxInt64/int64(time.Minute) {
		return invalid("scheduling.statisticsMaxAgeMinutes", reasonImpossibleRange)
	}
	if p.Scheduling.DormancyDays <= 0 {
		return invalid("scheduling.dormancyDays", reasonImpossibleRange)
	}
	if p.Scheduling.TaskNoticeSLADays <= 0 {
		return invalid("scheduling.taskNoticeSlaDays", reasonImpossibleRange)
	}
	if p.Scheduling.SuspensionReminderDays <= 0 {
		return invalid("scheduling.suspensionReminderDays", reasonImpossibleRange)
	}
	if p.Scheduling.SuspensionCancelDays <= p.Scheduling.SuspensionReminderDays {
		return invalid("scheduling.suspensionCancelDays", "must follow the reminder")
	}
	if p.Scheduling.SuspensionExpiryWarningDays <= 0 {
		return invalid("scheduling.suspensionExpiryWarningDays", reasonImpossibleRange)
	}
	if p.Scheduling.UnpostedReturnEscalationDays <= 0 {
		return invalid("scheduling.unpostedReturnEscalationDays", reasonImpossibleRange)
	}
	if p.Scheduling.DebitBalanceEnforcementDays <= 0 {
		return invalid("scheduling.debitBalanceEnforcementDays", reasonImpossibleRange)
	}
	if _, err := time.Parse("15:04", p.Scheduling.DailyRunAt); err != nil {
		return invalid("scheduling.dailyRunAt", "invalid time")
	}
	return nil
}

var lowerCodePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// checkSuspensionRange validates the reason-coded suspension catalogue.
func (p *Pack) checkSuspensionRange() error {
	seen := map[string]bool{}
	for _, reason := range p.Suspension.Reasons {
		if !lowerCodePattern.MatchString(reason.Code) {
			return invalid(settingSuspensionReasons, "invalid reason code")
		}
		if reason.Label == "" {
			return invalid(settingSuspensionReasons, "missing label")
		}
		if reason.MaxMonths <= 0 {
			return invalid(settingSuspensionReasons, "impossible maxMonths")
		}
		if seen[reason.Code] {
			return invalid(settingSuspensionReasons, "duplicate reason code")
		}
		seen[reason.Code] = true
	}
	return nil
}

// checkDeregistrationRange validates the terminal deregistration policy.
func (p *Pack) checkDeregistrationRange() error {
	if p.Deregistration.RetentionYears < 0 {
		return invalid("deregistration.retentionYears", reasonImpossibleRange)
	}
	if strings.TrimSpace(p.Deregistration.BalanceTolerance) == "" {
		return nil
	}
	if _, err := p.Money(p.Deregistration.BalanceTolerance); err != nil {
		return invalid("deregistration.balanceTolerance", reasonInvalidThreshold)
	}
	return nil
}

func (p *Pack) checkTaxesRange() error {
	if p.Taxes.CustomsLookbackMonths <= 0 {
		return invalid("taxes.customsLookbackMonths", reasonImpossibleRange)
	}
	if !p.HasTaxType(p.Taxes.ImportType) || p.Taxes.ImportType == TaxTypeVAT {
		return invalid("taxes.importType", "expected a registered non-VAT type")
	}
	if _, err := time.Parse("01-02", p.Taxes.FiscalYearEnd); err != nil {
		return invalid("taxes.fiscalYearEnd", reasonImpossibleRange)
	}
	if p.Taxes.StartHorizonDays <= 0 {
		return invalid("taxes.startHorizonDays", reasonImpossibleRange)
	}
	if p.Taxes.VAT.Rate <= 0 {
		return invalid("taxes.vat.rate", reasonImpossibleRange)
	}
	if p.Taxes.VAT.DueDay < 1 || p.Taxes.VAT.DueDay > 31 {
		return invalid("taxes.vat.dueDay", reasonImpossibleRange)
	}
	if p.Taxes.VAT.FinalReturnDueDays < 0 || p.Taxes.VAT.FinalReturnDueDays > 365 {
		return invalid("taxes.vat.finalReturnDueDays", reasonImpossibleRange)
	}
	if p.Taxes.VAT.Edition == "" {
		return invalid("taxes.vat.edition", "missing edition")
	}
	if err := p.validateCadences(); err != nil {
		return err
	}
	return p.validateFrequencyGuards()
}

func (p *Pack) checkChecksRange() error {
	if p.Checks.CompanyEntrySeconds <= 0 || p.Checks.CompanyEntrySeconds > 3 || p.Checks.AttemptsPerCycle < 2 {
		return invalid("checks", reasonImpossibleRange)
	}
	if p.Checks.TimeoutSeconds <= 0 || p.Checks.AttemptsPerCycle <= 0 {
		return invalid("checks", reasonImpossibleRange)
	}
	if len(p.Checks.RetryDelaySeconds) != p.Checks.AttemptsPerCycle-1 {
		return invalid("checks.retryDelaySeconds", "wrong retry count")
	}
	for _, delay := range p.Checks.RetryDelaySeconds {
		if delay <= 0 {
			return invalid("checks.retryDelaySeconds", reasonImpossibleRange)
		}
	}
	return nil
}

func (p *Pack) checkRiskRange() error {
	if err := p.checkRiskScoring(); err != nil {
		return err
	}
	if p.Risk.NewImporterWindowDays <= 0 || p.Risk.ShellAgeDays <= 0 {
		return invalid("risk", reasonImpossibleRange)
	}
	if _, err := parseMoneyMinor(p.Risk.RefundFlagThreshold, p.FractionalDigits); err != nil {
		return invalid("risk.refundFlagThreshold", reasonImpossibleRange)
	}
	return nil
}

func (p *Pack) checkDeliveryRange() error {
	if len(p.Delivery.RetryDelaySeconds) == 0 || p.Delivery.RepeatDelaySeconds <= 0 {
		return invalid("delivery", reasonImpossibleRange)
	}
	for _, delay := range p.Delivery.RetryDelaySeconds {
		if delay <= 0 {
			return invalid("delivery.retryDelaySeconds", reasonImpossibleRange)
		}
	}
	return nil
}

func (p *Pack) checkMandatesRange() error {
	if p.Mandates.WalkInIdentityProofs <= 0 {
		return invalid("mandates.walkInIdentityProofs", reasonImpossibleRange)
	}
	if p.Mandates.WalkInAttorneyProofs <= 0 {
		return invalid("mandates.walkInAttorneyProofs", reasonImpossibleRange)
	}
	if p.Mandates.MaxAcceptedPerRepresentative <= 0 {
		return invalid("mandates.maxAcceptedPerRepresentative", "nonpositive client cap")
	}
	if p.Mandates.MaxValidDays <= 0 {
		return invalid("mandates.maxValidDays", reasonImpossibleRange)
	}
	return nil
}

func (p *Pack) checkControllingRange() error {
	if p.ControllingPersons.ThresholdPercent < 0 || p.ControllingPersons.ThresholdPercent > 100 {
		return invalid("controllingPersons.thresholdPercent", "ownership threshold outside 0 to 100")
	}
	for _, base := range p.ControllingPersons.Bases {
		if base != "ownership" && base != "voting_rights" && base != "other_control" {
			return invalid("controllingPersons.bases", "unknown basis")
		}
	}
	return nil
}

func (p *Pack) checkProcessing() error {
	if p.Processing.CaptureDays <= 0 {
		return invalid("processing.captureDays", reasonImpossibleRange)
	}
	if hours := p.Processing.DigitalVatDeadlineHours; hours <= 0 || int64(hours) > math.MaxInt64/int64(time.Hour) {
		return invalid("processing.digitalVatDeadlineHours", reasonImpossibleRange)
	}
	return p.Processing.Deadlines.validate()
}

func (p *Pack) checkDiscovery() error {
	if _, err := parseMoneyMinor(p.Discovery.MaterialityThreshold, p.FractionalDigits); err != nil {
		return invalid("discovery.materialityThreshold", reasonInvalidThreshold)
	}
	if len(p.Discovery.Sources) == 0 {
		return invalid(settingDiscoverySources, "missing discovery sources")
	}
	seen := map[string]bool{}
	for _, source := range p.Discovery.Sources {
		if source.Code == "" || source.Label == "" {
			return invalid(settingDiscoverySources, "incomplete discovery source")
		}
		if seen[source.Code] {
			return invalid(settingDiscoverySources, "duplicate discovery source")
		}
		seen[source.Code] = true
	}
	if !seen[p.Discovery.DefaultSource] {
		return invalid("discovery.defaultSource", "reference to an unknown discovery source")
	}
	return nil
}

func (p *Pack) checkCredential() error {
	c := p.Credential
	if strings.TrimSpace(c.Issuer) == "" {
		return invalid("credential.issuer", "missing issuer")
	}
	if len(c.Contexts) == 0 {
		return invalid("credential.contexts", "missing contexts")
	}
	for _, context := range c.Contexts {
		if strings.TrimSpace(context) == "" {
			return invalid("credential.contexts", "blank context")
		}
	}
	if err := checkCredentialTypes(c.RegistrationTypes, "credential.registrationTypes"); err != nil {
		return err
	}
	if err := checkCredentialTypes(c.TaxTypeTypes, "credential.taxTypeTypes"); err != nil {
		return err
	}
	if !editionPattern.MatchString(c.RegistrationSerialPrefix) {
		return invalid("credential.registrationSerialPrefix", reasonSerialPrefix)
	}
	if !editionPattern.MatchString(c.TaxTypeSerialPrefix) {
		return invalid("credential.taxTypeSerialPrefix", reasonSerialPrefix)
	}
	if strings.TrimSpace(c.KeyID) == "" {
		return invalid("credential.keyId", "missing key id")
	}
	if err := checkCredentialKey(c.PublicKey); err != nil {
		return invalid("credential.publicKey", "invalid public key")
	}
	if err := checkCredentialKey(c.SigningSeed); err != nil {
		return invalid("credential.signingSeed", "invalid signing key")
	}
	return checkCredentialLinksAndTypes(c)
}

// PublicOrigin is the public issuer origin shared by the status list and
// public verification links.
func (c CredentialPolicy) PublicOrigin() string {
	return strings.TrimSuffix(c.StatusListURL, "/credentials/status")
}

// VerificationBaseURL shares the public issuer origin with the status list.
func (c CredentialPolicy) VerificationBaseURL() string {
	return c.PublicOrigin() + "/v/"
}

func checkCredentialLinksAndTypes(c CredentialPolicy) error {
	u, err := url.Parse(c.StatusListURL)
	if err != nil || u.Hostname() == "" || c.StatusListURL != "https://"+u.Host+"/credentials/status" {
		return invalid("credential.statusListURL", "expected HTTPS status list endpoint")
	}
	if !editionPattern.MatchString(c.NoticeSerialPrefix) {
		return invalid("credential.noticeSerialPrefix", reasonSerialPrefix)
	}
	if !editionPattern.MatchString(c.DeregistrationSerialPrefix) {
		return invalid("credential.deregistrationSerialPrefix", reasonSerialPrefix)
	}
	if err := checkCredentialTypes(c.DeregistrationTypes, "credential.deregistrationTypes"); err != nil {
		return err
	}
	if !editionPattern.MatchString(c.FactOfFilingReceiptSerialPrefix) {
		return invalid("credential.factOfFilingReceiptSerialPrefix", reasonSerialPrefix)
	}
	if err := checkCredentialTypes(c.FactOfFilingReceiptTypes, "credential.factOfFilingReceiptTypes"); err != nil {
		return err
	}
	if !editionPattern.MatchString(c.FilingReceiptSerialPrefix) {
		return invalid("credential.filingReceiptSerialPrefix", reasonSerialPrefix)
	}
	if err := checkCredentialTypes(c.FilingReceiptTypes, "credential.filingReceiptTypes"); err != nil {
		return err
	}
	// Version 4-M fits 62 bytes in byte mode. Allow for the serial separator
	// and the 16 hexadecimal digits appended to each configured prefix.
	longest := max(len(c.RegistrationSerialPrefix), len(c.TaxTypeSerialPrefix), len(c.NoticeSerialPrefix), len(c.RefundSerialPrefix),
		len(c.DeregistrationSerialPrefix), len(c.FactOfFilingReceiptSerialPrefix), len(c.FilingReceiptSerialPrefix))
	if len(c.VerificationBaseURL())+longest+17 > 62 {
		return invalid("credential.statusListURL", "verification link exceeds QR capacity")
	}
	if !editionPattern.MatchString(c.RefundSerialPrefix) {
		return invalid("credential.refundSerialPrefix", reasonSerialPrefix)
	}
	if err := checkCredentialTypes(c.RefundTypes, "credential.refundTypes"); err != nil {
		return err
	}
	return checkCredentialTypes(c.NoticeTypes, "credential.noticeTypes")
}

func checkCredentialTypes(types []string, setting string) error {
	if len(types) == 0 {
		return invalid(setting, "missing credential type")
	}
	hasVerifiable := false
	for _, t := range types {
		if strings.TrimSpace(t) == "" {
			return invalid(setting, "blank credential type")
		}
		if t == "VerifiableCredential" {
			hasVerifiable = true
		}
	}
	if !hasVerifiable {
		return invalid(setting, "missing VerifiableCredential type")
	}
	return nil
}

func checkCredentialKey(encoded string) error {
	decoded, err := hex.DecodeString(strings.TrimSpace(encoded))
	if err != nil || len(decoded) != 32 {
		return fmt.Errorf("invalid key length")
	}
	return nil
}

func (p *Pack) checkPublicLookupRange() error {
	if !p.PublicLookup.Enabled {
		return nil
	}
	if p.PublicLookup.PerClientPerMinute <= 0 || p.PublicLookup.OverallPerMinute <= 0 {
		return invalid("publicLookup", "nonpositive rate limit")
	}
	return nil
}

// checkThresholds validates ordered thresholds and money values.
func (p *Pack) checkThresholds() error {
	var previous int64
	for i, band := range p.Sizes.Turnover {
		value, err := parseMoneyMinor(band.From, p.FractionalDigits)
		if err != nil {
			return invalid(settingSizesTurnover, reasonInvalidThreshold)
		}
		if i > 0 && value <= previous {
			return invalid(settingSizesTurnover, reasonUnorderedThresholds)
		}
		if band.Level != "small" && band.Level != "medium" && band.Level != "large" {
			return invalid(settingSizesTurnover, reasonUnknownSizeLevel)
		}
		previous = value
	}
	if !isSizeLevel(p.Sizes.ImporterMinimum) {
		return invalid("sizes.importerMinimum", reasonUnknownSizeLevel)
	}
	if !isSizeLevel(p.Sizes.Sector4690Minimum) {
		return invalid("sizes.sector4690Minimum", reasonUnknownSizeLevel)
	}

	if _, err := parseMoneyMinor(p.ServiceGroups.HNWIAssetThreshold, p.FractionalDigits); err != nil {
		return invalid("serviceGroups.hnwiAssetThreshold", reasonInvalidThreshold)
	}

	return p.checkVATRows()
}

func isSizeLevel(level string) bool {
	return level == "small" || level == "medium" || level == "large"
}

// knownExchangeFields is the vocabulary every grant field must come from.
var knownExchangeFields = map[string]bool{
	"issuer":                      true,
	"document_kind":               true,
	"document_number":             true,
	"official_name":               true,
	"birth_date":                  true,
	"incorporation_country":       true,
	"company_number":              true,
	"registered_name":             true,
	"incorporation_date":          true,
	"ownership_digest":            true,
	"phone":                       true,
	"country":                     true,
	"locality":                    true,
	"first_line":                  true,
	"bank_token":                  true,
	"subject_evidence_token":      true,
	"trader_id":                   true,
	"identifier_kind":             true,
	"official_display_name":       true,
	"import_role":                 true,
	"export_role":                 true,
	"eligibility":                 true,
	"pass_end":                    true,
	"review_indication":           true,
	"successor_trader_id":         true,
	"customs_trader_id":           true,
	"party_address":               true,
	"aeo_tier":                    true,
	"broker_mandates":             true,
	"party_communication":         true,
	"tax_residency_country":       true,
	"foreign_tin":                 true,
	"crs_classification":          true,
	"ultimate_parent_lei":         true,
	"event_reference":             true,
	"review_reasons":              true,
	"assessment_time":             true,
	"revision":                    true,
	fieldTIN:                      true,
	"active_indication":           true,
	"vat_registration_indication": true,
	"status":                      true,
	"effective_date":              true,
	"cessation_date":              true,
	"public_display_name":         true,
	"answer_time":                 true,
	"consultation_reference":      true,
	"field_paths":                 true,
}

// checkProfileChangeTiers validates that tier paths are distinct profile
// pointers. An empty table selects the built-in default classification.
func (p *Pack) checkProfileChangeTiers() error {
	tiers := p.ProfileChangeTiers
	if tiers.empty() {
		return nil
	}
	seen := map[string]bool{}
	for _, entry := range tiers.entries() {
		if !strings.HasPrefix(entry.path, profilePrefix) || len(entry.path) <= len(profilePrefix) || strings.ContainsAny(entry.path, " \t\n") {
			return invalid("profileChangeTiers", reasonInvalidFieldPath)
		}
		if seen[entry.path] {
			return invalid("profileChangeTiers", "duplicate field path")
		}
		seen[entry.path] = true
	}
	if p.ChangeTierForField("/profile/ownership") != ChangeTierHigh ||
		p.ChangeTierForField("/profile/tax_types") != ChangeTierHigh ||
		p.ChangeTierForField("/profile/branches") != ChangeTierMedium ||
		p.ChangeTierForField("/profile/directors") != ChangeTierMedium {
		return invalid("profileChangeTiers", "invalid branch, director, ownership or tax type tier")
	}
	return nil
}

// checkProfileFollowUp validates configured field paths and designated
// large-taxpayer sectors without naming any value in the failure.
func (p *Pack) checkProfileFollowUp() error {
	rules := p.ProfileFollowUp
	if rules.StandardYearMonths < 1 {
		return invalid("profileFollowUp.standardYearMonths", "must be positive")
	}
	if rules.MaxTransitionalMonths < 1 {
		return invalid("profileFollowUp.maxTransitionalMonths", "must be positive")
	}
	if rules.FinancialYearEndField != "" && !validProfilePointer(rules.FinancialYearEndField) {
		return invalid("profileFollowUp.financialYearEndField", reasonInvalidFieldPath)
	}
	if rules.PrimarySectorField != "" && !validProfilePointer(rules.PrimarySectorField) {
		return invalid("profileFollowUp.primarySectorField", reasonInvalidFieldPath)
	}
	if err := checkFollowUpPaths(rules.CertificateFields); err != nil {
		return err
	}
	if !p.hasOfficeCode(rules.LargeTaxpayerOffice) {
		return invalid("profileFollowUp.largeTaxpayerOffice", unknownOfficeReason)
	}
	if strings.TrimSpace(rules.LargeTaxpayerSegment) == "" || len(rules.LargeTaxpayerSegment) > 40 || strings.ContainsAny(rules.LargeTaxpayerSegment, " \t\n") {
		return invalid("profileFollowUp.largeTaxpayerSegment", "invalid segment")
	}
	return checkFollowUpSectors(p, rules.LargeTaxpayerSectors)
}

func checkFollowUpPaths(paths []string) error {
	seen := map[string]bool{}
	for _, path := range paths {
		if !validProfilePointer(path) {
			return invalid("profileFollowUp.certificateFields", reasonInvalidFieldPath)
		}
		if seen[path] {
			return invalid("profileFollowUp.certificateFields", "duplicate field path")
		}
		seen[path] = true
	}
	return nil
}

func checkFollowUpSectors(p *Pack, sectors []string) error {
	known := map[string]bool{}
	for _, sector := range p.Sectors {
		known[sector.Code] = true
	}
	seen := map[string]bool{}
	for _, code := range sectors {
		if !known[code] {
			return invalid("profileFollowUp.largeTaxpayerSectors", "unknown activity code")
		}
		if seen[code] {
			return invalid("profileFollowUp.largeTaxpayerSectors", "duplicate activity code")
		}
		seen[code] = true
	}
	return nil
}

func validProfilePointer(path string) bool {
	return strings.HasPrefix(path, profilePrefix) && len(path) > len(profilePrefix) &&
		!strings.ContainsAny(path, " \t\n")
}

// checkGrants validates grant dates, field scopes and overlaps.
func (p *Pack) checkGrants() error {
	type window struct {
		from, until time.Time
	}
	seen := map[string]window{}

	for _, g := range p.Grants {
		from, until, err := validateGrant(g)
		if err != nil {
			return err
		}
		key := g.Recipient + "/" + g.Purpose
		if existing, ok := seen[key]; ok && overlap(existing.from, existing.until, from, until) {
			return invalid("grants", "overlapping grants")
		}
		seen[key] = window{from: from, until: until}
	}
	return nil
}

func validateGrant(g Grant) (time.Time, time.Time, error) {
	if g.Recipient == "" {
		return time.Time{}, time.Time{}, invalid("grants", "missing recipient")
	}
	if g.Purpose == "" {
		return time.Time{}, time.Time{}, invalid("grants", "missing purpose")
	}
	from, err := parsePackDate(g.ValidFrom)
	if err != nil {
		return time.Time{}, time.Time{}, invalid("grants", reasonInvalidDate)
	}
	until, err := parsePackDate(g.ValidUntil)
	if err != nil {
		return time.Time{}, time.Time{}, invalid("grants", reasonInvalidDate)
	}
	if !until.After(from) {
		return time.Time{}, time.Time{}, invalid("grants", reasonInvalidDate)
	}
	if g.Recipient == "customs" && g.Purpose == "trader publication" && !slices.Contains(g.Fields, "trader_id") {
		return time.Time{}, time.Time{}, invalid("grants", "Customs publication requires trader_id")
	}
	if err := validateGrantFields(g.Fields); err != nil {
		return time.Time{}, time.Time{}, err
	}
	return from, until, nil
}

func validateGrantFields(fields []string) error {
	if len(fields) == 0 {
		return invalid("grants", "missing fields")
	}
	for _, field := range fields {
		if !knownExchangeFields[field] {
			return invalid("grants", "recipient asks for an unrecognised field")
		}
	}
	return nil
}

func overlap(aFrom, aUntil, bFrom, bUntil time.Time) bool {
	return aFrom.Before(bUntil) && bFrom.Before(aUntil)
}

func parsePackDate(s string) (time.Time, error) {
	return time.Parse(isoDateLayout, strings.TrimSpace(s))
}

func (p *Pack) checkAgeBounds() error {
	if p.MinimumAge <= 0 {
		return invalid("minimumAge", reasonImpossibleRange)
	}
	if p.MaximumPlausibleAge < p.MinimumAge {
		return invalid("maximumPlausibleAge", reasonImpossibleRange)
	}
	const setting = "ageBandStarts"
	if len(p.AgeBandStarts) == 0 || p.AgeBandStarts[0] != 0 {
		return invalid(setting, reasonInvalidThreshold)
	}
	for i, start := range p.AgeBandStarts {
		if start > p.MaximumPlausibleAge || (i > 0 && start <= p.AgeBandStarts[i-1]) {
			return invalid(setting, reasonUnorderedThresholds)
		}
	}
	return nil
}

func (p *Pack) checkDigitalVAT() error {
	if !p.HasTaxType(TaxTypeVAT) {
		return invalid(settingTaxTypes, "digital VAT requires VAT")
	}
	const setting = "digitalVatDomesticRequirements"
	if p.DigitalVATDomesticRequirements == nil {
		return invalid(setting, "explicit list required")
	}
	seen := map[string]bool{}
	for _, field := range p.DigitalVATDomesticRequirements {
		switch field {
		case "address", "bank", "fiscal_representative":
		default:
			return invalid(setting, "unknown domestic requirement")
		}
		if seen[field] {
			return invalid(setting, reasonDuplicateCode)
		}
		seen[field] = true
	}
	return nil
}

func (p *Pack) checkAccountBinding() error {
	b := p.AccountBinding
	if b.Maximum <= 0 {
		return invalid("accountBinding.maximum", reasonInvalidThreshold)
	}
	for field, n := range map[string]int{"windowMinutes": b.WindowMinutes, "codeMinutes": b.CodeMinutes} {
		if n <= 0 || int64(n) > int64(math.MaxInt64/time.Minute) {
			return invalid("accountBinding."+field, reasonImpossibleRange)
		}
	}
	return nil
}
