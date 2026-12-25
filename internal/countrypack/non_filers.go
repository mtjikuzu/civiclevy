package countrypack

import "slices"

const (
	maxEscalationDays = 3650

	settingNonFilers           = "filing.nonFilers.escalationDays"
	settingNonFilerGranularity = "filing.nonFilers.caseGranularity"

	// CaseGranularityOnePerPeriod asks Enforcement for one case per escalated
	// obligation period.
	CaseGranularityOnePerPeriod = "one_per_period"
	// CaseGranularityConsolidatedPerRegistration asks Enforcement for one case
	// per registration that covers all of its escalated periods.
	CaseGranularityConsolidatedPerRegistration = "consolidated_per_registration"
)

// FilingNonFilers holds the pack's non-filer escalation settings. Escalation
// days are counted after the effective due date and resolved by tax type and
// segment, with a required default.
type FilingNonFilers struct {
	CaseGranularity string               `json:"caseGranularity"`
	EscalationDays  FilingEscalationDays `json:"escalationDays"`
}

// FilingEscalationDays is the default escalation day plus optional overrides
// by tax type and by segment. A segment override takes precedence over a tax
// type override when both match.
type FilingEscalationDays struct {
	Default   int            `json:"default"`
	ByTaxType map[string]int `json:"byTaxType,omitempty"`
	BySegment map[string]int `json:"bySegment,omitempty"`
}

// EscalationDays returns the number of days after the effective due date an
// overdue obligation may remain overdue before it escalates. A nil pack returns
// zero so a missing dependency fails loudly.
func (p *Pack) EscalationDays(taxType, segment string) int {
	if p == nil {
		return 0
	}
	settings := p.Filing.NonFilers.EscalationDays
	if segment != "" {
		if days, ok := settings.BySegment[segment]; ok {
			return days
		}
	}
	if taxType != "" {
		if days, ok := settings.ByTaxType[taxType]; ok {
			return days
		}
	}
	return settings.Default
}

func (p *Pack) checkNonFilers() error {
	settings := p.Filing.NonFilers.EscalationDays
	if !validEscalationDays(settings.Default) {
		return invalid(settingNonFilers+".default", reasonImpossibleRange)
	}
	for taxType, days := range settings.ByTaxType {
		if _, ok := p.TaxDefinition(taxType); !ok {
			return invalid(settingNonFilers+".byTaxType", "unknown tax type")
		}
		if !validEscalationDays(days) {
			return invalid(settingNonFilers+".byTaxType."+taxType, reasonImpossibleRange)
		}
	}
	allowed := []string{SizeIndividual, SizeMicro, SizeSmall, SizeMedium, SizeLarge,
		ServiceGroupHNWI, ServiceGroupSME, ServiceGroupInformal, ServiceGroupCustomsOnly}
	for segment, days := range settings.BySegment {
		if !slices.Contains(allowed, segment) {
			return invalid(settingNonFilers+".bySegment", "unknown segment")
		}
		if !validEscalationDays(days) {
			return invalid(settingNonFilers+".bySegment."+segment, reasonImpossibleRange)
		}
	}
	return p.checkNonFilerCaseGranularity()
}

func validEscalationDays(days int) bool {
	return days > 0 && days <= maxEscalationDays
}

func (p *Pack) checkNonFilerCaseGranularity() error {
	switch p.Filing.NonFilers.CaseGranularity {
	case CaseGranularityOnePerPeriod, CaseGranularityConsolidatedPerRegistration:
		return nil
	default:
		return invalid(settingNonFilerGranularity, "unknown case granularity")
	}
}
