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
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// Payment order inquiry routes.
const (
	PaymentOrderPath         = "/api/v1/payment-orders/{order}"
	AccountPaymentOrdersPath = "/api/v1/taxpayer-accounts/{account}/payment-orders"

	paymentOrderReadAction      = "read_account"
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

type paymentOrderReader struct {
	db       *Store
	pack     *countrypack.Pack
	clock    clock.Clock
	registry RegistryFacts
}

// NewPaymentOrderHandler exposes payment order reads by reference and by account.
func NewPaymentOrderHandler(db *Store, pack *countrypack.Pack, c clock.Clock,
	registry RegistryFacts,
) http.Handler {
	reader := paymentOrderReader{db: db, pack: pack, clock: c, registry: registry}
	mux := httproute.NewMux()
	mux.Handle(PaymentOrderPath, reader.handleGet, httproute.GET(paymentOrderReadAccess))
	mux.Handle(AccountPaymentOrdersPath, reader.handleList, httproute.GET(paymentOrderReadAccess))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func (s paymentOrderReader) handleGet(w http.ResponseWriter, r *http.Request) {
	s.serve(w, r, func(ctx context.Context, actor auth.Principal) (any, error) {
		return s.get(ctx, actor, r.PathValue("order"))
	})
}

func (s paymentOrderReader) handleList(w http.ResponseWriter, r *http.Request) {
	s.serve(w, r, func(ctx context.Context, actor auth.Principal) (any, error) {
		return s.list(ctx, actor, r.PathValue("account"))
	})
}

func (s paymentOrderReader) serve(w http.ResponseWriter, r *http.Request,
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

func (s paymentOrderReader) available() error {
	if s.db == nil || s.pack == nil || s.clock == nil || s.registry == nil {
		return domain.ErrUnavailable
	}
	return nil
}

func (s paymentOrderReader) get(ctx context.Context, actor auth.Principal, reference string,
) (PaymentOrder, error) {
	if err := s.available(); err != nil {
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
	row, found, err := loadPaymentOrderByReference(ctx, s.db, reference)
	if err != nil {
		return PaymentOrder{}, err
	}
	if !found {
		return PaymentOrder{}, domain.ErrNotFound
	}
	if !staff {
		if err := s.authorizeScope(ctx, actor, row); err != nil {
			return PaymentOrder{}, err
		}
	}
	return row.view(s.pack.FractionalDigits)
}

func (s paymentOrderReader) list(ctx context.Context, actor auth.Principal, account string,
) ([]PaymentOrder, error) {
	if err := s.available(); err != nil {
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
	rows, err := listPaymentOrdersByAccount(ctx, s.db, account)
	if err != nil {
		return nil, err
	}
	if !staff && len(rows) > 0 {
		if err := s.authorizeScope(ctx, actor, rows[0]); err != nil {
			return nil, err
		}
	}
	out := make([]PaymentOrder, len(rows))
	for i, row := range rows {
		view, err := row.view(s.pack.FractionalDigits)
		if err != nil {
			return nil, err
		}
		out[i] = view
	}
	return out, nil
}

func checkPaymentOrderRole(actor auth.Principal, staff bool) error {
	if actor.ID == "" || (!staff && !actor.HasRole(auth.RoleApplicant)) {
		return domain.NewForbidden(domain.ReasonRoleMissing, "/roles", paymentOrderRoleDetail)
	}
	return nil
}

func (s paymentOrderReader) authorizeScope(ctx context.Context, actor auth.Principal,
	row storedPaymentOrder,
) error {
	registration, err := s.registry.Registration(ctx, row.RegistrationReference)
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
	scope, err := s.registry.AccountScope(ctx, taxpayer, actor.ID)
	if err != nil {
		return err
	}
	return checkPaymentOrderScope(scope, actor, taxpayer, row.TaxType, s.pack, s.clock.Now())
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
