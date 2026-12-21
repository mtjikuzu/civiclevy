package registration

import (
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	// TaxpayerStatusMerged is terminal and preserves the successor link.
	TaxpayerStatusMerged  = "merged"
	successionPending     = "pending"
	actionTakenOver       = "taken_over"
	successionPurpose     = "business_succession"
	successionMerger      = "merger"
	successionAcquisition = "acquisition"
)

type successionRequest struct {
	Kind                string `json:"kind"`
	SuccessorTIN        string `json:"successor_tin"`
	TypeReference       string `json:"type_reference"`
	TransactionDate     string `json:"transaction_date"`
	Value               string `json:"value"`
	SupportingReference string `json:"supporting_reference"`
}

type succession struct {
	successionRequest
	Reference       string `json:"reference"`
	PredecessorTIN  string `json:"predecessor_tin"`
	PredecessorName string `json:"predecessor_name"`
	Revision        int    `json:"revision"`
	State           string `json:"state"`
	maker           domain.PrincipalID
	successor       string
}

type successionApproval struct {
	Revision *int `json:"revision"`
}

func (r successionRequest) validate(pack *countrypack.Pack, tin, today string) error {
	issues := issueList{}
	if r.Kind != successionAcquisition && r.Kind != successionMerger {
		issues.add("/kind", reasonInvalidValue, "expected acquisition or merger")
	}
	if !pack.TINRule().ValidTIN(r.SuccessorTIN) || tin == r.SuccessorTIN {
		issues.add("/successor_tin", reasonInvalidValue, "a different valid successor TIN is required")
	}
	if strings.TrimSpace(r.TypeReference) == "" {
		issues.add("/type_reference", reasonMissing, "predecessor type reference is required")
	}
	if strings.TrimSpace(r.SupportingReference) == "" {
		issues.add(supportingReferencePointer, reasonMissing, "supporting reference is required")
	}
	if !validDay(r.TransactionDate) || r.TransactionDate > today {
		issues.add("/transaction_date", reasonInvalidValue, "expected a date no later than today")
	}
	if amount, err := pack.MoneyMinor(r.Value); err != nil || amount < 0 {
		issues.add("/value", reasonInvalidValue, "expected a non-negative monetary amount")
	}
	if len(issues) > 0 {
		return validationError(issues)
	}
	return nil
}
