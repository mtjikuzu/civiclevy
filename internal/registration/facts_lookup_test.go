package registration

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestSellerVATStatusRules(t *testing.T) {
	t.Parallel()
	const day = "2026-06-01"
	cases := []struct {
		name, parent, state, start, end, want string
	}{
		{"active", TaxpayerStatusActive, TypeRegistrationStateActive, "2026-01-01", "", VATStatusActive},
		{"type suspended", TaxpayerStatusActive, TypeRegistrationStateSuspended, "2026-01-01", "", VATStatusSuspended},
		{"parent suspended", TaxpayerStatusSuspended, TypeRegistrationStateActive, "2026-01-01", "", VATStatusSuspended},
		{"closed", TaxpayerStatusActive, TypeRegistrationStateClosed, "2026-01-01", "", VATStatusDeregistered},
		{"charged ended", TaxpayerStatusActive, TypeRegistrationStateActive, "2026-01-01", day, VATStatusDeregistered},
		{"not yet started", TaxpayerStatusActive, TypeRegistrationStateActive, "2026-06-02", "", VATStatusInactive},
		{"approved but inactive", TaxpayerStatusActive, TypeRegistrationStateApproved, "2026-01-01", "", VATStatusInactive},
		{"parent dormant", TaxpayerStatusDormant, TypeRegistrationStateActive, "2026-01-01", "", VATStatusInactive},
		{"parent deregistered", TaxpayerStatusDeregistered, TypeRegistrationStateActive, "2026-01-01", "", VATStatusDeregistered},
	}
	for _, tc := range cases {
		if got := sellerVATStatus(tc.parent, tc.state, tc.start, tc.end, day); got != tc.want {
			t.Errorf("%s = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestSellerVATStatusForServiceReadsRegistrationNumber(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	verifiedTurnoverProof(t, s, app.Reference)
	vat := f0oActivateTypes(t, s, app.Taxpayer.TIN, "vat")["vat"]
	number := scalarString(t, s.store,
		`SELECT fin FROM type_registration WHERE reference = $1`, vat.Reference)
	if number == "" {
		t.Fatal("activated VAT registration has no VAT registration number")
	}
	status, err := s.svc.SellerVATStatusForService(t.Context(), number)
	if err != nil || status != VATStatusActive {
		t.Fatalf("seller VAT status = %q, %v", status, err)
	}
	if _, err := s.store.Exec(t.Context(),
		`UPDATE type_registration SET state = 'closed', effective_end = $2 WHERE reference = $1`,
		vat.Reference, fixedInstant.Format(time.DateOnly)); err != nil {
		t.Fatalf("close VAT registration: %v", err)
	}
	status, err = s.svc.SellerVATStatusForService(t.Context(), number)
	if err != nil || status != VATStatusDeregistered {
		t.Fatalf("closed seller VAT status = %q, %v", status, err)
	}
	unknown, err := s.svc.SellerVATStatusForService(t.Context(), "VAT-UNKNOWN234")
	if err != nil || unknown != VATStatusInactive {
		t.Fatalf("unknown seller VAT status = %q, %v", unknown, err)
	}
	if _, err := s.svc.SellerVATStatusForService(t.Context(), " "); err == nil {
		t.Fatal("blank registration number succeeded")
	}
}

func TestPayerDisplayNameForServiceMasksBusinessName(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveNewProfile(t, s, "organisation", validOrganisation())
	got, err := s.svc.PayerDisplayNameForService(t.Context(), app.TaxpayerRef)
	if err != nil {
		t.Fatalf("PayerDisplayNameForService: %v", err)
	}
	if got != "Example H. L." {
		t.Fatalf("masked display name = %q, want %q", got, "Example H. L.")
	}
	if _, err := s.svc.PayerDisplayNameForService(t.Context(), "taxpayer-unknown"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown payer error = %v, want not found", err)
	}
	if _, err := s.svc.PayerDisplayNameForService(t.Context(), ""); err == nil {
		t.Fatal("blank payer reference succeeded")
	}
}

func TestTrustedTraderTierForServiceReadsLatestDecision(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	taxpayer := approved.Taxpayer.Reference
	tier, err := s.svc.TrustedTraderTierForService(t.Context(), taxpayer)
	if err != nil || tier != "" {
		t.Fatalf("tier without customs decision = %q, %v; want empty", tier, err)
	}
	insertTrustedChange := func(version int, payload string, weight any) {
		t.Helper()
		_, err := s.store.Exec(t.Context(), `INSERT INTO customs_party_change
			(taxpayer, version, payload, actor, request_id, instrument, pack_version, received_at, trusted_weight)
			VALUES ($1, $2, $3::jsonb, 'actor-1', 'request-1', 'instrument-1', $4, $5, $6)`,
			taxpayer, version, payload, s.pack.Edition, fixedInstant, weight)
		if err != nil {
			t.Fatalf("insert customs change version %d: %v", version, err)
		}
	}
	insertTrustedChange(1, `{"aeo_tier":"tier_1"}`, -10)
	insertTrustedChange(2, `{"aeo_tier":"tier_2"}`, -20)
	insertTrustedChange(3, `{"trader_id":"000000001"}`, nil)
	tier, err = s.svc.TrustedTraderTierForService(t.Context(), taxpayer)
	if err != nil || tier != "tier_2" {
		t.Fatalf("latest trusted trader tier = %q, %v; want tier_2", tier, err)
	}
	if unknown, err := s.svc.TrustedTraderTierForService(t.Context(), "taxpayer-unknown"); err != nil || unknown != "" {
		t.Fatalf("unknown taxpayer tier = %q, %v; want empty", unknown, err)
	}
	if _, err := s.svc.TrustedTraderTierForService(t.Context(), " "); err == nil {
		t.Fatal("blank taxpayer succeeded")
	}
}

func TestRegistrationDayForService(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	day, err := s.svc.RegistrationDayForService(t.Context(), approved.Taxpayer.Reference)
	if err != nil || day != approved.Taxpayer.RegisteredOn || day == "" {
		t.Fatalf("registration day = %q, %v; want %q", day, err, approved.Taxpayer.RegisteredOn)
	}
	if _, err := s.svc.RegistrationDayForService(t.Context(), "taxpayer-unknown"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown taxpayer error = %v, want not found", err)
	}
	if _, err := s.svc.RegistrationDayForService(t.Context(), " "); err == nil {
		t.Fatal("blank taxpayer succeeded")
	}
	var nilSvc *Service
	if _, err := nilSvc.RegistrationDayForService(t.Context(), "taxpayer-1"); err == nil {
		t.Fatal("nil service succeeded")
	}
}

func TestTaxpayersByNumberForServiceFindsTaxpayerNumbersInText(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	matches, err := s.svc.TaxpayersByNumberForService(t.Context(),
		"Payment from TIN "+app.Taxpayer.TIN+" thanks")
	if err != nil || len(matches) != 1 || matches[0].TaxpayerReference != app.Taxpayer.Reference ||
		matches[0].TIN != app.Taxpayer.TIN || matches[0].Office != "A" {
		t.Fatalf("taxpayer matches = %+v, %v", matches, err)
	}
	byReference, err := s.svc.TaxpayersByNumberForService(t.Context(),
		"ref "+app.Taxpayer.Reference)
	if err != nil || len(byReference) != 1 ||
		byReference[0].TaxpayerReference != app.Taxpayer.Reference {
		t.Fatalf("reference matches = %+v, %v", byReference, err)
	}
	empty, err := s.svc.TaxpayersByNumberForService(t.Context(), " - / . ")
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty matches = %#v, %v", empty, err)
	}
	none, err := s.svc.TaxpayersByNumberForService(t.Context(), "nothing relevant")
	if err != nil || len(none) != 0 {
		t.Fatalf("unrelated matches = %+v, %v", none, err)
	}
}

func TestOpenClosureRefundRequestsForServiceListsOnlyUnconfirmed(t *testing.T) {
	t.Parallel()
	fx := newE4cFixtureWithoutBalance(t, "000000981", "Cleo", "Lake")
	seedBalance(t, fx.s, fx.vat.Reference, creditBalance("50.00"))
	statusReq := e4cProposeDeregistration(t, fx, "CESS-P0I-1")
	e4cRunDaily(t, fx, "p0i-daily")

	requests, err := fx.s.svc.OpenClosureRefundRequestsForService(t.Context())
	if err != nil {
		t.Fatalf("OpenClosureRefundRequestsForService: %v", err)
	}
	refundRef := statusReq.Reference + "-refund-vat"
	if len(requests) != 1 {
		t.Fatalf("open closure refund requests = %+v, want one", requests)
	}
	request := requests[0]
	if request.CaseReference != statusReq.Reference ||
		request.Registration != fx.vat.Reference ||
		request.Reference != refundRef || request.TaxType != "vat" ||
		request.Amount != "50.00" || request.State != DeregistrationRefundStateRequested {
		t.Fatalf("open closure refund request = %+v", request)
	}

	settled := e4cSettle(t, fx, tokenService, fx.vat.Reference, statusReq.Reference, refundRef, "")
	assertStatus(t, settled, http.StatusOK)
	open, err := fx.s.svc.OpenClosureRefundRequestsForService(t.Context())
	if err != nil || len(open) != 0 || open == nil {
		t.Fatalf("open requests after confirmation = %#v, %v; want empty non-nil", open, err)
	}
}

func TestAccountScopeForServiceOmitsUngrantedMandateAction(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e8aTestPack(t))
	mc := useMutableClock(t, s)
	client := e8aApprove(t, s, e12eProfile("000000002", "Ada", "Lovelace"))
	rep := e8bApproveAs(t, s, tokenOther, e12eProfile("000000009", "Grace", "Hopper"))
	agent := e8bRegisterAgent(t, s, tokenOther, rep.Taxpayer.TIN, "PR-000001")
	mc.Set(time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC))
	offer := s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(client.Taxpayer.TIN),
		mustJSON(t, map[string]any{
			"representative": agent.Reference,
			"actions":        []string{"read_account"},
			"tax_types":      []string{"vat"},
			"valid_from":     "2026-05-01",
			"valid_until":    "2027-05-01",
		}), "")
	assertStatus(t, offer, http.StatusOK)
	accepted := decodeMandate(t, offer.Body.Bytes())
	mc.Set(time.Date(2026, 5, 3, 10, 0, 0, 0, time.UTC))
	assertStatus(t, s.request(t, tokenOther, http.MethodPost,
		e8bMandatePath(client.Taxpayer.TIN)+"/"+accepted.Reference+"/accept", `{}`, ""), http.StatusOK)

	owner, mandates, err := s.svc.AccountScopeForService(t.Context(), accepted.Client,
		f4aRepresentativePrincipal)
	if err != nil || string(owner) != "principal-owner" || len(mandates) != 1 {
		t.Fatalf("account scope = %s %+v, %v", owner, mandates, err)
	}
	if !slices.Equal(mandates[0].Actions, []string{"read_account"}) ||
		slices.Contains(mandates[0].Actions, "request_refund") {
		t.Fatalf("mandate actions = %v, want only read_account", mandates[0].Actions)
	}
}

func TestAccountHolderNamesForService(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	names, err := s.svc.AccountHolderNamesForService(t.Context(), approved.Taxpayer.Reference)
	if err != nil || len(names) == 0 || names[0] != "Ada Lovelace" {
		t.Fatalf("account holder names = %v, %v", names, err)
	}
	if _, err := s.svc.AccountHolderNamesForService(t.Context(), "missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing taxpayer = %v, want not found", err)
	}
	var nilSvc *Service
	if _, err := nilSvc.AccountHolderNamesForService(t.Context(), "taxpayer-1"); err == nil {
		t.Fatal("nil service returned holder names")
	}
	if _, err := s.svc.AccountHolderNamesForService(t.Context(), " "); err == nil {
		t.Fatal("blank taxpayer returned holder names")
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.svc.AccountHolderNamesForService(cancelled, "taxpayer-1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled lookup = %v", err)
	}
}

func TestTaxpayerKindForService(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	kind, err := s.svc.TaxpayerKindForService(t.Context(), approved.Taxpayer.Reference)
	if err != nil || kind != "individual" {
		t.Fatalf("taxpayer kind = %q, %v", kind, err)
	}
	if _, err := s.svc.TaxpayerKindForService(t.Context(), "missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing taxpayer kind = %v, want not found", err)
	}
	if _, err := s.svc.TaxpayerKindForService(t.Context(), " "); err == nil {
		t.Fatal("blank taxpayer kind lookup succeeded")
	}
	var nilSvc *Service
	if _, err := nilSvc.TaxpayerKindForService(t.Context(), "taxpayer-1"); err == nil {
		t.Fatal("nil service returned taxpayer kind")
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.svc.TaxpayerKindForService(cancelled, "taxpayer-1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled kind lookup = %v", err)
	}
}

func TestRegistryFactLookupsRejectUnavailableInput(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	var nilSvc *Service
	unavailable := []struct {
		name string
		run  func(*Service, context.Context) error
	}{
		{"seller VAT status", func(svc *Service, c context.Context) error {
			_, err := svc.SellerVATStatusForService(c, "VAT-1")
			return err
		}},
		{"payer display name", func(svc *Service, c context.Context) error {
			_, err := svc.PayerDisplayNameForService(c, "TP-1")
			return err
		}},
		{"registration day", func(svc *Service, c context.Context) error {
			_, err := svc.RegistrationDayForService(c, "TP-1")
			return err
		}},
		{"trusted trader tier", func(svc *Service, c context.Context) error {
			_, err := svc.TrustedTraderTierForService(c, "TP-1")
			return err
		}},
		{"taxpayer kind", func(svc *Service, c context.Context) error {
			_, err := svc.TaxpayerKindForService(c, "TP-1")
			return err
		}},
		{"open closure refund requests", func(svc *Service, c context.Context) error {
			_, err := svc.OpenClosureRefundRequestsForService(c)
			return err
		}},
		{"taxpayer numbers", func(svc *Service, c context.Context) error {
			_, err := svc.TaxpayersByNumberForService(c, "TP-1")
			return err
		}},
	}
	for _, tc := range unavailable {
		if err := tc.run(nilSvc, ctx); err == nil {
			t.Errorf("%s without service succeeded", tc.name)
		}
	}
	s := newTestServer(t)
	for _, tc := range unavailable {
		if err := tc.run(s.svc, cancelled); !errors.Is(err, context.Canceled) {
			t.Errorf("%s on cancelled context = %v, want context canceled", tc.name, err)
		}
	}
}
