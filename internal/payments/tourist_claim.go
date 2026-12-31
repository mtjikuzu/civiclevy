package payments

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// Tourist claim routes and versioned event identifiers.
const (
	TouristClaimsPath          = "/api/v1/tourist-claims"
	TouristClaimPath           = TouristClaimsPath + "/{claim}"
	TouristClaimExitChecksPath = TouristClaimPath + "/exit-checks"
	TouristClaimInspectionPath = TouristClaimPath + "/inspection"
	TouristClaimIssuedAction   = "tourist_claim_issued"
	TouristClaimIssuedType     = paymentcontract.TypePrefix + TouristClaimIssuedAction
	SchemaTouristClaimIssued   = "TouristClaimIssued"

	touristClaimKind       = "tourist_claim"
	touristDocumentIndex   = "tourist-claim-document"
	touristCodeIndex       = "tourist-claim-verification"
	touristInvoicesPointer = "/invoices"
)

// Field names shared by tourist claim requests, history and CSV columns.
const (
	fieldPlannedDeparture  = "planned_departure"
	fieldPayoutMode        = "payout_mode"
	fieldTravellerDocument = "traveller_document"
	fieldInvoices          = "invoices"
)

// Tourist claim states across issue, the border check, inspection and expiry.
const (
	TouristClaimStateIssued             = "issued"
	TouristClaimStateAtBorder           = "at_border"
	TouristClaimStateExitValidated      = "exit_validated"
	TouristClaimStateInspectionRequired = "inspection_required"
	TouristClaimStateRejectedBorder     = "rejected_border"
	TouristClaimStateExpired            = "expired"
	TouristClaimStatePayoutQueued       = "payout_queued"
	TouristClaimStatePaid               = "paid"
)

// TouristClaimRequest is a traveller's document and purchases at issue.
type TouristClaimRequest struct {
	TravellerDocument string           `json:"traveller_document"`
	PlannedDeparture  string           `json:"planned_departure"`
	PayoutMode        string           `json:"payout_mode"`
	Invoices          []TouristInvoice `json:"invoices"`
}

// TouristInvoice identifies one sale and its amounts in the pack currency.
type TouristInvoice struct {
	SellerRegistration string `json:"seller_registration"`
	InvoiceNumber      string `json:"invoice_number"`
	InvoiceDay         string `json:"invoice_day"`
	Spend              string `json:"spend"`
	VAT                string `json:"vat"`
}

// TouristClaim includes the code on first issue and the document on audited reads.
type TouristClaim struct {
	Reference         string           `json:"reference"`
	State             string           `json:"state"`
	TravellerDocument string           `json:"traveller_document,omitempty"`
	PlannedDeparture  string           `json:"planned_departure"`
	PayoutMode        string           `json:"payout_mode"`
	Currency          string           `json:"currency"`
	Invoices          []TouristInvoice `json:"invoices"`
	VerificationCode  string           `json:"verification_code,omitempty"`
	IssuedAt          time.Time        `json:"issued_at"`
	Revision          int              `json:"revision"`
	Reason            string           `json:"reason,omitempty"`
}

// TouristClaimIssued identifies the claim without publishing traveller or seller details.
type TouristClaimIssued struct {
	SchemaID         string `json:"schema_id"`
	SchemaVersion    int    `json:"schema_version"`
	ClaimReference   string `json:"claim_reference"`
	PlannedDeparture string `json:"planned_departure"`
	PayoutMode       string `json:"payout_mode"`
	InvoiceCount     int    `json:"invoice_count"`
}

type invoiceAmounts struct {
	spend, vat int64
}

type claimInput struct {
	TouristClaimRequest
	amounts []invoiceAmounts
}

func validateTouristClaim(pack *countrypack.Pack, req TouristClaimRequest) (claimInput, []api.FieldError, error) {
	policy := pack.Payments.TouristRefunds
	minimum, err := pack.MoneyMinor(policy.MinimumSpend)
	if err != nil {
		return claimInput{}, nil, err
	}
	req.TravellerDocument = strings.TrimSpace(req.TravellerDocument)
	req.PlannedDeparture = strings.TrimSpace(req.PlannedDeparture)
	req.PayoutMode = strings.TrimSpace(req.PayoutMode)
	var issues []api.FieldError
	if req.TravellerDocument == "" {
		issues = append(issues, api.FieldError{Pointer: "/traveller_document", Reason: "passport_required", Detail: "Supply the traveller's passport."})
	}
	if !slices.Contains(policy.PayoutModes, req.PayoutMode) {
		issues = append(issues, api.FieldError{Pointer: "/payout_mode", Reason: "payout_mode_unknown", Detail: "Choose a configured payout mode."})
	}
	if !validClaimDay(req.PlannedDeparture) {
		issues = append(issues, claimDateError("/planned_departure"))
	}
	if len(req.Invoices) == 0 {
		issues = append(issues, api.FieldError{Pointer: touristInvoicesPointer, Reason: "missing", Detail: "Supply at least one invoice."})
	}
	out := claimInput{TouristClaimRequest: req, amounts: make([]invoiceAmounts, len(req.Invoices))}
	out.Invoices = slices.Clone(req.Invoices)
	for i := range out.Invoices {
		amounts, errs := validateInvoice(pack, minimum, i, &out.Invoices[i])
		out.amounts[i] = amounts
		issues = append(issues, errs...)
	}
	return out, issues, nil
}

func validClaimDay(value string) bool {
	day, err := time.Parse(time.DateOnly, value)
	return err == nil && day.Year() > 0
}

func claimDateError(pointer string) api.FieldError {
	return api.FieldError{Pointer: pointer, Reason: "invalid_date", Detail: "Use a valid YYYY-MM-DD date."}
}

func sellerIssue(index int) api.FieldError {
	return api.FieldError{Pointer: fmt.Sprintf("/invoices/%d/seller_registration", index),
		Reason: "seller_not_registered", Detail: "The seller needs an active VAT registration."}
}

func validateInvoice(pack *countrypack.Pack, minimum int64, index int, line *TouristInvoice) (invoiceAmounts, []api.FieldError) {
	line.SellerRegistration = strings.ToUpper(strings.TrimSpace(line.SellerRegistration))
	line.InvoiceNumber = strings.TrimSpace(line.InvoiceNumber)
	line.InvoiceDay = strings.TrimSpace(line.InvoiceDay)
	prefix := fmt.Sprintf("/invoices/%d", index)
	var issues []api.FieldError
	if line.SellerRegistration == "" {
		issues = append(issues, sellerIssue(index))
	}
	if line.InvoiceNumber == "" || strings.ContainsRune(line.InvoiceNumber, 0) {
		issues = append(issues, api.FieldError{Pointer: prefix + "/invoice_number", Reason: "invalid", Detail: "Supply an invoice number."})
	}
	if !validClaimDay(line.InvoiceDay) {
		issues = append(issues, claimDateError(prefix+"/invoice_day"))
	}
	spend, err := pack.Money(line.Spend)
	if err != nil {
		issues = append(issues, claimAmountError(prefix+"/spend"))
	} else if spend.MinorUnits() < minimum {
		issues = append(issues, api.FieldError{Pointer: prefix + "/spend", Reason: "spend_below_minimum", Detail: "This purchase falls below the minimum spend."})
	}
	vat, err := pack.Money(line.VAT)
	if err != nil {
		issues = append(issues, claimAmountError(prefix+"/vat"))
	}
	line.Spend, line.VAT = spend.String(), vat.String()
	return invoiceAmounts{spend.MinorUnits(), vat.MinorUnits()}, issues
}

func claimAmountError(pointer string) api.FieldError {
	return api.FieldError{Pointer: pointer, Reason: "invalid_amount", Detail: "Supply a nonnegative amount at the pack scale."}
}
