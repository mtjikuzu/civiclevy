package payments

import (
	"crypto/rand"
	"fmt"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Deposit slip and cash office day API paths.
const (
	DepositSlipsPath            = "/api/v1/deposit-slips"
	DepositSlipDecisionPath     = "/api/v1/deposit-slips/{slip}/decision"
	DepositSlipBankReceiptPath  = "/api/v1/deposit-slips/{slip}/bank-receipt"
	CashOfficeDayClosePath      = "/api/v1/cash-offices/{office}/days/{day}/close"
	depositSlipPathSlipParam    = "slip"
	depositSlipReferencePrefix  = "depositslip-"
	depositSlipNumberPrefix     = "DS-"
	depositSlipTargetKind       = "deposit_slip"
	depositSlipPurpose          = "deposit_slip"
	depositSlipPreparedAction   = "deposit_slip_prepared"
	depositSlipApprovedAction   = "deposit_slip_approved"
	depositSlipRejectedAction   = "deposit_slip_rejected"
	depositSlipReceiptedAction  = "deposit_slip_receipted"
	depositSlipDayTargetKind    = "cash_office_day"
	depositSlipDayPurpose       = "cash_office_day"
	depositSlipDayClosedAction  = "cash_office_day_closed"
	depositSlipStateField       = "state"
	depositSlipDayField         = reportDayParam
	fieldOffice                 = "office"
	depositSlipPreparedByField  = "prepared_by"
	depositSlipRolesPointer     = "/roles"
	depositSlipDecidedByField   = "decided_by"
	depositSlipDecidedAtField   = "decided_at"
	depositSlipReceiptField     = "bank_receipt"
	depositSlipReceiptedByField = "receipted_by"
	depositSlipReceiptedAtField = "receipted_at"
)

// Deposit slip lifecycle states.
const (
	DepositSlipStatePrepared  = "prepared"
	DepositSlipStateApproved  = "approved"
	DepositSlipStateRejected  = "rejected"
	DepositSlipStateReceipted = "receipted"
)

// Deposit slip decision values.
const (
	DepositSlipDecisionApprove = "approve"
	DepositSlipDecisionReject  = "reject"
)

// CashOfficeDayStateClosed is the only state of a closed cash office day.
const CashOfficeDayStateClosed = "closed"

// Deposit slip pointers and validation details.
const (
	depositSlipDayPointer         = "/day"
	depositSlipOfficePointer      = "/office"
	depositSlipModePointer        = "/mode"
	depositSlipDecisionPointer    = "/decision"
	depositSlipStatePointer       = "/state"
	depositSlipPreparedByPointer  = "/prepared_by"
	depositSlipBankReceiptPointer = "/bank_receipt"
	depositSlipDayRequiredDetail  = "Supply the office day as YYYY-MM-DD."
	depositSlipDayInvalidDetail   = "Use a valid YYYY-MM-DD office day."
	depositSlipOfficeDetail       = "Supply the office."
	depositSlipModeDetail         = "Choose a cash office mode configured by the pack."
	depositSlipDecisionDetail     = "Choose approve or reject."
	depositSlipReceiptDetail      = "Supply the bank deposit receipt reference."
	depositSlipPreparerDetail     = "A different supervisor must approve this slip."
	depositSlipInvalidStateDetail = "The deposit slip cannot make that transition."
	depositSlipDuplicateDetail    = "A deposit slip already exists for this day, office and mode."
	depositSlipNoTakingsDetail    = "No reconciled takings match this day, office and mode."
	depositSlipDayClosedDetail    = "The cash office day is already closed."
	depositSlipSessionsDetail     = "A till session for the office day is not reconciled."
	depositSlipReceiptsDetail     = "A deposit slip for the office day has no bank receipt."
	depositSlipSupervisorDetail   = "A till supervisor role is required."
	depositSlipGroupIndex         = "deposit_slip_group"
	depositSlipDayPrimaryKey      = "cash_office_day_pkey"
	depositSlipOfficeScopeDetail  = "The office is outside the caller's scope."
)

// CreateDepositSlipRequest groups one day's reconciled takings for an office
// and mode into a numbered slip. Office defaults to the caller's office.
type CreateDepositSlipRequest struct {
	Day    string `json:"day"`
	Mode   string `json:"mode"`
	Office string `json:"office,omitempty"`
}

// DepositSlipDecisionRequest approves or rejects one prepared deposit slip.
type DepositSlipDecisionRequest struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
}

// DepositSlipBankReceiptRequest records the bank's receipt for one approved slip.
type DepositSlipBankReceiptRequest struct {
	BankReceipt string `json:"bank_receipt"`
}

// CloseCashOfficeDayRequest closes one office day; its body carries no fields.
type CloseCashOfficeDayRequest struct{}

// DepositSlip is a numbered grouping of reconciled takings by day, office and mode.
type DepositSlip struct {
	Reference         string     `json:"reference"`
	Number            string     `json:"number"`
	Day               string     `json:"day"`
	Office            string     `json:"office"`
	Mode              string     `json:"mode"`
	Amount            string     `json:"amount"`
	Currency          string     `json:"currency"`
	PaymentCount      int        `json:"payment_count"`
	PaymentReferences []string   `json:"payment_references"`
	State             string     `json:"state"`
	PreparedBy        string     `json:"prepared_by"`
	DecidedBy         string     `json:"decided_by,omitempty"`
	DecidedAt         *time.Time `json:"decided_at,omitempty"`
	DecisionReason    string     `json:"decision_reason,omitempty"`
	BankReceipt       string     `json:"bank_receipt,omitempty"`
	ReceiptedBy       string     `json:"receipted_by,omitempty"`
	ReceiptedAt       *time.Time `json:"receipted_at,omitempty"`
	Revision          int        `json:"revision"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
}

// CashOfficeDay reports one closed office day.
type CashOfficeDay struct {
	Office       string    `json:"office"`
	Day          string    `json:"day"`
	State        string    `json:"state"`
	SessionCount int       `json:"session_count"`
	SlipCount    int       `json:"slip_count"`
	ClosedBy     string    `json:"closed_by"`
	ClosedAt     time.Time `json:"closed_at"`
	Revision     int       `json:"revision"`
}

type depositSlipGroup struct {
	Day    string
	Office string
	Mode   string
}

type cashOfficeDayInput struct {
	Office string
	Day    string
}

type storedDepositSlip struct {
	Reference         string
	Number            string
	Day               string
	Office            string
	Mode              string
	AmountMinor       int64
	Currency          string
	FractionalDigits  int
	PaymentReferences []string
	State             string
	PreparedBy        string
	DecidedBy         string
	DecidedAt         *time.Time
	DecisionReason    string
	BankReceipt       string
	ReceiptedBy       string
	ReceiptedAt       *time.Time
	Revision          int
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

type storedCashOfficeDay struct {
	Office       string
	Day          string
	State        string
	SessionCount int
	SlipCount    int
	ClosedBy     string
	ClosedAt     time.Time
	Revision     int
}

type depositSlipDecisionOutcome struct {
	State         string
	Action        string
	ChangedFields []string
}

func newDepositSlipReference() string {
	return depositSlipReferencePrefix + strings.ToLower(rand.Text())
}

func depositSlipNumber(sequence int64) string {
	return fmt.Sprintf("%s%06d", depositSlipNumberPrefix, sequence)
}

func validOfficeDay(raw string) bool {
	if raw == "" {
		return false
	}
	_, err := time.Parse(time.DateOnly, raw)
	return err == nil
}

func depositSlipGroupFor(pack *countrypack.Pack, actor auth.Principal,
	req CreateDepositSlipRequest,
) (depositSlipGroup, []api.FieldError, error) {
	office := strings.TrimSpace(req.Office)
	actorOffice := strings.TrimSpace(string(actor.Office))
	if office == "" {
		office = actorOffice
	}
	if actorOffice != "" && office != "" && office != actorOffice {
		return depositSlipGroup{}, nil, domain.NewForbidden(domain.ReasonOfficeScope,
			depositSlipOfficePointer, depositSlipOfficeScopeDetail)
	}
	day := strings.TrimSpace(req.Day)
	mode := strings.TrimSpace(req.Mode)
	var issues []api.FieldError
	if office == "" {
		issues = append(issues, depositSlipIssue(depositSlipOfficePointer,
			paymentReasonRequired, depositSlipOfficeDetail))
	}
	issues = append(issues, depositSlipDayIssues(day)...)
	if _, ok := pack.CashOfficeModeSunsetDay(mode); !ok {
		issues = append(issues, depositSlipIssue(depositSlipModePointer,
			reasonCashOfficeMode, depositSlipModeDetail))
	}
	if len(issues) > 0 {
		return depositSlipGroup{}, issues, nil
	}
	return depositSlipGroup{Day: day, Office: office, Mode: mode}, nil, nil
}

func depositSlipDayIssues(day string) []api.FieldError {
	switch {
	case day == "":
		return []api.FieldError{depositSlipIssue(depositSlipDayPointer,
			paymentReasonRequired, depositSlipDayRequiredDetail)}
	case !validOfficeDay(day):
		return []api.FieldError{depositSlipIssue(depositSlipDayPointer,
			paymentReasonInvalid, depositSlipDayInvalidDetail)}
	default:
		return nil
	}
}

func depositSlipDecisionFor(raw string) (string, *api.FieldError) {
	decision := strings.TrimSpace(raw)
	if decision == DepositSlipDecisionApprove || decision == DepositSlipDecisionReject {
		return decision, nil
	}
	issue := depositSlipIssue(depositSlipDecisionPointer, paymentReasonInvalid,
		depositSlipDecisionDetail)
	return "", &issue
}

func depositSlipBankReceiptFor(raw string) (string, *api.FieldError) {
	receipt := strings.TrimSpace(raw)
	if receipt == "" {
		issue := depositSlipIssue(depositSlipBankReceiptPointer, paymentReasonRequired,
			depositSlipReceiptDetail)
		return "", &issue
	}
	return receipt, nil
}

func cashOfficeDayInputFor(actor auth.Principal, office, day string) (cashOfficeDayInput, []api.FieldError, error) {
	office = strings.TrimSpace(office)
	day = strings.TrimSpace(day)
	actorOffice := strings.TrimSpace(string(actor.Office))
	if actorOffice != "" && office != "" && office != actorOffice {
		return cashOfficeDayInput{}, nil, domain.NewForbidden(domain.ReasonOfficeScope,
			depositSlipOfficePointer, depositSlipOfficeScopeDetail)
	}
	var issues []api.FieldError
	if office == "" {
		issues = append(issues, depositSlipIssue(depositSlipOfficePointer,
			paymentReasonRequired, depositSlipOfficeDetail))
	}
	issues = append(issues, depositSlipDayIssues(day)...)
	if len(issues) > 0 {
		return cashOfficeDayInput{}, issues, nil
	}
	return cashOfficeDayInput{Office: office, Day: day}, nil, nil
}

func depositSlipIssue(pointer, reason, detail string) api.FieldError {
	return api.FieldError{Pointer: pointer, Reason: reason, Detail: detail}
}

func depositSlipDecisionTransition(current, decision string, actor, preparedBy domain.PrincipalID) (depositSlipDecisionOutcome, error) {
	if actor == preparedBy {
		return depositSlipDecisionOutcome{}, domain.NewForbidden(domain.ReasonPreparerIsApprover,
			depositSlipPreparedByPointer, depositSlipPreparerDetail)
	}
	if current != DepositSlipStatePrepared {
		return depositSlipDecisionOutcome{}, depositSlipInvalidState()
	}
	if decision == DepositSlipDecisionApprove {
		return depositSlipDecisionOutcome{
			State:  DepositSlipStateApproved,
			Action: depositSlipApprovedAction,
			ChangedFields: []string{depositSlipStateField, depositSlipDecidedByField,
				depositSlipDecidedAtField},
		}, nil
	}
	return depositSlipDecisionOutcome{
		State:  DepositSlipStateRejected,
		Action: depositSlipRejectedAction,
		ChangedFields: []string{depositSlipStateField, depositSlipDecidedByField,
			depositSlipDecidedAtField},
	}, nil
}

func depositSlipReceiptTransition(current string) (string, error) {
	if current != DepositSlipStateApproved {
		return "", depositSlipInvalidState()
	}
	return DepositSlipStateReceipted, nil
}

func depositSlipInvalidState() error {
	return domain.NewConflict(domain.ReasonInvalidState, depositSlipStatePointer,
		depositSlipInvalidStateDetail)
}

func depositSlipView(row storedDepositSlip) DepositSlip {
	amount := ""
	if money, err := domain.NewMoney(row.Currency, row.FractionalDigits, row.AmountMinor); err == nil {
		amount = money.String()
	}
	references := append([]string{}, row.PaymentReferences...)
	return DepositSlip{
		Reference: row.Reference, Number: row.Number, Day: row.Day,
		Office: row.Office, Mode: row.Mode, Amount: amount,
		Currency: row.Currency, PaymentCount: len(references),
		PaymentReferences: references, State: row.State,
		PreparedBy: row.PreparedBy, DecidedBy: row.DecidedBy,
		DecidedAt: row.DecidedAt, DecisionReason: row.DecisionReason,
		BankReceipt: row.BankReceipt, ReceiptedBy: row.ReceiptedBy,
		ReceiptedAt: row.ReceiptedAt, Revision: row.Revision,
		CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
}

func cashOfficeDayView(row storedCashOfficeDay) CashOfficeDay {
	return CashOfficeDay(row)
}
