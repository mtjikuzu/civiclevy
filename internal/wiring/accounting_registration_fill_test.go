package wiring

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func TestAccountingFillFromRegistry(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, registry, _, ledger := openAccountingModuleStores(t)
	stores := &Stores{Registry: registry, Accounting: ledger}
	c := clock.NewFixedClock(filingInboxInstant)
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	// Registry-only deployments have no Accounting worker.
	RunAccountingRegistrationFill(ctx, &Stores{Registry: registry}, pack, c, slog.New(slog.DiscardHandler))
	checkFillShutdown(t, ledger, pack, c)
	seedSnapshotRegistrations(t, registry)
	// The interrupted startup left buffering active. Replay must preserve
	// activation's account opening even when its snapshot was already paged.
	svc := registration.NewService(registry, pack, nil, nil, nil, c)
	dest := accountingRegistrationView(ledger, svc, pack)
	event := outbox.NewEvent(outbox.Transition{
		Subject: "reg-1", Action: registration.ActionTypeRegistrationActivated,
		PreviousState: "approved", NextState: "active", Revision: 1, Time: c.Now(),
	}, 1)
	if err := dest.Sender.Send(ctx, dest.ID, event); err != nil {
		t.Fatal(err)
	}
	checkActivationAccounts(t, ledger, 0)
	done, err := fillAccountingRegistrations(ctx, stores, pack, c)
	if err != nil || !done {
		t.Fatalf("fill completed = %t, %v", done, err)
	}
	RunAccountingRegistrationFill(ctx, stores, pack, c, slog.New(slog.DiscardHandler))
	checkActivationAccounts(t, ledger, 1)
	var count, matching int
	err = ledger.QueryRow(ctx, `SELECT count(*), count(*) FILTER (
		WHERE registration_reference='reg-' || registry_revision
		  AND taxpayer_reference='client-' || registry_revision
		  AND office='A' AND tax_type='vat' AND tax_type_status='active')
		FROM registration_view`).Scan(&count, &matching)
	if err != nil || count != 500 || matching != count {
		t.Fatalf("registration rows / matching registry revisions = %d/%d, %v", count, matching, err)
	}
}

func checkActivationAccounts(t *testing.T, ledger *store.Store, want int) {
	t.Helper()
	var count int
	err := ledger.QueryRow(t.Context(), `SELECT count(*) FROM taxpayer_account
        WHERE registration_reference='reg-1' AND taxpayer_reference='client-1' AND tax_type='vat'`).Scan(&count)
	if err != nil || count != want {
		t.Fatalf("activation accounts = %d, %v, want %d", count, err, want)
	}
}

// A worker without registry access must leave the fill resumable. Cancel
// on its first error so the test exercises shutdown during the retry delay.
func checkFillShutdown(t *testing.T, ledger *store.Store, pack *countrypack.Pack, c clock.Clock) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, attr slog.Attr) slog.Attr {
			if attr.Key == "error" {
				cancel()
			}
			return attr
		},
	}))
	RunAccountingRegistrationFill(ctx, &Stores{Registry: ledger, Accounting: ledger}, pack, c, logger)
	if ctx.Err() == nil || !strings.Contains(logs.String(), "accounting registration fill failed") {
		t.Fatalf("expected failure without registry access, got %s", logs.String())
	}
}

func seedSnapshotRegistrations(t *testing.T, registry *store.Store) {
	t.Helper()
	for _, query := range []string{
		`INSERT INTO party_application
		 (reference, kind, purpose, state, owner, source, maker, office, pack_version, revision, created_at, updated_at, lineage)
		 SELECT 'app-'||n, 'individual', 'full', 'draft', 'owner', 'self_service', 'owner', 'A', 'EXAMPLE-1', 1,
				$1, $1, 'app-'||n FROM generate_series(1,500) n`,
		`INSERT INTO party (reference, application, kind, owner, office, pack_version, revision, display_name, created_at, updated_at)
		 SELECT 'party-'||n, 'app-'||n, 'individual', 'owner', 'A', 'EXAMPLE-1', 1, 'Example', $1, $1
		 FROM generate_series(1,500) n`,
		`INSERT INTO taxpayer (reference, party, tin, registered_on, status, created_at)
		 SELECT 'client-'||n, 'party-'||n, lpad(n::text,9,'0'), '2026-12-15', 'active', $1 FROM generate_series(1,500) n`,
		`INSERT INTO type_registration
		 (reference, taxpayer, type, state, requested_start, requester, requested_at, pack_version, revision, effective_start, created_at, updated_at)
		 SELECT 'reg-'||n, 'client-'||n, 'vat', 'active', '2026-12-15', 'owner', $1, 'EXAMPLE-1', n, '2026-12-15', $1, $1
		 FROM generate_series(1,500) n`,
	} {
		if _, err := registry.Exec(t.Context(), query, filingInboxInstant); err != nil {
			t.Fatal(err)
		}
	}
	_, err := registry.Exec(t.Context(), `INSERT INTO history_record
		(target, target_revision, action, actor, office, recorded_at, outcome, next_state, purpose, channel, correlation_reference)
		SELECT reference, revision, $1, 'officer', 'A', $2, 'success', 'active', 'tax_type_registration', 'staff', reference
		FROM type_registration`, registration.ActionTypeRegistrationActivated, filingInboxInstant)
	if err != nil {
		t.Fatal(err)
	}
}
