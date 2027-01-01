package wiring

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestRegistryDeliveryRejectsIncompleteIdentity(t *testing.T) {
	t.Parallel()
	f := newDeliveryFixture(t)
	seedAccountingOwner(t, f.stores.Registry, f.clock.Now())
	for subject, data := range map[string]map[string]any{
		"empty":    {"office": "A", "registration_reference": ""},
		"null":     {"office": "A", "taxpayer": nil},
		"conflict": {"office": "A", "taxpayer_reference": wiringTaxpayer, "taxpayer": "other"},
	} {
		insertRawRegistryEvent(t, f.stores.Registry, rawRegistryEvent{
			ID: subject, Subject: subject, Type: outbox.EventType("application_submitted"), Data: data,
		})
		if v := f.status(t, "A", delivery.Path+"?subject="+subject); len(v.Deliveries) != 0 {
			t.Errorf("%s identity exposed deliveries: %+v", subject, v)
		}
	}
}

func (f deliveryFixture) accountingHandler(t *testing.T, scope delivery.OfficeScope) http.Handler {
	t.Helper()
	source := accountingOutboxSource(f.stores.Accounting, f.stores.Filing)
	source.OfficeScope = scope
	destinations := delivery.NewRegistry()
	if err := destinations.Register(delivery.Destination{
		ID: paymentsLiabilityFactDestinationID, Subscriptions: []delivery.Subscription{{Source: source.Name}},
	}); err != nil {
		t.Fatal(err)
	}
	return delivery.NewHandler(delivery.NewDispatcher(f.stores.Registry, f.clock, delivery.DefaultConfig(), destinations, delivery.WithSource(source)))
}

func deliveryWithTransferDuringLookup(t *testing.T) deliveryFixture {
	t.Helper()
	f := failLiabilityDelivery(t)
	lookup := accountingSubjects(f.stores.Filing)
	f.handler = f.accountingHandler(t, currentOfficeScope(func(ctx context.Context, db store.DBTX, subject, event string) ([]domain.OfficeSubject, error) {
		links, err := lookup(ctx, db, subject, event)
		if err != nil || len(links) == 0 {
			t.Fatalf("expected account links: %v, %v", links, err)
		}
		// Commit both changes between source identification and the Registry
		// check. At no instant does B have a corroborated account.
		_, err = f.admin.Exec(ctx, "DELETE FROM accounting.registration_view; UPDATE registry.party SET office='B'")
		return links, err
	}))
	return f
}

func TestDeliveryCannotCombineRemovedAccountWithNewOffice(t *testing.T) {
	t.Parallel()
	t.Run(http.MethodGet, func(t *testing.T) {
		t.Parallel()
		f := deliveryWithTransferDuringLookup(t)
		if v := f.status(t, "B", liabilityStatusPath); len(v.Deliveries) != 0 {
			t.Fatalf("mixed ownership: %+v", v)
		}
	})
	t.Run(http.MethodPost, func(t *testing.T) {
		t.Parallel()
		f := deliveryWithTransferDuringLookup(t)
		f.request(t, "B", http.MethodPost, recoveryURL("accounting:1"), http.StatusNotFound)
		if queryCount(t, f.admin, "SELECT count(*) FROM accounting.event_dead_letter WHERE recovered_at IS NULL") != 1 {
			t.Fatal("requeued a letter without ownership")
		}
	})
}

func TestHandoffScopeUsesFilingReadinessAtSourceSnapshot(t *testing.T) {
	t.Parallel()
	f := newDeliveryFixture(t)
	seedAccountingWiringHandoff(t, f.stores.Registry, f.stores.Filing, f.clock.Now())
	f.exec(t, `INSERT INTO registry.type_registration
		(reference,taxpayer,type,state,requested_start,requester,requested_at,pack_version,revision,effective_start,created_at,updated_at)
		VALUES ('CLREG-0000000000000001','TP-000001','vat','active','2026-12-15','owner',now(),'EXAMPLE-1',1,'2026-12-15',now(),now())`)
	if _, err := f.admin.Exec(t.Context(), `INSERT INTO accounting.outbox
		(event_id,specversion,event_type,source,subject,revision,sequence,event_time,data,envelope)
		VALUES ('refusal','1.0',$1,$2,$3,1,1,now(),'{"handoff_reference":"HND-000001","reason":"account_closed"}','{}')`,
		accountingcontract.EventType(accountingcontract.ActionLiabilityHandoffRefused), accountingcontract.Source, wiringHandoffReference); err != nil {
		t.Fatal(err)
	}
	scope := accountingOutboxSource(f.stores.Accounting, f.stores.Filing).OfficeScope
	path := delivery.Path + "?subject=" + wiringHandoffReference
	for _, state := range []string{"stale", "bootstrapping"} {
		if _, err := f.admin.Exec(t.Context(), "UPDATE filing.registration_view SET view_state=$1", state); err != nil {
			t.Fatal(err)
		}
		f.handler = f.accountingHandler(t, func(ctx context.Context, tx pgx.Tx, registry store.DBTX, filter delivery.ScopeFilter) ([]string, error) {
			if _, err := tx.Exec(ctx, "SELECT 1 FROM accounting.outbox"); err != nil {
				return nil, err
			}
			if _, err := f.admin.Exec(ctx, "UPDATE filing.registration_view SET view_state='ready'"); err != nil {
				return nil, err
			}
			return scope(ctx, tx, registry, filter)
		})
		if v := f.status(t, "A", path); len(v.Deliveries) != 0 {
			t.Errorf("%s handoff visible in earlier snapshot: %+v", state, v)
		}
		f.handler = f.accountingHandler(t, scope)
		if v := f.status(t, "A", path); len(v.Deliveries) != 1 {
			t.Fatalf("ready handoff missing: %+v", v)
		}
	}
}

func TestRecoveryRechecksAssignmentAfterConcurrentAudit(t *testing.T) {
	t.Parallel()
	f := failLiabilityDelivery(t)
	scope := accountingOutboxSource(f.stores.Accounting, f.stores.Filing).OfficeScope
	calls := 0
	f.handler = f.accountingHandler(t, func(ctx context.Context, tx pgx.Tx, registry store.DBTX, filter delivery.ScopeFilter) ([]string, error) {
		ids, err := scope(ctx, tx, registry, filter)
		calls++
		if calls == 1 && err == nil {
			// Another protected read advances the shared audit head before
			// this recovery can append history. The office also changes.
			if _, err := f.admin.Exec(ctx, "UPDATE registry.party SET office='B'"); err != nil {
				return nil, err
			}
			err = audit.NewWriter(f.clock).ProtectedRead(ctx, f.stores.Registry, "reader", "B", "concurrent", "party", "read_detail")
		}
		return ids, err
	})
	f.request(t, "A", http.MethodPost, recoveryURL("accounting:1"), http.StatusNotFound)
	if calls != 2 || queryCount(t, f.admin, "SELECT count(*) FROM accounting.event_dead_letter WHERE recovered_at IS NULL") != 1 {
		t.Fatalf("expected a fresh ownership check and unresolved letter, checks = %d", calls)
	}
}
