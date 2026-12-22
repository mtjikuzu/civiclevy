package registration

import (
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
)

const (
	// TaxpayerStatusMerged is terminal and preserves the successor link.
	TaxpayerStatusMerged    = "merged"
	successionPending       = "pending"
	actionTakenOver         = "taken_over"
	successionPurpose       = "business_succession"
	successionDemerger      = "demerger"
	successionIncorporation = "incorporation"
	successionInheritance   = "inheritance"
	successionMerger        = "merger"
	successionAcquisition   = "acquisition"
)

type successionRequest struct {
	GoingConcern        *bool  `json:"going_concern,omitempty"`
	Kind                string `json:"kind"`
	SuccessorTIN        string `json:"successor_tin"`
	TypeReference       string `json:"type_reference"`
	TransactionDate     string `json:"transaction_date"`
	Value               string `json:"value"`
	SupportingReference string `json:"supporting_reference"`
}

type succession struct {
	successionRequest
	Reference               string   `json:"reference"`
	PredecessorTIN          string   `json:"predecessor_tin"`
	PredecessorTradingName  *string  `json:"predecessor_trading_name,omitempty"`
	PredecessorTradingNames []string `json:"predecessor_trading_names,omitempty"`
	PredecessorFIN          *string  `json:"predecessor_fin,omitempty"`
	PredecessorName         string   `json:"predecessor_name"`
	Revision                int      `json:"revision"`
	State                   string   `json:"state"`
	maker                   domain.PrincipalID
	successor               string
}

type successionApproval struct {
	Revision *int `json:"revision"`
}

func (r successionRequest) validate(pack *countrypack.Pack, tin, today string) error {
	issues := issueList{}
	switch r.Kind {
	case successionAcquisition, successionMerger, successionDemerger, successionIncorporation, successionInheritance:
	default:
		issues.add("/kind", reasonInvalidValue, "unknown succession kind")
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

func (r successionRequest) allowsParties(predecessor, subtype, successor string) bool {
	switch r.Kind {
	case successionMerger, successionDemerger:
		return predecessor == organisationKind && successor == organisationKind
	case successionIncorporation:
		return predecessor == duplicate.KindIndividual && subtype == "sole_proprietor" && successor == organisationKind
	case successionInheritance:
		return predecessor == duplicate.KindIndividual && successor == duplicate.KindIndividual
	default:
		return r.Kind == successionAcquisition
	}
}
