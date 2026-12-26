package accounting

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/charge"
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const penaltyKind = "penalty"

type penaltyForm struct {
	Kind     string `json:"penalty_kind"`
	Basis    string `json:"basis"`
	Amount   string `json:"amount"`
	Evidence string `json:"evidence_sha256"`
}

type penaltyImposition struct {
	Account   string `json:"account_reference"`
	Liability string `json:"liability_reference,omitempty"`
	penaltyForm
}

func (s *Requests) validatePenalty(_ context.Context, _ pgx.Tx, action RequestAction, p penaltyImposition) error {
	_, err := s.penaltyCharge(action.Request, p)
	return err
}

// The officer supplies the amount. Only the cap depends on the basis.
func (s *Requests) penaltyCharge(r Request, p penaltyImposition) (ChargeRequest, error) {
	var req ChargeRequest
	issues := checkEvidence(nil, p.Evidence)
	policies := s.pack.Accounting.Penalties
	i := slices.IndexFunc(policies, func(policy countrypack.PenaltyPolicy) bool { return policy.Kind == p.Kind })
	if i < 0 {
		issues = append(issues, api.FieldError{Pointer: "/penalty_kind", Reason: "penalty_kind_unknown", Detail: "Select a penalty kind from the current pack."})
	}
	amount, err := s.pack.Money(p.Amount)
	if err != nil || amount.MinorUnits() <= 0 || !s.matchesAmount(amount.MinorUnits(), r.Amount) {
		issues = append(issues, api.FieldError{Pointer: amountPointer, Reason: string(domain.CodeInvalid), Detail: "Supply a positive penalty at the ledger scale."})
	}
	basis, err := s.pack.Money(p.Basis)
	if err != nil {
		issues = append(issues, api.FieldError{Pointer: "/basis", Reason: string(domain.CodeInvalid), Detail: "Supply a nonnegative tax basis at the ledger scale."})
	}
	if len(issues) > 0 {
		return req, issues
	}
	rule := charge.Penalty{Currency: s.pack.Currency, Rule: policies[i].PenaltyRule, Scale: s.pack.FractionalDigits, Rounding: s.pack.Rounding}
	capAmount, err := rule.Cap(basis.MinorUnits())
	if err != nil {
		return req, err
	}
	if amount.MinorUnits() > capAmount.MinorUnits() {
		return req, requestIssues{{Pointer: amountPointer, Reason: "amount_above_cap", Detail: "The penalty exceeds the pack cap for this basis."}}
	}
	return ChargeRequest{LiabilityReference: p.Liability, Component: "LRPEN", Basis: basis, Due: amount, Capped: amount.MinorUnits() == capAmount.MinorUnits()}, nil
}
