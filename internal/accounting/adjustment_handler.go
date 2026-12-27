package accounting

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
)

// AdjustmentsPath creates or replaces a maker's adjustment draft.
const AdjustmentsPath = "/api/v1/taxpayer-accounts/{account}/adjustments"

// OfficerHandler registers the enabled officer journals before serving work.
func (s *Requests) OfficerHandler() (http.Handler, error) {
	movements, err := s.officerService()
	if err != nil {
		return nil, err
	}
	drafts, err := RegisterRequestKind(s, RequestKind[adjustment]{
		Name: adjustmentKind, Permission: makeRequest,
		Validate: s.validateAdjustment, Post: movements.postAdjustment,
	})
	if err != nil {
		return nil, err
	}
	reallocations, err := RegisterRequestKind(s, RequestKind[creditReallocation]{
		Name: creditReallocationKind, Permission: makeRequest,
		Validate: s.validateCreditReallocation, Post: movements.postCreditReallocation,
	})
	if err != nil {
		return nil, err
	}
	if err := s.enableLedgerVouchers(movements); err != nil {
		return nil, err
	}
	s.penalties, err = RegisterRequestKind(s, RequestKind[penaltyImposition]{
		Name: penaltyKind, Permission: makeRequest, Validate: s.validatePenalty, Post: movements.postPenalty,
	})
	if err != nil {
		return nil, err
	}
	s.waivers, err = RegisterRequestKind(s, RequestKind[waiver]{
		Name: waiverKind, Permission: makeRequest,
		Validate: s.validateWaiver, Post: movements.postWaiver,
	})
	if err != nil {
		return nil, err
	}
	s.writeOffs, err = RegisterRequestKind(s, RequestKind[writeOff]{
		Name: writeOffKind, Permission: makeRequest,
		Validate: s.validateWriteOff, Post: movements.postWriteOff,
		VoucherType: s.writeOffVoucherKey, Approval: s.writeOffApproval,
	})
	if err != nil {
		return nil, err
	}
	s.reinstatements, err = RegisterRequestKind(s, RequestKind[writeOff]{
		Name: reinstatementKind, Permission: makeRequest,
		Validate: s.validateReinstatement, Post: movements.postReinstatement,
		VoucherType: s.writeOffVoucherKey, Approval: s.writeOffApproval,
	})
	if err != nil {
		return nil, err
	}
	if _, err := RegisterRequestKind(s, RequestKind[paymentExtension]{
		Name: extensionKind, Permission: makeRequest, Validate: validateExtension, Post: s.postExtension,
	}); err != nil {
		return nil, err
	}
	clearances, err := RegisterRequestKind(s, RequestKind[suspenseClearance]{
		Name: suspenseClearanceKind, Permission: makeRequest,
		Validate: s.validateSuspenseClearance, Submit: s.submitSuspenseClearance,
		Release: s.releaseSuspenseClearance, Post: movements.postSuspenseClearance,
	})
	if err != nil {
		return nil, err
	}
	s.suspenseClearances = clearances
	reversals, err := RegisterRequestKind(s, RequestKind[reversal]{
		Name: reversalKind, Permission: makeRequest,
		Validate: s.validateReversal, Submit: s.submitReversal, Post: movements.postReversal,
	})
	if err != nil {
		return nil, err
	}
	s.reversals = reversals
	s.movements = movements
	s.adjustments = drafts
	s.reallocations = reallocations
	mux := s.Handler()
	s.mountProblems(mux)
	if err := s.mountBankReconciliations(mux); err != nil {
		return nil, err
	}
	if err := s.mountPeriodCloses(mux); err != nil {
		return nil, err
	}
	if err := s.mountYearCloses(mux); err != nil {
		return nil, err
	}
	if err := s.mountBudgets(mux); err != nil {
		return nil, err
	}
	return mux, nil
}

func (s *Requests) adjustmentHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		adjustmentForm
		Reference string `json:"request_reference"`
		Revision  int    `json:"revision"`
	}
	if err := api.DecodeJSON(r, &body); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	if (body.Reference == "" && body.Revision != 0) || (body.Reference != "" && body.Revision < 1) {
		invalidRequestNumber(w, r, "/revision")
		return
	}
	actor, _ := auth.PrincipalFrom(r.Context())
	c := routeChange(r, actor, draftState)
	c.reference, c.revision, c.yearEnd = body.Reference, body.Revision, body.YearEnd
	payload := adjustment{Account: c.account, adjustmentForm: body.adjustmentForm}
	result, err := s.adjustments.save(r.Context(), c, Draft[adjustment]{AmountMinor: payload.debits(s.pack), Payload: payload})
	result.Payload = nil
	writeRequestResult(w, r, result, err)
}
