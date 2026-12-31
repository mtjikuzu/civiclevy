package payments

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments/payref"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	orderTestTaxpayer      = "taxpayer-1"
	orderTestVAT           = "vat"
	orderTestDay           = "2026-12-15"
	orderTestAmount        = "1200.00"
	orderZeroAmount        = "0.00"
	orderTestReference     = "RF61EXV00017"
	orderTestOwnerID       = "owner"
	orderTestAgentID       = "agent"
	orderTestValidFrom     = "2026-01-01"
	orderTestValidUntil    = "2027-01-01"
	orderSettlementOpen    = "open"
	orderSettlementPart    = "part_settled"
	orderSettlementSettled = "settled"
	orderSettlementVoid    = "void"
	orderNotFoundBody      = "not found"
	orderBlank             = " "
)

func orderTestPack(t *testing.T) *countrypack.Pack {
	t.Helper()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	return pack
}

func orderTestFact() LiabilityFact {
	return LiabilityFact{
		PayloadSchema:         domain.VersionOne(LiabilitySettlementChangedSchema),
		LiabilityReference:    liabilityTestRef,
		AccountReference:      liabilityTestAccount,
		RegistrationReference: liabilityTestReg,
		TaxType:               liabilityTestTaxType,
		Currency:              liabilityTestCurrency,
		Origin:                "return",
		PeriodStart:           liabilityTestPeriodStart,
		PeriodEnd:             liabilityTestPeriodEnd,
		DueDate:               liabilityTestDueDate,
		Settlement:            orderSettlementOpen,
		OpenByComponent:       map[string]string{liabilityTestComponent: liabilityTestAmount},
		Revision:              1,
	}
}

func TestSumOpenComponents(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		open    map[string]string
		scale   int
		want    int64
		wantErr bool
	}{
		{"empty", map[string]string{}, 2, 0, false},
		{"single", map[string]string{liabilityTestComponent: orderTestAmount}, 2, 120000, false},
		{"multiple", map[string]string{liabilityTestComponent: "900.00", "LPPEN": "50.25"}, 2, 95025, false},
		{"invalid amount", map[string]string{liabilityTestComponent: "1.001"}, 2, 0, true},
		{"negative amount", map[string]string{liabilityTestComponent: "-1.00"}, 2, 0, true},
		{"overflow", map[string]string{"A": "9000000000.000000000", "B": "9000000000.000000000"}, 9, 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := sumOpenComponents(tc.open, tc.scale)
			if tc.wantErr {
				if !errors.Is(err, domain.ErrMalformedPayload) {
					t.Fatalf("sumOpenComponents error = %v, want malformed", err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("sumOpenComponents = %d, %v; want %d", got, err, tc.want)
			}
		})
	}
}

type paymentOrderSettlementCase struct {
	settlement string
	state      string
	issue      bool
	wantErr    bool
}

func TestPaymentOrderSettlementMapping(t *testing.T) {
	t.Parallel()
	cases := []paymentOrderSettlementCase{
		{orderSettlementOpen, PaymentOrderStateIssued, true, false},
		{orderSettlementPart, PaymentOrderStatePartPaid, true, false},
		{orderSettlementSettled, PaymentOrderStatePaid, false, false},
		{orderSettlementVoid, PaymentOrderStateCancelled, false, false},
		{"closed", "", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.settlement, func(t *testing.T) {
			t.Parallel()
			assertPaymentOrderSettlement(t, tc)
		})
	}
}

func assertPaymentOrderSettlement(t *testing.T, tc paymentOrderSettlementCase) {
	t.Helper()
	state, err := paymentOrderStateForSettlement(tc.settlement)
	if tc.wantErr {
		if !errors.Is(err, domain.ErrMalformedPayload) || state != "" {
			t.Fatalf("state = %q, err = %v; want malformed", state, err)
		}
		return
	}
	if err != nil || state != tc.state {
		t.Fatalf("state = %q, %v; want %q", state, err, tc.state)
	}
	assertPaymentOrderShouldIssue(t, tc)
}

func assertPaymentOrderShouldIssue(t *testing.T, tc paymentOrderSettlementCase) {
	t.Helper()
	if tc.issue && !shouldIssuePaymentOrder(tc.settlement, 1) {
		t.Fatalf("shouldIssue(%q, 1) = false, want true", tc.settlement)
	}
	issuable := tc.state == PaymentOrderStateIssued || tc.state == PaymentOrderStatePartPaid
	if issuable && shouldIssuePaymentOrder(tc.settlement, 0) {
		t.Fatalf("shouldIssue(%q, 0) = true, want false", tc.settlement)
	}
	if !issuable && shouldIssuePaymentOrder(tc.settlement, 1) {
		t.Fatalf("shouldIssue(%q, 1) = true, want false", tc.settlement)
	}
}

func TestBuildPaymentOrderReference(t *testing.T) {
	t.Parallel()
	t.Run("iso11649 reference verifies", func(t *testing.T) {
		t.Parallel()
		pack := orderTestPack(t)
		reference, err := buildPaymentOrderReference(pack, orderTestVAT, 17)
		if err != nil || reference != orderTestReference {
			t.Fatalf("reference = %q, %v; want RF61EXV00017", reference, err)
		}
		if !payref.Valid(payref.KindISO11649, reference) {
			t.Fatalf("reference %q does not verify", reference)
		}
	})
	t.Run("domestic aliases build numeric reference", func(t *testing.T) {
		t.Parallel()
		pack := orderTestPack(t)
		pack.Payments.References.Kind = ""
		pack.Payments.References.SchemeKind = ""
		pack.Payments.References.Scheme = payref.KindDomesticMod97
		pack.Payments.References.Prefix = "42"
		pack.Payments.References.TaxTypeHints = nil
		pack.Payments.References.Hints = map[string]string{orderTestVAT: "2"}
		reference, err := buildPaymentOrderReference(pack, orderTestVAT, 1)
		if err != nil || !strings.HasPrefix(reference, "42200001") {
			t.Fatalf("reference = %q, %v", reference, err)
		}
		if !payref.Valid(payref.KindDomesticMod97, reference) {
			t.Fatalf("reference %q does not verify", reference)
		}
	})
	t.Run("missing tax type hint uses prefix and number", func(t *testing.T) {
		t.Parallel()
		pack := orderTestPack(t)
		reference, err := buildPaymentOrderReference(pack, "unknown", 3)
		if err != nil || !payref.Valid(payref.KindISO11649, reference) {
			t.Fatalf("reference = %q, %v", reference, err)
		}
	})
	for _, tc := range []struct {
		name   string
		pack   *countrypack.Pack
		tax    string
		number int64
	}{
		{"nil pack", nil, orderTestVAT, 1},
		{"zero number", orderTestPack(t), orderTestVAT, 0},
		{"unknown kind", mutatedReferencePack(t, payref.KindISO11649+invalidSuffix), orderTestVAT, 1},
		{"body too long", orderTestPack(t), orderTestVAT, 1_000_000_000_000_000_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := buildPaymentOrderReference(tc.pack, tc.tax, tc.number); err == nil {
				t.Fatal("buildPaymentOrderReference succeeded, want error")
			}
		})
	}
}

const invalidSuffix = "-invalid"

func mutatedReferencePack(t *testing.T, kind string) *countrypack.Pack {
	t.Helper()
	pack := orderTestPack(t)
	pack.Payments.References.Kind = kind
	return pack
}

func TestPaymentOrderFactApplication(t *testing.T) {
	t.Parallel()
	fact := orderTestFact()
	created, err := newStoredPaymentOrder(orderTestReference, fact, 120000, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	if err != nil || created.State != PaymentOrderStateIssued || created.Kind != PaymentOrderKindLiability ||
		created.Revision != 1 || created.AccountRevision != 1 || created.AmountMinor != 120000 ||
		created.CreatedAt.Format(time.RFC3339Nano) == "" {
		t.Fatalf("new order = %+v, %v", created, err)
	}
	at := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	settled := fact
	settled.Revision = 2
	settled.Settlement = orderSettlementSettled
	settled.OpenByComponent = map[string]string{liabilityTestComponent: "0.00"}
	settled.DueDate = "2026-05-01"
	updated, changed, err := applyLiabilityFactToPaymentOrder(created, settled, 0, at)
	if err != nil || !changed || updated.State != PaymentOrderStatePaid || updated.AmountMinor != 0 ||
		updated.DueDate != "2026-05-01" || updated.AccountRevision != 2 || updated.Revision != 2 ||
		updated.Reference != created.Reference || !updated.UpdatedAt.Equal(at) {
		t.Fatalf("settled update = %+v, %t, %v", updated, changed, err)
	}
	unchanged, changed, err := applyLiabilityFactToPaymentOrder(updated, settled, 0, at)
	if err != nil || changed || !reflect.DeepEqual(unchanged, updated) {
		t.Fatalf("terminal update = %+v, %t, %v", unchanged, changed, err)
	}
	stale := fact
	stale.Revision = 0
	unchanged, changed, err = applyLiabilityFactToPaymentOrder(created, stale, 120000, at)
	if err != nil || changed || !reflect.DeepEqual(unchanged, created) {
		t.Fatalf("stale update = %+v, %t, %v", unchanged, changed, err)
	}
	bad := fact
	bad.Revision = 3
	bad.Settlement = "closed"
	if _, _, err := applyLiabilityFactToPaymentOrder(created, bad, 1, at); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("unknown settlement update = %v", err)
	}
	if _, err := newStoredPaymentOrder("REF", LiabilityFact{
		Settlement: orderSettlementOpen, OpenByComponent: map[string]string{"A": "1"},
	}, 1, at); err != nil {
		t.Fatalf("stored order with simple component = %v", err)
	}
	partPaidFact := fact
	partPaidFact.Revision = 2
	partPaidFact.Settlement = orderSettlementPart
	partPaidFact.OpenByComponent = map[string]string{liabilityTestComponent: "800.00"}
	partial, changed, err := applyLiabilityFactToPaymentOrder(created, partPaidFact, 80000, at)
	if err != nil || !changed || partial.State != PaymentOrderStatePartPaid ||
		partial.AmountMinor != 80000 || partial.AccountRevision != 2 {
		t.Fatalf("partial update = %+v, %t, %v", partial, changed, err)
	}
	thenPaid := partPaidFact
	thenPaid.Revision = 3
	thenPaid.Settlement = orderSettlementSettled
	thenPaid.OpenByComponent = map[string]string{liabilityTestComponent: "0.00"}
	paid, changed, err := applyLiabilityFactToPaymentOrder(partial, thenPaid, 0, at)
	if err != nil || !changed || paid.State != PaymentOrderStatePaid || paid.AmountMinor != 0 {
		t.Fatalf("part-paid to paid update = %+v, %t, %v", paid, changed, err)
	}
}

func TestReopenedOrderFromSettlementFact(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	fact := orderTestFact()
	fact.Revision = 4
	fact.Settlement = orderSettlementOpen
	fact.OpenByComponent = map[string]string{liabilityTestComponent: "1200.00"}
	paid := storedPaymentOrder{Reference: orderTestReference, State: PaymentOrderStatePaid,
		AccountRevision: 3, Revision: 3}
	reopened, applied, err := reopenedOrderFromSettlementFact(paid, fact, 120000, at)
	if err != nil || !applied || reopened.State != PaymentOrderStateIssued ||
		reopened.AmountMinor != 120000 || reopened.AccountRevision != 4 || reopened.Revision != 4 {
		t.Fatalf("reopened paid order = %+v, %t, %v", reopened, applied, err)
	}
	stale, applied, err := reopenedOrderFromSettlementFact(reopened, fact, 120000, at)
	if err != nil || applied || !reflect.DeepEqual(stale, reopened) {
		t.Fatalf("stale reopened order = %+v, %t, %v", stale, applied, err)
	}
	settled := fact
	settled.Settlement = orderSettlementSettled
	settledResult, applied, err := reopenedOrderFromSettlementFact(paid, settled, 0, at)
	if err != nil || applied || !reflect.DeepEqual(settledResult, paid) {
		t.Fatalf("settled fact reopened order = %+v, %t, %v", settledResult, applied, err)
	}
	bad := fact
	bad.Settlement = "closed"
	if _, _, err := reopenedOrderFromSettlementFact(paid, bad, 1, at); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("unknown reopened settlement = %v", err)
	}
}

func TestPaymentOrderViewAndPayload(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	stored := storedPaymentOrder{
		Reference: orderTestReference, Kind: PaymentOrderKindLiability, State: PaymentOrderStateIssued,
		LiabilityReference: liabilityTestRef, AccountReference: liabilityTestAccount,
		RegistrationReference: liabilityTestReg, TaxType: liabilityTestTaxType,
		Currency: liabilityTestCurrency, AmountMinor: 120000,
		OpenByComponent: []byte(`{"TAXLB":"1200.00"}`), DueDate: liabilityTestDueDate,
		AccountRevision: 1, Revision: 1, CreatedAt: at, UpdatedAt: at,
	}
	view, err := stored.view(2)
	if err != nil || view.Amount != orderTestAmount || view.OpenByComponent[liabilityTestComponent] != orderTestAmount ||
		view.Reference != stored.Reference || view.Revision != 1 || !view.CreatedAt.Equal(at) {
		t.Fatalf("view = %+v, %v", view, err)
	}
	payload := paymentOrderIssuedPayload(view)
	if payload.SchemaID != SchemaPaymentOrderIssued || payload.SchemaVersion != 1 ||
		payload.Reference != view.Reference || payload.Amount != orderTestAmount ||
		payload.OpenByComponent[liabilityTestComponent] != orderTestAmount ||
		payload.Kind != PaymentOrderKindLiability || payload.DueDate != liabilityTestDueDate {
		t.Fatalf("payload = %+v", payload)
	}
	if _, err := stored.view(-1); err == nil {
		t.Fatal("invalid scale accepted")
	}
	badJSON := stored
	badJSON.OpenByComponent = []byte("{")
	if _, err := badJSON.view(2); err == nil {
		t.Fatal("bad open amounts accepted")
	}
	nullOpen := stored
	nullOpen.OpenByComponent = []byte("null")
	emptyView, err := nullOpen.view(2)
	if err != nil || emptyView.OpenByComponent == nil || len(emptyView.OpenByComponent) != 0 {
		t.Fatalf("null open view = %+v, %v", emptyView, err)
	}
}

func TestPaymentOrderMandateCovers(t *testing.T) {
	t.Parallel()
	pack := orderTestPack(t)
	base := AccountMandate{
		Client: orderTestTaxpayer, RepresentativePrincipal: orderTestAgentID, State: "accepted",
		ValidFrom: orderTestValidFrom, ValidUntil: orderTestValidUntil,
		Actions: []string{paymentOrderReadAction}, TaxTypes: []string{orderTestVAT},
	}
	if !paymentOrderMandateCovers(base, pack, orderTestVAT, orderTestDay) {
		t.Fatal("valid mandate did not cover read")
	}
	allTypes := base
	allTypes.TaxTypes = nil
	if !paymentOrderMandateCovers(allTypes, pack, orderTestVAT, orderTestDay) {
		t.Fatal("empty tax types did not cover every enabled tax type")
	}
	cases := []struct {
		name string
		m    AccountMandate
		pack *countrypack.Pack
		tax  string
		day  string
	}{
		{"nil pack", base, nil, orderTestVAT, orderTestDay},
		{"unknown tax type", base, pack, "unknown", orderTestDay},
		{"not accepted", mutatedMandate(base, func(m *AccountMandate) { m.State = "pending" }), pack, orderTestVAT, orderTestDay},
		{"missing from", mutatedMandate(base, func(m *AccountMandate) { m.ValidFrom = "" }), pack, orderTestVAT, orderTestDay},
		{"missing until", mutatedMandate(base, func(m *AccountMandate) { m.ValidUntil = "" }), pack, orderTestVAT, orderTestDay},
		{"before from", base, pack, orderTestVAT, "2025-12-31"},
		{"at until", base, pack, orderTestVAT, orderTestValidUntil},
		{"missing action", mutatedMandate(base, func(m *AccountMandate) { m.Actions = []string{"read_profile"} }), pack, orderTestVAT, orderTestDay},
		{"other tax type", mutatedMandate(base, func(m *AccountMandate) { m.TaxTypes = []string{"paye"} }), pack, orderTestVAT, orderTestDay},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if paymentOrderMandateCovers(tc.m, tc.pack, tc.tax, tc.day) {
				t.Fatal("mandate covered read, want false")
			}
		})
	}
}

func mutatedMandate(base AccountMandate, mutate func(*AccountMandate)) AccountMandate {
	m := base
	mutate(&m)
	return m
}

func TestCheckPaymentOrderScope(t *testing.T) {
	t.Parallel()
	pack := orderTestPack(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	actor := auth.Principal{ID: orderTestAgentID, Roles: []auth.Role{auth.RoleApplicant}}
	valid := AccountMandate{
		Client: orderTestTaxpayer, RepresentativePrincipal: orderTestAgentID, State: "accepted",
		ValidFrom: orderTestValidFrom, ValidUntil: orderTestValidUntil,
		Actions: []string{paymentOrderReadAction}, TaxTypes: []string{orderTestVAT},
	}
	ownerScope := AccountScope{Owner: orderTestOwnerID}
	if err := checkPaymentOrderScope(ownerScope, auth.Principal{ID: orderTestOwnerID}, orderTestTaxpayer,
		orderTestVAT, pack, now); err != nil {
		t.Fatalf("owner scope = %v", err)
	}
	if err := checkPaymentOrderScope(AccountScope{}, actor, orderTestTaxpayer, orderTestVAT, pack, now); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("empty owner = %v, want not found", err)
	}
	covered := AccountScope{Owner: orderTestOwnerID, Mandates: []AccountMandate{valid}}
	if err := checkPaymentOrderScope(covered, actor, orderTestTaxpayer, orderTestVAT, pack, now); err != nil {
		t.Fatalf("covered scope = %v", err)
	}
	missing := AccountScope{Owner: orderTestOwnerID, Mandates: []AccountMandate{mutatedMandate(valid,
		func(m *AccountMandate) { m.Actions = []string{"read_profile"} })}}
	err := checkPaymentOrderScope(missing, actor, orderTestTaxpayer, orderTestVAT, pack, now)
	var domainErr *domain.Error
	if !errors.As(err, &domainErr) || domainErr.Reason() != domain.ReasonMandateActionMissing {
		t.Fatalf("missing action scope = %v", err)
	}
	unrelated := AccountScope{Owner: orderTestOwnerID, Mandates: []AccountMandate{mutatedMandate(valid,
		func(m *AccountMandate) { m.Client = "other-taxpayer" })}}
	if err := checkPaymentOrderScope(unrelated, actor, orderTestTaxpayer, orderTestVAT, pack, now); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unrelated mandate = %v, want not found", err)
	}
	if err := checkPaymentOrderScope(AccountScope{}, auth.Principal{}, orderTestTaxpayer,
		orderTestVAT, pack, now); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("anonymous scope = %v, want not found", err)
	}
}

func TestCheckPaymentOrderRole(t *testing.T) {
	t.Parallel()
	applicant := auth.Principal{ID: "applicant", Roles: []auth.Role{auth.RoleApplicant}}
	if err := checkPaymentOrderRole(applicant, false); err != nil {
		t.Fatalf("applicant role = %v", err)
	}
	if err := checkPaymentOrderRole(auth.Principal{ID: "staff"}, true); err != nil {
		t.Fatalf("staff role = %v", err)
	}
	for _, actor := range []auth.Principal{
		{},
		{ID: "maker", Roles: []auth.Role{auth.RoleMaker}},
	} {
		if err := checkPaymentOrderRole(actor, false); err == nil {
			t.Fatalf("actor %+v accepted, want forbidden", actor)
		}
	}
}
