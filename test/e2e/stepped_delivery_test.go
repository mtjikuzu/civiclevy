package e2e

import (
	"testing"
)

type deliverySnapshot struct {
	outbox       int64
	deliveries   int64
	notices      int64
	noticeEvents int64
}

func steppedDeliverySnapshot(t *testing.T, a *app) deliverySnapshot {
	t.Helper()
	return deliverySnapshot{
		outbox:       readJSONCount(t, a.store, `SELECT count(*) FROM domain_events_outbox`),
		deliveries:   readJSONCount(t, a.store, `SELECT count(*) FROM event_delivery`),
		notices:      readJSONCount(t, a.store, `SELECT count(*) FROM owner_notice`),
		noticeEvents: readJSONCount(t, a.store, `SELECT count(*) FROM owner_notice_history`),
	}
}

// TestHarnessSteppedDeliveryRunsProductionDispatcherAndHooks proves the
// stepped harness mode runs exactly one production delivery pass on demand:
// the dispatcher delivers the committed outbox event, the shared production
// hook list sends the owner notice it queues, a cascading event waits for the
// next pass, and a pass with nothing new changes nothing.
func TestHarnessSteppedDeliveryRunsProductionDispatcherAndHooks(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "stepped").url)
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})

	if got := steppedDeliverySnapshot(t, a); got.deliveries != 0 || got.notices != 0 {
		t.Fatalf("before the stepped pass = %+v, want no deliveries and no notices", got)
	}
	if got := readJSONCount(t, a.store,
		`SELECT count(*) FROM domain_events_outbox WHERE subject = $1 AND data->>'action' = 'registration_completed'`,
		fx.Reference); got != 1 {
		t.Fatalf("queued registration_completed events = %d, want 1", got)
	}

	a.dispatchPass(t)
	first := steppedDeliverySnapshot(t, a)
	if first.deliveries == 0 || first.notices == 0 {
		t.Fatalf("after the stepped pass = %+v, want deliveries and notices", first)
	}
	if got := readJSONCount(t, a.store,
		`SELECT count(*) FROM owner_notice n JOIN domain_events_outbox e USING (event_id)
		 WHERE e.subject = $1 AND n.channel = 'email' AND n.state = 'sent' AND n.attempts = 1`,
		fx.Reference); got != 1 {
		t.Fatalf("sent email owner notices = %d, want 1", got)
	}
	if got := readJSONCount(t, a.store,
		`SELECT count(*) FROM owner_notice n JOIN domain_events_outbox e USING (event_id)
		 WHERE e.subject = $1 AND n.channel = 'letter' AND n.state = 'pending' AND n.attempts = 0`,
		fx.Reference); got != 1 {
		t.Fatalf("pending letter owner notices = %d, want 1", got)
	}
	if got := readJSONCount(t, a.store,
		`SELECT count(*) FROM event_delivery d JOIN domain_events_outbox e USING (event_id)
		 WHERE e.subject = $1 AND e.data->>'action' = 'registration_completed'
		   AND d.state = 'acknowledged'`, fx.Reference); got != 3 {
		t.Fatalf("acknowledged registration_completed deliveries = %d, want 3", got)
	}
	if got := readJSONCount(t, a.store,
		`SELECT count(*) FROM domain_events_outbox
		 WHERE data->>'action' = 'credential_issued'`); got != 1 {
		t.Fatalf("queued credential_issued events after the first pass = %d, want 1", got)
	}
	if got := readJSONCount(t, a.store,
		`SELECT count(*) FROM event_delivery d JOIN domain_events_outbox e USING (event_id)
		 WHERE e.data->>'action' = 'credential_issued'`); got != 0 {
		t.Fatalf("credential_issued deliveries after the first pass = %d, want 0", got)
	}

	a.dispatchPass(t)
	second := steppedDeliverySnapshot(t, a)
	if second.deliveries != first.deliveries+1 || second.notices != first.notices || second.outbox != first.outbox {
		t.Fatalf("after the second stepped pass = %+v, want one more delivery from %+v", second, first)
	}
	if got := readJSONCount(t, a.store,
		`SELECT count(*) FROM event_delivery d JOIN domain_events_outbox e USING (event_id)
		 WHERE e.data->>'action' = 'credential_issued' AND d.state = 'acknowledged'`); got != 1 {
		t.Fatalf("acknowledged credential_issued deliveries = %d, want 1", got)
	}

	a.dispatchPass(t)
	if got := steppedDeliverySnapshot(t, a); got != second {
		t.Fatalf("after a third stepped pass = %+v, want unchanged %+v", got, second)
	}
}

// TestHarnessBackgroundDeliveryRunsProductionHooks proves the default
// background delivery mode still runs the dispatcher loop, now with the same
// after-poll hooks the binary runs.
func TestHarnessBackgroundDeliveryRunsProductionHooks(t *testing.T) {
	t.Parallel()
	a := startAppWithEventDelivery(t, newTestDatabase(t, "backgroundhooks").url)
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	journeyWait(t, "production DispatchNotices hook sends the owner notice", func() (bool, error) {
		var sent int64
		err := a.store.QueryRow(t.Context(),
			`SELECT count(*) FROM owner_notice n JOIN domain_events_outbox e USING (event_id)
			 WHERE e.subject = $1 AND n.channel = 'email' AND n.state = 'sent' AND n.attempts = 1`,
			fx.Reference).Scan(&sent)
		return sent == 1, err
	})
	if got := readJSONCount(t, a.store,
		`SELECT count(*) FROM owner_notice n JOIN domain_events_outbox e USING (event_id)
		 WHERE e.subject = $1 AND n.channel = 'letter' AND n.state = 'pending' AND n.attempts = 0`,
		fx.Reference); got != 1 {
		t.Fatalf("pending letter owner notices = %d, want 1", got)
	}
}
