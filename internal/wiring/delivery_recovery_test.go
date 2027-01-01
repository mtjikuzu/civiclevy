package wiring

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/simulated/payments"
)

const (
	liabilityStatusPath = delivery.Path + "?subject=" + liabilityFactWireRef
	liabilityEvent      = "liability-settlement-changed:LIAB-1:1"
	restoreReceiver     = `DROP TRIGGER reject_fact ON payments.liability_fact;
		CREATE FUNCTION require_first_revision() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.revision <> 1 THEN RAISE EXCEPTION 'missing first revision'; END IF;
			RETURN NEW;
		END; $$;
		CREATE TRIGGER check_insert AFTER INSERT ON payments.liability_fact
		FOR EACH ROW EXECUTE FUNCTION require_first_revision()`
)

type deliveryFixture struct {
	stores     Stores
	clock      *accountingMutableClock
	admin      *pgx.Conn
	dispatcher *delivery.Dispatcher
	handler    http.Handler
}

func (f deliveryFixture) exec(t *testing.T, sql string) {
	t.Helper()
	if _, err := f.admin.Exec(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
}

func (f deliveryFixture) dispatch(t *testing.T) delivery.Result {
	t.Helper()
	result, err := f.dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func newDeliveryFixture(t *testing.T) deliveryFixture {
	t.Helper()
	base, registry, filing, accounting := openAccountingModuleStores(t)
	payments, err := OpenPaymentsStore(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(payments.Close)
	if err := payments.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}
	clock, _ := wiringPack(t)
	c := &accountingMutableClock{at: clock.Now()}
	d, err := buildEventDeliveryWithModules(registry,
		deliveryModuleStores{filing: filing, accounting: accounting, payments: payments},
		c, func(string) string { return "" }, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatal(err)
	}
	return deliveryFixture{admin: connectURL(t, base), dispatcher: d, handler: delivery.NewHandler(d),
		clock: c, stores: Stores{Registry: registry, Filing: filing, Accounting: accounting, Payments: payments}}
}

func failLiabilityDelivery(t *testing.T) deliveryFixture {
	t.Helper()
	f := newDeliveryFixture(t)
	c := f.clock
	accounting, registry, d := f.stores.Accounting, f.stores.Registry, f.dispatcher
	seedAccountingOwner(t, registry, c.Now())
	f.exec(t, `INSERT INTO registry.type_registration
		(reference,taxpayer,type,state,requested_start,requester,requested_at,pack_version,revision,effective_start,created_at,updated_at)
		VALUES ('REG-1','TP-000001','vat','active','2026-12-15','owner',now(),'EXAMPLE-1',1,'2026-12-15',now(),now());
		INSERT INTO accounting.registration_view
		(registration_reference,tax_type,taxpayer_reference,office,registration_status,tax_type_status,registry_revision)
		VALUES ('REG-1','vat','TP-000001','A','active','active',1);
		INSERT INTO accounting.taxpayer_account (registration_reference,taxpayer_reference,tax_type,currency)
		VALUES ('REG-1','TP-000001','vat','example');
		INSERT INTO accounting.liability (account_id,origin,origin_reference,period_start,period_end,settlement)
		VALUES (1,'return','return-1','2026-01-01','2026-03-31','open');
		CREATE FUNCTION reject_fact() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'receiver temporarily unavailable'; END; $$;
		CREATE TRIGGER reject_fact BEFORE INSERT ON payments.liability_fact FOR EACH ROW EXECUTE FUNCTION reject_fact();
		CREATE TRIGGER reject_local BEFORE INSERT ON registry.delivery_receiver_dedup FOR EACH ROW EXECUTE FUNCTION reject_fact()`)
	insertLiabilitySettlementEvent(t, accounting, 1, liabilityFactWireAmount, c.Now())
	insertLiabilitySettlementEvent(t, accounting, 2, "900.00", c.Now())
	insertRawRegistryEvent(t, registry, rawRegistryEvent{ID: "registry-failure", Subject: "draft",
		Type: outbox.EventType("application_submitted"), Data: map[string]any{"office": "A"}})
	for range 3 {
		f.dispatch(t)
		c.Set(c.Now().Add(3 * time.Minute))
	}
	letter, ok, err := d.LookupDeadLetter(t.Context(), paymentsLiabilityFactDestinationID, liabilityEvent)
	if err != nil || !ok || letter.Attempts != 3 || queryCount(t, f.admin, "SELECT count(*) FROM payments.liability_fact") != 0 {
		t.Fatalf("failed liability = %+v, %v", letter, err)
	}
	other, ok, err := d.LookupDeadLetter(t.Context(), LocalDeliveryDestination, "registry-failure")
	if err != nil || !ok || other.ID != letter.ID {
		t.Fatalf("expected colliding Registry letter, got %+v, %v", other, err)
	}
	if letter.ID != 1 {
		t.Fatalf("first letter ID = %d", letter.ID)
	}
	return f
}

func (f deliveryFixture) request(t *testing.T, office auth.Office, method, path string, status int) []byte {
	t.Helper()
	ctx := auth.WithPrincipal(api.WithRequestID(t.Context(), "delivery-test"), auth.Principal{
		ID: "operator", Office: office, Offices: []auth.Office{office}, Roles: []auth.Role{auth.RoleSupervisor}})
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, method, path, nil))
	if rec.Code != status {
		t.Fatalf("%s %s office %s: %d %s", method, path, office, rec.Code, rec.Body)
	}
	return rec.Body.Bytes()
}

func (f deliveryFixture) status(t *testing.T, office auth.Office, path string) delivery.StatusView {
	t.Helper()
	var v delivery.StatusView
	if err := json.Unmarshal(f.request(t, office, http.MethodGet, path, http.StatusOK), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestLiabilityDeliveryFollowsOfficeAssignment(t *testing.T) {
	t.Parallel()
	f := failLiabilityDelivery(t)
	for _, path := range []string{liabilityStatusPath, delivery.Path + "?destination=" + paymentsLiabilityFactDestinationID} {
		if v := f.status(t, "B", path); len(v.Deliveries) != 0 {
			t.Fatalf("other office: %+v", v)
		}
		v := f.status(t, "A", path)
		if len(v.Deliveries) != 2 || v.Deliveries[0].DeadLetter == nil ||
			len(v.Deliveries[0].Attempts) != 3 || v.Deliveries[1].State != delivery.StatePending ||
			len(v.Deliveries[1].Attempts) != 0 {
			t.Fatalf("owning office: %+v", v)
		}
		if path == liabilityStatusPath && v.Status != "failed" {
			t.Fatalf("rollup = %s", v.Status)
		}
	}
}

func TestTransferredOrUnknownDeliveryCannotBeRecoveredByOriginalOffice(t *testing.T) {
	t.Parallel()
	f := failLiabilityDelivery(t)
	path := recoveryURL("accounting:1")
	f.exec(t, `UPDATE registry.party SET office='B'`)
	f.request(t, "A", http.MethodPost, path, 404)
	if v := f.status(t, "A", liabilityStatusPath); len(v.Deliveries) != 0 {
		t.Fatalf("previous office: %+v", v)
	}
	if v := f.status(t, "B", liabilityStatusPath); v.Status != "failed" {
		t.Fatalf("new office: %+v", v)
	}
	f.exec(t, `UPDATE accounting.registration_view SET office='B'`)
	f.request(t, "A", http.MethodPost, path, 404)
	if v := f.status(t, "A", liabilityStatusPath); len(v.Deliveries) != 0 {
		t.Fatalf("previous office after projection: %+v", v)
	}
	if v := f.status(t, "B", liabilityStatusPath); v.Status != "failed" {
		t.Fatalf("after projection: %+v", v)
	}
	f.exec(t, `DELETE FROM accounting.registration_view`)
	f.request(t, "B", http.MethodPost, path, 404)
	if v := f.status(t, "B", liabilityStatusPath); len(v.Deliveries) != 0 {
		t.Fatalf("missing ownership: %+v", v)
	}
}

func recoveryURL(handle string) string {
	return delivery.Path + "/dead-letters/" + handle + "/requeue"
}

func TestRequeueTargetsOnlyAccountingLetter(t *testing.T) {
	t.Parallel()
	f := failLiabilityDelivery(t)
	path := recoveryURL("accounting:1")
	f.request(t, "B", http.MethodPost, path, 404)
	f.request(t, "A", http.MethodPost, path, 200)
	if queryCount(t, f.admin, "SELECT count(*) FROM registry.event_dead_letter WHERE recovered_at IS NULL") != 1 {
		t.Fatal("requeued Registry letter")
	}
	if r := f.dispatch(t); r.DeadLettered != 1 {
		t.Fatalf("expected re-exhaustion: %+v", r)
	}
	f.request(t, "A", http.MethodPost, path, 404)
	v := f.status(t, "A", liabilityStatusPath)
	if len(v.Deliveries) != 2 || v.Deliveries[0].DeadLetter == nil || v.Deliveries[0].DeadLetter.Handle != "accounting:2" {
		t.Fatalf("new letter: %+v", v)
	}
	f.request(t, "A", http.MethodPost, recoveryURL("1"), 200)
	if queryCount(t, f.admin, "SELECT count(*) FROM accounting.event_dead_letter WHERE recovered_at IS NULL") != 1 {
		t.Fatal("legacy ID requeued Accounting letter")
	}
}

func TestTrustedRequeueRestoresPaymentsFactsInOrder(t *testing.T) {
	t.Parallel()
	f := failLiabilityDelivery(t)
	f.exec(t, restoreReceiver)
	for _, want := range []bool{true, false} {
		ok, err := f.dispatcher.RequeueDeadLetter(t.Context(), paymentsLiabilityFactDestinationID, liabilityEvent)
		if ok != want || err != nil {
			t.Fatalf("trusted requeue = %v, %v", ok, err)
		}
	}
	f.assertReplay(t, "dispatcher")
}

func (f deliveryFixture) assertReplay(t *testing.T, actor string) {
	t.Helper()
	if queryCount(t, f.admin, `SELECT count(*) FROM core.history_record WHERE action='delivery_requeued'
		AND actor=$1 AND target='LIAB-1' AND metadata->>'source'='accounting' AND metadata->>'event_id'=$2`, actor, liabilityEvent) != 1 {
		t.Fatal("missing or duplicate recovery history")
	}
	r := f.dispatch(t)
	if r.Acknowledged != 2 || len(r.Deliveries) != 2 || r.Deliveries[0].EventID != liabilityEvent ||
		r.Deliveries[1].EventID != "liability-settlement-changed:LIAB-1:2" || len(f.dispatch(t).Deliveries) != 0 {
		t.Fatalf("replay: %+v", r)
	}
	v := f.status(t, "A", liabilityStatusPath)
	if v.Status != "complete" || len(v.Deliveries) != 2 || len(v.Deliveries[0].Attempts) != 4 ||
		v.Deliveries[0].Attempts[3].Outcome != delivery.OutcomeAcknowledged || len(v.Deliveries[1].Attempts) != 1 {
		t.Fatalf("after replay: %+v", v)
	}
	if queryCount(t, f.admin, `SELECT count(*) FROM payments.liability_fact
		WHERE liability_reference='LIAB-1' AND revision=2 AND open_by_component->>'TAXLB'='900.00'`) != 1 {
		t.Fatal("missing updated liability fact")
	}
}

func TestRequeueByAccountingHandle(t *testing.T) {
	t.Parallel()
	f := failLiabilityDelivery(t)
	v := f.status(t, "A", liabilityStatusPath)
	if len(v.Deliveries) != 2 || v.Deliveries[0].DeadLetter == nil {
		t.Fatalf("missing letter: %+v", v)
	}
	letter := v.Deliveries[0].DeadLetter
	handle := letter.Handle
	if handle != "accounting:1" || letter.ID != 0 {
		t.Fatalf("unsafe handle: %+v", letter)
	}
	f.exec(t, restoreReceiver)
	path := recoveryURL(handle)
	f.exec(t, `CREATE TRIGGER reject_history BEFORE INSERT ON core.history_record FOR EACH ROW
		WHEN (NEW.action='delivery_requeued') EXECUTE FUNCTION reject_fact()`)
	f.request(t, "A", http.MethodPost, path, 500)
	f.exec(t, "DROP TRIGGER reject_history ON core.history_record")
	body := f.request(t, "A", http.MethodPost, path, 200)
	if !strings.Contains(string(body), `"handle":"accounting:1"`) {
		t.Fatalf("response = %s", body)
	}
	f.request(t, "A", http.MethodPost, path, 404)
	f.assertReplay(t, "operator")
	if queryCount(t, f.admin, "SELECT count(*) FROM registry.event_dead_letter WHERE recovered_at IS NULL") != 1 {
		t.Fatal("requeued Registry letter instead of Accounting")
	}
}

func TestPendingDeliveriesUseSourceAssignmentWithoutPayloadOffice(t *testing.T) {
	t.Parallel()
	f := newDeliveryFixture(t)
	ctx := t.Context()
	seedAccountingOwner(t, f.stores.Registry, f.clock.Now())
	if err := outbox.AppendProfileReplacement(ctx, f.stores.Registry, "request", wiringTaxpayer, f.clock.Now()); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO filing.registration_view(registration_reference,office,view_state,taxpayer_reference,tax_type)
		VALUES ('CLREG-0000000000000001','A','ready','TP-000001','vat');
		INSERT INTO registry.type_registration
		(reference,taxpayer,type,state,requested_start,requester,requested_at,pack_version,revision,effective_start,created_at,updated_at)
		VALUES ('CLREG-0000000000000001','TP-000001','vat','closed','2026-12-15','owner',now(),'EXAMPLE-1',1,'2026-12-15',now(),now()),
		('CLREG-0000000000000099','TP-000001','vat','active','2026-12-15','owner',now(),'EXAMPLE-1',1,'2026-12-15',now(),now())`)
	appendAccountingHandoffEvent(t, f.stores.Filing, "handoff", 1, f.clock.Now())
	sender := payments.NewHandler(f.stores.Payments, f.clock, 2, payments.ModeSimulated, EnqueueSimulatedPayment)
	ctx = auth.WithPrincipal(ctx, auth.Principal{ID: "service", Roles: []auth.Role{auth.RoleService}})
	rec := httptest.NewRecorder()
	sender.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, payments.Path, strings.NewReader(paymentBody)))
	if rec.Code != 201 {
		t.Fatalf("payment: %d %s", rec.Code, rec.Body)
	}
	insertRawRegistryEvent(t, f.stores.Registry, rawRegistryEvent{
		ID: "old-office", Subject: "registered", Type: outbox.EventType("application_submitted"),
		Data: map[string]any{"office": "A", "taxpayer_reference": wiringTaxpayer},
	})
	insertRawRegistryEvent(t, f.stores.Registry, rawRegistryEvent{
		ID: "mixed", Subject: "mixed", Type: outbox.EventType("application_submitted"),
		Data: map[string]any{"office": "A", "registration_reference": wiringRegistration, "taxpayer_reference": "unknown"},
	})
	f.checkPendingOffice(t, "A", "B")
	f.exec(t, `UPDATE registry.party SET office='B'`)
	f.checkPendingOffice(t, "B", "A")
}

func (f deliveryFixture) checkPendingOffice(t *testing.T, owner, other auth.Office) {
	t.Helper()
	if v := f.status(t, owner, delivery.Path+"?subject=mixed"); len(v.Deliveries) != 0 {
		t.Fatalf("mixed owner: %+v", v)
	}
	for _, subject := range []string{"certificate:request", "registered", wiringRegistration, "CLREG-0000000000000099"} {
		path := delivery.Path + "?subject=" + subject
		if v := f.status(t, owner, path); len(v.Deliveries) == 0 || v.Deliveries[0].State != delivery.StatePending {
			t.Fatalf("%s: %+v", subject, v)
		}
		if v := f.status(t, other, path); len(v.Deliveries) != 0 {
			t.Fatalf("%s other office: %+v", subject, v)
		}
	}
}
