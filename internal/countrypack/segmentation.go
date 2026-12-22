package countrypack

import "strings"

// Party kinds understood by the segmentation rules.
const (
	PartyKindIndividual   = "individual"
	PartyKindOrganisation = "organisation"
)

// Sector4690 is the general wholesale sector carrying a Medium floor.
const Sector4690 = "4690"

// Size bands returned by segmentation. Individual is the non-trading
// individual band; the remaining four are economic-activity bands.
const (
	SizeIndividual = "individual"
	SizeMicro      = "micro"
	SizeSmall      = "small"
	SizeMedium     = "medium"
	SizeLarge      = "large"
)

// Service groups returned by segmentation.
const (
	ServiceGroupHNWI        = "hnwi"
	ServiceGroupLarge       = "large"
	ServiceGroupInformal    = "informal"
	ServiceGroupSME         = "sme"
	ServiceGroupIndividual  = "individual"
	ServiceGroupCustomsOnly = "customs_only"
)

// Segmentation decision outcomes.
const (
	SegmentationOutcomeClassified = "classified"
	SegmentationOutcomeRefused    = "refused"
)

// Rule identifiers recorded with a segmentation decision.
const (
	RuleSegmentation           = "segmentation.classify"
	SegmentationRuleFacts      = "segmentation.facts"
	SizeRuleIndividual         = "size.non_trading_individual"
	SizeRuleThreshold          = "size.turnover_threshold"
	SizeRuleImporterFloor      = "size.importer_floor"
	SizeRuleSector4690Floor    = "size.sector_4690_floor"
	SizeRuleFacts              = "size.facts"
	SizeRuleTemporary          = "size.temporary_not_applicable"
	ServiceGroupRuleTemporary  = "service_group.temporary_customs_only"
	ServiceGroupRuleHNWI       = "service_group.hnwi"
	ServiceGroupRuleLarge      = "service_group.large"
	ServiceGroupRuleInformal   = "service_group.informal"
	ServiceGroupRuleSME        = "service_group.sme"
	ServiceGroupRuleIndividual = "service_group.individual"
	ServiceGroupRuleFacts      = "service_group.facts"
)

// Reason codes recorded with segmentation decisions so a threshold, floor or
// precedence rule can be replayed.
const (
	ReasonNonTradingIndividual     = "non_trading_individual"
	ReasonTurnoverBelowSmall       = "turnover_below_small_threshold"
	ReasonTurnoverAtOrAboveSmall   = "turnover_at_or_above_small_threshold"
	ReasonTurnoverAtOrAboveMedium  = "turnover_at_or_above_medium_threshold"
	ReasonTurnoverAtOrAboveLarge   = "turnover_at_or_above_large_threshold"
	ReasonImporterFloorApplied     = "importer_or_exporter_minimum_applied"
	ReasonSector4690FloorApplied   = "sector_4690_minimum_applied"
	ReasonHNWIThresholdMet         = "net_assets_at_or_above_hnwi_threshold"
	ReasonPrecedenceHNWI           = "precedence_hnwi_first"
	ReasonServiceGroupLarge        = "size_large_routed_to_large"
	ReasonPrecedenceLarge          = "precedence_large_second"
	ReasonServiceGroupInformal     = "economically_active_informal_micro_routed_to_informal"
	ReasonPrecedenceInformal       = "precedence_informal_before_sme"
	ReasonServiceGroupSME          = "remaining_micro_small_medium_routed_to_sme"
	ReasonPrecedenceSME            = "remaining_after_hnwi_large_informal"
	ReasonServiceGroupIndividual   = "remaining_individual_routed_to_individual"
	ReasonPrecedenceIndividual     = "remaining_after_hnwi_large_informal_sme"
	ReasonTemporaryNoDomesticSize  = "temporary_party_no_domestic_size"
	ReasonTemporaryCustomsOnly     = "temporary_party_customs_only_pending_conversion"
	ReasonEconomicActivityRequired = "economic_activity_required_for_trading_indicators"
	ReasonDeclaredNetAssetsInvalid = "declared_net_assets_invalid"
	ReasonPartyKindInvalid         = "party_kind_invalid"
)

// SegmentationFacts are the profile facts section 4 classifies. It embeds the
// R7a TaxChoiceFacts contract instead of duplicating those inputs, and carries
// no identity or candidate data.
type SegmentationFacts struct {
	TaxChoiceFacts
	Subtype           string
	AssessedTurnover  string
	TaxPaid           string
	Kind              string
	PrimarySector     string
	DeclaredNetAssets string
	InformalActivity  bool
	Temporary         bool
}

// SizeDecision is the explainable size result. RuleID names the decisive rule,
// Threshold carries the configured band boundary or floor boundary in minor
// unit policy terms, and Reasons records every applied threshold and floor.
type SizeDecision struct {
	Size      string   `json:"size"`
	RuleID    string   `json:"rule_id"`
	Threshold string   `json:"threshold,omitempty"`
	Reasons   []string `json:"reasons"`
}

// ServiceGroupDecision is the explainable routing result. RuleID names the
// decisive precedence rule and Threshold carries the configured HNWI asset
// boundary when that rule decided the route.
type ServiceGroupDecision struct {
	ServiceGroup string   `json:"service_group"`
	RuleID       string   `json:"rule_id"`
	Threshold    string   `json:"threshold,omitempty"`
	Reasons      []string `json:"reasons"`
}

// SegmentationDecision carries both output dimensions, the pack edition and
// every applied reason. Temporary parties have no domestic size and route to
// customs_only pending conversion.
type SegmentationDecision struct {
	Comparisons          []SegmentComparison  `json:"comparisons,omitempty"`
	Outcome              string               `json:"outcome"`
	Size                 string               `json:"size"`
	ServiceGroup         string               `json:"service_group"`
	RuleID               string               `json:"rule_id"`
	PackVersion          string               `json:"pack_version"`
	Reasons              []string             `json:"reasons"`
	SizeDecision         SizeDecision         `json:"size_decision"`
	ServiceGroupDecision ServiceGroupDecision `json:"service_group_decision"`
}

// EvaluateSegmentation applies section 4's ordered size thresholds, trade
// floors and service-group precedence using exact minor-unit comparisons.
func (p *Pack) EvaluateSegmentation(facts SegmentationFacts) SegmentationDecision {
	if facts.Temporary {
		return p.temporarySegmentation()
	}
	if !isKnownPartyKind(facts.Kind) {
		return p.refuseSegmentation([]string{ReasonPartyKindInvalid})
	}
	amounts, refusal := p.segmentAmounts(facts)
	if refusal != "" {
		return p.refuseSegmentation([]string{refusal})
	}
	if !facts.EconomicActivity && hasTradingIndicators(facts, amounts.turnover) {
		return p.refuseSegmentation([]string{ReasonNoEconomicActivity, ReasonEconomicActivityRequired})
	}
	if !facts.EconomicActivity && facts.Kind != PartyKindIndividual {
		return p.refuseSegmentation([]string{ReasonEconomicActivityRequired})
	}
	assets, assetsKnown, assetRefusal := p.segmentationAssets(facts)
	if len(assetRefusal) > 0 {
		return p.refuseSegmentation(assetRefusal)
	}
	sizeDecision, sizeRefusal := p.evaluateSize(facts, amounts.turnover)
	if len(sizeRefusal) > 0 {
		return p.refuseSegmentation(sizeRefusal)
	}
	comparisons := p.compareSizeFacts(&sizeDecision, facts, amounts)
	groupDecision, groupRefusal := p.evaluateServiceGroup(facts, sizeDecision.Size, assets, assetsKnown)
	if len(groupRefusal) > 0 {
		return p.refuseSegmentation(groupRefusal)
	}
	decision := p.classifiedSegmentation(sizeDecision, groupDecision)
	if assetsKnown {
		comparisons = append(comparisons, SegmentComparison{ServiceGroupRuleHNWI, "declared_net_assets", facts.DeclaredNetAssets, p.ServiceGroups.HNWIAssetThreshold, groupDecision.ServiceGroup == ServiceGroupHNWI})
	}
	decision.Comparisons = comparisons
	return decision
}

func isKnownPartyKind(kind string) bool {
	return kind == PartyKindIndividual || kind == PartyKindOrganisation
}

func hasTradingIndicators(facts SegmentationFacts, turnoverMinor int64) bool {
	return turnoverMinor > 0 || facts.EmployeeCount > 0 || facts.ImportIntent || facts.ExportIntent
}

func (p *Pack) segmentationAssets(facts SegmentationFacts) (int64, bool, []string) {
	if facts.Kind != PartyKindIndividual || strings.TrimSpace(facts.DeclaredNetAssets) == "" {
		return 0, false, nil
	}
	minor, err := parseMoneyMinor(facts.DeclaredNetAssets, p.FractionalDigits)
	if err != nil {
		return 0, false, []string{ReasonDeclaredNetAssetsInvalid}
	}
	return minor, true, nil
}

func (p *Pack) evaluateSize(facts SegmentationFacts, turnoverMinor int64) (SizeDecision, []string) {
	if !facts.EconomicActivity {
		return SizeDecision{
			Size:    SizeIndividual,
			RuleID:  SizeRuleIndividual,
			Reasons: []string{ReasonNonTradingIndividual},
		}, nil
	}
	decision, err := p.turnoverSize(turnoverMinor)
	if err != nil {
		return SizeDecision{}, []string{ReasonRuleUnavailable}
	}
	return decision, nil
}

func (p *Pack) applyTradeFloors(decision *SizeDecision, facts SegmentationFacts) {
	if facts.ImportIntent || facts.ExportIntent {
		p.applySizeFloor(decision, p.Sizes.ImporterMinimum, SizeRuleImporterFloor, ReasonImporterFloorApplied)
	}
	if facts.PrimarySector == Sector4690 && (facts.ImportIntent || facts.ExportIntent) {
		p.applySizeFloor(decision, p.Sizes.Sector4690Minimum, SizeRuleSector4690Floor, ReasonSector4690FloorApplied)
	}
}

func (p *Pack) turnoverSize(turnoverMinor int64) (SizeDecision, error) {
	level := SizeMicro
	reason := ReasonTurnoverBelowSmall
	threshold := ""
	firstThreshold := ""
	for _, band := range p.Sizes.Turnover {
		value, err := parseMoneyMinor(band.From, p.FractionalDigits)
		if err != nil {
			return SizeDecision{}, err
		}
		if firstThreshold == "" {
			firstThreshold = band.From
		}
		if turnoverMinor >= value {
			level = band.Level
			reason = sizeThresholdReason(band.Level)
			threshold = band.From
		}
	}
	if threshold == "" {
		threshold = firstThreshold
	}
	return SizeDecision{
		Size:      level,
		RuleID:    SizeRuleThreshold,
		Threshold: threshold,
		Reasons:   []string{reason},
	}, nil
}

func sizeThresholdReason(level string) string {
	switch level {
	case SizeSmall:
		return ReasonTurnoverAtOrAboveSmall
	case SizeMedium:
		return ReasonTurnoverAtOrAboveMedium
	case SizeLarge:
		return ReasonTurnoverAtOrAboveLarge
	default:
		return ReasonTurnoverBelowSmall
	}
}

func (p *Pack) applySizeFloor(decision *SizeDecision, minimum, ruleID, reason string) {
	if sizeRank(minimum) <= sizeRank(decision.Size) {
		return
	}
	decision.Size = minimum
	decision.RuleID = ruleID
	decision.Threshold = p.sizeThresholdForLevel(minimum)
	decision.Reasons = append(decision.Reasons, reason)
}

func (p *Pack) sizeThresholdForLevel(level string) string {
	for _, band := range p.Sizes.Turnover {
		if band.Level == level {
			return band.From
		}
	}
	return ""
}

func sizeRank(level string) int {
	switch level {
	case SizeMicro:
		return 1
	case SizeSmall:
		return 2
	case SizeMedium:
		return 3
	case SizeLarge:
		return 4
	default:
		return 0
	}
}

func (p *Pack) evaluateServiceGroup(facts SegmentationFacts, size string, assetsMinor int64, assetsKnown bool) (ServiceGroupDecision, []string) {
	decision, refusal := p.hnwiDecision(facts, assetsMinor, assetsKnown)
	if refusal != nil {
		return ServiceGroupDecision{}, refusal
	}
	if decision != nil {
		return *decision, nil
	}
	switch {
	case size == SizeLarge:
		return ServiceGroupDecision{
			ServiceGroup: ServiceGroupLarge,
			RuleID:       ServiceGroupRuleLarge,
			Reasons:      []string{ReasonServiceGroupLarge, ReasonPrecedenceLarge},
		}, nil
	case isInformalMicro(facts, size):
		return ServiceGroupDecision{
			ServiceGroup: ServiceGroupInformal,
			RuleID:       ServiceGroupRuleInformal,
			Reasons:      []string{ReasonServiceGroupInformal, ReasonPrecedenceInformal},
		}, nil
	case size == SizeMicro || size == SizeSmall || size == SizeMedium:
		return ServiceGroupDecision{
			ServiceGroup: ServiceGroupSME,
			RuleID:       ServiceGroupRuleSME,
			Reasons:      []string{ReasonServiceGroupSME, ReasonPrecedenceSME},
		}, nil
	default:
		return ServiceGroupDecision{
			ServiceGroup: ServiceGroupIndividual,
			RuleID:       ServiceGroupRuleIndividual,
			Reasons:      []string{ReasonServiceGroupIndividual, ReasonPrecedenceIndividual},
		}, nil
	}
}

func (p *Pack) hnwiDecision(facts SegmentationFacts, assetsMinor int64, assetsKnown bool) (*ServiceGroupDecision, []string) {
	if facts.Kind != PartyKindIndividual || !assetsKnown {
		return nil, nil
	}
	threshold, err := parseMoneyMinor(p.ServiceGroups.HNWIAssetThreshold, p.FractionalDigits)
	if err != nil {
		return nil, []string{ReasonRuleUnavailable}
	}
	if assetsMinor < threshold {
		return nil, nil
	}
	return &ServiceGroupDecision{
		ServiceGroup: ServiceGroupHNWI,
		RuleID:       ServiceGroupRuleHNWI,
		Threshold:    p.ServiceGroups.HNWIAssetThreshold,
		Reasons:      []string{ReasonHNWIThresholdMet, ReasonPrecedenceHNWI},
	}, nil
}

func isInformalMicro(facts SegmentationFacts, size string) bool {
	return facts.Kind == PartyKindIndividual && facts.EconomicActivity && facts.InformalActivity && size == SizeMicro
}

func (p *Pack) temporarySegmentation() SegmentationDecision {
	size := SizeDecision{
		RuleID:  SizeRuleTemporary,
		Reasons: []string{ReasonTemporaryNoDomesticSize},
	}
	group := ServiceGroupDecision{
		ServiceGroup: ServiceGroupCustomsOnly,
		RuleID:       ServiceGroupRuleTemporary,
		Reasons:      []string{ReasonTemporaryCustomsOnly},
	}
	return p.classifiedSegmentation(size, group)
}

func (p *Pack) classifiedSegmentation(size SizeDecision, group ServiceGroupDecision) SegmentationDecision {
	reasons := make([]string, 0, len(size.Reasons)+len(group.Reasons))
	reasons = append(reasons, size.Reasons...)
	reasons = append(reasons, group.Reasons...)
	return SegmentationDecision{
		Outcome:              SegmentationOutcomeClassified,
		Size:                 size.Size,
		ServiceGroup:         group.ServiceGroup,
		RuleID:               RuleSegmentation,
		PackVersion:          p.Edition,
		Reasons:              reasons,
		SizeDecision:         size,
		ServiceGroupDecision: group,
	}
}

func (p *Pack) refuseSegmentation(reasons []string) SegmentationDecision {
	sizeReasons := append([]string{}, reasons...)
	groupReasons := append([]string{}, reasons...)
	return SegmentationDecision{
		Outcome:     SegmentationOutcomeRefused,
		RuleID:      SegmentationRuleFacts,
		PackVersion: p.Edition,
		Reasons:     sizeReasons,
		SizeDecision: SizeDecision{
			RuleID:  SizeRuleFacts,
			Reasons: sizeReasons,
		},
		ServiceGroupDecision: ServiceGroupDecision{
			RuleID:  ServiceGroupRuleFacts,
			Reasons: groupReasons,
		},
	}
}
