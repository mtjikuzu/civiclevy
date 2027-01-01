package storetest

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

func registerPool(t *testing.T, scope templateScope, variant string, p *slotPool) {
	t.Helper()
	key := fmt.Sprintf("%s|%d|%s", baseURL(t), scope, variant)
	slotPoolsMu.Lock()
	slotPools[key] = p
	slotPoolsMu.Unlock()
	t.Cleanup(func() {
		slotPoolsMu.Lock()
		delete(slotPools, key)
		slotPoolsMu.Unlock()
	})
}

func baseWithParam(t *testing.T, key, value string) string {
	t.Helper()
	u, err := url.Parse(baseURL(t))
	if err != nil {
		t.Fatalf("parse base url: %v", err)
	}
	q := u.Query()
	q.Set(key, value)
	u.RawQuery = q.Encode()
	return u.String()
}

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
	if err := p.prepare(t.Context(), s, nil); err != nil {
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

func testConnectionURL(t *testing.T, slotURL, appName string) string {
	t.Helper()
	u, err := url.Parse(slotURL)
	if err != nil {
		t.Fatalf("parse slot url: %v", err)
	}
	q := u.Query()
	q.Set("application_name", appName)
	u.RawQuery = q.Encode()
	return u.String()
}

func closeAfter(delay time.Duration, closeFn func()) <-chan struct{} {
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		time.Sleep(delay)
		closeFn()
	}()
	return closed
}

func requireProbeRows(t *testing.T, databaseURL string, want int) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), databaseURL)
	if err != nil {
		t.Fatalf("connect probe reader: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var got int
	if err := conn.QueryRow(t.Context(),
		"SELECT count(*) FROM registry.technical_write_probe").Scan(&got); err != nil {
		t.Fatalf("read probes: %v", err)
	}
	if got != want {
		t.Fatalf("probe rows = %d, want %d", got, want)
	}
}

func TestPoolWaitsForClosingTestSessionBeforeReset(t *testing.T) {
	t.Parallel()
	p, s := testSlotPool(t)
	if err := p.prepare(t.Context(), s, nil); err != nil {
		t.Fatalf("prepare fresh slot: %v", err)
	}
	conn, err := pgx.Connect(t.Context(), testConnectionURL(t, s.url, pooledTestApplicationName))
	if err != nil {
		t.Fatalf("connect test session: %v", err)
	}
	if _, err := conn.Exec(t.Context(),
		"INSERT INTO registry.technical_write_probe (note) VALUES ('pending stats probe')"); err != nil {
		t.Fatalf("insert probe: %v", err)
	}
	closed := closeAfter(30*time.Millisecond, func() { _ = conn.Close(context.Background()) })
	err = p.prepare(t.Context(), s, nil)
	<-closed
	if err != nil {
		t.Fatalf("prepare slot with closing test session: %v", err)
	}
	requireProbeRows(t, s.url, 0)
}

func TestPoolCachedStoreWaitsForWorkerSessionBeforeReset(t *testing.T) {
	t.Parallel()
	p, s := testSlotPool(t)
	st, err := store.New(t.Context(), s.url, store.WithoutRuntimeRole())
	if err != nil {
		t.Fatalf("open cached store: %v", err)
	}
	s.cached = st
	if err := p.prepare(t.Context(), s, nil); err != nil {
		t.Fatalf("prepare fresh cached slot: %v", err)
	}
	workers, err := st.WorkerPool(context.Background(), 1)
	if err != nil {
		t.Fatalf("open worker pool: %v", err)
	}
	if _, err := workers.Exec(t.Context(),
		"INSERT INTO registry.technical_write_probe (note) VALUES ('worker stats probe')"); err != nil {
		t.Fatalf("insert worker probe: %v", err)
	}
	closed := closeAfter(30*time.Millisecond, workers.Close)
	err = reuseSlot(t.Context(), p, s, []store.Option{store.WithoutRuntimeRole()})
	<-closed
	if err != nil {
		t.Fatalf("reuse cached slot with closing worker session: %v", err)
	}
	requireProbeRows(t, s.url, 0)
}

func TestPoolWaitsForUnflushedSameAppSessionBeforeReset(t *testing.T) {
	t.Parallel()
	p, s := testSlotPool(t)
	st, err := store.New(t.Context(), s.url, store.WithoutRuntimeRole())
	if err != nil {
		t.Fatalf("open cached store: %v", err)
	}
	s.cached = st
	if err := reuseSlot(t.Context(), p, s, []store.Option{store.WithoutRuntimeRole()}); err != nil {
		t.Fatalf("prepare fresh cached slot: %v", err)
	}
	conn, err := pgx.Connect(t.Context(), testConnectionURL(t, s.url, pooledTestApplicationName))
	if err != nil {
		t.Fatalf("connect orphaned slot session: %v", err)
	}
	if _, err := conn.Exec(t.Context(),
		"INSERT INTO registry.technical_write_probe (note) VALUES ('orphan stats probe')"); err != nil {
		t.Fatalf("insert orphan probe: %v", err)
	}
	closed := closeAfter(30*time.Millisecond, func() { _ = conn.Close(context.Background()) })
	err = reuseSlot(t.Context(), p, s, []store.Option{store.WithoutRuntimeRole()})
	<-closed
	if err != nil {
		t.Fatalf("reuse cached slot with orphaned same-app session: %v", err)
	}
	requireProbeRows(t, s.url, 0)
}

func TestPooledSlotRebuildsAfterSchemaChange(t *testing.T) {
	t.Parallel()
	p, s := testSlotPool(t)
	st, err := store.New(t.Context(), s.url, store.WithoutRuntimeRole())
	if err != nil {
		t.Fatalf("open cached store: %v", err)
	}
	if _, ok := cachedStoreUsable(t.Context(), st); !ok {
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
	if err := p.prepare(t.Context(), s, nil); err == nil {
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
	if _, ok := cachedStoreUsable(t.Context(), st); ok {
		t.Fatal("closed cached store reported usable")
	}
	s.cached = st
}

func TestPoolWaitForClosedSessions(t *testing.T) {
	t.Parallel()
	p, s := testSlotPool(t)
	conn, err := pgx.Connect(t.Context(), s.url)
	if err != nil {
		t.Fatalf("connect slot: %v", err)
	}
	go func() {
		time.Sleep(5 * time.Millisecond)
		_ = conn.Close(context.Background())
	}()
	if err := waitForClosedSessions(t.Context(), s.reset, nil); err != nil {
		t.Fatalf("wait for closing session: %v", err)
	}
	blocked, err := pgx.Connect(t.Context(), s.url)
	if err != nil {
		t.Fatalf("connect blocking slot session: %v", err)
	}
	defer func() { _ = blocked.Close(context.Background()) }()
	if err := waitForClosedSessions(t.Context(), s.reset, nil); err == nil {
		t.Fatal("wait with open session = nil, want timeout error")
	}
	if err := p.prepare(t.Context(), s, nil); err == nil {
		t.Fatal("prepare with open session = nil, want timeout error")
	}
	if err := blocked.Close(t.Context()); err != nil {
		t.Fatalf("close blocking session: %v", err)
	}
	ignored, err := pgx.Connect(t.Context(), testConnectionURL(t, s.url, pooledTestApplicationName))
	if err != nil {
		t.Fatalf("connect ignored slot session: %v", err)
	}
	defer func() { _ = ignored.Close(context.Background()) }()
	if err := waitForClosedSessions(t.Context(), s.reset, nil); err == nil {
		t.Fatal("wait with cached-app session = nil, want timeout error")
	}
	var pid int32
	if err := ignored.QueryRow(t.Context(), "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatalf("read ignored session pid: %v", err)
	}
	if err := waitForClosedSessions(t.Context(), s.reset, []int32{pid}); err != nil {
		t.Fatalf("wait ignoring flushed session pid: %v", err)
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
	owner, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("connect lock owner: %v", err)
	}
	defer func() { _ = owner.Close(context.Background()) }()
	// A live slot holds its advisory lock before its database exists, so no
	// concurrent cleanup can claim it during the creation window.
	if _, err := owner.Exec(ctx, "SELECT pg_advisory_lock($1)", slotLockKey(live)); err != nil {
		t.Fatalf("lock live slot: %v", err)
	}
	for _, name := range []string{stale, live} {
		if err := CreateDatabase(ctx, base, name, "", 0); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		t.Cleanup(func() {
			_ = DropDatabase(context.Background(), base, name, true, 30*time.Second)
		})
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

func TestCleanupPoolDatabasesSerializesConcurrentCleaners(t *testing.T) {
	t.Parallel()
	base := baseURL(t)
	ctx := t.Context()
	kconn, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("connect cleanup connection: %v", err)
	}
	defer func() { _ = kconn.Close(context.Background()) }()
	k := &keeper{conn: kconn, eligible: true}
	other, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("connect concurrent cleaner: %v", err)
	}
	defer func() { _ = other.Close(context.Background()) }()
	if _, err := other.Exec(ctx, "SELECT pg_advisory_lock($1)", cleanupLockKey()); err != nil {
		t.Fatalf("hold cleanup lock: %v", err)
	}
	name := poolPrefix + "serial_" + randomSuffix()
	if err := CreateDatabase(ctx, base, name, "", 0); err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	t.Cleanup(func() {
		_ = DropDatabase(context.Background(), base, name, true, 30*time.Second)
	})
	blocked, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if err := cleanupPoolDatabases(blocked, base, k); err == nil {
		t.Fatal("cleanup while another cleaner holds the lock = nil, want error")
	}
	if exists, err := databaseExists(ctx, base, name); err != nil || !exists {
		t.Fatalf("database while cleanup blocked: exists=%v err=%v", exists, err)
	}
	if _, err := other.Exec(ctx, "SELECT pg_advisory_unlock($1)", cleanupLockKey()); err != nil {
		t.Fatalf("release cleanup lock: %v", err)
	}
	retryConn, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("connect cleanup retry: %v", err)
	}
	defer func() { _ = retryConn.Close(context.Background()) }()
	if err := cleanupPoolDatabases(ctx, base, &keeper{conn: retryConn, eligible: true}); err != nil {
		t.Fatalf("cleanup after lock release: %v", err)
	}
	if exists, err := databaseExists(ctx, base, name); err != nil || exists {
		t.Fatalf("database after cleanup: exists=%v err=%v", exists, err)
	}
}

func TestPooledSlotRejectsGooseChangeAndMissingReset(t *testing.T) {
	t.Parallel()
	p, s := testSlotPool(t)
	if err := p.prepare(t.Context(), &slot{}, nil); err == nil {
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
	if err := p.prepare(t.Context(), s, nil); err == nil {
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
	if err := p.prepare(t.Context(), bad, nil); err == nil {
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
	if _, ok := cachedStoreUsable(t.Context(), s.cached); !ok {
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

func TestPoolAcquireSlotErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		variant string
		free    []*slot
	}{
		{"acquire-no-free-" + randomSuffix(), nil},
		{"acquire-free-" + randomSuffix(), []*slot{{name: "broken"}}},
	}
	for _, tc := range cases {
		p := &slotPool{base: "://bad", scope: registryOnly, variant: tc.variant, free: tc.free}
		registerPool(t, registryOnly, tc.variant, p)
		if _, err := acquireSlot(t, registryOnly, tc.variant); err == nil {
			t.Fatalf("%s: acquireSlot error = nil, want error", tc.variant)
		}
	}
}

func TestPoolSetupStoreStoreError(t *testing.T) {
	t.Parallel()
	base := baseURL(t)
	scope := templateScope(99)
	pool := poolFor(base, scope, "default")
	pool.next = 900000
	t.Cleanup(func() {
		pool.mu.Lock()
		free := pool.free
		pool.free = nil
		pool.mu.Unlock()
		for _, s := range free {
			_ = pool.destroySlot(context.Background(), s)
		}
	})
	if _, err := scope.setupStore(t, false, store.WithMigrations(fstest.MapFS{})); err == nil {
		t.Fatal("setupStore with empty migrations = nil, want error")
	}
}

func TestPoolCreateDuplicateDatabaseCleansUp(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := baseURL(t)
	k, err := keeperFor(ctx, base)
	if err != nil {
		t.Fatalf("keeper: %v", err)
	}
	p := &slotPool{base: base, scope: registryOnly, variant: "duplicate-" + randomSuffix()}
	name := fmt.Sprintf("%s%s%s%d_%s", poolPrefix, p.scopeCode(), p.variantCode(), 0, processToken)
	if err := k.lock(ctx, name); err != nil {
		t.Fatalf("lock duplicate slot: %v", err)
	}
	if err := CreateDatabase(ctx, base, name, "", 0); err != nil {
		t.Fatalf("create duplicate slot database: %v", err)
	}
	t.Cleanup(func() {
		_ = DropDatabase(context.Background(), base, name, true, 30*time.Second)
	})
	if _, err := p.get(ctx); err == nil {
		t.Fatal("get with pre-existing slot database = nil, want error")
	}
	conn, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("connect base for duplicate check: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var exists bool
	if err := conn.QueryRow(ctx,
		"SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", name).Scan(&exists); err != nil {
		t.Fatalf("check duplicate slot database: %v", err)
	}
	if exists {
		t.Fatal("duplicate slot database was not dropped")
	}
}

func TestPoolCreateTemplateAndLockErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	templateBase := baseWithParam(t, "application_name", "tplfail_"+randomSuffix())
	tk, err := keeperFor(ctx, templateBase)
	if err != nil {
		t.Fatalf("template keeper: %v", err)
	}
	t.Cleanup(func() {
		_ = tk.conn.Close(context.Background())
		keepersMu.Lock()
		delete(keepers, templateBase)
		keepersMu.Unlock()
	})
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	tp := &slotPool{base: templateBase, scope: registryOnly, variant: "tpl-" + randomSuffix()}
	if _, err := tp.get(canceled); err == nil {
		t.Fatal("get with canceled template lookup = nil, want error")
	}

	lockBase := baseWithParam(t, "application_name", "lockfail_"+randomSuffix())
	lk, err := keeperFor(ctx, lockBase)
	if err != nil {
		t.Fatalf("lock keeper: %v", err)
	}
	if err := lk.conn.Close(ctx); err != nil {
		t.Fatalf("close lock keeper connection: %v", err)
	}
	t.Cleanup(func() {
		keepersMu.Lock()
		delete(keepers, lockBase)
		keepersMu.Unlock()
	})
	lp := &slotPool{base: lockBase, scope: registryOnly, variant: "lock-" + randomSuffix()}
	if _, err := lp.get(ctx); err == nil {
		t.Fatal("get with closed keeper connection = nil, want error")
	}
}

func TestPoolInitSlotConfigurationError(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := baseURL(t)
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	role := "pool_createdb_" + randomSuffix()
	if _, err := admin.Exec(ctx, "CREATE ROLE "+role+" LOGIN CREATEDB"); err != nil {
		t.Fatalf("create createdb role: %v", err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP ROLE IF EXISTS "+role)
	})
	parsed, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parse base url: %v", err)
	}
	parsed.User = url.User(role)
	name := "pool_configure_" + randomSuffix()
	t.Cleanup(func() {
		_ = DropDatabase(context.Background(), base, name, true, 30*time.Second)
	})
	p := &slotPool{base: parsed.String(), scope: registryOnly}
	s := &slot{name: name}
	if err := p.initSlot(ctx, s); err == nil {
		t.Fatal("initSlot as non-superuser = nil, want configure error")
	}
	if s.reset != nil {
		t.Fatal("initSlot kept reset connection after configure error")
	}
}

func TestPoolInitSlotGuardError(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := baseURL(t)
	template := "pool_guard_tpl_" + randomSuffix()
	if err := CreateDatabase(ctx, base, template, "", 0); err != nil {
		t.Fatalf("create guard template: %v", err)
	}
	t.Cleanup(func() {
		_ = DropDatabase(context.Background(), base, template, true, 30*time.Second)
	})
	tplURL, err := DatabaseURL(base, template)
	if err != nil {
		t.Fatalf("template url: %v", err)
	}
	conn, err := pgx.Connect(ctx, tplURL)
	if err != nil {
		t.Fatalf("connect guard template: %v", err)
	}
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+guardSchema); err != nil {
		t.Fatalf("create guard schema: %v", err)
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatalf("close guard template: %v", err)
	}
	name := "pool_guard_" + randomSuffix()
	t.Cleanup(func() {
		_ = DropDatabase(context.Background(), base, name, true, 30*time.Second)
	})
	p := &slotPool{base: base, scope: registryOnly}
	s := &slot{name: name, template: template}
	if err := p.initSlot(ctx, s); err == nil {
		t.Fatal("initSlot with existing guard schema = nil, want error")
	}
	if s.reset != nil {
		t.Fatal("initSlot kept reset connection after guard error")
	}
}

func TestPoolPrepareReadOnlyDeleteError(t *testing.T) {
	t.Parallel()
	p, s := testSlotPool(t)
	if _, err := s.reset.Exec(t.Context(), "SET default_transaction_read_only = on"); err != nil {
		t.Fatalf("set read-only reset connection: %v", err)
	}
	stats, err := readStats(t.Context(), s.reset)
	if err != nil {
		t.Fatalf("read current stats: %v", err)
	}
	stats["registry.technical_write_probe"]--
	bad := &slot{reset: s.reset, meta: s.meta, marker: s.marker, stats: stats}
	if err := p.prepare(t.Context(), bad, nil); err == nil {
		t.Fatal("prepare with read-only reset connection = nil, want error")
	}
}

func TestPoolPrepareSequenceResetError(t *testing.T) {
	t.Parallel()
	p, s := testSlotPool(t)
	current, err := readStats(t.Context(), s.reset)
	if err != nil {
		t.Fatalf("read current stats: %v", err)
	}
	meta := &guardMeta{
		goose:      s.meta.goose,
		seed:       s.meta.seed,
		seqByTable: s.meta.seqByTable,
		seqUnowned: []string{"SELECT no_such_function()"},
	}
	bad := &slot{reset: s.reset, meta: meta, marker: s.marker, stats: current}
	if err := p.prepare(t.Context(), bad, nil); err == nil {
		t.Fatal("prepare with invalid sequence reset = nil, want error")
	}
}

func TestPoolResetDirtyTableSeedError(t *testing.T) {
	t.Parallel()
	_, s := testSlotPool(t)
	ident := `"registry"."technical_write_probe"`
	meta := &guardMeta{seed: map[string][]byte{ident: []byte("malformed row\n")}}
	bad := &slot{reset: s.reset, meta: meta}
	if err := resetDirtyTables(t.Context(), bad, []string{ident}); err == nil {
		t.Fatal("resetDirtyTables with malformed seed = nil, want error")
	}
}

type poolScanErrorRows struct{ pgx.Rows }

func (poolScanErrorRows) Scan(...any) error { return errors.New("scan failed") }

func TestPoolClosedConnectionAndDirtyTableErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	closed, err := pgx.Connect(ctx, baseURL(t))
	if err != nil {
		t.Fatalf("connect base: %v", err)
	}
	if err := closed.Close(ctx); err != nil {
		t.Fatalf("close base connection: %v", err)
	}
	if err := waitForClosedSessions(ctx, closed, nil); err == nil {
		t.Fatal("waitForClosedSessions on closed connection = nil, want error")
	}
	if err := cleanupPoolDatabases(ctx, baseURL(t), &keeper{conn: closed}); err == nil {
		t.Fatal("cleanupPoolDatabases on closed connection = nil, want error")
	}
	dirty, err := (&slot{stats: map[string]int64{}}).dirtyTables(map[string]int64{"nodot": 1})
	if err != nil || len(dirty) != 0 {
		t.Fatalf("dirtyTables for name without dot = %v, %v; want empty, nil", dirty, err)
	}
	if err := captureSequenceRow(poolScanErrorRows{}, &guardMeta{}); err == nil {
		t.Fatal("captureSequenceRow scan error = nil, want error")
	}
}

func TestCleanupPoolDatabasesDropError(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := baseURL(t)
	kconn, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("connect cleanup connection: %v", err)
	}
	defer func() { _ = kconn.Close(context.Background()) }()
	k := &keeper{conn: kconn, eligible: true}
	name := poolPrefix + "dropfail_" + randomSuffix()
	if err := k.lock(ctx, name); err != nil {
		t.Fatalf("lock drop-failure slot: %v", err)
	}
	if err := CreateDatabase(ctx, base, name, "", 0); err != nil {
		t.Fatalf("create drop-failure slot database: %v", err)
	}
	t.Cleanup(func() {
		_ = DropDatabase(context.Background(), base, name, true, 30*time.Second)
	})
	if err := cleanupPoolDatabases(ctx, "://bad", k); err == nil {
		t.Fatal("cleanupPoolDatabases with malformed base = nil, want error")
	}
	var exists bool
	if err := kconn.QueryRow(ctx,
		"SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", name).Scan(&exists); err != nil {
		t.Fatalf("check drop-failure slot database: %v", err)
	}
	if !exists {
		t.Fatal("cleanup dropped slot database despite malformed base")
	}
}

func TestPoolReleasesSurplusIdleBackendsAfterBurst(t *testing.T) {
	t.Parallel()
	p := &slotPool{base: baseURL(t), scope: registryOnly, variant: "idle-burst"}
	var slots []*slot
	for range 5 {
		s, err := p.get(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		slots = append(slots, s)
		t.Cleanup(func() { _ = p.destroySlot(context.Background(), s) })
	}
	for _, s := range slots {
		if err := p.release(s); err != nil {
			t.Fatal(err)
		}
	}
	if len(p.free) > 4 || slots[4].reset != nil {
		t.Fatalf("kept %d slots, excess reset connection open = %t", len(p.free), slots[4].reset != nil)
	}
}
