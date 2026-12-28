package storetest

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Per-test databases used to be cloned from the migrated template and dropped
// for every test. On a slow four-CPU runner the clone and drop, its forced
// checkpoints and the catalogue work for every fresh session took most of the
// test time. A small pool of reusable databases gets the same isolation after
// a much cheaper reset: rows inserted by the previous test are deleted, the
// template's seeded rows are restored, and sequences return to their template
// values. Schema changes trigger a fresh clone instead.
//
// Reset statements run with session_replication_role=replica on the private
// reset connection so append-only audit triggers and foreign-key triggers do
// not reject deleting the test's own rows. The connection is never shared with
// a test.

const poolPrefix = "civiclevy_test_pool_"
const guardSchema = "civiclevy_test_guard"

// errNoPool reports that the server cannot support pooled databases, for
// example because the test user is not a superuser.
var errNoPool = errors.New("database pooling unavailable")

type guardMeta struct {
	goose      map[string]bool
	seed       map[string][]byte // COPY text rows for template-seeded tables
	seqByTable map[string][]string
	seqUnowned []string
}

type slotScopeMeta struct {
	once sync.Once
	meta *guardMeta
	err  error
}

var scopeMetas = struct {
	sync.Mutex
	byKey map[string]*slotScopeMeta
}{byKey: map[string]*slotScopeMeta{}}

func scopeMetaFor(ctx context.Context, conn *pgx.Conn, base string, scope templateScope) (*guardMeta, error) {
	key := fmt.Sprintf("%s|%d", base, scope)
	scopeMetas.Lock()
	entry := scopeMetas.byKey[key]
	if entry == nil {
		entry = &slotScopeMeta{}
		scopeMetas.byKey[key] = entry
	}
	scopeMetas.Unlock()
	entry.once.Do(func() {
		entry.meta, entry.err = captureGuardMeta(ctx, conn)
	})
	return entry.meta, entry.err
}

func captureGuardMeta(ctx context.Context, conn *pgx.Conn) (*guardMeta, error) {
	m := &guardMeta{goose: map[string]bool{}, seed: map[string][]byte{}, seqByTable: map[string][]string{}}
	rows, err := conn.Query(ctx, `
		SELECT n.nspname, c.relname
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind = 'r'
		  AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')
		  AND n.nspname <> $1
		ORDER BY n.nspname, c.relname`, guardSchema)
	if err != nil {
		return nil, fmt.Errorf("list slot tables: %w", err)
	}
	type tbl struct{ schema, name, ident string }
	var tables []tbl
	for rows.Next() {
		var t tbl
		if err := rows.Scan(&t.schema, &t.name); err != nil {
			rows.Close()
			return nil, err
		}
		t.ident = pgx.Identifier{t.schema, t.name}.Sanitize()
		tables = append(tables, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, t := range tables {
		if t.name == "goose_db_version" {
			m.goose[strings.ToLower(t.ident)] = true
			continue
		}
		var buf bytes.Buffer
		if _, err := conn.PgConn().CopyTo(ctx, &buf, "COPY (SELECT * FROM "+t.ident+") TO STDOUT"); err != nil {
			return nil, fmt.Errorf("snapshot %s: %w", t.ident, err)
		}
		if buf.Len() > 0 {
			m.seed[strings.ToLower(t.ident)] = append([]byte(nil), buf.Bytes()...)
		}
	}

	seqRows, err := conn.Query(ctx, `
		SELECT DISTINCT ON (s.schemaname, s.sequencename)
		       s.schemaname, s.sequencename, s.start_value, s.last_value,
		       onsp.nspname, o.relname
		FROM pg_sequences s
		JOIN pg_namespace sn ON sn.nspname = s.schemaname
		JOIN pg_class sc ON sc.relname = s.sequencename
		 AND sc.relnamespace = sn.oid AND sc.relkind = 'S'
		LEFT JOIN pg_depend d ON d.objid = sc.oid
		 AND d.classid = 'pg_class'::regclass AND d.refclassid = 'pg_class'::regclass
		 AND d.deptype IN ('a', 'i')
		LEFT JOIN pg_class o ON o.oid = d.refobjid
		LEFT JOIN pg_namespace onsp ON onsp.oid = o.relnamespace
		WHERE s.schemaname NOT IN ('pg_catalog', 'information_schema')
		  AND s.schemaname <> $1
		ORDER BY s.schemaname, s.sequencename, d.deptype`, guardSchema)
	if err != nil {
		return nil, fmt.Errorf("list slot sequences: %w", err)
	}
	for seqRows.Next() {
		var schema, name string
		var start int64
		var last *int64
		var ownerSchema, ownerTable *string
		if err := seqRows.Scan(&schema, &name, &start, &last, &ownerSchema, &ownerTable); err != nil {
			seqRows.Close()
			return nil, err
		}
		value, called := start, false
		if last != nil {
			value, called = *last, true
		}
		ident := pgx.Identifier{schema, name}.Sanitize()
		stmt := fmt.Sprintf("SELECT setval(%s, %d, %t)", quoteLiteral(ident), value, called)
		if ownerSchema == nil || ownerTable == nil {
			m.seqUnowned = append(m.seqUnowned, stmt)
			continue
		}
		key := strings.ToLower(pgx.Identifier{*ownerSchema, *ownerTable}.Sanitize())
		m.seqByTable[key] = append(m.seqByTable[key], stmt)
	}
	seqRows.Close()
	if err := seqRows.Err(); err != nil {
		return nil, err
	}
	return m, nil
}

func quoteLiteral(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func lowerIdent(ident string) string { return strings.ToLower(ident) }

type slot struct {
	pool     *slotPool
	name     string
	url      string
	template string
	reset    *pgx.Conn
	meta     *guardMeta
	marker   string
	stats    map[string]int64
	cached   *store.Store
}

type slotPool struct {
	base    string
	scope   templateScope
	variant string
	mu      sync.Mutex
	free    []*slot
	next    int
}

var (
	slotPoolsMu sync.Mutex
	slotPools   = map[string]*slotPool{}
)

func acquireSlot(t *testing.T, scope templateScope, variant string) (string, bool, error) {
	s, pooled, err := acquireSlotRecord(t, scope, variant, nil)
	if pooled && err == nil {
		return s.url, true, nil
	}
	return "", pooled, err
}

func acquireSlotRecord(t *testing.T, scope templateScope, variant string, opts []store.Option) (*slot, bool, error) {
	t.Helper()
	base := baseURL(t)
	key := fmt.Sprintf("%s|%d|%s", base, scope, variant)
	slotPoolsMu.Lock()
	pool := slotPools[key]
	if pool == nil {
		pool = &slotPool{base: base, scope: scope, variant: variant}
		slotPools[key] = pool
	}
	slotPoolsMu.Unlock()

	ctx := t.Context()
	s, err := pool.get(ctx)
	if errors.Is(err, errNoPool) {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, err
	}
	if s.cached != nil {
		if _, err := s.cached.Exec(ctx, "SELECT 1"); err != nil {
			s.cached.Close()
			s.cached = nil
		} else {
			s.cached.FlushTableStatistics(ctx)
		}
	}
	if err := pool.prepare(ctx, s); err != nil {
		// The previous test may have left an open session or an unexpected
		// state. Replace the slot once with a fresh clone.
		if rerr := pool.rebuild(ctx, s); rerr != nil {
			return nil, true, errors.Join(err, rerr)
		}
		if perr := pool.prepare(ctx, s); perr != nil {
			return nil, true, perr
		}
	}
	if variant != "url" {
		if s.cached == nil {
			st, err := store.New(ctx, s.url, opts...)
			if err != nil {
				pool.release(s)
				return nil, true, err
			}
			s.cached = st
		}
	}
	t.Cleanup(func() {
		pool.release(s)
	})
	return s, true, nil
}

func (scope templateScope) setupStore(t *testing.T, admin bool, opts ...store.Option) (*store.Store, error) {
	t.Helper()
	variant := "default"
	if admin {
		variant = "admin"
	}
	s, pooled, err := acquireSlotRecord(t, scope, variant, opts)
	if pooled {
		if err != nil {
			return nil, err
		}
		return s.cached, nil
	}
	u, err := scope.provisionMigrated(t, baseURL(t))
	if err != nil {
		return nil, err
	}
	st, err := store.New(context.Background(), u, opts...)
	if err != nil {
		return nil, err
	}
	t.Cleanup(st.Close)
	return st, nil
}

func (p *slotPool) get(ctx context.Context) (*slot, error) {
	p.mu.Lock()
	if len(p.free) > 0 {
		s := p.free[len(p.free)-1]
		p.free = p.free[:len(p.free)-1]
		p.mu.Unlock()
		return s, nil
	}
	id := p.next
	p.next++
	p.mu.Unlock()
	return p.create(ctx, id)
}

func (p *slotPool) release(s *slot) {
	p.mu.Lock()
	p.free = append(p.free, s)
	p.mu.Unlock()
}

func (p *slotPool) create(ctx context.Context, id int) (*slot, error) {
	keeper, err := keeperFor(ctx, p.base)
	if err != nil {
		return nil, err
	}
	if !keeper.eligible {
		return nil, errNoPool
	}
	tmpl, err := p.scope.migratedTemplate(ctx, p.base)
	if err != nil {
		return nil, err
	}
	name := fmt.Sprintf("%s%c%c%d_%s", poolPrefix, p.scopeLetter(), p.variantLetter(), id, processToken)
	if len(name) > 63 {
		return nil, fmt.Errorf("pool database name too long: %s", name)
	}
	if err := keeper.lock(ctx, name); err != nil {
		return nil, err
	}
	s := &slot{pool: p, name: name, template: tmpl}
	if err := p.initSlot(ctx, s); err != nil {
		_ = p.destroySlot(ctx, s)
		return nil, err
	}
	return s, nil
}

func (p *slotPool) variantLetter() byte {
	switch p.variant {
	case "admin":
		return 'a'
	case "url":
		return 'u'
	default:
		return 'd'
	}
}

func (p *slotPool) scopeLetter() byte {
	switch p.scope {
	case registryOnly:
		return 'r'
	case filingOnly:
		return 'f'
	case accountingOnly:
		return 'a'
	default:
		return 'm'
	}
}

func (p *slotPool) initSlot(ctx context.Context, s *slot) error {
	if err := CreateDatabase(ctx, p.base, s.name, s.template, 0); err != nil {
		return fmt.Errorf("create pooled database %s: %w", s.name, err)
	}
	u, err := DatabaseURL(p.base, s.name)
	if err != nil {
		return err
	}
	s.url = u
	cfg, err := pgx.ParseConfig(u)
	if err != nil {
		return err
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return fmt.Errorf("connect pooled database %s: %w", s.name, err)
	}
	s.reset = conn
	for _, q := range []string{
		"SET lock_timeout = '10s'",
		"SET statement_timeout = '60s'",
		"SET session_replication_role = replica",
		"SET stats_fetch_consistency = none",
	} {
		if _, err := conn.Exec(ctx, q); err != nil {
			_ = conn.Close(ctx)
			s.reset = nil
			return fmt.Errorf("configure pooled database %s: %w", s.name, err)
		}
	}
	if err := setupGuard(ctx, conn); err != nil {
		_ = conn.Close(ctx)
		s.reset = nil
		return fmt.Errorf("install guard on %s: %w", s.name, err)
	}
	m, err := scopeMetaFor(ctx, conn, p.base, p.scope)
	if err != nil {
		_ = conn.Close(ctx)
		s.reset = nil
		return err
	}
	s.meta = m
	if s.marker, err = readMarker(ctx, conn); err != nil {
		_ = conn.Close(ctx)
		s.reset = nil
		return err
	}
	if s.stats, err = readStats(ctx, conn); err != nil {
		_ = conn.Close(ctx)
		s.reset = nil
		return err
	}
	return nil
}

func setupGuard(ctx context.Context, conn *pgx.Conn) error {
	_, err := conn.Exec(ctx, `
		CREATE SCHEMA `+guardSchema+`;
		CREATE SEQUENCE `+guardSchema+`.ddl_seq;
		CREATE FUNCTION `+guardSchema+`.mark_ddl() RETURNS event_trigger
			LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, `+guardSchema+`
			AS $$ BEGIN PERFORM nextval('`+guardSchema+`.ddl_seq'); END $$;
		CREATE EVENT TRIGGER `+guardSchema+` ON ddl_command_end
			EXECUTE FUNCTION `+guardSchema+`.mark_ddl();
		REVOKE ALL ON SCHEMA `+guardSchema+` FROM PUBLIC;
		REVOKE ALL ON FUNCTION `+guardSchema+`.mark_ddl() FROM PUBLIC;
	`)
	return err
}

func readMarker(ctx context.Context, conn *pgx.Conn) (string, error) {
	var marker string
	err := conn.QueryRow(ctx,
		`SELECT last_value::text || ':' || is_called::text FROM `+guardSchema+`.ddl_seq`,
	).Scan(&marker)
	return marker, err
}

func readStats(ctx context.Context, conn *pgx.Conn) (map[string]int64, error) {
	rows, err := conn.Query(ctx, `
		SELECT schemaname || '.' || relname, n_tup_ins + n_tup_upd + n_tup_del
		FROM pg_stat_user_tables
		WHERE schemaname <> $1`, guardSchema)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var name string
		var n int64
		if err := rows.Scan(&name, &n); err != nil {
			return nil, err
		}
		out[name] = n
	}
	return out, rows.Err()
}

func waitForClosedSessions(ctx context.Context, conn *pgx.Conn) error {
	deadline := time.Now().Add(200 * time.Millisecond)
	for {
		var others int
		if err := conn.QueryRow(ctx, `
			SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND pid <> pg_backend_pid()
			  AND coalesce(application_name, '') <> 'civiclevy_test_pool'`).Scan(&others); err != nil {
			return err
		}
		if others == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%d test session(s) still connected", others)
		}
		time.Sleep(time.Millisecond)
	}
}

func (p *slotPool) prepare(ctx context.Context, s *slot) error {
	if s.reset == nil {
		return errors.New("slot reset connection missing")
	}
	marker, err := readMarker(ctx, s.reset)
	if err != nil {
		return err
	}
	if marker != s.marker {
		return errors.New("schema changed")
	}
	if s.cached == nil {
		if err := waitForClosedSessions(ctx, s.reset); err != nil {
			return err
		}
	}
	current, err := readStats(ctx, s.reset)
	if err != nil {
		return err
	}
	var dirty []string
	for name, n := range current {
		if old, ok := s.stats[name]; !ok || old != n {
			if s.meta.goose[lowerIdent(pgx.Identifier{strings.SplitN(name, ".", 2)[0], strings.SplitN(name, ".", 2)[1]}.Sanitize())] {
				return errors.New("goose table changed")
			}
			dirty = append(dirty, pgx.Identifier{strings.SplitN(name, ".", 2)[0], strings.SplitN(name, ".", 2)[1]}.Sanitize())
		}
	}
	if len(dirty) > 0 {
		var stmt strings.Builder
		stmt.WriteString("BEGIN;\n")
		for _, ident := range dirty {
			stmt.WriteString("DELETE FROM ")
			stmt.WriteString(ident)
			stmt.WriteString(";\n")
		}
		stmt.WriteString("COMMIT;")
		if _, err := s.reset.Exec(ctx, stmt.String()); err != nil {
			return fmt.Errorf("clear dirty slot rows: %w", err)
		}
		for _, ident := range dirty {
			seed, ok := s.meta.seed[lowerIdent(ident)]
			if !ok {
				continue
			}
			reader := io.NopCloser(bytes.NewReader(seed))
			if _, err := s.reset.PgConn().CopyFrom(ctx, reader, "COPY "+ident+" FROM STDIN"); err != nil {
				return fmt.Errorf("restore seeded rows to %s: %w", ident, err)
			}
		}
	}
	seqs := append([]string(nil), s.meta.seqUnowned...)
	for _, ident := range dirty {
		seqs = append(seqs, s.meta.seqByTable[lowerIdent(ident)]...)
	}
	if len(seqs) > 0 {
		if _, err := s.reset.Exec(ctx, strings.Join(seqs, ";\n")+";"); err != nil {
			return fmt.Errorf("reset slot sequences: %w", err)
		}
	}
	if _, err := s.reset.Exec(ctx, "SELECT pg_stat_force_next_flush()"); err != nil {
		return fmt.Errorf("flush slot statistics: %w", err)
	}
	if s.stats, err = readStats(ctx, s.reset); err != nil {
		return err
	}
	return nil
}

func (p *slotPool) rebuild(ctx context.Context, s *slot) error {
	if err := p.destroySlot(ctx, s); err != nil {
		return err
	}
	return p.initSlot(ctx, s)
}

func (p *slotPool) destroySlot(ctx context.Context, s *slot) error {
	if s.cached != nil {
		s.cached.Close()
		s.cached = nil
	}
	if s.reset != nil {
		_ = s.reset.Close(context.Background())
		s.reset = nil
	}
	s.url = ""
	if err := DropDatabase(context.Background(), p.base, s.name, true, 30*time.Second); err != nil {
		return fmt.Errorf("drop pooled database %s: %w", s.name, err)
	}
	return nil
}

type keeper struct {
	conn     *pgx.Conn
	mu       sync.Mutex
	eligible bool
}

var (
	keepersMu    sync.Mutex
	keepers      = map[string]*keeper{}
	processToken = newProcessToken()
)

func newProcessToken() string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func keeperFor(ctx context.Context, base string) (*keeper, error) {
	keepersMu.Lock()
	defer keepersMu.Unlock()
	if k := keepers[base]; k != nil {
		return k, nil
	}
	k := &keeper{}
	conn, err := pgx.Connect(ctx, base)
	if err != nil {
		return nil, err
	}
	k.conn = conn
	var super bool
	if err := conn.QueryRow(ctx, `SELECT rolsuper FROM pg_roles WHERE rolname = current_user`).Scan(&super); err != nil {
		_ = conn.Close(ctx)
		return nil, err
	}
	k.eligible = super
	if !super {
		keepers[base] = k
		return k, nil
	}
	if err := cleanupPoolDatabases(ctx, base, k); err != nil {
		_ = conn.Close(ctx)
		return nil, err
	}
	keepers[base] = k
	return k, nil
}

func cleanupPoolDatabases(ctx context.Context, base string, k *keeper) error {
	rows, err := k.conn.Query(ctx, `SELECT datname FROM pg_database WHERE datname LIKE $1`, poolPrefix+"%")
	if err != nil {
		return err
	}
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		names = append(names, name)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, name := range names {
		key := slotLockKey(name)
		var got bool
		if err := k.conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&got); err != nil {
			return err
		}
		if !got {
			continue
		}
		if err := DropDatabase(ctx, base, name, true, 30*time.Second); err != nil {
			_, _ = k.conn.Exec(ctx, `SELECT pg_advisory_unlock($1)`, key)
			continue
		}
		_, _ = k.conn.Exec(ctx, `SELECT pg_advisory_unlock($1)`, key)
	}
	return nil
}

func (k *keeper) lock(ctx context.Context, name string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	_, err := k.conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, slotLockKey(name))
	return err
}

func slotLockKey(name string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte("civiclevy_test_pool_slot:"))
	_, _ = h.Write([]byte(name))
	return int64(h.Sum64())
}
