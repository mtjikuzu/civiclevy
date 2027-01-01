package wiring

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

var _ payments.RegistryFacts = (*RegistryFacts)(nil)
var _ payments.TaxpayerNumberFacts = (*RegistryFacts)(nil)
var _ payments.AccountHolderNamesFacts = (*RegistryFacts)(nil)
var _ payments.RegistrationDayFacts = (*RegistryFacts)(nil)
var _ payments.TrustedTraderFacts = (*RegistryFacts)(nil)
var _ payments.TaxpayerKindFacts = (*RegistryFacts)(nil)

type registryFactsService interface {
	RegistrationSnapshotForService(ctx context.Context, requestID, ref string) (registration.Snapshot, error)
	AccountScopeForService(ctx context.Context, taxpayer string, actor domain.PrincipalID) (domain.PrincipalID, []registration.MandateSnapshot, error)
	SellerVATStatusForService(ctx context.Context, number string) (string, error)
	PayerDisplayNameForService(ctx context.Context, taxpayer string) (string, error)
	OpenClosureRefundRequestsForService(ctx context.Context) ([]registration.DeregistrationRefundRequest, error)
}

var _ registryFactsService = (*registration.Service)(nil)

// RegistryFacts adapts the registry's service reads for Payments.
type RegistryFacts struct {
	registry registryFactsService
}

// NewRegistryFacts builds the registry facts adapter over the registration
// service.
func NewRegistryFacts(registry registryFactsService) *RegistryFacts {
	return &RegistryFacts{registry: registry}
}

func registryFactsAvailable(f *RegistryFacts, operation string) error {
	if f == nil || f.registry == nil {
		return errors.New("registry facts " + operation + " unavailable")
	}
	return nil
}

// Registration returns one registration's service snapshot, including its
// office and segment.
func (f *RegistryFacts) Registration(ctx context.Context,
	registrationReference string,
) (payments.RegistrationFacts, error) {
	if err := ctx.Err(); err != nil {
		return payments.RegistrationFacts{}, err
	}
	if err := registryFactsAvailable(f, "registration"); err != nil {
		return payments.RegistrationFacts{}, err
	}
	if strings.TrimSpace(registrationReference) == "" {
		return payments.RegistrationFacts{}, errors.New("registry registration facts: registration reference is required")
	}
	snap, err := f.registry.RegistrationSnapshotForService(ctx,
		"payments-facts:"+registrationReference, registrationReference)
	if err != nil {
		return payments.RegistrationFacts{}, err
	}
	return paymentsRegistrationFacts(snap), nil
}

func paymentsRegistrationFacts(snap registration.Snapshot) payments.RegistrationFacts {
	out := payments.RegistrationFacts{
		RegistrationReference: snap.RegistrationReference,
		TaxpayerReference:     snap.TaxpayerReference,
		TIN:                   snap.TIN,
		Office:                snap.Office,
		Segment:               snap.Segment,
		OwnerPrincipal:        snap.OwnerPrincipal,
		Eligibility:           snap.Eligibility,
		Date:                  snap.Date,
		Cutoff:                snap.Cutoff,
		TrustedTraderTier:     snap.TrustedTraderTier,
	}
	if snap.DatedFacts == nil {
		return out
	}
	facts := snap.DatedFacts
	out.TaxType = facts.Type
	out.FIN = facts.FIN
	out.ParentState = facts.ParentState
	out.State = facts.State
	out.Frequency = facts.Frequency
	out.EffectiveStart = facts.EffectiveStart
	out.EffectiveEnd = facts.EffectiveEnd
	out.Dormant = facts.Dormant
	out.Exempt = facts.Exempt
	out.Revision = facts.Revision
	return out
}

// AccountScope returns the current owner and only this actor's verified
// mandates for one taxpayer.
func (f *RegistryFacts) AccountScope(ctx context.Context, taxpayer string,
	actor domain.PrincipalID,
) (payments.AccountScope, error) {
	if err := ctx.Err(); err != nil {
		return payments.AccountScope{}, err
	}
	if err := registryFactsAvailable(f, "account scope"); err != nil {
		return payments.AccountScope{}, err
	}
	if strings.TrimSpace(taxpayer) == "" {
		return payments.AccountScope{}, errors.New("registry account scope: taxpayer reference is required")
	}
	owner, mandates, err := f.registry.AccountScopeForService(ctx, taxpayer, actor)
	if err != nil {
		return payments.AccountScope{}, err
	}
	return paymentsAccountScope(owner, mandates), nil
}

func paymentsAccountScope(owner domain.PrincipalID,
	mandates []registration.MandateSnapshot,
) payments.AccountScope {
	out := payments.AccountScope{
		Owner:    owner,
		Mandates: make([]payments.AccountMandate, 0, len(mandates)),
	}
	for _, mandate := range mandates {
		out.Mandates = append(out.Mandates, payments.AccountMandate{
			Reference:               mandate.MandateReference,
			Client:                  mandate.ClientReference,
			Representative:          mandate.RepresentativeReference,
			RepresentativePrincipal: domain.PrincipalID(mandate.RepresentativePrincipal),
			Actions:                 slices.Clone(mandate.Actions),
			TaxTypes:                slices.Clone(mandate.TaxTypes),
			ValidFrom:               mandate.ValidFrom,
			ValidUntil:              mandate.ValidUntil,
			State:                   mandate.State,
			EndedAt:                 mandate.EndedAt,
			Revision:                mandate.Revision,
		})
	}
	return out
}

type taxpayerNumberSource interface {
	TaxpayersByNumberForService(ctx context.Context, text string) ([]registration.TaxpayerNumberMatch, error)
}

// TaxpayersByNumber returns taxpayers whose number appears in remittance text.
func (f *RegistryFacts) TaxpayersByNumber(ctx context.Context,
	text string,
) ([]payments.TaxpayerNumberMatch, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := registryFactsAvailable(f, "taxpayer number"); err != nil {
		return nil, err
	}
	source, ok := f.registry.(taxpayerNumberSource)
	if !ok {
		return nil, nil
	}
	matches, err := source.TaxpayersByNumberForService(ctx, text)
	if err != nil {
		return nil, err
	}
	return paymentsTaxpayerNumberMatches(matches), nil
}

func paymentsTaxpayerNumberMatches(matches []registration.TaxpayerNumberMatch) []payments.TaxpayerNumberMatch {
	out := make([]payments.TaxpayerNumberMatch, 0, len(matches))
	for _, match := range matches {
		out = append(out, payments.TaxpayerNumberMatch{
			TaxpayerReference: match.TaxpayerReference, TIN: match.TIN, Office: match.Office,
		})
	}
	return out
}

type accountHolderNamesSource interface {
	AccountHolderNamesForService(ctx context.Context, taxpayer string) ([]string, error)
}

// AccountHolderNames returns the taxpayer's official and trading names for a
// payout account holder comparison.
func (f *RegistryFacts) AccountHolderNames(ctx context.Context, taxpayer string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := registryFactsAvailable(f, "account holder names"); err != nil {
		return nil, err
	}
	if strings.TrimSpace(taxpayer) == "" {
		return nil, errors.New("registry account holder names: taxpayer reference is required")
	}
	source, ok := f.registry.(accountHolderNamesSource)
	if !ok {
		return nil, nil
	}
	return source.AccountHolderNamesForService(ctx, taxpayer)
}

type registrationDaySource interface {
	RegistrationDayForService(ctx context.Context, taxpayer string) (string, error)
}

// RegistrationDay returns the taxpayer's registration day for risk scoring.
func (f *RegistryFacts) RegistrationDay(ctx context.Context, taxpayer string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := registryFactsAvailable(f, "registration day"); err != nil {
		return "", err
	}
	if strings.TrimSpace(taxpayer) == "" {
		return "", errors.New("registry registration day: taxpayer reference is required")
	}
	source, ok := f.registry.(registrationDaySource)
	if !ok {
		return "", nil
	}
	return source.RegistrationDayForService(ctx, taxpayer)
}

type taxpayerKindSource interface {
	TaxpayerKindForService(ctx context.Context, taxpayer string) (string, error)
}

// TaxpayerKind returns the taxpayer's party kind for shared payout account
// limits.
func (f *RegistryFacts) TaxpayerKind(ctx context.Context, taxpayer string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := registryFactsAvailable(f, "taxpayer kind"); err != nil {
		return "", err
	}
	if strings.TrimSpace(taxpayer) == "" {
		return "", errors.New("registry taxpayer kind: taxpayer reference is required")
	}
	source, ok := f.registry.(taxpayerKindSource)
	if !ok {
		return "", nil
	}
	return source.TaxpayerKindForService(ctx, taxpayer)
}

type trustedTraderTierSource interface {
	TrustedTraderTierForService(ctx context.Context, taxpayer string) (string, error)
}

// TrustedTraderTier returns the taxpayer's trusted-trader tier for risk
// scoring.
func (f *RegistryFacts) TrustedTraderTier(ctx context.Context, taxpayer string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := registryFactsAvailable(f, "trusted trader tier"); err != nil {
		return "", err
	}
	if strings.TrimSpace(taxpayer) == "" {
		return "", errors.New("registry trusted trader tier: taxpayer reference is required")
	}
	source, ok := f.registry.(trustedTraderTierSource)
	if !ok {
		return "", nil
	}
	return source.TrustedTraderTierForService(ctx, taxpayer)
}

// SellerVATStatus returns a seller's VAT status by VAT registration number.
func (f *RegistryFacts) SellerVATStatus(ctx context.Context,
	registrationNumber string,
) (payments.VATStatus, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := registryFactsAvailable(f, "seller VAT status"); err != nil {
		return "", err
	}
	status, err := f.registry.SellerVATStatusForService(ctx, registrationNumber)
	if err != nil {
		return "", err
	}
	return payments.VATStatus(status), nil
}

// PayerDisplayName returns a payer's display name masked with protected.Name.
func (f *RegistryFacts) PayerDisplayName(ctx context.Context, taxpayer string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := registryFactsAvailable(f, "payer display name"); err != nil {
		return "", err
	}
	return f.registry.PayerDisplayNameForService(ctx, taxpayer)
}

// OpenClosureRefundRequests lists the closure refund requests the registry has
// raised and not yet confirmed.
func (f *RegistryFacts) OpenClosureRefundRequests(ctx context.Context) ([]payments.ClosureRefundRequest, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := registryFactsAvailable(f, "open closure refund requests"); err != nil {
		return nil, err
	}
	requests, err := f.registry.OpenClosureRefundRequestsForService(ctx)
	if err != nil {
		return nil, err
	}
	return paymentsClosureRefundRequests(requests), nil
}

func paymentsClosureRefundRequests(requests []registration.DeregistrationRefundRequest) []payments.ClosureRefundRequest {
	out := make([]payments.ClosureRefundRequest, 0, len(requests))
	for _, request := range requests {
		out = append(out, payments.ClosureRefundRequest{
			CaseReference:   request.CaseReference,
			Registration:    request.Registration,
			RefundReference: request.Reference,
			TaxType:         request.TaxType,
			Amount:          request.Amount,
		})
	}
	return out
}

// AssignedSubjectsForService checks the current office of Payments records.
func (f *RegistryFacts) AssignedSubjectsForService(ctx context.Context, office string, subjects []domain.OfficeSubject) ([]string, error) {
	if err := registryFactsAvailable(f, "office assignment"); err != nil {
		return nil, err
	}
	source, ok := f.registry.(payments.OfficeAssignments)
	if !ok {
		return nil, domain.ErrUnavailable
	}
	return source.AssignedSubjectsForService(ctx, office, subjects)
}
