package paymentcontract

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
type PaymentProblemReported struct {
	header
	PaymentReference string `json:"payment_reference"`
	Problem
}

// Subject orders evidence by the payment it concerns.
func (p PaymentProblemReported) Subject() string { return p.PaymentReference }

func (p PaymentProblemReported) validate(v *validator) {
	v.required("/payment_reference", p.PaymentReference)
	v.issues = append(v.issues, p.Issues()...)
}
