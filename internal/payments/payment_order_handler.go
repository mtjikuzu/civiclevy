package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
)

// Payment order inquiry routes.
const (
	PaymentOrderPath         = "/api/v1/payment-orders/{order}"
	AccountPaymentOrdersPath = "/api/v1/taxpayer-accounts/{account}/payment-orders"

	paymentOrderReadAction      = "read_account"
	permissionReadAccount       = paymentOrderReadAction
	paymentOrderAccessScope     = "owner_or_staff_scoped"
	paymentOrderReadDescription = "The taxpayer owner, an agent with read_account for this tax type today, or Payments staff may read payment orders."
	paymentOrderRoleDetail      = "the caller lacks an account read role"
	paymentOrderMandateDetail   = "no mandate covers reading this account today"
)

var paymentOrderReadAccess = httproute.Access{
	Roles:             append([]string{string(auth.RoleApplicant)}, paymentStaffRoles...),
	Ownership:         paymentOrderAccessScope,
	Office:            accessNone,
	RequiresPrincipal: true,
	Description:       paymentOrderReadDescription,
}

var paymentOrderWriteAccess = httproute.Access{
	Roles:             append([]string{string(auth.RoleApplicant)}, paymentStaffRoles...),
	Ownership:         paymentOrderAccessScope,
	Office:            accessNone,
	RequiresPrincipal: true,
	Description:       "The taxpayer owner, an agent with read_account for every tax type in the order today, or Payments staff may compose a composed, plan, advance, account or non-tax payment order. Unknown kinds, liabilities, revenue codes and line amounts return 422; an unknown account returns 404; a liability not open or a plan not payable returns 409.",
}

// PaymentOrderOption configures optional payment order dependencies.
type PaymentOrderOption func(*paymentOrderHandler)

// WithPaymentOrderPlanFacts supplies the Accounting plan facts used for plan orders.
func WithPaymentOrderPlanFacts(facts PaymentOrderPlanFacts) PaymentOrderOption {
	return func(h *paymentOrderHandler) { h.plans = facts }
}

// WithPaymentOrderAccountFacts supplies the Accounting account facts used for account orders.
func WithPaymentOrderAccountFacts(facts PaymentOrderAccountFacts) PaymentOrderOption {
	return func(h *paymentOrderHandler) { h.accounts = facts }
}

type paymentOrderHandler struct {
	db        *Store
	pack      *countrypack.Pack
	clock     clock.Clock
	registry  RegistryFacts
	plans     PaymentOrderPlanFacts
	accounts  PaymentOrderAccountFacts
	initiator PaymentInitiator
	writer    *audit.Writer
}

// NewPaymentOrderHandler exposes payment order composition and reads.
func NewPaymentOrderHandler(db *Store, pack *countrypack.Pack, c clock.Clock,
	registry RegistryFacts, opts ...PaymentOrderOption,
) http.Handler {
	h := paymentOrderHandler{db: db, pack: pack, clock: c, registry: registry}
	if c != nil {
		h.writer = audit.NewWriter(c)
	}
	for _, opt := range opts {
		opt(&h)
	}
	create := idempotency.New(db).Handler(http.HandlerFunc(h.handleCreate))
	pay := idempotency.New(db).Handler(http.HandlerFunc(h.handlePay))
	initiate := idempotency.New(db).Handler(http.HandlerFunc(h.handleInitiation))
	cancel := idempotency.New(db).Handler(http.HandlerFunc(h.handleCancel))
	mux := httproute.NewMux()
	mux.Handle(PaymentOrdersPath, h.guardPost(createOrderRole, create.ServeHTTP), httproute.POST(paymentOrderWriteAccess))
	mux.Handle(PaymentOrderPaymentPath, h.guardPost(payOrderRole, pay.ServeHTTP), httproute.POST(paymentOrderPayAccess))
	mux.Handle(PaymentOrderInitiationsPath, h.guardPost(createOrderRole, initiate.ServeHTTP), httproute.POST(paymentOrderInitiationAccess))
	mux.Handle(PaymentOrderCancellationPath, h.guardPost(cancelOrderRole, cancel.ServeHTTP), httproute.POST(paymentOrderCancelAccess))
	mux.Handle(PaymentOrderPath, h.handleGet, httproute.GET(paymentOrderReadAccess))
	mux.Handle(AccountPaymentOrdersPath, h.handleList, httproute.GET(paymentOrderReadAccess))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func (h paymentOrderHandler) guardPost(roleCheck func(auth.Principal) error,
	next http.HandlerFunc,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			api.WriteProblem(w, r, api.Problem{
				Status: http.StatusMethodNotAllowed, Title: http.StatusText(http.StatusMethodNotAllowed),
			})
			return
		}
		principal, ok := auth.PrincipalFrom(r.Context())
		if !ok {
			api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
			return
		}
		if err := h.available(); err != nil {
			api.WriteErrorProblem(w, r, err)
			return
		}
		if err := roleCheck(principal); err != nil {
			api.WriteErrorProblem(w, r, err)
			return
		}
		next(w, r)
	}
}

func createOrderRole(principal auth.Principal) error {
	return checkPaymentOrderRole(principal, hasPaymentStaffRole(principal))
}

func payOrderRole(principal auth.Principal) error {
	if principal.ID == "" || !hasPaymentStaffRole(principal) {
		return domain.NewForbidden(domain.ReasonRoleMissing, "/roles", paymentRoleRequiredDetail)
	}
	return nil
}

func (h paymentOrderHandler) handleCreate(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	var req CreatePaymentOrderRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	order, err := h.createOrder(r.Context(), principal, api.RequestID(r.Context()), req)
	if err != nil {
		writePaymentOrderError(w, r, err)
		return
	}
	w.Header().Set("Location", PaymentOrdersPath+"/"+order.Reference)
	writePayoutJSON(w, http.StatusCreated, order)
}

func writePaymentOrderError(w http.ResponseWriter, r *http.Request, err error) {
	var validation *paymentOrderValidationError
	if errors.As(err, &validation) {
		api.WriteProblem(w, r, api.Problem{
			Status: http.StatusUnprocessableEntity, Title: http.StatusText(http.StatusUnprocessableEntity),
			Detail:   api.SafeDetail(http.StatusUnprocessableEntity),
			Instance: api.RequestID(r.Context()), Errors: validation.Issues,
		})
		return
	}
	api.WriteErrorProblem(w, r, err)
}

func (h paymentOrderHandler) handleGet(w http.ResponseWriter, r *http.Request) {
	h.serve(w, r, func(ctx context.Context, actor auth.Principal) (any, error) {
		return h.get(ctx, actor, r.PathValue("order"))
	})
}

func (h paymentOrderHandler) handleList(w http.ResponseWriter, r *http.Request) {
	h.serve(w, r, func(ctx context.Context, actor auth.Principal) (any, error) {
		return h.list(ctx, actor, r.PathValue("account"))
	})
}

func (h paymentOrderHandler) serve(w http.ResponseWriter, r *http.Request,
	read func(context.Context, auth.Principal) (any, error),
) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		api.WriteProblem(w, r, api.Problem{
			Status: http.StatusMethodNotAllowed, Title: http.StatusText(http.StatusMethodNotAllowed),
		})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	principal, ok := auth.PrincipalFrom(ctx)
	if !ok {
		api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		return
	}
	result, err := read(ctx, principal)
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

func (h paymentOrderHandler) available() error {
	if h.db == nil || h.pack == nil || h.clock == nil {
		return domain.ErrUnavailable
	}
	return nil
}

func (h paymentOrderHandler) get(ctx context.Context, actor auth.Principal, reference string,
) (PaymentOrder, error) {
	if err := h.available(); err != nil {
		return PaymentOrder{}, err
	}
	staff := hasPaymentStaffRole(actor)
	if err := checkPaymentOrderRole(actor, staff); err != nil {
		return PaymentOrder{}, err
	}
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return PaymentOrder{}, domain.ErrNotFound
	}
	row, found, err := h.loadOrderWithLines(ctx, reference)
	if err != nil {
		return PaymentOrder{}, err
	}
	if !found {
		return PaymentOrder{}, domain.ErrNotFound
	}
	if !staff {
		if err := h.authorizeScope(ctx, actor, row); err != nil {
			return PaymentOrder{}, err
		}
	}
	return row.view(h.pack.FractionalDigits)
}

func (h paymentOrderHandler) list(ctx context.Context, actor auth.Principal, account string,
) ([]PaymentOrder, error) {
	if err := h.available(); err != nil {
		return nil, err
	}
	staff := hasPaymentStaffRole(actor)
	if err := checkPaymentOrderRole(actor, staff); err != nil {
		return nil, err
	}
	account = strings.TrimSpace(account)
	if account == "" {
		return nil, domain.ErrNotFound
	}
	rows, err := listPaymentOrdersByAccount(ctx, h.db, account)
	if err != nil {
		return nil, err
	}
	if len(rows) > 0 {
		if err := h.attachOrderLines(ctx, rows); err != nil {
			return nil, err
		}
		if !staff {
			if err := h.authorizeScopeRows(ctx, actor, rows); err != nil {
				return nil, err
			}
		}
	}
	return h.orderViews(rows)
}

func (h paymentOrderHandler) authorizeScopeRows(ctx context.Context, actor auth.Principal,
	rows []storedPaymentOrder,
) error {
	for _, row := range rows {
		if err := h.authorizeScope(ctx, actor, row); err != nil {
			return err
		}
	}
	return nil
}

func (h paymentOrderHandler) orderViews(rows []storedPaymentOrder) ([]PaymentOrder, error) {
	out := make([]PaymentOrder, len(rows))
	for i, row := range rows {
		view, err := row.view(h.pack.FractionalDigits)
		if err != nil {
			return nil, err
		}
		out[i] = view
	}
	return out, nil
}

func (h paymentOrderHandler) attachOrderLines(ctx context.Context,
	rows []storedPaymentOrder,
) error {
	for i := range rows {
		lines, err := loadPaymentOrderLines(ctx, h.db, rows[i].Reference)
		if err != nil {
			return err
		}
		rows[i].Lines = lines
	}
	return nil
}

func checkPaymentOrderRole(actor auth.Principal, staff bool) error {
	if actor.ID == "" || (!staff && !actor.HasRole(auth.RoleApplicant)) {
		return domain.NewForbidden(domain.ReasonRoleMissing, "/roles", paymentOrderRoleDetail)
	}
	return nil
}

func (h paymentOrderHandler) authorizeScope(ctx context.Context, actor auth.Principal,
	row storedPaymentOrder,
) error {
	if row.Kind == PaymentOrderKindNonTax {
		return nil
	}
	if row.Kind == PaymentOrderKindComposed && len(row.Lines) > 0 {
		for _, line := range row.Lines {
			if err := h.authorizeRegistration(ctx, actor, line.RegistrationReference, line.TaxType); err != nil {
				return err
			}
		}
		return nil
	}
	return h.authorizeRegistration(ctx, actor, row.RegistrationReference, row.TaxType)
}

func (h paymentOrderHandler) authorizeRegistration(ctx context.Context, actor auth.Principal,
	registrationReference, taxType string,
) error {
	if h.registry == nil {
		return domain.ErrUnavailable
	}
	registration, err := h.registry.Registration(ctx, registrationReference)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return domain.ErrNotFound
		}
		return err
	}
	taxpayer := strings.TrimSpace(registration.TaxpayerReference)
	if taxpayer == "" {
		return domain.ErrNotFound
	}
	scope, err := h.registry.AccountScope(ctx, taxpayer, actor.ID)
	if err != nil {
		return err
	}
	return checkPaymentOrderScope(scope, actor, taxpayer, taxType, h.pack, h.clock.Now())
}

func checkPaymentOrderScope(scope AccountScope, actor auth.Principal, taxpayer, taxType string,
	pack *countrypack.Pack, now time.Time,
) error {
	if scope.Owner == "" {
		return domain.ErrNotFound
	}
	if scope.Owner == actor.ID {
		return nil
	}
	day := countrypack.StatutoryDay(pack, now)
	var denied error = domain.ErrNotFound
	for _, mandate := range scope.Mandates {
		if mandate.Client != taxpayer || mandate.RepresentativePrincipal != actor.ID {
			continue
		}
		if paymentOrderMandateCovers(mandate, pack, taxType, day) {
			return nil
		}
		denied = domain.NewForbidden(domain.ReasonMandateActionMissing, "/mandate", paymentOrderMandateDetail)
	}
	return denied
}

func paymentOrderMandateCovers(mandate AccountMandate, pack *countrypack.Pack,
	taxType, day string,
) bool {
	if pack == nil || !pack.HasTaxType(taxType) {
		return false
	}
	if mandate.State != mandateStateAccepted || mandate.ValidFrom == "" || mandate.ValidUntil == "" {
		return false
	}
	if day < mandate.ValidFrom || day >= mandate.ValidUntil {
		return false
	}
	if !slices.Contains(mandate.Actions, paymentOrderReadAction) {
		return false
	}
	return len(mandate.TaxTypes) == 0 || slices.Contains(mandate.TaxTypes, taxType)
}
