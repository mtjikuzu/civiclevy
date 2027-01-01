// Package storetest provisions fresh, uniquely named, migrated PostgreSQL
// databases for integration tests in any package. Each database is dropped in
// t.Cleanup, so callers can run with t.Parallel.
//
// Migrated databases are cloned from a shared template database instead of
// replaying every migration per test. Each template is named after the
// included migration digests, built once per migration set under a PostgreSQL
// advisory lock so concurrently running test binaries never race to build it,
// and kept between runs so later runs skip the build. A changed migration set
// gets a new template; obsolete civiclevy_test_template_* databases are
// harmless and may be dropped by hand.
package storetest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

// templatePrefix names the shared migrated template databases. It sits under
// the civiclevy_test_ namespace so it reads as test-owned.
const templatePrefix = "civiclevy_test_template_"

// fatalFormat is the common prefix for provisioning failures.
const fatalFormat = "storetest: %v"

// templateLockKey is the PostgreSQL advisory lock key that serialises template
// builds across every test binary sharing one server.
const templateLockKey int64 = 0x63697669636c6576 // "civiclev"

// New returns a Store connected to a fresh database with all migrations
// applied. The store is closed and the database dropped in t.Cleanup.
func New(t *testing.T) *store.Store {
	t.Helper()
	s, err := Setup(t)
	if err != nil {
		t.Fatalf(fatalFormat, err)
	}
	return s
}

// Setup provisions a fresh database holding the fully migrated schema,
// returning the ready store. The database is cloned from the shared migrated
// template, so every migration is already recorded and Init is not replayed
// per test. It returns an error instead of failing so callers can inspect
// failures.
func Setup(t *testing.T) (*store.Store, error) {
	t.Helper()
	return allModules.setupStore(t, false)
}

// NewAdmin returns the same fresh migrated database as New, but leaves the
// pool on the connection URL's session role so a test can deliberately run DDL
// or bypass the runtime role's privileges. Ordinary tests use New so their
// queries exercise the runtime role.
func NewAdmin(t *testing.T) *store.Store {
	t.Helper()
	s, err := SetupAdmin(t)
	if err != nil {
		t.Fatalf(fatalFormat, err)
	}
	return s
}

// SetupAdmin is the error-returning form of NewAdmin.
func SetupAdmin(t *testing.T) (*store.Store, error) {
	t.Helper()
	return allModules.setupStore(t, true, store.WithoutRuntimeRole())
}

// NewRegistry clones just the registry and core schemas for tests that use
// no other module's tables. As with New, each clone is private to the test.
func NewRegistry(t *testing.T, opts ...store.Option) *store.Store {
	t.Helper()
	var (
		s   *store.Store
		err error
	)
	if len(opts) == 0 {
		s, err = registryOnly.setupStore(t, false)
	} else {
		s, err = registryOnly.setup(t, opts...)
	}
	if err != nil {
		t.Fatalf(fatalFormat, err)
	}
	return s
}

// NewRegistryAdmin is NewRegistry without switching the pool to the runtime
// role, for tests that deliberately alter schema objects or bypass grants.
func NewRegistryAdmin(t *testing.T) *store.Store {
	t.Helper()
	s, err := registryOnly.setupStore(t, true, store.WithoutRuntimeRole())
	if err != nil {
		t.Fatalf(fatalFormat, err)
	}
	return s
}

func (scope templateScope) setup(t *testing.T, opts ...store.Option) (*store.Store, error) {
	t.Helper()
	u, err := scope.provisionMigrated(t, baseURL(t))
	if err != nil {
		return nil, err
	}
	s, err := store.New(context.Background(), u, opts...)
	if err != nil {
		return nil, err
	}
	t.Cleanup(s.Close)
	return s, nil
}

// MigratedURL returns a fresh clone with all module migrations applied.
// Use URL for tests that need a blank database.
func MigratedURL(t *testing.T) string {
	t.Helper()
	u, err := acquireSlot(t, allModules, "url")
	if err != nil {
		t.Fatalf(fatalFormat, err)
	}
	return u
}

// FilingURL returns a fresh clone with only the registry and Filing migrations
// applied, for tests that never open another module's tables.
func FilingURL(t *testing.T) string {
	t.Helper()
	u, err := acquireSlot(t, filingOnly, "url")
	if err != nil {
		t.Fatalf(fatalFormat, err)
	}
	return u
}

// AccountingURL returns a fresh clone with only the registry and Accounting
// migrations applied, for tests that never open another module's tables.
func AccountingURL(t *testing.T) string {
	t.Helper()
	u, err := acquireSlot(t, accountingOnly, "url")
	if err != nil {
		t.Fatalf(fatalFormat, err)
	}
	return u
}

func (scope templateScope) provisionMigrated(t *testing.T, base string) (string, error) {
	t.Helper()
	tmpl, err := scope.migratedTemplate(t.Context(), base)
	if err != nil {
		return "", err
	}
	return provision(t, base, tmpl)
}

// URL returns a connection URL for a fresh, uniquely named database that is
// dropped in t.Cleanup. The schema is not applied.
func URL(t *testing.T) string {
	t.Helper()
	u, err := provision(t, baseURL(t), "")
	if err != nil {
		t.Fatalf(fatalFormat, err)
	}
	return u
}

// provision creates a uniquely named database, cloned from template when it is
// not empty, and returns its URL, registering cleanup that drops it.
func provision(t *testing.T, base, template string) (string, error) {
	t.Helper()
	name := DatabaseName(t.Name())

	u, err := DatabaseURL(base, name)
	if err != nil {
		return "", err
	}
	if err := createDatabase(t.Context(), base, name, template); err != nil {
		return "", err
	}
	t.Cleanup(func() {
		if err := dropDatabase(context.Background(), base, name); err != nil {
			t.Errorf("storetest: drop test database: %v", err)
		}
	})
	return u, nil
}

// DatabaseName derives a unique database name for a test name. The name
// starts with civiclevy_test_, carries an 8-hex-character random suffix that
// differs per call, and is truncated to PostgreSQL's 63-byte identifier
// limit by shortening only the sanitized test-name part.
func DatabaseName(testName string) string {
	prefix := "civiclevy_test_" + randomSuffix() + "_"
	name := sanitizeName(testName)
	if maxLen := 63 - len(prefix); len(name) > maxLen {
		name = name[:maxLen]
	}
	return prefix + name
}

func sanitizeName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// DatabaseURL points a parsed base URL at the named database.
func DatabaseURL(base, name string) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	u.Path = "/" + name
	return u.String(), nil
}

func baseURL(t *testing.T) string {
	t.Helper()
	base := os.Getenv("CIVICLEVY_TEST_DATABASE_URL")
	if base == "" {
		if os.Getenv("CIVICLEVY_REQUIRE_DB") == "1" {
			t.Fatal("CIVICLEVY_TEST_DATABASE_URL not set")
		}
		t.Skip("CIVICLEVY_TEST_DATABASE_URL not set")
	}
	return base
}

func randomSuffix() string {
	buf := make([]byte, 4)
	if _, err := rand.Read(buf); err != nil {
		return "00000000"
	}
	return hex.EncodeToString(buf)
}

// adminSlots bounds how many administrative database statements (CREATE
// DATABASE and DROP DATABASE) run at once on one PostgreSQL server across every
// test process using it. go test runs packages in parallel and each package
// runs its tests in parallel, so without a bound a full local run starts
// hundreds of creations and drops together. Both statements force a checkpoint
// on the shared checkpointer, and a drop also emits a server-wide proc-signal
// barrier, so they stall behind the server's shared WAL and checkpoint I/O. A
// few shared slots keep the server busy while giving every administrative
// statement a predictable latency.
const adminSlots = 4

// adminSlotLockClass is the first key of the two-key advisory locks that
// represent administrative slots; the second key is the slot number.
const adminSlotLockClass int32 = 0x636c7663 // "clvc"

// AdminOption configures an administrative database statement.
type AdminOption func(*adminOptions)

type adminOptions struct {
	slotWait time.Duration
}

// WithAdminSlotWait bounds the wait for a free administrative slot with
// PostgreSQL's lock_timeout on the slot-acquiring statement. It does not bound
// connection setup or the database statement itself; a non-positive duration
// leaves the wait bounded only by ctx.
func WithAdminSlotWait(wait time.Duration) AdminOption {
	return func(o *adminOptions) { o.slotWait = wait }
}

func resolveAdminOptions(opts []AdminOption) adminOptions {
	var cfg adminOptions
	for _, opt := range opts {
		opt(&cfg)
	}
	return cfg
}

// withAdminSlot takes a server-wide administrative slot on a pooled connection
// to base, then runs statement with a context bounded by limit when limit is
// positive. The wait for a slot is bound by ctx, or by cfg.slotWait when it is
// positive, not by limit, so callers queue for their turn before the statement's
// own deadline applies.
func withAdminSlot(ctx context.Context, base string, cfg adminOptions, limit time.Duration, statement func(context.Context, *pgx.Conn) error) error {
	pool, err := adminPool(ctx, base)
	if err != nil {
		return err
	}
	admin, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer admin.Release()

	if err := acquireAdminSlot(ctx, admin.Conn(), cfg.slotWait); err != nil {
		return fmt.Errorf("wait for database admin slot: %w", err)
	}
	// The pooled session stays open, so release the slot explicitly.
	defer func() {
		_, _ = admin.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock_all()")
	}()
	stmtCtx := ctx
	if limit > 0 {
		var cancel context.CancelFunc
		stmtCtx, cancel = context.WithTimeout(ctx, limit)
		defer cancel()
	}
	return statement(stmtCtx, admin.Conn())
}

// CreateDatabase creates the database name on the server behind base, as a
// copy of template when template is not empty and as an empty database
// otherwise. It first waits, under ctx, for a server-wide administrative slot.
// When limit is positive it bounds the CREATE DATABASE statement itself, once a
// slot is held, rather than the wait for a slot. Options configure the slot
// wait.
func CreateDatabase(ctx context.Context, base, name, template string, limit time.Duration, opts ...AdminOption) error {
	stmt := "CREATE DATABASE " + pgx.Identifier{name}.Sanitize()
	if template != "" {
		stmt += " TEMPLATE " + pgx.Identifier{template}.Sanitize()
	}
	// FILE_COPY copies the template files directly instead of replaying every
	// block through WAL, which is several times faster for a disposable test
	// database. A crash mid-copy cannot affect the source template, and the
	// throwaway server needs no point-in-time recovery.
	stmt += " STRATEGY = FILE_COPY"
	return withAdminSlot(ctx, base, resolveAdminOptions(opts), limit, func(stmtCtx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(stmtCtx, stmt)
		return err
	})
}

// CreateMigratedDatabase creates the database name on the server behind base
// as a clone of the shared migrated template, building and sealing the
// template first when no test binary has yet. Like CreateDatabase it waits,
// under ctx, for a server-wide administrative slot and bounds the CREATE
// DATABASE statement itself by limit when limit is positive. Cloning copies the
// per-database schema and grants, while the roles themselves are cluster-wide
// and already created by the template migration.
func CreateMigratedDatabase(ctx context.Context, base, name string, limit time.Duration) error {
	template, err := allModules.migratedTemplate(ctx, base)
	if err != nil {
		return fmt.Errorf("prepare migrated template: %w", err)
	}
	return CreateDatabase(ctx, base, name, template, limit)
}

// DropDatabase drops the database name on the server behind base. Like
// CreateDatabase it first waits, under ctx, for a server-wide administrative
// slot, and when limit is positive it bounds the DROP DATABASE statement itself,
// once a slot is held, rather than the wait for a slot. When force is true it
// terminates other sessions still connected to name. Options configure the slot
// wait.
func DropDatabase(ctx context.Context, base, name string, force bool, limit time.Duration, opts ...AdminOption) error {
	stmt := "DROP DATABASE IF EXISTS " + pgx.Identifier{name}.Sanitize()
	if force {
		stmt += " WITH (FORCE)"
	}
	return withAdminSlot(ctx, base, resolveAdminOptions(opts), limit, func(stmtCtx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(stmtCtx, stmt)
		return err
	})
}

// acquireAdminSlot takes a free administrative slot for the session, or when
// all are busy waits for one picked at random. The slot is a session advisory
// lock, so it is released when the session ends, even if the process dies. A
// positive wait bounds only the advisory lock wait with PostgreSQL's
// lock_timeout.
func acquireAdminSlot(ctx context.Context, conn *pgx.Conn, wait time.Duration) error {
	start := randomSlot()
	for i := range int32(adminSlots) {
		slot := (start + i) % adminSlots
		var got bool
		if err := conn.QueryRow(ctx,
			"SELECT pg_try_advisory_lock($1, $2)", adminSlotLockClass, slot,
		).Scan(&got); err != nil {
			return err
		}
		if got {
			return nil
		}
	}
	if wait <= 0 {
		_, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1, $2)", adminSlotLockClass, start)
		return err
	}
	return lockAdminSlotWithWait(ctx, conn, start, wait)
}

// lockAdminSlotWithWait acquires the session advisory lock inside a
// transaction that sets lock_timeout locally, so the bound applies only to the
// advisory lock wait and cannot leak into connection setup or later statements.
func lockAdminSlotWithWait(ctx context.Context, conn *pgx.Conn, slot int32, wait time.Duration) (err error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if err == nil {
			return
		}
		_ = tx.Rollback(context.WithoutCancel(ctx))
		_, _ = conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock_all()")
	}()
	timeout := (wait + time.Millisecond - 1) / time.Millisecond
	if _, err = tx.Exec(ctx,
		"SELECT set_config('lock_timeout', $1, true)", fmt.Sprintf("%dms", timeout),
	); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_lock($1, $2)", adminSlotLockClass, slot); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// randomSlot spreads callers across slots so waiters do not all queue on one.
func randomSlot() int32 {
	var b [1]byte
	_, _ = rand.Read(b[:])
	return int32(b[0]) % adminSlots
}

// createDatabase creates name with no bound beyond ctx; see CreateDatabase.
func createDatabase(ctx context.Context, base, name, template string) error {
	return CreateDatabase(ctx, base, name, template, 0)
}

// dropDatabase drops name without terminating other sessions and with no bound
// beyond ctx; see DropDatabase.
func dropDatabase(ctx context.Context, base, name string) error {
	return DropDatabase(ctx, base, name, false, 0)
}

var adminPools = struct {
	sync.Mutex
	pools map[string]*pgxpool.Pool
}{pools: map[string]*pgxpool.Pool{}}

// adminPool returns a small reusable pool of administrative connections for
// base, so each CREATE DATABASE and DROP DATABASE reuses a backend instead of
// forking and authenticating a fresh session for every disposable database.
func adminPool(ctx context.Context, base string) (*pgxpool.Pool, error) {
	adminPools.Lock()
	defer adminPools.Unlock()
	if pool, ok := adminPools.pools[base]; ok {
		return pool, nil
	}
	cfg, err := pgxpool.ParseConfig(base)
	if err != nil {
		return nil, err
	}
	// Queue callers locally instead of holding idle backends for every
	// parallel test waiting on the same four server-wide slots.
	cfg.MaxConns = adminSlots / 2
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	adminPools.pools[base] = pool
	return pool, nil
}

type templateKey struct {
	base  string
	scope templateScope
}

var (
	templateMu    sync.Mutex
	templateReady = map[templateKey]string{}
)

// migratedTemplate returns the name of the migrated template database on the
// server behind base, building it first when no test binary has yet. Only
// success is cached, so a transient failure is retried by the next caller.
func (scope templateScope) migratedTemplate(ctx context.Context, base string) (string, error) {
	templateMu.Lock()
	defer templateMu.Unlock()
	key := templateKey{base, scope}
	if name, ok := templateReady[key]; ok {
		return name, nil
	}
	name, err := scope.name()
	if err != nil {
		return "", err
	}
	if err := scope.ensureTemplate(ctx, base, name); err != nil {
		return "", fmt.Errorf("prepare migrated template %s: %w", name, err)
	}
	templateReady[key] = name
	return name, nil
}

// ensureTemplate makes sure the migrated template database name exists. The
// build holds a session advisory lock, so concurrent test binaries wait for one
// builder and then reuse its result. The template is migrated under a staging
// name and renamed into place only when complete, so a template that exists is
// always fully migrated; a staging database left by an interrupted build is
// dropped and rebuilt. Connections to the finished template are disallowed so
// a stray session can never block cloning it.
func (scope templateScope) ensureTemplate(ctx context.Context, base, name string) error {
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		return err
	}
	// Closing the session also releases the advisory lock, even after ctx ends.
	defer func() { _ = admin.Close(context.WithoutCancel(ctx)) }()

	if _, err := admin.Exec(ctx, "SELECT pg_advisory_lock($1)", templateLockKey); err != nil {
		return fmt.Errorf("lock template build: %w", err)
	}
	// The check must be a separate statement from the lock: a statement's
	// snapshot is taken before it waits, so it would miss a template that the
	// previous lock holder published meanwhile.
	var exists bool
	if err := admin.QueryRow(ctx,
		"SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", name,
	).Scan(&exists); err != nil {
		return fmt.Errorf("look up template: %w", err)
	}
	if exists {
		return nil
	}
	return scope.buildTemplate(ctx, base, admin, name)
}

// buildTemplate builds and seals one template while the caller holds the
// template advisory lock. Module templates start from a clone of the sealed
// registry template, so the shared registry migrations run only once.
func (scope templateScope) buildTemplate(ctx context.Context, base string, admin *pgx.Conn, name string) error {
	source := ""
	if scope != registryOnly {
		registryName, err := registryOnly.name()
		if err != nil {
			return err
		}
		var registryExists bool
		if err := admin.QueryRow(ctx,
			"SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", registryName,
		).Scan(&registryExists); err != nil {
			return fmt.Errorf("look up registry template: %w", err)
		}
		if !registryExists {
			if err := registryOnly.buildTemplate(ctx, base, admin, registryName); err != nil {
				return err
			}
		}
		source = " TEMPLATE " + pgx.Identifier{registryName}.Sanitize() + " STRATEGY = FILE_COPY"
	}

	staging := pgx.Identifier{name + "_staging"}.Sanitize()
	if err := execAll(ctx, admin,
		"DROP DATABASE IF EXISTS "+staging+" WITH (FORCE)",
		"CREATE DATABASE "+staging+source,
	); err != nil {
		return err
	}
	if err := scope.migrate(ctx, base, name+"_staging", source != ""); err != nil {
		return err
	}
	return execAll(ctx, admin,
		"ALTER DATABASE "+staging+" ALLOW_CONNECTIONS false",
		"ALTER DATABASE "+staging+" RENAME TO "+pgx.Identifier{name}.Sanitize(),
	)
}

// execAll runs each statement in order, stopping at the first failure.
func execAll(ctx context.Context, conn *pgx.Conn, stmts ...string) error {
	for _, stmt := range stmts {
		if _, err := conn.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("%s: %w", stmt, err)
		}
	}
	return nil
}

// migrate applies the template's migrations and trims its clone-only objects.
// When modulesOnly is true the database is already a copy of the sealed
// registry template, so only the module migrations run.
func (scope templateScope) migrate(ctx context.Context, base, name string, modulesOnly bool) error {
	u, err := DatabaseURL(base, name)
	if err != nil {
		return err
	}
	if modulesOnly {
		if err := applyModuleMigrations(ctx, u, scope.modules()); err != nil {
			return err
		}
	} else if err := migrateModules(ctx, u, scope.modules()); err != nil {
		return err
	}
	return trimTemplate(ctx, u)
}
