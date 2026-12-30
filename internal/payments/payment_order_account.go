package payments

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// PaymentOrderAccountFact identifies the registration and tax type of one
// taxpayer account as Accounting holds them.
type PaymentOrderAccountFact struct {
	AccountReference      string `json:"account_reference"`
	RegistrationReference string `json:"registration_reference"`
	TaxpayerReference     string `json:"taxpayer_reference"`
	TaxType               string `json:"tax_type"`
	Currency              string `json:"currency"`
}

// PaymentOrderAccountFacts is Payments' read-only port over Accounting's
// taxpayer accounts, used to issue and authorize account reference orders.
type PaymentOrderAccountFacts interface {
	PaymentOrderAccount(ctx context.Context, account string) (PaymentOrderAccountFact, error)
}

type accountOrderInput struct {
	AccountReference string
}

func validateAccountOrderRequest(req CreatePaymentOrderRequest) (accountOrderInput, []api.FieldError) {
	if req.AccountReference == "" {
		return accountOrderInput{}, []api.FieldError{{
			Pointer: orderAccountPointer, Reason: reasonOrderFieldRequired,
			Detail: "Supply the account reference.",
		}}
	}
	return accountOrderInput{AccountReference: req.AccountReference}, nil
}

func loadAccountPaymentOrder(ctx context.Context, db store.DBTX, account string,
) (storedPaymentOrder, bool, error) {
	row, err := scanPaymentOrder(db.QueryRow(ctx,
		`SELECT `+paymentOrderColumns+` FROM `+paymentOrderTable+`
		 WHERE kind = $1 AND account_reference = $2`, PaymentOrderKindAccount, account))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedPaymentOrder{}, false, nil
	}
	if err != nil {
		return storedPaymentOrder{}, false, err
	}
	return row, true, nil
}

func (h paymentOrderHandler) existingAccountOrder(ctx context.Context, account string,
) (PaymentOrder, error) {
	row, found, err := loadAccountPaymentOrder(ctx, h.db, account)
	if err != nil {
		return PaymentOrder{}, err
	}
	if !found {
		return PaymentOrder{}, errors.New("payment account order missing after conflict")
	}
	return row.view(h.pack.FractionalDigits)
}

func (h paymentOrderHandler) createAccountOrder(ctx context.Context, actor auth.Principal,
	requestID string, req CreatePaymentOrderRequest, now time.Time,
) (PaymentOrder, error) {
	input, issues := validateAccountOrderRequest(req)
	if len(issues) > 0 {
		return PaymentOrder{}, newPaymentOrderValidationError(issues...)
	}
	if h.accounts == nil {
		return PaymentOrder{}, domain.ErrUnavailable
	}
	fact, err := h.accounts.PaymentOrderAccount(ctx, input.AccountReference)
	if err != nil {
		return PaymentOrder{}, err
	}
	if err := h.authorizeAccountOrder(ctx, actor, fact); err != nil {
		return PaymentOrder{}, err
	}
	existing, found, err := loadAccountPaymentOrder(ctx, h.db, input.AccountReference)
	if err != nil {
		return PaymentOrder{}, err
	}
	if found {
		return existing.view(h.pack.FractionalDigits)
	}
	validFrom := countrypack.StatutoryDay(h.pack, now)
	row := storedPaymentOrder{
		Kind: PaymentOrderKindAccount, State: PaymentOrderStateIssued,
		AccountReference:      input.AccountReference,
		RegistrationReference: fact.RegistrationReference,
		TaxType:               fact.TaxType, Currency: h.pack.Currency,
		AmountMinor: 0, OpenByComponent: []byte("{}"), DueDate: validFrom,
		ValidFrom: validFrom, ValidUntil: "",
		AccountRevision: 0, Revision: 1, CreatedAt: now, UpdatedAt: now,
	}
	view, err := h.persistOrder(ctx, actor, requestID, fact.TaxType, row, nil)
	if isUniqueViolation(err, paymentOrderAccountKindIndex) {
		return h.existingAccountOrder(ctx, input.AccountReference)
	}
	return view, err
}

func (h paymentOrderHandler) authorizeAccountOrder(ctx context.Context, actor auth.Principal,
	fact PaymentOrderAccountFact,
) error {
	if hasPaymentStaffRole(actor) {
		return nil
	}
	if h.registry == nil {
		return domain.ErrUnavailable
	}
	scope, err := h.registry.AccountScope(ctx, fact.TaxpayerReference, actor.ID)
	if err != nil {
		return err
	}
	return checkPaymentOrderScope(scope, actor, fact.TaxpayerReference, fact.TaxType,
		h.pack, h.clock.Now())
}
