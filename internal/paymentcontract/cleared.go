package paymentcontract

import (
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Cleared payment evidence keeps its own action and schema identifiers.
const (
	paymentClearedAction = "payment_cleared"
	// ActionPaymentCleared names clearance evidence consumed by Accounting.
	ActionPaymentCleared = paymentClearedAction
	PaymentClearedType   = TypePrefix + ActionPaymentCleared
	SchemaPaymentCleared = "PaymentCleared"
)

// Target identifies an account or gives more specific allocation instructions.
type Target struct {
	RegistrationReference string `json:"registration_reference,omitempty"`
	TaxType               string `json:"tax_type,omitempty"`
	LiabilityReference    string `json:"liability_reference,omitempty"`
	PeriodStart           string `json:"period_start,omitempty"`
	PeriodEnd             string `json:"period_end,omitempty"`
	PlanReference         string `json:"plan_reference,omitempty"`
	Purpose               string `json:"purpose,omitempty"`
	RevenueCode           string `json:"revenue_code,omitempty"`
}

func (t Target) valid() bool {
	return ValidTarget(t.RegistrationReference, t.TaxType, t.LiabilityReference,
		t.PeriodStart, t.PeriodEnd, t.PlanReference, t.Purpose, t.RevenueCode)
}

// Evidence is supplied by the caller. The sender owns the schema and envelope.
type Evidence struct {
	PaymentReference string  `json:"payment_reference"`
	Amount           string  `json:"amount"`
	SettledAmount    *string `json:"settled_amount,omitempty"`
	Currency         string  `json:"currency"`
	ValueDate        string  `json:"value_date"`
	Channel          string  `json:"channel"`
	BankAccount      string  `json:"bank_account"`
	PayerText        string  `json:"payer_text,omitempty"`
	Target           *Target `json:"target,omitempty"`
}

// Message is the service request to send a cleared-payment event.
type Message struct {
	Message string `json:"message"`
	Evidence
}

// PaymentCleared is the versioned payload sent to Accounting.
type PaymentCleared struct {
	SchemaID         string  `json:"schema_id"`
	SchemaVersion    int     `json:"schema_version"`
	PaymentReference string  `json:"payment_reference"`
	Amount           string  `json:"amount"`
	SettledAmount    *string `json:"settled_amount,omitempty"`
	Currency         string  `json:"currency"`
	ValueDate        string  `json:"value_date"`
	Channel          string  `json:"channel"`
	BankAccount      string  `json:"bank_account"`
	PayerText        string  `json:"payer_text,omitempty"`
	Target           *Target `json:"target,omitempty"`
	// BankEntryReference is optional on version 2. Posting the receipt writes
	// it as the bank reference of the receipt's cash line.
	BankEntryReference string `json:"bank_entry_reference,omitempty"`
}

// Subject orders cleared payments by registration when known, then payment reference.
func (p PaymentCleared) Subject() string {
	if p.Target != nil && p.Target.RegistrationReference != "" {
		return p.Target.RegistrationReference
	}
	return p.PaymentReference
}

// Marker exposes the payload schema marker without changing the wire shape.
func (p PaymentCleared) Marker() *domain.PayloadSchema {
	return &domain.PayloadSchema{SchemaID: p.SchemaID, SchemaVersion: p.SchemaVersion}
}

func (p PaymentCleared) validate(v *validator) {
	v.required("/payment_reference", p.PaymentReference)
	v.required("/currency", p.Currency)
	v.required("/channel", p.Channel)
	v.required("/bank_account", p.BankAccount)
	if _, err := time.Parse(time.DateOnly, p.ValueDate); err != nil {
		v.issue("/value_date", "date_invalid")
	}
	if p.Target != nil && !p.Target.valid() {
		v.issue("/target", "target_invalid")
	}
	v.money(amountPath, &p.Amount, false)
	if p.SettledAmount != nil {
		v.money("/settled_amount", p.SettledAmount, false)
	}
	if p.SchemaVersion >= 2 {
		if p.BankEntryReference != "" && strings.TrimSpace(p.BankEntryReference) == "" {
			v.issue("/bank_entry_reference", "required")
		}
	} else if p.BankEntryReference != "" {
		v.issue("/bank_entry_reference", "field_not_allowed")
	}
}

// BuildPaymentCleared preserves the value date and renders money at pack scale.
func BuildPaymentCleared(in Message, scale int) (PaymentCleared, []api.FieldError) {
	if in.Message != ActionPaymentCleared {
		return PaymentCleared{}, []api.FieldError{{Pointer: "/message", Reason: "message_unknown", Detail: "Unknown Payments message."}}
	}
	var issues []api.FieldError
	required := func(pointer, value string) {
		if strings.TrimSpace(value) == "" {
			issues = append(issues, api.FieldError{Pointer: pointer, Reason: "required", Detail: "A value is required."})
		}
	}
	required("/payment_reference", in.PaymentReference)
	required("/currency", in.Currency)
	required("/channel", in.Channel)
	required("/bank_account", in.BankAccount)
	if _, err := time.Parse(time.DateOnly, in.ValueDate); err != nil {
		issues = append(issues, api.FieldError{Pointer: "/value_date", Reason: "date_invalid", Detail: "Supply a valid calendar date."})
	}
	if in.Target != nil && !in.Target.valid() {
		issues = append(issues, api.FieldError{Pointer: "/target", Reason: "target_invalid", Detail: "Supply a registration and tax type, liability, period, plan or purpose."})
	}
	normalise := func(pointer, input string) string {
		_, minor, err := domain.ParseMoneyInput(input, scale)
		if err != nil || minor <= 0 {
			issues = append(issues, api.FieldError{Pointer: pointer, Reason: "amount_scale_invalid", Detail: "Supply a positive decimal within the pack scale."})
			return ""
		}
		amount, _ := domain.NewMoney(in.Currency, scale, minor)
		return amount.String()
	}
	in.Amount = normalise("/amount", in.Amount)
	if in.SettledAmount != nil {
		settled := normalise("/settled_amount", *in.SettledAmount)
		in.SettledAmount = &settled
	}
	if len(issues) > 0 {
		return PaymentCleared{}, issues
	}
	marker := domain.VersionOne(SchemaPaymentCleared)
	return PaymentCleared{
		SchemaID: marker.SchemaID, SchemaVersion: marker.SchemaVersion,
		PaymentReference: in.PaymentReference, Amount: in.Amount, SettledAmount: in.SettledAmount,
		Currency: in.Currency, ValueDate: in.ValueDate, Channel: in.Channel,
		BankAccount: in.BankAccount, PayerText: in.PayerText, Target: in.Target,
	}, nil
}
