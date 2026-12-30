package payments

import (
	"crypto/rand"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Till API paths.
const (
	TillsPath                     = "/api/v1/tills"
	TillSessionsPath              = "/api/v1/tills/{till}/sessions"
	TillSessionOpeningPath        = "/api/v1/till-sessions/{session}/opening"
	TillSessionSuspensionPath     = "/api/v1/till-sessions/{session}/suspension"
	TillSessionResumptionPath     = "/api/v1/till-sessions/{session}/resumption"
	TillSessionClosePath          = "/api/v1/till-sessions/{session}/close"
	TillSessionReconciliationPath = "/api/v1/till-sessions/{session}/reconciliation"
	TillSessionPath               = "/api/v1/till-sessions/{session}"
)

const (
	tillPathTillParam    = "till"
	tillPathSessionParam = "session"
)

// Till session lifecycle states.
const (
	TillSessionStatePrepared    TillSessionState = "prepared"
	TillSessionStateOpen        TillSessionState = "open"
	TillSessionStateSuspended   TillSessionState = "suspended"
	TillSessionStateClosedBlind TillSessionState = "closed_blind"
	TillSessionStateReconciled  TillSessionState = "reconciled"
)

// Till session suspension causes.
const (
	tillCauseManual  = "manual"
	tillCauseLogout  = "logout"
	tillCauseForced  = "forced"
	tillCausePointer = "/cause"
)

const (
	tillTillField                 = "till"
	tillSessionTargetKind         = "till_session"
	tillShortageTargetKind        = "till_shortage"
	tillTargetKind                = tillTillField
	tillCreatedAction             = "till_created"
	tillSessionPreparedAction     = "till_session_prepared"
	tillSessionOpenedAction       = "till_session_opened"
	tillSessionSuspendedAction    = "till_session_suspended"
	tillSessionResumedAction      = "till_session_resumed"
	tillSessionClosedBlindAction  = "till_session_closed_blind"
	tillSessionReconciledAction   = "till_session_reconciled"
	tillShortageRecordedAction    = "till_shortage_recorded"
	tillShortageSettledAction     = "till_shortage_settled"
	tillStateField                = "state"
	tillFloatField                = "float"
	tillCashierField              = "cashier"
	tillOpenedAtField             = "opened_at"
	tillSuspendedAtField          = "suspended_at"
	tillSuspensionCauseField      = "suspension_cause"
	tillCountedCashField          = "counted_cash"
	tillCountedChequesField       = "counted_cheques"
	tillVarianceField             = "variance"
	tillClosedAtField             = "closed_at"
	tillReconciledAtField         = "reconciled_at"
	tillReconciledByField         = "reconciled_by"
	tillPurpose                   = tillTillField
	tillSessionPurpose            = tillSessionTargetKind
	tillShortagePurpose           = tillShortageTargetKind
	tillPointer                   = "/till"
	tillStatePointer              = "/state"
	tillFloatPointer              = "/float"
	tillRolesPointer              = "/roles"
	tillCashierPointer            = "/cashier"
	tillSupervisorPointer         = "/supervisor"
	tillOfficePointer             = "/office"
	tillCountedCashPointer        = "/counted_cash"
	tillCountedChequesPointer     = "/counted_cheques"
	tillInvalidAmountReason       = "invalid_amount"
	tillInvalidCauseReason        = "invalid_cause"
	tillInvalidFloatDetail        = "Supply a non-negative float amount at the pack scale."
	tillInvalidCauseDetail        = "Choose manual, logout or forced."
	tillCountedCashDetail         = "Supply the counted cash amount."
	tillInvalidCountDetail        = "Supply a non-negative count at the pack scale."
	tillSupervisorRoleDetail      = "A till supervisor role is required."
	tillCashierRoleDetail         = "A cashier role is required."
	tillOfficeRequiredDetail      = "An office is required."
	tillSupervisorIsCashierDetail = "A supervisor cannot operate the till in the same session."
	tillSessionOwnershipDetail    = "This session belongs to another cashier."
	tillAlreadyOpenDetail         = "The till already has an open session."
	tillCashierHasOpenTillDetail  = "The cashier already has an open till session."
	tillInvalidStateDetail        = "The till session cannot make that transition."
	tillReferencePrefix           = "till-"
	tillSessionReferencePrefix    = "tillsession-"
	tillShortageReferencePrefix   = "tillshortage-"
	tillRecoveryReferencePrefix   = "tillrecovery-"
	tillSurplusReferencePrefix    = "tillsurplus-"
	tillSessionOpenTillIndex      = "till_session_open_till"
	tillSessionOpenCashierIndex   = "till_session_open_cashier"
)

// TillSessionState is the lifecycle state of one cashier session on a till.
type TillSessionState string

// TillSessionTransitions lists every legal session state move. A session
// starts prepared, opens once, moves between open and suspended, closes blind
// from either, and is reconciled only once.
var TillSessionTransitions = map[TillSessionState][]TillSessionState{
	TillSessionStatePrepared:    {TillSessionStateOpen},
	TillSessionStateOpen:        {TillSessionStateSuspended, TillSessionStateClosedBlind},
	TillSessionStateSuspended:   {TillSessionStateOpen, TillSessionStateClosedBlind},
	TillSessionStateClosedBlind: {TillSessionStateReconciled},
}

// Transition reports whether the session may move to next and returns the
// history action to record, or an invalid_state conflict.
func (s TillSessionState) Transition(next TillSessionState) (string, error) {
	for _, allowed := range TillSessionTransitions[s] {
		if allowed == next {
			return tillSessionTransitionAction(s, next), nil
		}
	}
	return "", domain.NewConflict(domain.ReasonInvalidState, tillStatePointer,
		tillInvalidStateDetail)
}

func tillSessionTransitionAction(from, next TillSessionState) string {
	switch {
	case next == TillSessionStateClosedBlind:
		return tillSessionClosedBlindAction
	case next == TillSessionStateReconciled:
		return tillSessionReconciledAction
	case from == TillSessionStateSuspended:
		return tillSessionResumedAction
	case next == TillSessionStateSuspended:
		return tillSessionSuspendedAction
	default:
		return tillSessionOpenedAction
	}
}

// Till is a cash till in an office.
type Till struct {
	Reference string    `json:"reference"`
	Office    string    `json:"office"`
	CreatedAt time.Time `json:"created_at"`
}

// TillSession is one cashier session on a till. The float, expected cash and
// variance are omitted from cashier answers.
type TillSession struct {
	Reference       string     `json:"reference"`
	Till            string     `json:"till"`
	Supervisor      string     `json:"supervisor"`
	Cashier         string     `json:"cashier,omitempty"`
	Float           string     `json:"float,omitempty"`
	ExpectedCash    string     `json:"expected_cash,omitempty"`
	CountedCash     string     `json:"counted_cash,omitempty"`
	CountedCheques  string     `json:"counted_cheques,omitempty"`
	Variance        string     `json:"variance,omitempty"`
	State           string     `json:"state"`
	SuspensionCause string     `json:"suspension_cause,omitempty"`
	Revision        int        `json:"revision"`
	PreparedAt      time.Time  `json:"prepared_at"`
	OpenedAt        *time.Time `json:"opened_at,omitempty"`
	SuspendedAt     *time.Time `json:"suspended_at,omitempty"`
	ClosedAt        *time.Time `json:"closed_at,omitempty"`
	ReconciledAt    *time.Time `json:"reconciled_at,omitempty"`
	ReconciledBy    string     `json:"reconciled_by,omitempty"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// CreateTillRequest starts a new till; its body carries no fields.
type CreateTillRequest struct{}

// PrepareTillSessionRequest prepares a session with an opening float.
type PrepareTillSessionRequest struct {
	Float string `json:"float"`
}

// SuspendTillSessionRequest suspends an open session with an optional cause.
type SuspendTillSessionRequest struct {
	Cause string `json:"cause,omitempty"`
}

// TillSessionTransitionRequest opens or resumes a session; its body carries no
// fields.
type TillSessionTransitionRequest struct{}

// CloseTillSessionRequest records the cashier's blind cash and cheque count.
type CloseTillSessionRequest struct {
	CountedCash    string `json:"counted_cash"`
	CountedCheques string `json:"counted_cheques,omitempty"`
}

// ReconcileTillSessionRequest reconciles a closed session. The optional voucher
// number names the officer adjustment journal recorded for a shortage.
type ReconcileTillSessionRequest struct {
	VoucherNumber string `json:"voucher_number,omitempty"`
}

type storedTill struct {
	Reference string
	Office    string
	CreatedAt time.Time
}

type storedTillSession struct {
	Reference       string
	Till            string
	Supervisor      string
	Cashier         string
	FloatAmount     string
	ExpectedCash    string
	CountedCash     string
	CountedCheques  string
	Variance        string
	PackVersion     string
	State           string
	SuspensionCause string
	Revision        int
	PreparedAt      time.Time
	OpenedAt        *time.Time
	SuspendedAt     *time.Time
	ClosedAt        *time.Time
	ReconciledAt    *time.Time
	ReconciledBy    string
	UpdatedAt       time.Time
}

type storedTillShortage struct {
	Reference       string
	Session         string
	Cashier         string
	Amount          string
	State           string
	VoucherNumber   string
	RecoveryPayment string
	RecordedAt      time.Time
	SettledAt       *time.Time
	Revision        int
}

func newTillReference() string {
	return tillReferencePrefix + strings.ToLower(rand.Text())
}

func newTillSessionReference() string {
	return tillSessionReferencePrefix + strings.ToLower(rand.Text())
}

func newTillShortageReference() string {
	return tillShortageReferencePrefix + strings.ToLower(rand.Text())
}

func tillCountedAmount(pack *countrypack.Pack, raw, pointer string, required bool) (string, *api.FieldError) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		if required {
			return "", &api.FieldError{
				Pointer: pointer, Reason: string(domain.ReasonCountRequired),
				Detail: tillCountedCashDetail,
			}
		}
		money, _ := pack.Money("0")
		return money.String(), nil
	}
	money, err := pack.Money(raw)
	if err != nil {
		return "", &api.FieldError{
			Pointer: pointer, Reason: tillInvalidAmountReason, Detail: tillInvalidCountDetail,
		}
	}
	return money.String(), nil
}

func tillVariance(pack *countrypack.Pack, expectedCash, countedCash string) (domain.Money, error) {
	expected, err := pack.Money(expectedCash)
	if err != nil {
		return domain.Money{}, err
	}
	counted, err := pack.Money(countedCash)
	if err != nil {
		return domain.Money{}, err
	}
	return counted.Sub(expected)
}

func tillFloatAmount(pack *countrypack.Pack, raw string) (string, *api.FieldError) {
	money, err := pack.Money(strings.TrimSpace(raw))
	if err != nil || money.MinorUnits() < 0 {
		return "", &api.FieldError{
			Pointer: tillFloatPointer, Reason: tillInvalidAmountReason,
			Detail: tillInvalidFloatDetail,
		}
	}
	return money.String(), nil
}

func tillSuspensionCause(raw string, supervisor bool) (string, bool) {
	raw = strings.TrimSpace(raw)
	switch raw {
	case "":
		if supervisor {
			return tillCauseForced, true
		}
		return tillCauseManual, true
	case tillCauseManual, tillCauseLogout:
		if supervisor {
			return tillCauseForced, true
		}
		return raw, true
	case tillCauseForced:
		if supervisor {
			return tillCauseForced, true
		}
		return "", false
	default:
		return "", false
	}
}

func tillView(row storedTill) Till {
	return Till(row)
}

func tillSessionView(row storedTillSession, showFloat bool) TillSession {
	view := TillSession{
		Reference: row.Reference, Till: row.Till, Supervisor: row.Supervisor,
		Cashier: row.Cashier, CountedCash: row.CountedCash,
		CountedCheques: row.CountedCheques, State: row.State,
		SuspensionCause: row.SuspensionCause, Revision: row.Revision,
		PreparedAt: row.PreparedAt, OpenedAt: row.OpenedAt,
		SuspendedAt: row.SuspendedAt, ClosedAt: row.ClosedAt,
		ReconciledAt: row.ReconciledAt, ReconciledBy: row.ReconciledBy,
		UpdatedAt: row.UpdatedAt,
	}
	if showFloat {
		view.Float = row.FloatAmount
		view.ExpectedCash = row.ExpectedCash
		view.Variance = row.Variance
	}
	return view
}
