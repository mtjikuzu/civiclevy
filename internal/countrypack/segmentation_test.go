package countrypack

import "testing"

func segmentationPack(t *testing.T) *Pack {
	t.Helper()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	return pack
}

func baseSegmentationFacts() SegmentationFacts {
	return SegmentationFacts{
		TaxChoiceFacts: TaxChoiceFacts{
			EconomicActivity: true,
			AnnualTurnover:   "0.00",
		},
		Kind: PartyKindIndividual,
	}
}

func TestSegmentationSizeBoundariesWithoutTradeIntent(t *testing.T) {
	t.Parallel()
	pack := segmentationPack(t)
	cases := []sizeBoundaryCase{
		{name: "one minor unit below small", turnover: "99999.99", size: SizeMicro, threshold: "100000.00", reason: ReasonTurnoverBelowSmall},
		{name: "exactly at small", turnover: "100000", size: SizeSmall, threshold: "100000.00", reason: ReasonTurnoverAtOrAboveSmall},
		{name: "small with scale", turnover: "100000.00", size: SizeSmall, threshold: "100000.00", reason: ReasonTurnoverAtOrAboveSmall},
		{name: "one minor unit below medium", turnover: "999999.99", size: SizeSmall, threshold: "100000.00", reason: ReasonTurnoverAtOrAboveSmall},
		{name: "exactly at medium", turnover: "1000000", size: SizeMedium, threshold: "1000000.00", reason: ReasonTurnoverAtOrAboveMedium},
		{name: "one minor unit below large", turnover: "9999999.99", size: SizeMedium, threshold: "1000000.00", reason: ReasonTurnoverAtOrAboveMedium},
		{name: "exactly at large", turnover: "10000000", size: SizeLarge, threshold: "10000000.00", reason: ReasonTurnoverAtOrAboveLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertSizeBoundaryCase(t, pack, tc)
		})
	}
}

type sizeBoundaryCase struct {
	name      string
	turnover  string
	size      string
	threshold string
	reason    string
}

func assertSizeBoundaryCase(t *testing.T, pack *Pack, tc sizeBoundaryCase) {
	t.Helper()
	facts := baseSegmentationFacts()
	facts.AnnualTurnover = tc.turnover
	decision := pack.EvaluateSegmentation(facts)
	assertClassified(t, decision)
	if decision.Size != tc.size || decision.SizeDecision.Size != tc.size {
		t.Fatalf("size = %q / %q, want %q (decision %+v)", decision.Size, decision.SizeDecision.Size, tc.size, decision)
	}
	if decision.SizeDecision.RuleID != SizeRuleThreshold {
		t.Fatalf("size rule = %q, want %q", decision.SizeDecision.RuleID, SizeRuleThreshold)
	}
	if decision.SizeDecision.Threshold != tc.threshold {
		t.Fatalf("size threshold = %q, want %q", decision.SizeDecision.Threshold, tc.threshold)
	}
	if len(decision.SizeDecision.Reasons) != 1 || decision.SizeDecision.Reasons[0] != tc.reason {
		t.Fatalf("size reasons = %v, want [%s]", decision.SizeDecision.Reasons, tc.reason)
	}
	for _, floorReason := range []string{ReasonImporterFloorApplied, ReasonSector4690FloorApplied} {
		if containsReason(decision.Reasons, floorReason) {
			t.Fatalf("unexpected floor reason %q in %+v", floorReason, decision)
		}
	}
}

func TestSegmentationLowTurnover4690ExporterIsMedium(t *testing.T) {
	t.Parallel()
	pack := segmentationPack(t)
	facts := baseSegmentationFacts()
	facts.Kind = PartyKindOrganisation
	facts.AnnualTurnover = "50000.00"
	facts.ExportIntent = true
	facts.PrimarySector = Sector4690
	decision := pack.EvaluateSegmentation(facts)
	assertClassified(t, decision)
	if decision.Size != SizeMedium {
		t.Fatalf("size = %q, want %q (decision %+v)", decision.Size, SizeMedium, decision)
	}
	if decision.ServiceGroup != ServiceGroupSME {
		t.Fatalf("service group = %q, want %q", decision.ServiceGroup, ServiceGroupSME)
	}
	if decision.SizeDecision.RuleID != SizeRuleSector4690Floor || decision.SizeDecision.Threshold != "1000000.00" {
		t.Fatalf("decisive size rule = %+v", decision.SizeDecision)
	}
	wantReasons := []string{ReasonTurnoverBelowSmall, ReasonImporterFloorApplied, ReasonSector4690FloorApplied}
	if len(decision.SizeDecision.Reasons) != len(wantReasons) {
		t.Fatalf("size reasons = %v, want %v", decision.SizeDecision.Reasons, wantReasons)
	}
	for i, reason := range wantReasons {
		if decision.SizeDecision.Reasons[i] != reason {
			t.Fatalf("size reasons = %v, want %v", decision.SizeDecision.Reasons, wantReasons)
		}
	}
}

func TestSegmentationHighAssetIndividualReceivesHNWI(t *testing.T) {
	t.Parallel()
	pack := segmentationPack(t)
	cases := []highAssetCase{
		{name: "at threshold with micro size", kind: PartyKindIndividual, turnover: "1000.00", assets: "5000000.00", wantSize: SizeMicro, wantGroup: ServiceGroupHNWI, wantHNWI: true, wantRuleID: ServiceGroupRuleHNWI},
		{name: "above threshold overriding large", kind: PartyKindIndividual, turnover: "20000000.00", assets: "9000000.50", wantSize: SizeLarge, wantGroup: ServiceGroupHNWI, wantHNWI: true, wantRuleID: ServiceGroupRuleHNWI},
		{name: "above threshold overriding informal", kind: PartyKindIndividual, turnover: "1000.00", assets: "5000000.00", informal: true, wantSize: SizeMicro, wantGroup: ServiceGroupHNWI, wantHNWI: true, wantRuleID: ServiceGroupRuleHNWI},
		{name: "one minor unit below threshold", kind: PartyKindIndividual, turnover: "1000.00", assets: "4999999.99", wantSize: SizeMicro, wantGroup: ServiceGroupSME, wantRuleID: ServiceGroupRuleSME},
		{name: "organisation does not qualify", kind: PartyKindOrganisation, turnover: "1000.00", assets: "9000000.00", wantSize: SizeMicro, wantGroup: ServiceGroupSME, wantRuleID: ServiceGroupRuleSME},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertHighAssetCase(t, pack, tc)
		})
	}
}

type highAssetCase struct {
	name       string
	kind       string
	turnover   string
	assets     string
	informal   bool
	wantSize   string
	wantGroup  string
	wantHNWI   bool
	wantRuleID string
}

func assertHighAssetCase(t *testing.T, pack *Pack, tc highAssetCase) {
	t.Helper()
	facts := baseSegmentationFacts()
	facts.Kind = tc.kind
	facts.AnnualTurnover = tc.turnover
	facts.DeclaredNetAssets = tc.assets
	facts.InformalActivity = tc.informal
	decision := pack.EvaluateSegmentation(facts)
	assertClassified(t, decision)
	if decision.Size != tc.wantSize || decision.ServiceGroup != tc.wantGroup {
		t.Fatalf("size/group = %q/%q, want %q/%q", decision.Size, decision.ServiceGroup, tc.wantSize, tc.wantGroup)
	}
	if decision.ServiceGroupDecision.RuleID != tc.wantRuleID {
		t.Fatalf("group rule = %q, want %q", decision.ServiceGroupDecision.RuleID, tc.wantRuleID)
	}
	if decision.ServiceGroupDecision.Threshold != "5000000.00" && tc.wantHNWI {
		t.Fatalf("group threshold = %q, want HNWI threshold", decision.ServiceGroupDecision.Threshold)
	}
	if tc.wantHNWI {
		if !containsReason(decision.ServiceGroupDecision.Reasons, ReasonHNWIThresholdMet) ||
			!containsReason(decision.ServiceGroupDecision.Reasons, ReasonPrecedenceHNWI) {
			t.Fatalf("HNWI reasons = %v", decision.ServiceGroupDecision.Reasons)
		}
	}
	if !tc.wantHNWI && containsReason(decision.ServiceGroupDecision.Reasons, ReasonHNWIThresholdMet) {
		t.Fatalf("unexpected HNWI reason in %v", decision.ServiceGroupDecision.Reasons)
	}
}

func TestSegmentationTradeFloorsAndExplanation(t *testing.T) {
	t.Parallel()
	pack := segmentationPack(t)
	cases := []tradeFloorCase{
		{
			name: "importer minimum raises micro to small", turnover: "100.00", sector: "6201", importIntent: true,
			wantSize: SizeSmall, wantRuleID: SizeRuleImporterFloor, wantThreshold: "100000.00",
			wantReasons: []string{ReasonTurnoverBelowSmall, ReasonImporterFloorApplied}, forbidReasons: []string{ReasonSector4690FloorApplied},
		},
		{
			name: "exporter minimum raises micro to small", turnover: "100.00", sector: "6201", exportIntent: true,
			wantSize: SizeSmall, wantRuleID: SizeRuleImporterFloor, wantThreshold: "100000.00",
			wantReasons: []string{ReasonTurnoverBelowSmall, ReasonImporterFloorApplied},
		},
		{
			name: "sector 4690 without intent keeps micro", turnover: "50000.00", sector: Sector4690,
			wantSize: SizeMicro, wantRuleID: SizeRuleThreshold, wantThreshold: "100000.00",
			wantReasons: []string{ReasonTurnoverBelowSmall}, forbidReasons: []string{ReasonSector4690FloorApplied, ReasonImporterFloorApplied},
		},
		{
			name: "4690 importer applies both floors to medium", turnover: "50000.00", sector: Sector4690, importIntent: true,
			wantSize: SizeMedium, wantRuleID: SizeRuleSector4690Floor, wantThreshold: "1000000.00",
			wantReasons: []string{ReasonTurnoverBelowSmall, ReasonImporterFloorApplied, ReasonSector4690FloorApplied},
		},
		{
			name: "4690 exporter raises small to medium", turnover: "500000.00", sector: Sector4690, exportIntent: true,
			wantSize: SizeMedium, wantRuleID: SizeRuleSector4690Floor, wantThreshold: "1000000.00",
			wantReasons: []string{ReasonTurnoverAtOrAboveSmall, ReasonSector4690FloorApplied}, forbidReasons: []string{ReasonImporterFloorApplied},
		},
		{
			name: "floor never lowers large", turnover: "20000000.00", sector: Sector4690, exportIntent: true,
			wantSize: SizeLarge, wantRuleID: SizeRuleThreshold, wantThreshold: "10000000.00",
			wantReasons: []string{ReasonTurnoverAtOrAboveLarge}, forbidReasons: []string{ReasonImporterFloorApplied, ReasonSector4690FloorApplied},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertTradeFloorCase(t, pack, tc)
		})
	}
}

type tradeFloorCase struct {
	name          string
	turnover      string
	sector        string
	importIntent  bool
	exportIntent  bool
	wantSize      string
	wantRuleID    string
	wantThreshold string
	wantReasons   []string
	forbidReasons []string
}

func assertTradeFloorCase(t *testing.T, pack *Pack, tc tradeFloorCase) {
	t.Helper()
	facts := baseSegmentationFacts()
	facts.AnnualTurnover = tc.turnover
	facts.PrimarySector = tc.sector
	facts.ImportIntent = tc.importIntent
	facts.ExportIntent = tc.exportIntent
	decision := pack.EvaluateSegmentation(facts)
	assertClassified(t, decision)
	if decision.Size != tc.wantSize {
		t.Fatalf("size = %q, want %q", decision.Size, tc.wantSize)
	}
	if decision.SizeDecision.RuleID != tc.wantRuleID || decision.SizeDecision.Threshold != tc.wantThreshold {
		t.Fatalf("decisive size rule = %+v, want rule %q threshold %q", decision.SizeDecision, tc.wantRuleID, tc.wantThreshold)
	}
	if len(decision.SizeDecision.Reasons) != len(tc.wantReasons) {
		t.Fatalf("size reasons = %v, want %v", decision.SizeDecision.Reasons, tc.wantReasons)
	}
	for i, reason := range tc.wantReasons {
		if decision.SizeDecision.Reasons[i] != reason {
			t.Fatalf("size reasons = %v, want %v", decision.SizeDecision.Reasons, tc.wantReasons)
		}
	}
	for _, reason := range tc.forbidReasons {
		if containsReason(decision.Reasons, reason) {
			t.Fatalf("unexpected reason %q in %v", reason, decision.Reasons)
		}
	}
}

func TestSegmentationServiceGroupPrecedence(t *testing.T) {
	t.Parallel()
	pack := segmentationPack(t)
	cases := []serviceGroupCase{
		{
			name: "HNWI precedes large", kind: PartyKindIndividual, turnover: "20000000.00", assets: "5000000.00", economic: true,
			wantSize: SizeLarge, wantGroup: ServiceGroupHNWI, wantRuleID: ServiceGroupRuleHNWI,
			wantReasons: []string{ReasonHNWIThresholdMet, ReasonPrecedenceHNWI}, forbidReasons: []string{ReasonPrecedenceLarge},
		},
		{
			name: "HNWI precedes informal and SME", kind: PartyKindIndividual, turnover: "1000.00", assets: "5000000.00", informal: true, economic: true,
			wantSize: SizeMicro, wantGroup: ServiceGroupHNWI, wantRuleID: ServiceGroupRuleHNWI,
			wantReasons: []string{ReasonHNWIThresholdMet, ReasonPrecedenceHNWI}, forbidReasons: []string{ReasonPrecedenceInformal, ReasonPrecedenceSME},
		},
		{
			name: "large routes to large", kind: PartyKindIndividual, turnover: "10000000.00", assets: "100.00", economic: true,
			wantSize: SizeLarge, wantGroup: ServiceGroupLarge, wantRuleID: ServiceGroupRuleLarge,
			wantReasons: []string{ReasonServiceGroupLarge, ReasonPrecedenceLarge},
		},
		{
			name: "informal micro precedes SME", kind: PartyKindIndividual, turnover: "1000.00", informal: true, economic: true,
			wantSize: SizeMicro, wantGroup: ServiceGroupInformal, wantRuleID: ServiceGroupRuleInformal,
			wantReasons: []string{ReasonServiceGroupInformal, ReasonPrecedenceInformal}, forbidReasons: []string{ReasonPrecedenceSME},
		},
		{
			name: "remaining micro routes to SME", kind: PartyKindIndividual, turnover: "1000.00", economic: true,
			wantSize: SizeMicro, wantGroup: ServiceGroupSME, wantRuleID: ServiceGroupRuleSME,
			wantReasons: []string{ReasonServiceGroupSME, ReasonPrecedenceSME},
		},
		{
			name: "medium informal is not informal", kind: PartyKindIndividual, turnover: "1000000.00", informal: true, economic: true,
			wantSize: SizeMedium, wantGroup: ServiceGroupSME, wantRuleID: ServiceGroupRuleSME,
			wantReasons: []string{ReasonServiceGroupSME, ReasonPrecedenceSME}, forbidReasons: []string{ReasonPrecedenceInformal},
		},
		{
			name: "organisation small routes to SME", kind: PartyKindOrganisation, turnover: "100000.00", economic: true,
			wantSize: SizeSmall, wantGroup: ServiceGroupSME, wantRuleID: ServiceGroupRuleSME,
			wantReasons: []string{ReasonServiceGroupSME, ReasonPrecedenceSME},
		},
		{
			name: "remaining individual routes to individual", kind: PartyKindIndividual, turnover: "0.00", economic: false,
			wantSize: SizeIndividual, wantGroup: ServiceGroupIndividual, wantRuleID: ServiceGroupRuleIndividual,
			wantReasons: []string{ReasonServiceGroupIndividual, ReasonPrecedenceIndividual},
		},
		{
			name: "temporary party is customs only without domestic size", kind: PartyKindIndividual, temporary: true,
			wantSize: "", wantGroup: ServiceGroupCustomsOnly, wantRuleID: ServiceGroupRuleTemporary,
			wantReasons: []string{ReasonTemporaryNoDomesticSize, ReasonTemporaryCustomsOnly}, forbidReasons: []string{ReasonPrecedenceHNWI},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertServiceGroupCase(t, pack, tc)
		})
	}
}

type serviceGroupCase struct {
	name          string
	kind          string
	turnover      string
	assets        string
	informal      bool
	economic      bool
	temporary     bool
	wantSize      string
	wantGroup     string
	wantRuleID    string
	wantReasons   []string
	forbidReasons []string
}

func assertServiceGroupCase(t *testing.T, pack *Pack, tc serviceGroupCase) {
	t.Helper()
	facts := baseSegmentationFacts()
	facts.Kind = tc.kind
	facts.AnnualTurnover = tc.turnover
	facts.DeclaredNetAssets = tc.assets
	facts.InformalActivity = tc.informal
	facts.EconomicActivity = tc.economic
	facts.Temporary = tc.temporary
	decision := pack.EvaluateSegmentation(facts)
	assertClassified(t, decision)
	if decision.Size != tc.wantSize || decision.ServiceGroup != tc.wantGroup {
		t.Fatalf("size/group = %q/%q, want %q/%q", decision.Size, decision.ServiceGroup, tc.wantSize, tc.wantGroup)
	}
	if decision.ServiceGroupDecision.RuleID != tc.wantRuleID {
		t.Fatalf("group rule = %q, want %q", decision.ServiceGroupDecision.RuleID, tc.wantRuleID)
	}
	for _, reason := range tc.wantReasons {
		if !containsReason(decision.ServiceGroupDecision.Reasons, reason) && !containsReason(decision.Reasons, reason) {
			t.Fatalf("missing reason %q in group %v / all %v", reason, decision.ServiceGroupDecision.Reasons, decision.Reasons)
		}
	}
	for _, reason := range tc.forbidReasons {
		if containsReason(decision.Reasons, reason) {
			t.Fatalf("unexpected reason %q in %v", reason, decision.Reasons)
		}
	}
}

func TestSegmentationRefusalsAndNonTradingIndividual(t *testing.T) {
	t.Parallel()
	pack := segmentationPack(t)
	t.Run("non-trading individual receives individual", func(t *testing.T) {
		t.Parallel()
		assertNonTradingIndividual(t, pack)
	})

	refusals := []struct {
		name    string
		mutate  func(*SegmentationFacts)
		reasons []string
	}{
		{
			name: "positive turnover without economic activity",
			mutate: func(f *SegmentationFacts) {
				f.EconomicActivity = false
				f.AnnualTurnover = "1.00"
			},
			reasons: []string{ReasonNoEconomicActivity, ReasonEconomicActivityRequired},
		},
		{
			name: "employees without economic activity",
			mutate: func(f *SegmentationFacts) {
				f.EconomicActivity = false
				f.EmployeeCount = 1
			},
			reasons: []string{ReasonNoEconomicActivity, ReasonEconomicActivityRequired},
		},
		{
			name: "trade intent without economic activity",
			mutate: func(f *SegmentationFacts) {
				f.EconomicActivity = false
				f.ImportIntent = true
			},
			reasons: []string{ReasonNoEconomicActivity, ReasonEconomicActivityRequired},
		},
		{
			name: "organisation without economic activity",
			mutate: func(f *SegmentationFacts) {
				f.Kind = PartyKindOrganisation
				f.EconomicActivity = false
			},
			reasons: []string{ReasonEconomicActivityRequired},
		},
		{
			name: "missing turnover",
			mutate: func(f *SegmentationFacts) {
				f.AnnualTurnover = ""
			},
			reasons: []string{ReasonAnnualTurnoverMissing},
		},
		{
			name: "invalid turnover",
			mutate: func(f *SegmentationFacts) {
				f.AnnualTurnover = "many"
			},
			reasons: []string{ReasonAnnualTurnoverInvalid},
		},
		{
			name: "invalid declared net assets",
			mutate: func(f *SegmentationFacts) {
				f.DeclaredNetAssets = "1.001"
			},
			reasons: []string{ReasonDeclaredNetAssetsInvalid},
		},
		{
			name: "invalid party kind",
			mutate: func(f *SegmentationFacts) {
				f.Kind = "trust"
			},
			reasons: []string{ReasonPartyKindInvalid},
		},
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			facts := baseSegmentationFacts()
			tc.mutate(&facts)
			assertRefusedFacts(t, pack.EvaluateSegmentation(facts), tc.reasons)
		})
	}
}

func assertNonTradingIndividual(t *testing.T, pack *Pack) {
	t.Helper()
	facts := baseSegmentationFacts()
	facts.EconomicActivity = false
	facts.AnnualTurnover = "0.00"
	decision := pack.EvaluateSegmentation(facts)
	assertClassified(t, decision)
	if decision.Size != SizeIndividual || decision.ServiceGroup != ServiceGroupIndividual {
		t.Fatalf("size/group = %q/%q, want individual/individual", decision.Size, decision.ServiceGroup)
	}
	if decision.SizeDecision.RuleID != SizeRuleIndividual || !containsReason(decision.SizeDecision.Reasons, ReasonNonTradingIndividual) {
		t.Fatalf("size decision = %+v", decision.SizeDecision)
	}
}

func assertRefusedFacts(t *testing.T, decision SegmentationDecision, wantReasons []string) {
	t.Helper()
	if decision.Outcome != SegmentationOutcomeRefused || decision.RuleID != SegmentationRuleFacts {
		t.Fatalf("decision = %+v, want refused", decision)
	}
	if decision.PackVersion != "EXAMPLE-1" {
		t.Fatalf("pack version = %q", decision.PackVersion)
	}
	if decision.Size != "" || decision.ServiceGroup != "" {
		t.Fatalf("refused decision fabricated outputs: %+v", decision)
	}
	for _, reason := range wantReasons {
		if !containsReason(decision.Reasons, reason) {
			t.Fatalf("reasons = %v, want %q", decision.Reasons, reason)
		}
	}
}

func assertClassified(t *testing.T, decision SegmentationDecision) {
	t.Helper()
	if decision.Outcome != SegmentationOutcomeClassified {
		t.Fatalf("outcome = %q, want %q (decision %+v)", decision.Outcome, SegmentationOutcomeClassified, decision)
	}
	if decision.RuleID != RuleSegmentation || decision.PackVersion != "EXAMPLE-1" {
		t.Fatalf("decision metadata = %+v", decision)
	}
	if len(decision.Reasons) == 0 {
		t.Fatalf("decision has no explanation: %+v", decision)
	}
}
