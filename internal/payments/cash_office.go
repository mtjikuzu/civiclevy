package payments

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// CashOfficePaymentsPath records a new counter payment when the pack enables
// the cash office. No cash office route is mounted while the pack leaves it
// disabled.
const CashOfficePaymentsPath = "/api/v1/cash-office/payments"

const (
	cashOfficeTargetKind      = "cash_office_payment"
	cashOfficeRecordAction    = "cash_office_payment_recorded"
	cashOfficeReferencePrefix = "cashpayment-"
	cashOfficeModePointer     = "/mode"
	cashOfficeAmountPointer   = "/amount"
	reasonCashOfficeMode      = "mode_unknown"
	reasonCashOfficeAmount    = "invalid_amount"
)

// CashOfficePaymentRequest records one new counter payment.
type CashOfficePaymentRequest struct {
	Mode   string `json:"mode"`
	Amount string `json:"amount"`
}

// CashOfficePayment is the recorded counter payment returned by the handler.
type CashOfficePayment struct {
	Reference  string `json:"reference"`
	Mode       string `json:"mode"`
	Amount     string `json:"amount"`
	RecordedOn string `json:"recorded_on"`
}

var cashOfficeAccess = httproute.Access{
	Roles:             []string{RoleCashier},
	Ownership:         accessNone,
	Office:            accessNone,
	RequiresPrincipal: true,
	Description:       "A cashier records a new counter payment when the pack enables the cash office; a caller without the cashier role receives 403 role_missing, an unknown mode answers 422 mode_unknown, and a mode past its sunset day answers 409 mode_sunset.",
}

// NewCashOfficeHandler exposes a new counter payment for the enabled cash
// office. Every request answers 404 when the pack leaves cash office disabled.
func NewCashOfficeHandler(db *Store, pack *countrypack.Pack, c clock.Clock) http.Handler {
	h := cashOfficeHandler{db: db, pack: pack, clock: c}
	mux := httproute.NewMux()
	mux.Handle(CashOfficePaymentsPath, h.serve, httproute.POST(cashOfficeAccess))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

type cashOfficeHandler struct {
	db    *Store
	pack  *countrypack.Pack
	clock clock.Clock
}

func (h cashOfficeHandler) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.pack.CashOfficeEnabled() {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		api.WriteProblem(w, r, api.Problem{
			Status: http.StatusMethodNotAllowed, Title: http.StatusText(http.StatusMethodNotAllowed),
			Instance: api.RequestID(r.Context()),
		})
		return
	}
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		return
	}
	if !principal.HasRole(auth.Role(RoleCashier)) {
		api.WriteErrorProblem(w, r, domain.NewForbidden(domain.ReasonRoleMissing, "/roles", "A cashier role is required."))
		return
	}
	if h.pack == nil || h.clock == nil {
		api.WriteErrorProblem(w, r, domain.ErrUnavailable)
		return
	}
	var request CashOfficePaymentRequest
	if err := api.DecodeJSON(r, &request); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	value, issues, err := cashOfficePaymentValue(h.pack, countrypack.StatutoryDay(h.pack, h.clock.Now()), request)
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	if len(issues) > 0 {
		api.WriteProblem(w, r, api.Problem{
			Status: http.StatusUnprocessableEntity, Title: http.StatusText(http.StatusUnprocessableEntity),
			Detail: api.SafeDetail(http.StatusUnprocessableEntity), Instance: api.RequestID(r.Context()),
			Errors: issues,
		})
		return
	}
	if h.db == nil {
		api.WriteErrorProblem(w, r, domain.ErrUnavailable)
		return
	}
	payment, err := h.record(r.Context(), value)
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(payment)
}

type cashOfficeValue struct {
	Mode   string
	Amount string
	Day    string
}

func cashOfficePaymentValue(pack *countrypack.Pack, day string,
	request CashOfficePaymentRequest,
) (cashOfficeValue, []api.FieldError, error) {
	issues := cashOfficeRequestIssues(pack, request)
	if _, ok := pack.CashOfficeModeSunsetDay(request.Mode); ok &&
		pack.CashOfficeModePastSunset(request.Mode, day) {
		return cashOfficeValue{}, nil, domain.NewConflict(domain.ReasonModeSunset, cashOfficeModePointer,
			"The cash office mode is past its sunset day.")
	}
	if len(issues) > 0 {
		return cashOfficeValue{}, issues, nil
	}
	money, _ := pack.Money(request.Amount)
	return cashOfficeValue{Mode: request.Mode, Amount: money.String(), Day: day}, nil, nil
}

func cashOfficeRequestIssues(pack *countrypack.Pack, request CashOfficePaymentRequest) []api.FieldError {
	var issues []api.FieldError
	if _, ok := pack.CashOfficeModeSunsetDay(request.Mode); !ok {
		issues = append(issues, api.FieldError{
			Pointer: cashOfficeModePointer, Reason: reasonCashOfficeMode,
			Detail: "Choose a cash office mode configured by the pack.",
		})
	}
	if money, err := pack.Money(request.Amount); err != nil || money.MinorUnits() <= 0 {
		issues = append(issues, api.FieldError{
			Pointer: cashOfficeAmountPointer, Reason: reasonCashOfficeAmount,
			Detail: "Supply a positive amount at the pack scale.",
		})
	}
	return issues
}

func (h cashOfficeHandler) record(ctx context.Context, value cashOfficeValue) (CashOfficePayment, error) {
	payment := CashOfficePayment{
		Reference:  cashOfficeReferencePrefix + strings.ToLower(rand.Text()),
		Mode:       value.Mode,
		Amount:     value.Amount,
		RecordedOn: value.Day,
	}
	writer := audit.NewWriter(h.clock)
	err := h.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return WriteHistory(ctx, tx, writer, HistoryChange{
			Record: audit.HistoryRecord{
				Target: payment.Reference, TargetKind: cashOfficeTargetKind,
				TargetRevision: 1, Action: cashOfficeRecordAction,
				NextState: "recorded", ChangedFields: []string{"mode", paymentOrderFieldAmount, "recorded_on"},
			},
			After: payment,
		})
	})
	if err != nil {
		return CashOfficePayment{}, err
	}
	return payment, nil
}
