package accounting

import (
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// PaymentReply carries the versioned marker checked against the outbox action.
type PaymentReply struct {
	domain.PayloadSchema
}

// Schema identifies the payload for the Accounting outbox.
func (r PaymentReply) Schema() domain.PayloadSchema { return r.PayloadSchema }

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
