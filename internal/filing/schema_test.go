package filing_test

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

// TestFilingStartsWithOnlyItsOwnSchema proves Filing can start and run its
// smoke path against a database with no registry schema at all. It keeps the
// shared core tables and its own Filing schema, so any hidden dependence on a
// registry table fails loudly.
func TestFilingStartsWithOnlyItsOwnSchema(t *testing.T) {
	t.Parallel()
	base := storetest.URL(t)
	registry, err := store.New(t.Context(), base)
	if err != nil {
		t.Fatalf("open registry store: %v", err)
	}
	if err := registry.Init(t.Context()); err != nil {
		registry.Close()
		t.Fatalf("apply registry migrations: %v", err)
	}
	registry.Close()

	// Filing's first migration revokes grants from schema registry, so the
	// migration set is applied while the registry schema still exists. The
	// module itself then starts against the database after registry is gone.
	seed, err := openFilingOnlyStore(t, base)
	if err != nil {
		t.Fatalf("open Filing store for migrations: %v", err)
	}
	if err := seed.Init(t.Context()); err != nil {
		seed.Close()
		t.Fatalf("apply Filing migrations: %v", err)
	}
	seed.Close()

	admin, err := pgx.Connect(t.Context(), base)
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	t.Cleanup(func() { _ = admin.Close(t.Context()) })
	if _, err := admin.Exec(t.Context(), "DROP SCHEMA registry CASCADE"); err != nil {
		t.Fatalf("drop registry schema: %v", err)
	}
	var registryPresent bool
	if err := admin.QueryRow(t.Context(),
		`SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'registry')`,
	).Scan(&registryPresent); err != nil {
		t.Fatalf("check registry schema: %v", err)
	}
	if registryPresent {
		t.Fatal("registry schema survived drop")
	}

	st, err := openFilingOnlyStore(t, base)
	if err != nil {
		t.Fatalf("open Filing store without registry schema: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.Init(t.Context()); err != nil {
		t.Fatalf("start Filing store without registry schema: %v", err)
	}

	pack := f1dReferencePack(t)
	c := clock.NewFixedClock(inboxInstant)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		"typereg-filing-only": {snapshot: monthlySnapshot("typereg-filing-only")},
	}}
	projector := filing.NewViewProjector(reader, c, pack)
	inbox := filing.NewInbox(st, c, filing.WithInboxApply(projector.Apply))
	receiver := filing.NewViewReceiver(inbox)
	if err := receiver.Receive(t.Context(), filing.Destination,
		viewStartEvent(t, "evt-filing-only", "typereg-filing-only")); err != nil {
		t.Fatalf("Filing inbox smoke path: %v", err)
	}

	var viewState string
	var obligations int
	if err := st.QueryRow(t.Context(),
		`SELECT (SELECT view_state FROM registration_view WHERE registration_reference = $1),
		        (SELECT count(*) FROM obligation WHERE registration_reference = $1)`,
		"typereg-filing-only").Scan(&viewState, &obligations); err != nil {
		t.Fatalf("read Filing smoke state: %v", err)
	}
	if viewState != filing.ViewReady || obligations == 0 {
		t.Fatalf("Filing smoke state = view %q, %d obligations; want ready with derived obligations",
			viewState, obligations)
	}
	if err := filing.NewDaily(st, pack, c).RunScheduledDaily(t.Context(), ""); err != nil {
		t.Fatalf("Filing daily smoke path without registry schema: %v", err)
	}
}

func openFilingOnlyStore(t *testing.T, base string) (*store.Store, error) {
	t.Helper()
	return store.New(t.Context(), base,
		store.WithSchema(filing.Schema),
		store.WithRuntimeRole(filing.RuntimeRole),
		store.WithVersionTable(filing.VersionTable),
		store.WithMigrations(filing.Migrations()),
		store.WithFilingSchemaBootstrap(),
	)
}
