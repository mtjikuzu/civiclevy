package accounting

import (
	"context"
	"errors"

	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// Movement refusal reasons are stable across handlers.
var (
	ErrKindUnknown         = errors.New("kind_unknown")
	ErrSourceNotAuthorised = errors.New("source_not_authorised")
)

// MovementInstruction identifies the movement and the source of its instruction.
type MovementInstruction struct {
	Kind               string
	Source             string
	EventID            string
	Payment            paymentcontract.Instruction
	receipt            *receiptPosting
	allocation         *allocationPosting
	refund             *refundApproval
	resolution         *refundResolution
	plan               *planPosting
	unwind             *planUnwinding
	refundInterest     *refundInterestPosting
	reallocation       *reallocationPosting
	creditReallocation *creditReallocationPosting
	charge             *chargePosting
	waiver             *waiverPosting
	writeOff           *writeOffPosting
	assessment         *assessmentPosting
	adjustment         *adjustmentPosting
	penalty            *penaltyPosting
	voucher            *voucherPosting
	closing            *closingPosting
	suspense           *suspensePosting
	impairment         *impairmentPosting
	reverse            *reversalPosting
	paymentReversal    *paymentReversalPosting
	dishonour          *dishonourPosting
	agencyOffset       *refundAgencyOffsetPosting
}

// MovementHandler binds a posting handler to one kind at startup. The register
// owns the authorised source, so a handler cannot choose its own authority.
type MovementHandler struct {
	Kind   string
	Handle func(context.Context, MovementInstruction) error
}

type movementKind struct {
	source            string
	reversal          string
	officerReversible bool
	handle            func(context.Context, MovementInstruction) error
}

const (
	accountingSource = "urn:civiclevy:accounting"
	refundKind       = "refund"
)

// movementKinds follows ledger roadmap section 4.3. A reversal belongs to
// the same source as the original and has no reversal of its own.
func movementKinds() map[string]movementKind {
	const (
		filing     = "urn:civiclevy:filing"
		payments   = "urn:civiclevy:payments"
		accounting = accountingSource
	)
	kinds := make(map[string]movementKind)
	pair := func(kind, reversal, source string) {
		kinds[kind] = movementKind{source: source, reversal: reversal, officerReversible: source == accounting}
		kinds[reversal] = movementKind{source: source}
	}
	pair(assessmentKind, assessmentReversalKind, filing)
	pair(paymentKind, paymentReversalKind, payments)
	pair(NonTaxReceiptKind, nonTaxReceiptReversalKind, payments)
	pair(allocationKind, "allocation_reversal", accounting)
	pair("reallocation", "reallocation_reversal", accounting)
	pair("interest", "interest_reversal", accounting)
	pair("late_payment_penalty", "late_payment_penalty_reversal", accounting)
	pair("late_filing_penalty", "late_filing_penalty_reversal", accounting)
	pair(penaltyKind, "penalty_reversal", accounting)
	pair(waiverKind, "waiver_reversal", accounting)
	pair(adjustmentKind, "adjustment_reversal", accounting)
	// A write-off can only be undone by its dedicated tier-checked journal.
	kinds[writeOffKind] = movementKind{source: accounting, reversal: reinstatementMovement}
	kinds[reinstatementMovement] = movementKind{source: accounting}
	pair("suspense_clearance", "suspense_clearance_reversal", accounting)
	pair(dishonourKind, "dishonour_penalty_reversal", accounting)
	pair(setOffKind, "set_off_reversal", accounting)
	pair(refundKind, refundReversalKind, payments)
	pair(RefundAgencyOffsetKind, refundAgencyOffsetReversalKind, payments)
	pair(refundInterestKind, "refund_interest_reversal", payments)
	pair("tourist_refund", "tourist_refund_reversal", payments)
	pair(VerificationDepositKind, verificationDepositReversalKind, payments)
	pair("plan_capital", "plan_capital_reversal", payments)
	pair("plan_interest", "plan_interest_reversal", payments)
	// Recognition rides in the allocation that clears the interest, and is
	// taken back only with that allocation, so no officer reverses it alone.
	kinds[planInterestRecognitionKind] = movementKind{source: accounting, reversal: planInterestRecognitionReversalKind}
	kinds[planInterestRecognitionReversalKind] = movementKind{source: accounting}
	pair("ledger_voucher", "ledger_voucher_reversal", accounting)
	pair(fxDifferenceKind, "fx_difference_reversal", accounting)
	pair(impairmentKind, impairmentReversalKind, accounting)
	kinds[closingKind] = movementKind{source: accounting}
	return kinds
}

// ReversalKind reports the inverse of a reversible forward movement.
func (s *Service) ReversalKind(kind string) (string, bool) {
	reversal := s.movements[kind].reversal
	return reversal, reversal != ""
}

// OfficerReversal returns the paired reversal kind when an officer may
// reverse an entry of this kind and source.
func (s *Service) OfficerReversal(kind, source string) (string, bool) {
	return reversalPairIn(s.movements, kind, source)
}

func reversalPairIn(kinds map[string]movementKind, kind, source string) (string, bool) {
	m, ok := kinds[kind]
	if !ok || !m.officerReversible || m.reversal == "" || m.source != source {
		return "", false
	}
	return m.reversal, true
}

func reversalPair(kind, source string) (string, bool) {
	return reversalPairIn(movementKinds(), kind, source)
}

// DispatchMovement refuses instructions without an active handler or from
// another source before any posting code runs.
func (s *Service) DispatchMovement(ctx context.Context, in MovementInstruction) error {
	movement, err := s.authorisedMovement(in)
	if err != nil {
		return err
	}
	return movement.handle(ctx, in)
}

func (s *Service) authorisedMovement(in MovementInstruction) (movementKind, error) {
	movement, ok := s.movements[in.Kind]
	switch {
	case !ok:
		return movementKind{}, ErrKindUnknown
	case in.Source != movement.source:
		return movementKind{}, ErrSourceNotAuthorised
	case movement.handle == nil:
		return movementKind{}, ErrKindUnknown
	}
	return movement, nil
}
