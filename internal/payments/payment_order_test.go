package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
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
	paymentOrderURLPrefix  = "/api/v1/payment-orders/"
	paymentAccountListPath = "/api/v1/taxpayer-accounts/" + liabilityTestAccount + "/payment-orders"
	paymentOrderTestActor  = "reader"
	paymentOrderOtherOwner = "other-owner"
	paymentOrderRegistryTP = "taxpayer-1"
)

type paymentOrderTestRegistry struct {
	*payoutTestRegistry
	registration    RegistrationFacts
	registrationErr error
}

func (r *paymentOrderTestRegistry) Registration(context.Context, string) (RegistrationFacts, error) {
	return r.registration, r.registrationErr
}

func orderReceiver(t *testing.T, st *Store) (*LiabilityFactReceiver, *countrypack.Pack, clock.Clock) {
	t.Helper()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	return NewLiabilityFactReceiver(st, pack, c), pack, c
}

func receiveOrderFact(t *testing.T, receiver *LiabilityFactReceiver, payload []byte) {
	t.Helper()
	if err := receiver.Receive(t.Context(), payload); err != nil {
		t.Fatalf("receive fact: %v", err)
	}
}

func orderFactJSON(t *testing.T, reference string, revision int, settlement, amount string) []byte {
	t.Helper()
	return liabilityTestJSON(t, func(m map[string]any) {
		m["liability_reference"] = reference
		m[liabilityTestRevisionField] = revision
		m[liabilityTestSettlementField] = settlement
		m[liabilityTestOpenField] = map[string]any{liabilityTestComponent: amount}
	})
}

func orderByLiability(t *testing.T, st *Store, liability string) storedPaymentOrder {
	t.Helper()
	rows, err := listPaymentOrdersByAccount(t.Context(), st, liabilityTestAccount)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.LiabilityReference == liability {
			return row
		}
	}
	t.Fatalf("payment order for %s not found in %+v", liability, rows)
	return storedPaymentOrder{}
}

func assertOrderCount(t *testing.T, st *Store, want int) {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM payments.payment_order`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != want {
		t.Fatalf("payment orders = %d, want %d", count, want)
	}
}

func assertIssuedOutbox(t *testing.T, st *Store, reference, amount string) {
	t.Helper()
	var count int
	var eventType, subject, schemaID, payloadAmount, component string
	err := st.QueryRow(t.Context(), `SELECT count(*), coalesce(max(event_type), ''),
		coalesce(max(subject), ''), coalesce(max(data->>'schema_id'), ''),
		coalesce(max(data->>'amount'), ''), coalesce(max(data->'open_by_component'->>'TAXLB'), '')
		FROM payments.outbox WHERE event_type = $1 AND subject = $2`,
		PaymentOrderIssuedType, reference).Scan(&count, &eventType, &subject,
		&schemaID, &payloadAmount, &component)
	if err != nil || count != 1 || eventType != PaymentOrderIssuedType || subject != reference ||
		schemaID != SchemaPaymentOrderIssued || payloadAmount != amount || component != amount {
		t.Fatalf("issued outbox = count=%d type=%q subject=%q schema=%q amount=%q component=%q err=%v",
			count, eventType, subject, schemaID, payloadAmount, component, err)
	}
}

func orderOutboxCount(t *testing.T, st *Store) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM payments.outbox`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestPaymentOrderIssuedFromFirstOpenFact(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	receiver, pack, _ := orderReceiver(t, st)
	receiveOrderFact(t, receiver, orderFactJSON(t, liabilityTestRef, 1, orderSettlementOpen, orderTestAmount))
	assertOrderCount(t, st, 1)
	row := orderByLiability(t, st, liabilityTestRef)
	view, err := row.view(pack.FractionalDigits)
	if err != nil || row.AmountMinor != 120000 || row.Kind != PaymentOrderKindLiability ||
		row.State != PaymentOrderStateIssued || row.AccountRevision != 1 || row.Revision != 1 ||
		view.Amount != orderTestAmount || view.OpenByComponent[liabilityTestComponent] != orderTestAmount ||
		view.DueDate != liabilityTestDueDate || view.AccountReference != liabilityTestAccount {
		t.Fatalf("order row=%+v view=%+v err=%v", row, view, err)
	}
	refs := pack.Payments.References
	if !payref.Valid(refs.Kind, row.Reference) {
		t.Fatalf("reference = %q does not verify as %s", row.Reference, refs.Kind)
	}
	assertIssuedOutbox(t, st, row.Reference, orderTestAmount)
}

func TestPaymentOrderAmendmentKeepsReference(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	receiver, pack, _ := orderReceiver(t, st)
	receiveOrderFact(t, receiver, orderFactJSON(t, liabilityTestRef, 1, orderSettlementOpen, orderTestAmount))
	first := orderByLiability(t, st, liabilityTestRef)
	receiveOrderFact(t, receiver, orderFactJSON(t, liabilityTestRef, 2, orderSettlementPart, "900.00"))
	row := orderByLiability(t, st, liabilityTestRef)
	view, err := row.view(pack.FractionalDigits)
	if err != nil || row.Reference != first.Reference || row.AmountMinor != 90000 ||
		row.State != PaymentOrderStatePartPaid || row.AccountRevision != 2 || row.Revision != 2 ||
		view.Amount != "900.00" || orderOutboxCount(t, st) != 1 {
		t.Fatalf("amended row=%+v view=%+v err=%v outbox=%d", row, view, err, orderOutboxCount(t, st))
	}
	assertOrderCount(t, st, 1)
}

func TestPaymentOrderFollowsRevisionsAndCloses(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	receiver, pack, _ := orderReceiver(t, st)
	receiveOrderFact(t, receiver, orderFactJSON(t, liabilityTestRef, 1, orderSettlementSettled, orderZeroAmount))
	receiveOrderFact(t, receiver, orderFactJSON(t, liabilityTestRef, 2, orderSettlementOpen, orderTestAmount))
	receiveOrderFact(t, receiver, orderFactJSON(t, liabilityTestRef, 1, orderSettlementOpen, "999.00"))
	receiveOrderFact(t, receiver, orderFactJSON(t, liabilityTestRef, 2, orderSettlementOpen, orderTestAmount))
	row := orderByLiability(t, st, liabilityTestRef)
	if row.AmountMinor != 120000 || row.State != PaymentOrderStateIssued ||
		row.AccountRevision != 2 || row.Revision != 1 || orderOutboxCount(t, st) != 1 {
		t.Fatalf("out-of-order order = %+v outbox=%d", row, orderOutboxCount(t, st))
	}
	receiveOrderFact(t, receiver, orderFactJSON(t, liabilityTestRef, 3, orderSettlementSettled, orderZeroAmount))
	settled := orderByLiability(t, st, liabilityTestRef)
	if settled.State != PaymentOrderStatePaid || settled.AmountMinor != 0 || settled.Revision != 2 {
		t.Fatalf("settled order = %+v", settled)
	}
	receiveOrderFact(t, receiver, orderFactJSON(t, liabilityTestRef, 4, orderSettlementOpen, "50.00"))
	if after := orderByLiability(t, st, liabilityTestRef); !reflect.DeepEqual(after, settled) {
		t.Fatalf("terminal order changed to %+v", after)
	}
	receiveOrderFact(t, receiver, orderFactJSON(t, liabilityTestOtherRef, 1, orderSettlementOpen, "50.00"))
	receiveOrderFact(t, receiver, orderFactJSON(t, liabilityTestOtherRef, 2, orderSettlementVoid, orderZeroAmount))
	voided := orderByLiability(t, st, liabilityTestOtherRef)
	view, err := voided.view(pack.FractionalDigits)
	if err != nil || voided.State != PaymentOrderStateCancelled || view.Amount != orderZeroAmount {
		t.Fatalf("voided order = %+v view=%+v err=%v", voided, view, err)
	}
	assertOrderCount(t, st, 2)
}

func orderTestHandler(t *testing.T, st *Store, pack *countrypack.Pack, c clock.Clock,
	registry *paymentOrderTestRegistry,
) http.Handler {
	t.Helper()
	return NewPaymentOrderHandler(st, pack, c, registry)
}

func orderTestRegistry(owner domain.PrincipalID, mandates []AccountMandate) *paymentOrderTestRegistry {
	return &paymentOrderTestRegistry{
		payoutTestRegistry: &payoutTestRegistry{owner: owner, mandates: mandates},
		registration: RegistrationFacts{
			RegistrationReference: liabilityTestReg, TaxpayerReference: paymentOrderRegistryTP,
			OwnerPrincipal: string(owner), TaxType: liabilityTestTaxType,
		},
	}
}

func createOrderForRead(t *testing.T, st *Store) string {
	t.Helper()
	receiver, _, _ := orderReceiver(t, st)
	receiveOrderFact(t, receiver, orderFactJSON(t, liabilityTestRef, 1, orderSettlementOpen, orderTestAmount))
	return orderByLiability(t, st, liabilityTestRef).Reference
}

func TestPaymentOrderHandlerReads(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openHistoryStore(t)
	_, pack, c := orderReceiver(t, st)
	reference := createOrderForRead(t, st)
	mandate := AccountMandate{
		Client: paymentOrderRegistryTP, RepresentativePrincipal: paymentOrderTestActor,
		State: "accepted", ValidFrom: orderTestValidFrom, ValidUntil: orderTestValidUntil,
		Actions: []string{paymentOrderReadAction}, TaxTypes: []string{orderTestVAT},
	}
	ownerHandler := orderTestHandler(t, st, pack, c,
		orderTestRegistry(paymentOrderTestActor, nil))
	body := paymentJobResponse(ctx, t, ownerHandler, http.MethodGet,
		paymentOrderURLPrefix+reference, auth.RoleApplicant, http.StatusOK)
	var got PaymentOrder
	if err := json.Unmarshal([]byte(body), &got); err != nil || got.Reference != reference ||
		got.Amount != orderTestAmount || got.State != PaymentOrderStateIssued {
		t.Fatalf("owner read = %+v, %v; body=%s", got, err, body)
	}
	staffHandler := orderTestHandler(t, st, pack, c, orderTestRegistry(paymentOrderOtherOwner, nil))
	paymentJobResponse(ctx, t, staffHandler, http.MethodGet,
		paymentOrderURLPrefix+reference, RolePaymentsOfficer, http.StatusOK)
	paymentJobResponse(ctx, t, staffHandler, http.MethodGet,
		paymentAccountListPath, RoleRefundOperator, http.StatusOK)
	mandateHandler := orderTestHandler(t, st, pack, c,
		orderTestRegistry(paymentOrderOtherOwner, []AccountMandate{mandate}))
	listBody := paymentJobResponse(ctx, t, mandateHandler, http.MethodGet,
		paymentAccountListPath, auth.RoleApplicant, http.StatusOK)
	var listed []PaymentOrder
	if err := json.Unmarshal([]byte(listBody), &listed); err != nil || len(listed) != 1 ||
		listed[0].Reference != reference {
		t.Fatalf("agent list = %+v, %v; body=%s", listed, err, listBody)
	}
	emptyBody := paymentJobResponse(ctx, t, staffHandler, http.MethodGet,
		"/api/v1/taxpayer-accounts/EMPTY/payment-orders", RolePaymentsOfficer, http.StatusOK)
	if strings.TrimSpace(emptyBody) != "[]" {
		t.Fatalf("empty list body = %q, want []", emptyBody)
	}
}

func TestPaymentOrderHandlerRefusesOutOfScope(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openHistoryStore(t)
	_, pack, c := orderReceiver(t, st)
	reference := createOrderForRead(t, st)
	missingMandate := AccountMandate{
		Client: paymentOrderRegistryTP, RepresentativePrincipal: paymentOrderTestActor,
		State: "accepted", ValidFrom: orderTestValidFrom, ValidUntil: orderTestValidUntil,
		Actions: []string{"read_profile"}, TaxTypes: []string{orderTestVAT},
	}
	cases := []struct {
		name      string
		registry  *paymentOrderTestRegistry
		method    string
		path      string
		role      auth.Role
		status    int
		bodyMatch string
	}{
		{"agent no mandate", orderTestRegistry(paymentOrderOtherOwner, nil), http.MethodGet,
			paymentOrderURLPrefix + reference, auth.RoleApplicant, http.StatusNotFound, orderNotFoundBody},
		{"agent missing action", orderTestRegistry(paymentOrderOtherOwner,
			[]AccountMandate{missingMandate}), http.MethodGet,
			paymentOrderURLPrefix + reference, auth.RoleApplicant, http.StatusForbidden, "mandate_action_missing"},
		{"agent list no mandate", orderTestRegistry(paymentOrderOtherOwner, nil), http.MethodGet,
			paymentAccountListPath, auth.RoleApplicant, http.StatusNotFound, orderNotFoundBody},
		{"role missing", orderTestRegistry(paymentOrderOtherOwner, nil), http.MethodGet,
			paymentOrderURLPrefix + reference, auth.RoleMaker, http.StatusForbidden, "role_missing"},
		{"unauthenticated", orderTestRegistry(paymentOrderOtherOwner, nil), http.MethodGet,
			paymentOrderURLPrefix + reference, "", http.StatusUnauthorized, "authentication required"},
		{"method not allowed", orderTestRegistry(paymentOrderTestActor, nil), http.MethodPost,
			paymentOrderURLPrefix + reference, auth.RoleApplicant, http.StatusMethodNotAllowed, ""},
		{"unknown reference", orderTestRegistry(paymentOrderTestActor, nil), http.MethodGet,
			paymentOrderURLPrefix + "RF00UNKNOWN", auth.RoleApplicant, http.StatusNotFound, orderNotFoundBody},
		{"unknown path", orderTestRegistry(paymentOrderTestActor, nil), http.MethodGet,
			paymentOrderURLPrefix + reference + "/extra", auth.RoleApplicant, http.StatusNotFound, orderNotFoundBody},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler := orderTestHandler(t, st, pack, c, tc.registry)
			body := paymentJobResponse(ctx, t, handler, tc.method, tc.path, tc.role, tc.status)
			if tc.bodyMatch != "" && !strings.Contains(body, tc.bodyMatch) {
				t.Fatalf("body = %s, want %q", body, tc.bodyMatch)
			}
		})
	}
}

func TestPaymentOrderHandlerServiceErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openHistoryStore(t)
	_, pack, c := orderReceiver(t, st)
	reference := createOrderForRead(t, st)
	boom := errors.New("registry failed")
	cases := []struct {
		name   string
		handle func(*testing.T) http.Handler
		status int
	}{
		{"unavailable", func(t *testing.T) http.Handler {
			t.Helper()
			return NewPaymentOrderHandler(nil, pack, c, orderTestRegistry(paymentOrderTestActor, nil))
		}, http.StatusServiceUnavailable},
		{"registration failed", func(t *testing.T) http.Handler {
			t.Helper()
			registry := orderTestRegistry(paymentOrderOtherOwner, nil)
			registry.registrationErr = boom
			return orderTestHandler(t, st, pack, c, registry)
		}, http.StatusInternalServerError},
		{"registration not found", func(t *testing.T) http.Handler {
			t.Helper()
			registry := orderTestRegistry(paymentOrderOtherOwner, nil)
			registry.registrationErr = domain.ErrNotFound
			return orderTestHandler(t, st, pack, c, registry)
		}, http.StatusNotFound},
		{"registration without taxpayer", func(t *testing.T) http.Handler {
			t.Helper()
			registry := orderTestRegistry(paymentOrderOtherOwner, nil)
			registry.registration.TaxpayerReference = orderBlank
			return orderTestHandler(t, st, pack, c, registry)
		}, http.StatusNotFound},
		{"account scope failed", func(t *testing.T) http.Handler {
			t.Helper()
			registry := orderTestRegistry(paymentOrderOtherOwner, nil)
			registry.scopeErr = boom
			return orderTestHandler(t, st, pack, c, registry)
		}, http.StatusInternalServerError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler := tc.handle(t)
			paymentJobResponse(ctx, t, handler, http.MethodGet,
				paymentOrderURLPrefix+reference, auth.RoleApplicant, tc.status)
		})
	}
	assertPaymentOrderReaderErrors(ctx, t, st, pack, c, reference)
}

func assertPaymentOrderReaderErrors(ctx context.Context, t *testing.T, st *Store,
	pack *countrypack.Pack, c clock.Clock, reference string,
) {
	t.Helper()
	badPack := *pack
	badPack.FractionalDigits = -1
	staffHandler := orderTestHandler(t, st, &badPack, c, orderTestRegistry(paymentOrderOtherOwner, nil))
	paymentJobResponse(ctx, t, staffHandler, http.MethodGet,
		paymentOrderURLPrefix+reference, RolePaymentsOfficer, http.StatusInternalServerError)
	reader := paymentOrderHandler{db: st, pack: pack, clock: c,
		registry: orderTestRegistry(paymentOrderTestActor, nil)}
	applicant := auth.Principal{ID: paymentOrderTestActor, Roles: []auth.Role{auth.RoleApplicant}}
	if _, err := reader.get(ctx, applicant, orderBlank); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("blank order read = %v", err)
	}
	if _, err := reader.list(ctx, applicant, orderBlank); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("blank account list = %v", err)
	}
	var nilReader paymentOrderHandler
	if _, err := nilReader.list(ctx, applicant, liabilityTestAccount); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unavailable account list = %v", err)
	}
	maker := auth.Principal{ID: "maker", Roles: []auth.Role{auth.RoleMaker}}
	if _, err := reader.list(ctx, maker, liabilityTestAccount); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("role-missing account list = %v", err)
	}
	badReader := paymentOrderHandler{db: st, pack: &badPack, clock: c,
		registry: orderTestRegistry(paymentOrderTestActor, nil)}
	staff := auth.Principal{ID: paymentOrderTestActor, Roles: []auth.Role{RolePaymentsOfficer}}
	if _, err := badReader.list(ctx, staff, liabilityTestAccount); err == nil {
		t.Fatal("bad-scale account list succeeded")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := reader.get(cancelled, applicant, reference); err == nil {
		t.Fatal("cancelled order read succeeded")
	}
	if _, err := reader.list(cancelled, applicant, liabilityTestAccount); err == nil {
		t.Fatal("cancelled account list succeeded")
	}
}
