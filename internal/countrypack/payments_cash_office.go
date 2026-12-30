package countrypack

import "slices"

// Cash office payment modes accepted by the pack.
const (
	CashOfficeModeCash   = "cash"
	CashOfficeModeCheque = "cheque"
	CashOfficeModeCard   = "card"
)

const settingPaymentsCashOffice = "payments.cashOffice"

var cashOfficeModeKinds = map[string]bool{
	CashOfficeModeCash:   true,
	CashOfficeModeCheque: true,
	CashOfficeModeCard:   true,
}

var cashOfficeModes = []string{
	CashOfficeModeCash,
	CashOfficeModeCheque,
	CashOfficeModeCard,
}

// CashOfficePolicy configures counter payment modes, their sunset days, the
// dishonour reason codes, the cashier strike limit and window, and the revenue
// codes used for till shortages and surpluses.
type CashOfficePolicy struct {
	Enabled          bool                      `json:"enabled"`
	Modes            map[string]CashOfficeMode `json:"modes,omitempty"`
	DishonourReasons []string                  `json:"dishonourReasons,omitempty"`
	StrikeLimit      int                       `json:"strikeLimit,omitempty"`
	StrikeWindowDays int                       `json:"strikeWindowDays,omitempty"`
	RecoveryCode     string                    `json:"recoveryCode,omitempty"`
	SurplusCode      string                    `json:"surplusCode,omitempty"`
}

// CashOfficeMode is one counter payment mode and the day it stops accepting
// new payments. A sunset day is the first excluded day; omitted means no
// sunset within the pack edition.
type CashOfficeMode struct {
	SunsetDay string `json:"sunsetDay,omitempty"`
}

func (p *Pack) checkPaymentsCashOffice() error {
	policy := p.Payments.CashOffice
	configured := policy.Enabled || len(policy.Modes) > 0 || len(policy.DishonourReasons) > 0 ||
		policy.StrikeLimit > 0 || policy.StrikeWindowDays > 0
	if !configured {
		return nil
	}
	if err := policy.checkModes(); err != nil {
		return err
	}
	if err := policy.checkDishonourReasons(); err != nil {
		return err
	}
	if policy.StrikeLimit < 1 {
		return invalid(settingPaymentsCashOffice+".strikeLimit", reasonImpossibleRange)
	}
	if policy.StrikeWindowDays < 1 {
		return invalid(settingPaymentsCashOffice+".strikeWindowDays", reasonImpossibleRange)
	}
	if !policy.Enabled {
		return nil
	}
	return p.checkCashOfficeCodes(policy)
}

func (p *Pack) checkCashOfficeCodes(policy CashOfficePolicy) error {
	for _, item := range []struct{ setting, code string }{
		{"recoveryCode", policy.RecoveryCode},
		{"surplusCode", policy.SurplusCode},
	} {
		if item.code == "" {
			return invalid(settingPaymentsCashOffice+"."+item.setting, reasonMissingCode)
		}
		if _, ok := p.RevenueAccount(item.code); !ok {
			return invalid(settingPaymentsCashOffice+"."+item.setting, "unknown revenue code")
		}
	}
	return nil
}

// CashOfficeRecoveryCode returns the pack's revenue code for a recovered till shortage.
func (p *Pack) CashOfficeRecoveryCode() string {
	if p == nil {
		return ""
	}
	return p.Payments.CashOffice.RecoveryCode
}

// CashOfficeSurplusCode returns the pack's revenue code for a till surplus.
func (p *Pack) CashOfficeSurplusCode() string {
	if p == nil {
		return ""
	}
	return p.Payments.CashOffice.SurplusCode
}

func (c CashOfficePolicy) checkModes() error {
	for _, mode := range cashOfficeModes {
		configured, ok := c.Modes[mode]
		if !ok {
			return invalid(settingPaymentsCashOffice+".modes", "missing mode")
		}
		if configured.SunsetDay != "" && !validDay(configured.SunsetDay) {
			return invalid(settingPaymentsCashOffice+".modes."+mode+".sunsetDay", "invalid sunset day")
		}
	}
	for mode := range c.Modes {
		if !cashOfficeModeKinds[mode] {
			return invalid(settingPaymentsCashOffice+".modes", "unknown mode")
		}
	}
	return nil
}

func (c CashOfficePolicy) checkDishonourReasons() error {
	setting := settingPaymentsCashOffice + ".dishonourReasons"
	if len(c.DishonourReasons) == 0 {
		return invalid(setting, reasonMissingCode)
	}
	seen := make(map[string]bool, len(c.DishonourReasons))
	for _, code := range c.DishonourReasons {
		if !lowerCodePattern.MatchString(code) {
			return invalid(setting, "invalid dishonour reason")
		}
		if seen[code] {
			return invalid(setting, reasonDuplicateCode)
		}
		seen[code] = true
	}
	return nil
}

// CashOfficeEnabled reports whether the pack enables the cash office. An
// absent or disabled setting mounts no cash office route.
func (p *Pack) CashOfficeEnabled() bool {
	return p != nil && p.Payments.CashOffice.Enabled
}

// CashOfficeModeSunsetDay returns the configured sunset day for mode. The
// second result is false when the mode is not configured; an empty day with
// true means the mode has no sunset.
func (p *Pack) CashOfficeModeSunsetDay(mode string) (string, bool) {
	if p == nil {
		return "", false
	}
	configured, ok := p.Payments.CashOffice.Modes[mode]
	if !ok {
		return "", false
	}
	return configured.SunsetDay, true
}

// CashOfficeModePastSunset reports whether mode refuses new payments on day.
// A sunset day is the first excluded day, matching the pack's other dated
// intervals. Absent, disabled or open-ended configurations never expire.
func (p *Pack) CashOfficeModePastSunset(mode, day string) bool {
	if p == nil || !p.Payments.CashOffice.Enabled {
		return false
	}
	sunset, ok := p.CashOfficeModeSunsetDay(mode)
	return ok && sunset != "" && day >= sunset
}

// HasCashOfficeDishonourReason reports whether code is a configured dishonour reason.
func (p *Pack) HasCashOfficeDishonourReason(code string) bool {
	return p != nil && slices.Contains(p.Payments.CashOffice.DishonourReasons, code)
}
