package wiring

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

func TestPaymentsRegistryFactMapping(t *testing.T) {
	t.Parallel()
	cutoff := time.Date(2026, 2, 16, 12, 0, 0, 0, time.UTC)
	ended := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		got  any
		want any
	}{
		{
			"registration with dated facts",
			paymentsRegistrationFacts(registration.Snapshot{
				RegistrationReference: "REG-1", TaxpayerReference: "TP-1",
				TIN: "000000012", Office: "A", Segment: "small",
				OwnerPrincipal: "principal-owner", Eligibility: "eligible",
				Date: "2026-02-16", Cutoff: cutoff,
				DatedFacts: &registration.DatedFacts{
					ParentState: "active", Type: "vat", Revision: 2, State: "active",
					FIN: "VAT-ABC234", Frequency: "monthly",
					EffectiveStart: "2026-01-01", EffectiveEnd: "", Dormant: false, Exempt: false,
				},
			}),
			payments.RegistrationFacts{
				RegistrationReference: "REG-1", TaxpayerReference: "TP-1",
				TIN: "000000012", TaxType: "vat", FIN: "VAT-ABC234", Office: "A",
				Segment: "small", OwnerPrincipal: "principal-owner",
				Eligibility: "eligible", ParentState: "active", State: "active",
				Frequency: "monthly", EffectiveStart: "2026-01-01",
				Revision: 2, Date: "2026-02-16", Cutoff: cutoff,
			},
		},
		{
			"registration without dated facts",
			paymentsRegistrationFacts(registration.Snapshot{
				RegistrationReference: "REG-2", Eligibility: "missing_evidence",
			}),
			payments.RegistrationFacts{
				RegistrationReference: "REG-2", Eligibility: "missing_evidence",
			},
		},
		{
			"account scope",
			paymentsAccountScope("principal-owner", []registration.MandateSnapshot{{
				MandateReference: "M-1", ClientReference: "TP-1",
				RepresentativeReference: "REP-1", RepresentativePrincipal: "principal-agent",
				Actions: []string{"read_account"}, TaxTypes: []string{"vat"},
				ValidFrom: "2026-01-01", ValidUntil: "2027-01-01",
				State: "ended", EndedAt: &ended, Revision: 3,
			}}),
			payments.AccountScope{
				Owner: domain.PrincipalID("principal-owner"),
				Mandates: []payments.AccountMandate{{
					Reference: "M-1", Client: "TP-1", Representative: "REP-1",
					RepresentativePrincipal: domain.PrincipalID("principal-agent"),
					Actions:                 []string{"read_account"}, TaxTypes: []string{"vat"},
					ValidFrom: "2026-01-01", ValidUntil: "2027-01-01",
					State: "ended", EndedAt: &ended, Revision: 3,
				}},
			},
		},
		{
			"empty account scope",
			paymentsAccountScope("", nil),
			payments.AccountScope{Mandates: []payments.AccountMandate{}},
		},
		{
			"closure refund requests",
			paymentsClosureRefundRequests([]registration.DeregistrationRefundRequest{{
				CaseReference: "CASE-1", Registration: "REG-1", Reference: "REF-1",
				TaxType: "vat", Amount: "50.00", State: "requested",
			}}),
			[]payments.ClosureRefundRequest{{
				CaseReference: "CASE-1", Registration: "REG-1",
				RefundReference: "REF-1", TaxType: "vat", Amount: "50.00",
			}},
		},
		{
			"empty closure refund requests",
			paymentsClosureRefundRequests(nil),
			[]payments.ClosureRefundRequest{},
		},
	}
	for _, tc := range cases {
		if !reflect.DeepEqual(tc.got, tc.want) {
			t.Errorf("%s = %#v, want %#v", tc.name, tc.got, tc.want)
		}
	}
}

const testRegistryTier = "tier_2"

type fakeRegistryFactsSource struct {
	snapshot          registration.Snapshot
	snapshotErr       error
	snapshotRequestID string
	snapshotReference string
	owner             domain.PrincipalID
	mandates          []registration.MandateSnapshot
	scopeErr          error
	scopeTaxpayer     string
	scopeActor        domain.PrincipalID
	vatStatus         string
	vatErr            error
	vatNumber         string
	displayName       string
	displayErr        error
	displayTaxpayer   string
	registrationDay   string
	registrationErr   error
	dayTaxpayer       string
	taxpayerKind      string
	taxpayerKindErr   error
	kindTaxpayer      string
	trustedTrader     string
	trustedTraderErr  error
	trustedTaxpayer   string
	refunds           []registration.DeregistrationRefundRequest
	refundsErr        error
	numberMatches     []registration.TaxpayerNumberMatch
	numberErr         error
	numberText        string
}

func (f *fakeRegistryFactsSource) RegistrationSnapshotForService(_ context.Context,
	requestID, ref string,
) (registration.Snapshot, error) {
	f.snapshotRequestID, f.snapshotReference = requestID, ref
	return f.snapshot, f.snapshotErr
}

func (f *fakeRegistryFactsSource) AccountScopeForService(_ context.Context,
	taxpayer string, actor domain.PrincipalID,
) (domain.PrincipalID, []registration.MandateSnapshot, error) {
	f.scopeTaxpayer, f.scopeActor = taxpayer, actor
	return f.owner, f.mandates, f.scopeErr
}

func (f *fakeRegistryFactsSource) SellerVATStatusForService(_ context.Context,
	number string,
) (string, error) {
	f.vatNumber = number
	return f.vatStatus, f.vatErr
}

func (f *fakeRegistryFactsSource) PayerDisplayNameForService(_ context.Context,
	taxpayer string,
) (string, error) {
	f.displayTaxpayer = taxpayer
	return f.displayName, f.displayErr
}

func (f *fakeRegistryFactsSource) RegistrationDayForService(_ context.Context,
	taxpayer string,
) (string, error) {
	f.dayTaxpayer = taxpayer
	return f.registrationDay, f.registrationErr
}

func (f *fakeRegistryFactsSource) TrustedTraderTierForService(_ context.Context,
	taxpayer string,
) (string, error) {
	f.trustedTaxpayer = taxpayer
	return f.trustedTrader, f.trustedTraderErr
}

func (f *fakeRegistryFactsSource) TaxpayerKindForService(_ context.Context,
	taxpayer string,
) (string, error) {
	f.kindTaxpayer = taxpayer
	return f.taxpayerKind, f.taxpayerKindErr
}

func (f *fakeRegistryFactsSource) OpenClosureRefundRequestsForService(
	_ context.Context,
) ([]registration.DeregistrationRefundRequest, error) {
	return f.refunds, f.refundsErr
}

func (f *fakeRegistryFactsSource) TaxpayersByNumberForService(_ context.Context,
	text string,
) ([]registration.TaxpayerNumberMatch, error) {
	f.numberText = text
	return f.numberMatches, f.numberErr
}

func TestRegistryFactsAdapterDelegatesAndMaps(t *testing.T) {
	t.Parallel()
	cutoff := time.Date(2026, 2, 16, 12, 0, 0, 0, time.UTC)
	source := &fakeRegistryFactsSource{
		snapshot: registration.Snapshot{
			RegistrationReference: "REG-1", TaxpayerReference: "TP-1", TIN: "000000012",
			Office: "A", Segment: "small", Eligibility: "eligible",
			Date: "2026-02-16", Cutoff: cutoff, TrustedTraderTier: testRegistryTier,
			DatedFacts: &registration.DatedFacts{
				Type: "vat", State: "active", ParentState: "active",
				Revision: 2, EffectiveStart: "2026-01-01",
			},
		},
		owner:           "principal-owner",
		mandates:        []registration.MandateSnapshot{{MandateReference: "M-1", ClientReference: "TP-1", RepresentativePrincipal: "principal-agent", Actions: []string{"read_account"}, State: "accepted"}},
		vatStatus:       registration.VATStatusActive,
		displayName:     "Ada L.",
		registrationDay: "2024-03-01",
		taxpayerKind:    "organisation",
		trustedTrader:   testRegistryTier,
		refunds:         []registration.DeregistrationRefundRequest{{CaseReference: "CASE-1", Registration: "REG-1", Reference: "REF-1", TaxType: "vat", Amount: "50.00"}},
	}
	facts := NewRegistryFacts(source)

	reg, err := facts.Registration(t.Context(), "REG-1")
	if err != nil || reg.RegistrationReference != "REG-1" || reg.Office != "A" ||
		reg.Segment != "small" || reg.TaxType != "vat" || reg.State != "active" ||
		reg.Revision != 2 || !reg.Cutoff.Equal(cutoff) || reg.TrustedTraderTier != testRegistryTier ||
		source.snapshotRequestID != "payments-facts:REG-1" || source.snapshotReference != "REG-1" {
		t.Fatalf("registration facts = %+v, %v; request %q/%q", reg, err,
			source.snapshotRequestID, source.snapshotReference)
	}
	scope, err := facts.AccountScope(t.Context(), "TP-1", "principal-agent")
	if err != nil || scope.Owner != "principal-owner" || len(scope.Mandates) != 1 ||
		scope.Mandates[0].Reference != "M-1" || scope.Mandates[0].RepresentativePrincipal != "principal-agent" ||
		source.scopeTaxpayer != "TP-1" || source.scopeActor != "principal-agent" {
		t.Fatalf("account scope = %+v, %v", scope, err)
	}
	status, err := facts.SellerVATStatus(t.Context(), "VAT-ABC234")
	if err != nil || status != payments.VATStatusActive || source.vatNumber != "VAT-ABC234" {
		t.Fatalf("seller VAT status = %q, %v; number %q", status, err, source.vatNumber)
	}
	name, err := facts.PayerDisplayName(t.Context(), "TP-1")
	if err != nil || name != "Ada L." || source.displayTaxpayer != "TP-1" {
		t.Fatalf("payer display name = %q, %v; taxpayer %q", name, err, source.displayTaxpayer)
	}
	day, err := facts.RegistrationDay(t.Context(), "TP-1")
	if err != nil || day != "2024-03-01" || source.dayTaxpayer != "TP-1" {
		t.Fatalf("registration day = %q, %v; taxpayer %q", day, err, source.dayTaxpayer)
	}
	tier, err := facts.TrustedTraderTier(t.Context(), "TP-1")
	if err != nil || tier != testRegistryTier || source.trustedTaxpayer != "TP-1" {
		t.Fatalf("trusted trader tier = %q, %v; taxpayer %q", tier, err, source.trustedTaxpayer)
	}
	refunds, err := facts.OpenClosureRefundRequests(t.Context())
	if err != nil || !reflect.DeepEqual(refunds, []payments.ClosureRefundRequest{{
		CaseReference: "CASE-1", Registration: "REG-1", RefundReference: "REF-1",
		TaxType: "vat", Amount: "50.00",
	}}) {
		t.Fatalf("open closure refund requests = %+v, %v", refunds, err)
	}
}

func TestRegistryFactsAdapterTaxpayerNumbers(t *testing.T) {
	t.Parallel()
	source := &fakeRegistryFactsSource{
		numberMatches: []registration.TaxpayerNumberMatch{{
			TaxpayerReference: "TP-1", TIN: "000000012", Office: "A",
		}},
	}
	facts := NewRegistryFacts(source)
	matches, err := facts.TaxpayersByNumber(t.Context(), "TIN 000-000-012")
	if err != nil || !reflect.DeepEqual(matches, []payments.TaxpayerNumberMatch{{
		TaxpayerReference: "TP-1", TIN: "000000012", Office: "A",
	}}) || source.numberText != "TIN 000-000-012" {
		t.Fatalf("taxpayer number matches = %+v, %v; text %q", matches, err, source.numberText)
	}
	if empty := paymentsTaxpayerNumberMatches(nil); empty == nil || len(empty) != 0 {
		t.Fatalf("empty taxpayer number matches = %#v", empty)
	}
}

func TestRegistryFactsAdapterTaxpayerKind(t *testing.T) {
	t.Parallel()
	source := &fakeRegistryFactsSource{taxpayerKind: "organisation"}
	facts := NewRegistryFacts(source)
	kind, err := facts.TaxpayerKind(t.Context(), "TP-1")
	if err != nil || kind != "organisation" || source.kindTaxpayer != "TP-1" {
		t.Fatalf("taxpayer kind = %q, %v; taxpayer %q", kind, err, source.kindTaxpayer)
	}
}

type registryFactLookup struct {
	name string
	run  func(*RegistryFacts, context.Context) error
}

var registryFactLookups = []registryFactLookup{
	{"registration", func(f *RegistryFacts, c context.Context) error {
		_, err := f.Registration(c, "REG-1")
		return err
	}},
	{"account scope", func(f *RegistryFacts, c context.Context) error {
		_, err := f.AccountScope(c, "TP-1", "principal-1")
		return err
	}},
	{"seller VAT status", func(f *RegistryFacts, c context.Context) error {
		_, err := f.SellerVATStatus(c, "VAT-1")
		return err
	}},
	{"payer display name", func(f *RegistryFacts, c context.Context) error {
		_, err := f.PayerDisplayName(c, "TP-1")
		return err
	}},
	{"registration day", func(f *RegistryFacts, c context.Context) error {
		_, err := f.RegistrationDay(c, "TP-1")
		return err
	}},
	{"trusted trader tier", func(f *RegistryFacts, c context.Context) error {
		_, err := f.TrustedTraderTier(c, "TP-1")
		return err
	}},
	{"taxpayer kind", func(f *RegistryFacts, c context.Context) error {
		_, err := f.TaxpayerKind(c, "TP-1")
		return err
	}},
	{"open closure refund requests", func(f *RegistryFacts, c context.Context) error {
		_, err := f.OpenClosureRefundRequests(c)
		return err
	}},
	{"taxpayer numbers", func(f *RegistryFacts, c context.Context) error {
		_, err := f.TaxpayersByNumber(c, "TP-1")
		return err
	}},
}

func TestRegistryFactsAdapterRejectsUnavailableInput(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for _, tc := range []struct {
		name string
		fact *RegistryFacts
	}{
		{"nil adapter", nil},
		{"nil source", NewRegistryFacts(nil)},
		{"zero adapter", &RegistryFacts{}},
	} {
		for _, lookup := range registryFactLookups {
			if err := lookup.run(tc.fact, ctx); err == nil {
				t.Errorf("%s %s succeeded", tc.name, lookup.name)
			}
		}
	}
}

func TestRegistryFactsAdapterPropagatesSourceErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sentinel := errors.New("registry source failed")
	source := &fakeRegistryFactsSource{
		snapshotErr: sentinel, scopeErr: sentinel, vatErr: sentinel,
		displayErr: sentinel, registrationErr: sentinel, trustedTraderErr: sentinel,
		taxpayerKindErr: sentinel, refundsErr: sentinel, numberErr: sentinel,
	}
	facts := NewRegistryFacts(source)
	for _, lookup := range registryFactLookups {
		if err := lookup.run(facts, ctx); !errors.Is(err, sentinel) {
			t.Errorf("%s error = %v, want source error", lookup.name, err)
		}
	}
	for _, tc := range []struct {
		name string
		run  func() error
	}{
		{"registration", func() error { _, err := facts.Registration(ctx, ""); return err }},
		{"account scope", func() error { _, err := facts.AccountScope(ctx, "", "principal-1"); return err }},
		{"registration day", func() error { _, err := facts.RegistrationDay(ctx, " "); return err }},
		{"trusted trader tier", func() error { _, err := facts.TrustedTraderTier(ctx, " "); return err }},
		{"taxpayer kind", func() error { _, err := facts.TaxpayerKind(ctx, " "); return err }},
	} {
		if err := tc.run(); err == nil || errors.Is(err, sentinel) {
			t.Errorf("%s blank input = %v, want validation error", tc.name, err)
		}
	}
}

func TestRegistryFactsAdapterHonoursCancellation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	facts := NewRegistryFacts(&fakeRegistryFactsSource{})
	for _, lookup := range registryFactLookups {
		if err := lookup.run(facts, cancelled); !errors.Is(err, context.Canceled) {
			t.Errorf("%s on cancelled context = %v, want context canceled", lookup.name, err)
		}
	}
}

func TestRegistryFactsFailsClosedWithoutOfficeLookup(t *testing.T) {
	t.Parallel()
	for _, facts := range []*RegistryFacts{nil, NewRegistryFacts(&fakeRegistryFactsSource{}), NewRegistryFacts(&registration.Service{})} {
		if _, err := facts.AssignedSubjectsForService(t.Context(), "A", nil); err == nil {
			t.Fatal("unavailable registry authorized office")
		}
	}
}
