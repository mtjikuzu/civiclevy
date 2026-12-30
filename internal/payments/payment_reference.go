package payments

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments/payref"
	"github.com/mtjikuzu/civiclevy/internal/publiclimit"
)

// Public payment reference lookup path, validation reason and pointer.
const (
	PaymentReferencePath = "/api/v1/payment-references/{reference}"

	paymentReferencePointer       = "/reference"
	reasonPaymentReferenceInvalid = "payment_reference_invalid"
	paymentReferenceInvalidDetail = "The payment reference is not valid."
	paymentReferenceExpiredDetail = "The payment reference has expired."
	paymentReferenceClosedDetail  = "The payment order is closed."
)

// PaymentReferenceView is the public projection of one payment order. It
// carries only the order state, its amount rule, the expected amount and the
// payer's masked name.
type PaymentReferenceView struct {
	State          string `json:"state"`
	AmountRule     string `json:"amount_rule"`
	ExpectedAmount string `json:"expected_amount"`
	PayerName      string `json:"payer_name"`
}

// PaymentReferenceService answers anonymous payment reference lookups under
// the pack's rolling public lookup limits.
type PaymentReferenceService struct {
	store    *Store
	pack     *countrypack.Pack
	clock    clock.Clock
	registry RegistryFacts
	window   publiclimit.Window
}

// NewPaymentReferenceService builds the public reference lookup over a
// Payments store, the active pack, a clock and registry facts.
func NewPaymentReferenceService(st *Store, pack *countrypack.Pack, c clock.Clock,
	registry RegistryFacts,
) *PaymentReferenceService {
	return &PaymentReferenceService{store: st, pack: pack, clock: c, registry: registry}
}

// Lookup checks one payment reference for the named client. The rate limit
// runs before reference validation and retrieval, so every attempt counts and
// an invalid reference never reads an order.
func (s *PaymentReferenceService) Lookup(ctx context.Context, client, reference string,
) (PaymentReferenceView, time.Duration, error) {
	if s == nil || s.store == nil || s.pack == nil || s.clock == nil || s.registry == nil {
		return PaymentReferenceView{}, 0, domain.ErrUnavailable
	}
	now := s.clock.Now().UTC()
	if retry := s.window.Admit(client, now, s.pack.PublicLookup); retry > 0 {
		return PaymentReferenceView{}, retry, nil
	}
	if !paymentReferenceValid(s.pack, reference) {
		return PaymentReferenceView{}, 0, newFieldValidationError(api.FieldError{
			Pointer: paymentReferencePointer,
			Reason:  reasonPaymentReferenceInvalid,
			Detail:  paymentReferenceInvalidDetail,
		})
	}
	row, found, err := loadPaymentOrderByReference(ctx, s.store, reference)
	if err != nil {
		return PaymentReferenceView{}, 0, err
	}
	if !found {
		return PaymentReferenceView{}, 0, domain.ErrNotFound
	}
	if err := paymentReferenceRefusal(row, countrypack.StatutoryDay(s.pack, now)); err != nil {
		return PaymentReferenceView{}, 0, err
	}
	view, err := s.paymentReferenceView(ctx, row)
	if err != nil {
		return PaymentReferenceView{}, 0, err
	}
	return view, 0, nil
}

func paymentReferenceValid(pack *countrypack.Pack, reference string) bool {
	if pack == nil || reference == "" {
		return false
	}
	return payref.Valid(paymentReferenceSchemeKind(pack), reference)
}

func paymentReferenceSchemeKind(pack *countrypack.Pack) string {
	refs := pack.Payments.References
	if refs.Kind != "" {
		return refs.Kind
	}
	if refs.SchemeKind != "" {
		return refs.SchemeKind
	}
	return refs.Scheme
}

func paymentReferenceRefusal(row storedPaymentOrder, today string) error {
	if row.State != PaymentOrderStateIssued {
		return domain.NewConflict(domain.ReasonOrderClosed,
			paymentReferencePointer, paymentReferenceClosedDetail)
	}
	if row.ValidUntil != "" && today >= row.ValidUntil {
		return domain.NewConflict(domain.ReasonPaymentReferenceExpired,
			paymentReferencePointer, paymentReferenceExpiredDetail)
	}
	return nil
}

func (s *PaymentReferenceService) paymentReferenceView(ctx context.Context,
	row storedPaymentOrder,
) (PaymentReferenceView, error) {
	amount, err := paymentReferenceAmount(s.pack, row)
	if err != nil {
		return PaymentReferenceView{}, err
	}
	rule, ok := paymentReferenceAmountRule(s.pack, row.Kind)
	if !ok {
		return PaymentReferenceView{}, errors.New("payment reference lookup: unknown order kind")
	}
	name, err := s.payerName(ctx, row)
	if err != nil {
		return PaymentReferenceView{}, err
	}
	return PaymentReferenceView{
		State: row.State, AmountRule: rule,
		ExpectedAmount: amount, PayerName: name,
	}, nil
}

func paymentReferenceAmount(pack *countrypack.Pack, row storedPaymentOrder) (string, error) {
	money, err := domain.NewMoney(row.Currency, pack.FractionalDigits, row.AmountMinor)
	if err != nil {
		return "", err
	}
	return money.String(), nil
}

func paymentReferenceAmountRule(pack *countrypack.Pack, kind string) (string, bool) {
	policy, ok := pack.PaymentOrder(kind)
	if !ok {
		return "", false
	}
	rule := policy.AmountRule
	if rule == "" {
		rule = policy.Rule
	}
	if rule == "" {
		return "", false
	}
	return rule, true
}

func (s *PaymentReferenceService) payerName(ctx context.Context,
	row storedPaymentOrder,
) (string, error) {
	if strings.TrimSpace(row.RegistrationReference) == "" {
		return "", nil
	}
	registration, err := s.registry.Registration(ctx, row.RegistrationReference)
	if err != nil {
		return "", err
	}
	taxpayer := strings.TrimSpace(registration.TaxpayerReference)
	if taxpayer == "" {
		return "", nil
	}
	return s.registry.PayerDisplayName(ctx, taxpayer)
}
