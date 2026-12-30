package countrypack

import (
	"fmt"
	"time"
)

// Payment channel kinds supported by the pack.
const (
	PaymentChannelBankTransfer = "bank_transfer"
	PaymentChannelMobileMoney  = "mobile_money"
	PaymentChannelOpenBanking  = "open_banking"
	PaymentChannelCard         = "card"
	PaymentChannelCash         = "cash"
	PaymentChannelCheque       = "cheque"
)

const (
	settingPaymentChannels    = "payments.channels"
	settingChannelOverlapDays = "payments.channelReplacementOverlapDays"
)

var paymentChannelKinds = map[string]bool{
	PaymentChannelBankTransfer: true,
	PaymentChannelMobileMoney:  true,
	PaymentChannelOpenBanking:  true,
	PaymentChannelCard:         true,
	PaymentChannelCash:         true,
	PaymentChannelCheque:       true,
}

// PaymentChannel is one configured way to receive a payment. Phase intervals
// include EffectiveDay and exclude SunsetDay, matching the other dated pack
// intervals. An omitted SunsetDay runs through the end of the pack edition.
type PaymentChannel struct {
	Code           string `json:"code"`
	Kind           string `json:"kind"`
	Provider       string `json:"provider"`
	BankAccount    string `json:"bankAccount"`
	CallbackClears bool   `json:"callbackClears"`
	// Positive SettlementDays reserves this account for provider reports and
	// sets the number of local days allowed after clearance.
	SettlementDays int    `json:"settlementDays,omitempty"`
	EffectiveDay   string `json:"effectiveDay"`
	SunsetDay      string `json:"sunsetDay,omitempty"`
	Replaces       string `json:"replaces,omitempty"`
}

// Payment channel states on a statutory day.
const (
	PaymentChannelStateInEffect       = "in_effect"
	PaymentChannelStateNotYetInEffect = "not_yet_in_effect"
	PaymentChannelStateEnded          = "ended"
)

// State reports the channel's state on day. EffectiveDay is the first included
// day and SunsetDay the first excluded day; an omitted sunset runs through the
// end of the pack edition.
func (channel PaymentChannel) State(day string) string {
	switch {
	case channel.SunsetDay != "" && day >= channel.SunsetDay:
		return PaymentChannelStateEnded
	case day < channel.EffectiveDay:
		return PaymentChannelStateNotYetInEffect
	default:
		return PaymentChannelStateInEffect
	}
}

// PaymentChannelInEffect reports whether the configured channel code was in
// effect on day. A pack that configures no channels places no date limits on
// channels, and a code the pack does not configure is never in effect.
func (p *Pack) PaymentChannelInEffect(code, day string) bool {
	if p == nil || len(p.Payments.Channels) == 0 {
		return true
	}
	for _, channel := range p.Payments.Channels {
		if channel.Code == code {
			return channel.State(day) == PaymentChannelStateInEffect
		}
	}
	return false
}

type channelInterval struct {
	from  time.Time
	until time.Time
}

// HasPaymentProvider reports whether provider names a payment provider in any
// configured channel of the pack, including retired channels.
func (p *Pack) HasPaymentProvider(provider string) bool {
	if p == nil || provider == "" {
		return false
	}
	for _, channel := range p.Payments.Channels {
		if channel.Provider == provider {
			return true
		}
	}
	return false
}

func (p *Pack) checkPaymentChannels() error {
	if p.Payments.ChannelReplacementOverlapDays < 0 {
		return invalid(settingChannelOverlapDays, reasonImpossibleRange)
	}
	channels := p.Payments.Channels
	if len(channels) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(channels))
	for _, channel := range channels {
		if err := p.validatePaymentChannel(channel, seen); err != nil {
			return err
		}
	}
	for _, channel := range channels {
		if err := checkChannelReplacement(channel, seen); err != nil {
			return err
		}
	}
	return p.checkChannelConflicts(channels)
}

func (p *Pack) validatePaymentChannel(channel PaymentChannel, seen map[string]bool) error {
	if !lowerCodePattern.MatchString(channel.Code) {
		return invalid(settingPaymentChannels, "invalid channel code")
	}
	if seen[channel.Code] {
		return invalid(settingPaymentChannels, reasonDuplicateCode)
	}
	seen[channel.Code] = true
	if !paymentChannelKinds[channel.Kind] {
		return invalid(settingPaymentChannels, "unknown channel kind")
	}
	if !validDetailCode(channel.Provider) {
		return invalid(settingPaymentChannels, "missing provider")
	}
	if !p.hasBankAccount(channel.BankAccount) {
		return invalid(settingPaymentChannels, "unknown settlement bank account")
	}
	if channel.SettlementDays < 0 {
		return invalid(settingPaymentChannels, "negative settlement days")
	}
	if !validDay(channel.EffectiveDay) {
		return invalid(settingPaymentChannels, "invalid effective day")
	}
	if channel.SunsetDay != "" && (!validDay(channel.SunsetDay) || channel.SunsetDay <= channel.EffectiveDay) {
		return invalid(settingPaymentChannels, "invalid sunset day")
	}
	return nil
}

func (p *Pack) hasBankAccount(code string) bool {
	for _, account := range p.Accounting.BankAccounts {
		if account.Code == code {
			return true
		}
	}
	return false
}

func checkChannelReplacement(channel PaymentChannel, codes map[string]bool) error {
	if channel.Replaces == "" {
		return nil
	}
	if channel.Replaces == channel.Code {
		return invalid(settingPaymentChannels, "channel cannot replace itself")
	}
	if !codes[channel.Replaces] {
		return invalid(settingPaymentChannels, "replacement channel does not exist")
	}
	return nil
}

func (p *Pack) checkChannelConflicts(channels []PaymentChannel) error {
	intervals := make([]channelInterval, len(channels))
	for i, channel := range channels {
		intervals[i] = p.channelInterval(channel)
	}
	for i := range channels {
		for j := i + 1; j < len(channels); j++ {
			if err := p.checkChannelPair(channels[i], channels[j], intervals[i], intervals[j]); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *Pack) checkChannelPair(a, b PaymentChannel, aInterval, bInterval channelInterval) error {
	if a.BankAccount == b.BankAccount && (a.SettlementDays > 0 || b.SettlementDays > 0) {
		return invalid(settingPaymentChannels, "provider reports require a dedicated bank account")
	}
	if a.Kind != b.Kind || a.Provider != b.Provider {
		return nil
	}
	overlap := channelOverlapDays(aInterval, bInterval)
	if overlap == 0 {
		return nil
	}
	replacement := a.Replaces == b.Code || b.Replaces == a.Code
	if replacement && overlap <= p.Payments.ChannelReplacementOverlapDays {
		return nil
	}
	reason := "both in effect without replacement"
	if replacement {
		reason = "overlap beyond replacement allowance"
	}
	return invalid(settingPaymentChannels, fmt.Sprintf("%s and %s: %s", a.Code, b.Code, reason))
}

func (p *Pack) channelInterval(channel PaymentChannel) channelInterval {
	from, _ := parsePackDate(channel.EffectiveDay)
	until := p.packEndExclusive()
	if channel.SunsetDay != "" {
		until, _ = parsePackDate(channel.SunsetDay)
	}
	return channelInterval{from: from, until: until}
}

func (p *Pack) packEndExclusive() time.Time {
	until, _ := parsePackDate(p.ValidUntil)
	return until.AddDate(0, 0, 1)
}

func channelOverlapDays(a, b channelInterval) int {
	start := a.from
	if b.from.After(start) {
		start = b.from
	}
	end := a.until
	if b.until.Before(end) {
		end = b.until
	}
	if !end.After(start) {
		return 0
	}
	return int(end.Sub(start) / (24 * time.Hour))
}
