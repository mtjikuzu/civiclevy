package countrypack

import (
	"strings"
	"unicode"
)

// MaritalStatus defines the spouse requirement for an individual profile.
type MaritalStatus struct {
	Code           string `json:"code"`
	RequiresSpouse bool   `json:"requiresSpouse"`
}

func (p *Pack) checkMaritalStatuses() error {
	const setting = "maritalStatuses"
	if len(p.MaritalStatuses) == 0 {
		return invalid(setting, reasonMissingCode)
	}
	for _, status := range p.MaritalStatuses {
		if strings.ContainsFunc(status.Code, unicode.IsSpace) || strings.ContainsFunc(status.Code, unicode.IsControl) {
			return invalid(setting, reasonInconsistentFormat)
		}
	}
	return unique(setting, p.MaritalStatuses, func(s MaritalStatus) string { return s.Code })
}

// FindMaritalStatus looks up an optional profile code.
func (p *Pack) FindMaritalStatus(code *string) (MaritalStatus, bool) {
	if code != nil {
		for _, status := range p.MaritalStatuses {
			if status.Code == *code {
				return status, true
			}
		}
	}
	return MaritalStatus{}, false
}
