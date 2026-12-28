package storetest

import (
	"context"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

func testSlotPool(t *testing.T) (*slotPool, *slot) {
	t.Helper()
	p := poolFor(baseURL(t), registryOnly, "pool-test")
	s, err := p.get(t.Context())
	if err != nil {
		t.Fatalf("get pooled slot: %v", err)
	}
	t.Cleanup(func() {
		_ = p.destroySlot(context.Background(), s)
	})
	return p, s
}

func TestPooledSlotResetsRowsSeedsAndSequences(t *testing.T) {
	t.Parallel()
	p, s := testSlotPool(t)
	conn, err := pgx.Connect(t.Context(), s.url)
	if err != nil {
		t.Fatalf("connect slot: %v", err)
	}
	if _, err := conn.Exec(t.Context(),
		"INSERT INTO registry.technical_write_probe (note) VALUES ('reuse probe')"); err != nil {
		t.Fatalf("insert probe: %v", err)
	}
	if _, err := conn.Exec(t.Context(),
		"SELECT setval('registry.technical_write_probe_id_seq', 42, true)"); err != nil {
		t.Fatalf("advance sequence: %v", err)
	}
	if _, err := conn.Exec(t.Context(), "DELETE FROM registry.daily_run_state"); err != nil {
		t.Fatalf("delete seeded row: %v", err)
	}
	if err := conn.Close(t.Context()); err != nil {
		t.Fatalf("close slot connection: %v", err)
	}
	if err := p.prepare(t.Context(), s); err != nil {
		t.Fatalf("prepare reused slot: %v", err)
	}
	conn, err = pgx.Connect(t.Context(), s.url)
	if err != nil {
		t.Fatalf("reconnect slot: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var probes, daily int
	var last int64
	var called bool
	if err := conn.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM registry.technical_write_probe),
		        (SELECT count(*) FROM registry.daily_run_state)`).Scan(&probes, &daily); err != nil {
		t.Fatalf("read slot rows: %v", err)
	}
	if err := conn.QueryRow(t.Context(),
		"SELECT last_value, is_called FROM registry.technical_write_probe_id_seq").Scan(&last, &called); err != nil {
		t.Fatalf("read sequence: %v", err)
	}
	if probes != 0 || daily != 1 {
		t.Fatalf("reset rows = probe %d daily %d, want 0 and 1", probes, daily)
	}
	if last != 1 || called {
		t.Fatalf("reset sequence = %d called=%v, want 1 false", last, called)
	}
}

func TestPooledSlotRebuildsAfterSchemaChange(t *testing.T) {
	t.Parallel()
	p, s := testSlotPool(t)
	st, err := store.New(t.Context(), s.url, store.WithoutRuntimeRole())
	if err != nil {
		t.Fatalf("open cached store: %v", err)
	}
	if !cachedStoreUsable(t.Context(), st) {
		t.Fatal("fresh cached store should be usable")
	}
	s.cached = st
	conn, err := pgx.Connect(t.Context(), s.url)
	if err != nil {
		t.Fatalf("connect slot: %v", err)
	}
	if _, err := conn.Exec(t.Context(),
		"ALTER TABLE registry.technical_write_probe ADD COLUMN probe integer"); err != nil {
		t.Fatalf("alter slot schema: %v", err)
	}
	if err := conn.Close(t.Context()); err != nil {
		t.Fatalf("close slot connection: %v", err)
	}
	if err := p.prepare(t.Context(), s); err == nil {
		t.Fatal("prepare after DDL = nil, want schema changed error")
	}
	if err := p.rebuild(t.Context(), s); err != nil {
		t.Fatalf("rebuild slot: %v", err)
	}
	if s.cached != nil {
		t.Fatal("rebuild kept cached store")
	}
	conn, err = pgx.Connect(t.Context(), s.url)
	if err != nil {
		t.Fatalf("connect rebuilt slot: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var column bool
	if err := conn.QueryRow(t.Context(), `
		SELECT EXISTS (
			SELECT 1 FROM pg_attribute
			WHERE attrelid = 'registry.technical_write_probe'::regclass
			  AND attname = 'probe' AND NOT attisdropped)`).Scan(&column); err != nil {
		t.Fatalf("check rebuilt column: %v", err)
	}
	if column {
		t.Fatal("rebuilt slot kept the added column")
	}
}

func TestCachedStoreClosedIsNotReused(t *testing.T) {
	t.Parallel()
	_, s := testSlotPool(t)
	st, err := store.New(t.Context(), s.url, store.WithoutRuntimeRole())
	if err != nil {
		t.Fatalf("open cached store: %v", err)
	}
	st.Close()
	if cachedStoreUsable(t.Context(), st) {
		t.Fatal("closed cached store reported usable")
	}
	s.cached = st
}

func TestPoolWaitForClosedSessions(t *testing.T) {
	t.Parallel()
	_, s := testSlotPool(t)
	conn, err := pgx.Connect(t.Context(), s.url)
	if err != nil {
		t.Fatalf("connect slot: %v", err)
	}
	go func() {
		time.Sleep(5 * time.Millisecond)
		_ = conn.Close(context.Background())
	}()
	if err := waitForClosedSessions(t.Context(), s.reset); err != nil {
		t.Fatalf("wait for closing session: %v", err)
	}
	blocked, err := pgx.Connect(t.Context(), s.url)
	if err != nil {
		t.Fatalf("connect blocking slot session: %v", err)
	}
	defer func() { _ = blocked.Close(context.Background()) }()
	if err := waitForClosedSessions(t.Context(), s.reset); err == nil {
		t.Fatal("wait with open session = nil, want timeout error")
	}
}

func TestCleanupPoolDatabasesDropsOnlyUnlockedSlots(t *testing.T) {
	t.Parallel()
	base := baseURL(t)
	ctx := t.Context()
	kconn, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("connect cleanup connection: %v", err)
	}
	defer func() { _ = kconn.Close(context.Background()) }()
	k := &keeper{conn: kconn, eligible: true}
	stale := poolPrefix + "stale_" + randomSuffix()
	live := poolPrefix + "live_" + randomSuffix()
	for _, name := range []string{stale, live} {
		if err := CreateDatabase(ctx, base, name, "", 0); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		t.Cleanup(func() {
			_ = DropDatabase(context.Background(), base, name, true, 30*time.Second)
		})
	}
	owner, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("connect lock owner: %v", err)
	}
	defer func() { _ = owner.Close(context.Background()) }()
	if _, err := owner.Exec(ctx, "SELECT pg_advisory_lock($1)", slotLockKey(live)); err != nil {
		t.Fatalf("lock live slot: %v", err)
	}
	if err := cleanupPoolDatabases(ctx, base, k); err != nil {
		t.Fatalf("cleanup pool databases: %v", err)
	}
	var staleExists, liveExists bool
	if err := owner.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1),
		        EXISTS (SELECT 1 FROM pg_database WHERE datname = $2)`,
		stale, live).Scan(&staleExists, &liveExists); err != nil {
		t.Fatalf("check cleanup result: %v", err)
	}
	if staleExists || !liveExists {
		t.Fatalf("cleanup left stale=%v live=%v, want false and true", staleExists, liveExists)
	}
}

func TestPooledSlotRejectsGooseChangeAndMissingReset(t *testing.T) {
	t.Parallel()
	p, s := testSlotPool(t)
	if err := p.prepare(t.Context(), &slot{}); err == nil {
		t.Fatal("prepare without reset connection = nil, want error")
	}
	conn, err := pgx.Connect(t.Context(), s.url)
	if err != nil {
		t.Fatalf("connect slot: %v", err)
	}
	if _, err := conn.Exec(t.Context(),
		"UPDATE registry.goose_db_version SET is_applied = is_applied WHERE version_id = (SELECT min(version_id) FROM registry.goose_db_version)"); err != nil {
		t.Fatalf("touch goose version table: %v", err)
	}
	if err := conn.Close(t.Context()); err != nil {
		t.Fatalf("close slot connection: %v", err)
	}
	if err := p.prepare(t.Context(), s); err == nil {
		t.Fatal("prepare after goose change = nil, want error")
	}
	closed, err := pgx.Connect(t.Context(), s.url)
	if err != nil {
		t.Fatalf("connect closed test session: %v", err)
	}
	if err := closed.Close(t.Context()); err != nil {
		t.Fatalf("close test session: %v", err)
	}
	bad := &slot{reset: closed, meta: s.meta, marker: s.marker, stats: s.stats}
	if err := p.prepare(t.Context(), bad); err == nil {
		t.Fatal("prepare on closed reset connection = nil, want error")
	}
}

func TestPooledSlotReopensClosedCachedStore(t *testing.T) {
	t.Parallel()
	p, s := testSlotPool(t)
	st, err := store.New(t.Context(), s.url, store.WithoutRuntimeRole())
	if err != nil {
		t.Fatalf("open cached store: %v", err)
	}
	st.Close()
	s.cached = st
	if err := reuseSlot(t.Context(), p, s, []store.Option{store.WithoutRuntimeRole()}); err != nil {
		t.Fatalf("reuse slot with closed store: %v", err)
	}
	if s.cached == nil || s.cached == st {
		t.Fatal("reuse did not replace the closed cached store")
	}
	if !cachedStoreUsable(t.Context(), s.cached) {
		t.Fatal("replacement cached store is not usable")
	}
}

func TestPooledSlotUnreachableBase(t *testing.T) {
	t.Parallel()
	p := &slotPool{base: "postgres://nobody@127.0.0.1:1/nope?sslmode=disable", scope: registryOnly}
	if _, err := p.get(t.Context()); err == nil {
		t.Fatal("get on unreachable base = nil, want error")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, baseURL(t))
	if err != nil {
		t.Fatalf("connect base: %v", err)
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatalf("close base connection: %v", err)
	}
	if _, err := captureGuardMeta(ctx, conn); err == nil {
		t.Fatal("captureGuardMeta on closed connection = nil, want error")
	}
	if err := captureSlotTable(ctx, conn, &guardMeta{}, slotTable{ident: `"registry"."taxpayer"`}); err == nil {
		t.Fatal("captureSlotTable on closed connection = nil, want error")
	}
	if _, err := readStats(ctx, conn); err == nil {
		t.Fatal("readStats on closed connection = nil, want error")
	}
	if err := captureSlotSequences(ctx, conn, &guardMeta{}); err == nil {
		t.Fatal("captureSlotSequences on closed connection = nil, want error")
	}
}

func TestPoolErrorPathsClosedConnection(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	closed, err := pgx.Connect(ctx, baseURL(t))
	if err != nil {
		t.Fatalf("connect base: %v", err)
	}
	if err := closed.Close(ctx); err != nil {
		t.Fatalf("close base connection: %v", err)
	}
	meta := &guardMeta{
		seqByTable: map[string][]string{},
		seqUnowned: []string{"SELECT setval('registry.daily_run_state', 1, false)"},
	}
	s := &slot{reset: closed, meta: meta}
	if err := resetDirtyTables(ctx, s, []string{`"registry"."taxpayer"`}); err == nil {
		t.Fatal("resetDirtyTables on closed connection = nil, want error")
	}
	if err := restoreSeedTable(ctx, closed, `"registry"."taxpayer"`, []byte("x\n")); err == nil {
		t.Fatal("restoreSeedTable on closed connection = nil, want error")
	}
	if err := resetChangedSequences(ctx, s, []string{`"registry"."taxpayer"`}); err == nil {
		t.Fatal("resetChangedSequences on closed connection = nil, want error")
	}
	if err := refreshStats(ctx, s); err == nil {
		t.Fatal("refreshStats on closed connection = nil, want error")
	}
	if err := setupGuard(ctx, closed); err == nil {
		t.Fatal("setupGuard on closed connection = nil, want error")
	}
	bad := &slotPool{base: "://bad", scope: registryOnly, variant: "bad"}
	if err := bad.destroySlot(ctx, &slot{name: "x"}); err == nil {
		t.Fatal("destroySlot with malformed base = nil, want error")
	}
}

func TestPoolRejectsNonSuperuser(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := baseURL(t)
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	role := "pool_nonsuper_" + randomSuffix()
	if _, err := admin.Exec(ctx, "CREATE ROLE "+role+" LOGIN"); err != nil {
		t.Fatalf("create non-superuser role: %v", err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP ROLE IF EXISTS "+role)
	})
	parsed, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parse base url: %v", err)
	}
	parsed.User = url.User(role)
	k, err := keeperFor(ctx, parsed.String())
	if err != nil {
		t.Fatalf("keeperFor non-superuser: %v", err)
	}
	if k.eligible {
		t.Fatal("non-superuser keeper reported eligible")
	}
	t.Cleanup(func() { _ = k.conn.Close(context.Background()) })
	p := &slotPool{base: parsed.String(), scope: registryOnly}
	if _, err := p.get(ctx); !errors.Is(err, errNoPool) {
		t.Fatalf("get as non-superuser = %v, want errNoPool", err)
	}
}
