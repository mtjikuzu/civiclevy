package paymentcontract

import "strings"

// Payment problem report action and schema identifiers.
const (
	paymentProblemReportedAction = "payment_problem_reported"
	// ActionPaymentProblemReported names problem evidence from Payments.
	ActionPaymentProblemReported = paymentProblemReportedAction
	// SchemaPaymentProblemReported identifies the problem report payload.
	SchemaPaymentProblemReported = "PaymentProblemReported"
)

// Problem describes the same instrument exception on both reporting paths.
type Problem struct {
	Class       string `json:"class"`
	SourceParty string `json:"source_party"`
}

// Issues lists every field that prevents attribution of a problem.
func (p Problem) Issues() []Issue {
	var issues []Issue
	switch p.Class {
	case "dishonoured", "unclaimed", "written_back", "fraudulent":
	default:
		issues = append(issues, Issue{"/class", "class_unknown"})
	}
	if p.SourceParty != "taxpayer" && p.SourceParty != "authority" {
		issues = append(issues, Issue{"/source_party", "source_party_required"})
	}
	return issues
}

// PaymentProblemReported identifies a cleared payment in the sender's namespace.
// Version 2 adds the reference of the bank statement line evidencing the return.
type PaymentProblemReported struct {
	header
	PaymentReference string `json:"payment_reference"`
	Problem
	StatementLineReference string `json:"statement_line_reference,omitempty"`
}

// Subject orders evidence by the payment it concerns.
func (p PaymentProblemReported) Subject() string { return p.PaymentReference }

func (p PaymentProblemReported) validate(v *validator) {
	v.required("/payment_reference", p.PaymentReference)
	v.issues = append(v.issues, p.Issues()...)
	if p.SchemaVersion >= 2 {
		v.required("/statement_line_reference", p.StatementLineReference)
	} else if strings.TrimSpace(p.StatementLineReference) != "" {
		v.issue("/statement_line_reference", "field_not_allowed")
	}
}
