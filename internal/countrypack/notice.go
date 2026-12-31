package countrypack

import (
	"regexp"
	"slices"
	"strings"
	"time"
)

// NoticeFamily is keyed by owner event action. Identifier permissions apply
// across every language, channel and version in the family.
type NoticeFamily struct {
	Unmasked  []string         `json:"unmasked,omitempty"`
	Templates []NoticeTemplate `json:"templates"`
}

// NoticeTemplate defines one effective version for a channel and language.
type NoticeTemplate struct {
	Channel        string `json:"channel"`
	Language       string `json:"language"`
	Version        int    `json:"version"`
	EffectiveFrom  string `json:"effectiveFrom"`
	EffectiveUntil string `json:"effectiveUntil,omitempty"`
	Body           string `json:"body"`
}

const noticeSetting = "notices"

// Accounting charge notice families.
const (
	NoticePenalty           = "penalty_notice"
	NoticeInterest          = "interest_notice"
	NoticePenaltyCorrection = "penalty_correction_notice"
)

// NoticePayoutAccountChanged identifies alerts to the previous contact channels.
const NoticePayoutAccountChanged = "payout_account_changed"

// NoticePayoutAccountRequired asks for a verified refund destination.
const NoticePayoutAccountRequired = "payout_account_required"

// NoticePaymentReceipted names the Payments receipt notice family.
const NoticePaymentReceipted = "payment_receipted"

// NoticeRefundSetOffNotified names the refund set-off notice family.
const NoticeRefundSetOffNotified = "refund_set_off_notified"

// NoticeRefundSettledNotified names the refund settlement notice family.
const NoticeRefundSettledNotified = "refund_settled_notified"

// NoticePaymentReturnNotified names the returned-payment notice family.
const NoticePaymentReturnNotified = "payment_return_notified"

var noticeAction = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
var noticeField = regexp.MustCompile(`\{(reference|tin|phone|email|tax_type|effective_date|notice_number|obligation|return_type|period|period_start|period_end|reason|receipt_reference|receipt_number|payment_reference|verification_url|return|version|declared_tax_due|assessed_tax_due|assessment_notice_number|currency|corrections|change_summary|due_date|kind|digest|filed_at|filed_on|amount|component|claim_reference|approved_amount|net_residual|interest|voucher_number|amount_paid|class|source_party)\}`)

func noticeIdentifier(name string) bool {
	return name == "tin" || name == "phone" || name == ContactEmail
}

func (p *Pack) checkNotices(now time.Time) error {
	if !p.NoticeDelivery.valid() {
		return invalid("noticeDelivery", "invalid attempt limit, retry window or backoff")
	}
	if len(p.Notices) == 0 {
		return invalid(noticeSetting, "missing notice families")
	}
	for _, required := range []string{
		NoticePenalty, NoticeInterest, NoticePenaltyCorrection,
		"filing_receipt", "filing_assessment_notice",
		"filing_deemed_assessment_notice", "filing_draft_discarded", "filing_rejection_notice", "filing_reminder",
	} {
		if _, ok := p.Notices[required]; !ok {
			return invalid(noticeSetting+"."+required, "missing notice family")
		}
	}
	day := StatutoryDay(p, now)
	if err := p.checkConditionalNotices(day); err != nil {
		return err
	}
	for action, family := range p.Notices {
		if err := p.checkNoticeFamily(action, family, day); err != nil {
			return err
		}
	}
	return nil
}

func (p *Pack) checkConditionalNotices(day string) error {
	if p.HasAssessmentRefunds() && p.Notices[NoticePayoutAccountRequired].Active(p.DefaultLanguage, day)["portal"].Version == 0 {
		return invalid(noticeSetting+"."+NoticePayoutAccountRequired, "missing portal notice")
	}
	if p.Payments.PayoutAccounts.CoolingDays > 0 {
		alerts := p.Notices[NoticePayoutAccountChanged].Active(p.DefaultLanguage, day)
		if alerts["email"].Version == 0 || alerts["sms"].Version == 0 {
			return invalid(noticeSetting+"."+NoticePayoutAccountChanged, "missing email or SMS alert")
		}
	}
	if _, ok := p.Notices[NoticePaymentReceipted]; ok &&
		p.Notices[NoticePaymentReceipted].Active(p.DefaultLanguage, day)["sms"].Version == 0 {
		return invalid(noticeSetting+"."+NoticePaymentReceipted, "missing SMS receipt template")
	}
	return nil
}

func (p *Pack) checkNoticeFamily(action string, family NoticeFamily, day string) error {
	if !noticeAction.MatchString(action) || len(family.Templates) == 0 {
		return invalid(noticeSetting+"."+action, "invalid family")
	}
	for _, name := range family.Unmasked {
		if !noticeIdentifier(name) {
			return invalid(noticeSetting, "unknown identifier")
		}
	}
	if err := p.checkNoticeTemplates(family.Templates); err != nil {
		return err
	}
	if !family.activeOn(day) {
		return invalid(noticeSetting+"."+action, "no template in force")
	}
	return nil
}

// activeOn reports whether any template of the family is in force on day.
func (f NoticeFamily) activeOn(day string) bool {
	for _, t := range f.Templates {
		if day >= t.EffectiveFrom && (t.EffectiveUntil == "" || day < t.EffectiveUntil) {
			return true
		}
	}
	return false
}

func (p *Pack) checkNoticeTemplates(templates []NoticeTemplate) error {
	type key struct {
		channel, language string
		version           int
	}
	seen := make(map[key]bool)
	for _, t := range templates {
		id := key{t.Channel, t.Language, t.Version}
		if seen[id] || t.Version < 1 {
			return invalid(noticeSetting, "invalid or duplicate version")
		}
		seen[id] = true
		if !slices.Contains([]string{"email", "letter", "sms", "portal"}, t.Channel) || !slices.ContainsFunc(p.Languages, func(l Language) bool { return l.Code == t.Language }) {
			return invalid(noticeSetting, "unknown channel or language")
		}
		if !t.validInterval() {
			return invalid(noticeSetting, reasonInvalidDate)
		}
		if strings.TrimSpace(t.Body) == "" || strings.ContainsAny(noticeField.ReplaceAllString(t.Body, ""), "{}") {
			return invalid(noticeSetting, "empty body or unknown field")
		}
	}
	return nil
}

func (t NoticeTemplate) validInterval() bool {
	if _, err := time.Parse(time.DateOnly, t.EffectiveFrom); err != nil {
		return false
	}
	if t.EffectiveUntil == "" {
		return true
	}
	_, err := time.Parse(time.DateOnly, t.EffectiveUntil)
	return err == nil && t.EffectiveFrom < t.EffectiveUntil
}

// Active selects one version per channel on a local calendar date.
func (f NoticeFamily) Active(language, day string) map[string]NoticeTemplate {
	selected := make(map[string]NoticeTemplate)
	for _, t := range f.Templates {
		if t.Language != language || day < t.EffectiveFrom || (t.EffectiveUntil != "" && day >= t.EffectiveUntil) {
			continue
		}
		if t.Version > selected[t.Channel].Version {
			selected[t.Channel] = t
		}
	}
	return selected
}

// Render substitutes once so a value containing braces cannot introduce a field.
func (f NoticeFamily) Render(t NoticeTemplate, fields map[string]string) string {
	return noticeField.ReplaceAllStringFunc(t.Body, func(token string) string {
		name := token[1 : len(token)-1]
		value := fields[name]
		if noticeIdentifier(name) && value != "" && !slices.Contains(f.Unmasked, name) {
			chars := []rune(value)
			if len(chars) <= 2 {
				return "****"
			}
			return "****" + string(chars[len(chars)-2:])
		}
		return value
	})
}

// NoticeDeliveryPolicy bounds all attempts, including the initial send.
type NoticeDeliveryPolicy struct {
	MaxAttempts    int32 `json:"maxAttempts"`
	WindowHours    int32 `json:"windowHours"`
	BackoffMinutes int32 `json:"backoffMinutes"`
}

func (p NoticeDeliveryPolicy) valid() bool {
	return p.MaxAttempts > 0 && p.WindowHours > 0 && int64(p.WindowHours) <= int64((1<<63-1)/time.Hour) &&
		p.BackoffMinutes > 0 && int64(p.BackoffMinutes) < int64(p.WindowHours)*60
}
