package registration

import (
	"fmt"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

// LightRequest declares the basis for customs-only entry.
type LightRequest struct {
	party.LightDraftInput
	PassReason string                  `json:"pass_reason"`
	Selections []countrypack.TaxChoice `json:"selections"`
}

// TradingPass is usable from Starts through the day before Ends.
type TradingPass struct {
	Party      string `json:"party"`
	Identifier string `json:"identifier"`
	Reason     string `json:"reason"`
	Starts     string `json:"starts"`
	Ends       string `json:"ends"`
	State      string `json:"state"`
	Revision   int    `json:"revision"`
	Successor  string `json:"successor,omitempty"`
}

const (
	passLive            = "live"
	passExpired         = "expired"
	passReasonPointer   = "/pass_reason"
	nonResident         = "non_resident"
	occasionalTrade     = "occasional_trade"
	knownFullParty      = "known_full_party"
	tradeIntentRequired = "trade_intent_required"
	domesticSelection   = "domestic_selection"
)

func hasEligibilityReason(reasons []string, want string) bool {
	for _, reason := range reasons {
		if reason == want {
			return true
		}
	}
	return false
}

func lightEligibility(app Application, pack *countrypack.Pack, start time.Time, opts ...countrypack.EvalOption) error {
	today := localDay(pack, start)
	if today < pack.ValidFrom || today > pack.ValidUntil {
		return domain.NewConflict(domain.ReasonTradingPermitStateRefused, "/pass", "pass state does not allow this action")
	}
	p := app.Profile
	var issues issueList
	outcome, reasons := pack.CustomsEligibility(party.TaxChoiceFacts(p, today, true, true), opts...)
	if outcome != countrypack.TaxOutcomeDirectlyEligible {
		if !hasEligibilityReason(reasons, countrypack.ReasonTradeIntent) {
			issues.add("/profile/import_intent", tradeIntentRequired, "declare import or export intent")
		}
		if !hasEligibilityReason(reasons, countrypack.ReasonEconomicActivity) {
			issues.add("/profile/economic_activity", "activity_required", "a trading pass requires economic activity")
		}
	}
	if id := p.Identity; id != nil && id.DocumentExpiry != nil {
		if issue := passDocumentExpiryIssue(*id.DocumentExpiry, pack, today); issue != nil {
			issues = append(issues, *issue)
		}
	}
	qualifiesByResidence := app.PassReason == nonResident && stringValue(p.ResidenceStatus) == nonResident
	if app.PassReason != occasionalTrade && !qualifiesByResidence {
		issues.add(passReasonPointer, "ineligible_pass_reason", "declare occasional trade or qualify as a non-resident")
	}
	if len(issues) > 0 {
		return validationError(issues)
	}
	return nil
}

func passDocumentExpiryIssue(expiry string, pack *countrypack.Pack, today string) *party.FieldIssue {
	day, _ := parseDay(today)
	limit := day.AddDate(0, 0, pack.Pass.ValidDays-1).Format(time.DateOnly)
	if expiry < limit {
		return &party.FieldIssue{Pointer: "/profile/identity/document_expiry", Reason: "insufficient_validity", Detail: "document must cover the entire pass window"}
	}
	return nil
}

func passIdentifier(pack *countrypack.Pack, serial int64) (string, error) {
	rule := pack.Pass
	if serial < 1 {
		return "", ErrPassRange
	}
	digits := fmt.Sprintf("%0*d", rule.SerialDigits, serial)
	id := rule.Prefix + digits
	if len(digits) != rule.SerialDigits || pack.TINRule().ValidTIN(id) {
		return "", ErrPassRange
	}
	return id, nil
}

// stateAt projects the validity window without masking a terminal decision.
func (p TradingPass) stateAt(at time.Time, packs ...*countrypack.Pack) string {
	if p.State != passLive {
		return p.State
	}
	var pack *countrypack.Pack
	if len(packs) > 0 {
		pack = packs[0]
	}
	day := localDay(pack, at)
	switch {
	case day < p.Starts:
		return "not_started"
	case day >= p.Ends:
		return passExpired
	default:
		return passLive
	}
}

func (p TradingPass) liveAt(at time.Time, packs ...*countrypack.Pack) bool {
	return p.stateAt(at, packs...) == passLive
}
