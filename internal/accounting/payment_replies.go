package accounting

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	// SchemaInstructionApplied names the answer to an applied instruction.
	SchemaInstructionApplied = "InstructionApplied"
	// SchemaPaymentProblemClosed names the answer when a problem payment closes.
	SchemaPaymentProblemClosed = "PaymentProblemClosed"
	// ProblemClosedReversed records that closure followed a reversed receipt.
	ProblemClosedReversed = "reversed"
	// ProblemClosedNoReversal records that closure left the receipt applied.
	ProblemClosedNoReversal = "no_reversal"
)

// PaymentReply carries the versioned marker checked against the outbox action.
type PaymentReply struct {
	domain.PayloadSchema
}

// Schema identifies the payload for the Accounting outbox.
func (r PaymentReply) Schema() domain.PayloadSchema { return r.PayloadSchema }

type publishInstructionApplied func(context.Context, pgx.Tx, time.Time, InstructionApplied) error

type problemClosedPublisher func(context.Context, pgx.Tx, time.Time, PaymentProblemClosed) error

// InstructionApplied answers an instruction that changes the ledger but has
// no other reply. Message names the instruction, Reference names the ledger
// record and Subject names the instruction key.
type InstructionApplied struct {
	PaymentReply
	Message   string `json:"message"`
	Reference string `json:"reference"`
	Subject   string `json:"subject"`
}

// BuildInstructionApplied echoes the applied instruction's identifying values.
func BuildInstructionApplied(message, reference, subject string) (InstructionApplied, error) {
	for _, field := range []string{message, reference, subject} {
		if strings.TrimSpace(field) == "" {
			return InstructionApplied{}, domain.ErrMalformedPayload
		}
	}
	return InstructionApplied{
		PaymentReply: PaymentReply{domain.VersionOne(SchemaInstructionApplied)},
		Message:      message, Reference: reference, Subject: subject,
	}, nil
}

// PaymentProblemClosed reports a closed problem payment to Payments, stating
// whether a reversal had already happened.
type PaymentProblemClosed struct {
	PaymentReply
	PaymentReference string `json:"payment_reference"`
	ProblemReference string `json:"problem_reference"`
	Outcome          string `json:"outcome"`
}

// BuildPaymentProblemClosed validates the closure answer sent to Payments.
func BuildPaymentProblemClosed(paymentReference, problemReference, outcome string) (PaymentProblemClosed, error) {
	if strings.TrimSpace(paymentReference) == "" || strings.TrimSpace(problemReference) == "" ||
		(outcome != ProblemClosedReversed && outcome != ProblemClosedNoReversal) {
		return PaymentProblemClosed{}, domain.ErrMalformedPayload
	}
	return PaymentProblemClosed{
		PaymentReply:     PaymentReply{domain.VersionOne(SchemaPaymentProblemClosed)},
		PaymentReference: paymentReference, ProblemReference: problemReference, Outcome: outcome,
	}, nil
}

// RefundReserved identifies the credit reserved on one account.
type RefundReserved struct {
	PaymentReply
	RefundReference  string `json:"refund_reference"`
	AccountReference string `json:"account_reference"`
	Amount           string `json:"amount"`
}

// RefundReady lists applied set-offs in order, including when the residual is zero.
type RefundReady struct {
	PaymentReply
	RefundReference string                            `json:"refund_reference"`
	SetOffs         []paymentcontract.LiabilityAmount `json:"set_offs"`
	NetResidual     string                            `json:"net_residual"`
	VoucherNumber   string                            `json:"voucher_number"`
}

// RefundJournal is shared by refund_settled and refund_returned.
type RefundJournal struct {
	PaymentReply
	RefundReference  string `json:"refund_reference"`
	JournalReference string `json:"journal_reference"`
}

// PlanBooked names the liabilities in instalment order.
type PlanBooked struct {
	PaymentReply
	PlanReference                 string   `json:"plan_reference"`
	InstalmentLiabilityReferences []string `json:"instalment_liability_references"`
}

// PlanJournal carries zero acceleration on settlement and the accelerated
// capital on unwind.
type PlanJournal struct {
	PaymentReply
	PlanReference     string `json:"plan_reference"`
	JournalReference  string `json:"journal_reference"`
	AcceleratedAmount string `json:"accelerated_amount"`
}
