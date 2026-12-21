// Package storetest provisions fresh, uniquely named, migrated PostgreSQL
// databases for integration tests in any package. Each database is dropped in
// t.Cleanup, so callers can run with t.Parallel.
//
// Migrated databases are cloned from a shared template database instead of
// replaying every migration per test. The template is named after
// store.MigrationsDigest, built once per migration set under a PostgreSQL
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

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

// templatePrefix names the shared migrated template databases. It sits under
// the civiclevy_test_ namespace so it reads as test-owned.
const templatePrefix = "civiclevy_test_template_"

// templateLockKey is the PostgreSQL advisory lock key that serialises template
// builds across every test binary sharing one server.
const templateLockKey int64 = 0x63697669636c6576 // "civiclev"

// New returns a Store connected to a fresh database with all migrations
// applied. The store is closed and the database dropped in t.Cleanup.
func New(t *testing.T) *store.Store {
	t.Helper()
	s, err := Setup(t)
	if err != nil {
		t.Fatalf("storetest: %v", err)
	}
	return s
}

// Setup provisions a fresh database holding the fully migrated schema,
// returning the ready store. The database is cloned from the shared migrated
// template, and Init still runs against it so the store confirms every
// migration is recorded as applied. It returns an error instead of failing so
// callers can inspect failures.
func Setup(t *testing.T) (*store.Store, error) {
	t.Helper()
	base := baseURL(t)
	tmpl, err := migratedTemplate(t.Context(), base)
	if err != nil {
		return nil, err
	}
	u, err := provision(t, base, tmpl)
	if err != nil {
		return nil, err
	}
	s, err := store.New(context.Background(), u)
	if err != nil {
		return nil, err
	}
	t.Cleanup(s.Close)
	if err := s.Init(context.Background()); err != nil {
		return nil, err
	}
	return s, nil
}

// URL returns a connection URL for a fresh, uniquely named database that is
// dropped in t.Cleanup. The schema is not applied.
func URL(t *testing.T) string {
	t.Helper()
	u, err := provision(t, baseURL(t), "")
	if err != nil {
		t.Fatalf("storetest: %v", err)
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

// createDatabase creates name, as a copy of template when template is not
// empty and as an empty database otherwise.
func createDatabase(ctx context.Context, base, name, template string) error {
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		return err
	}
	defer func() { _ = admin.Close(ctx) }()

	stmt := "CREATE DATABASE " + pgx.Identifier{name}.Sanitize()
	if template != "" {
		stmt += " TEMPLATE " + pgx.Identifier{template}.Sanitize()
	}
	_, err = admin.Exec(ctx, stmt)
	return err
}

func dropDatabase(ctx context.Context, base, name string) error {
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		return err
	}
	defer func() { _ = admin.Close(ctx) }()

	_, err = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize())
	return err
}

// TemplateName returns the name of the shared migrated template database for
// the embedded migration set.
func TemplateName() (string, error) {
	digest, err := store.MigrationsDigest()
	if err != nil {
		return "", err
	}
	return templatePrefix + digest[:16], nil
}

var (
	templateMu    sync.Mutex
	templateReady = map[string]string{} // base URL -> ready template name
)

// migratedTemplate returns the name of the migrated template database on the
// server behind base, building it first when no test binary has yet. Only
// success is cached, so a transient failure is retried by the next caller.
func migratedTemplate(ctx context.Context, base string) (string, error) {
	templateMu.Lock()
	defer templateMu.Unlock()
	if name, ok := templateReady[base]; ok {
		return name, nil
	}
	name, err := TemplateName()
	if err != nil {
		return "", err
	}
	if err := ensureTemplate(ctx, base, name); err != nil {
		return "", fmt.Errorf("prepare migrated template %s: %w", name, err)
	}
	templateReady[base] = name
	return name, nil
}

// ensureTemplate makes sure the migrated template database name exists. The
// build holds a session advisory lock, so concurrent test binaries wait for one
// builder and then reuse its result. The template is migrated under a staging
// name and renamed into place only when complete, so a template that exists is
// always fully migrated; a staging database left by an interrupted build is
// dropped and rebuilt. Connections to the finished template are disallowed so
// a stray session can never block cloning it.
func ensureTemplate(ctx context.Context, base, name string) error {
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		return err
	}
	// Closing the session also releases the advisory lock, even after ctx ends.
	defer func() { _ = admin.Close(context.WithoutCancel(ctx)) }()

	if _, err := admin.Exec(ctx, "SELECT pg_advisory_lock($1)", templateLockKey); err != nil {
		return fmt.Errorf("lock template build: %w", err)
	}
	var exists bool
	if err := admin.QueryRow(ctx,
		"SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", name,
	).Scan(&exists); err != nil {
		return fmt.Errorf("look up template: %w", err)
	}
	if exists {
		return nil
	}

	staging := name + "_staging"
	stagingIdent := pgx.Identifier{staging}.Sanitize()
	if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+stagingIdent+" WITH (FORCE)"); err != nil {
		return fmt.Errorf("drop stale staging database: %w", err)
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+stagingIdent); err != nil {
		return fmt.Errorf("create staging database: %w", err)
	}
	if err := migrate(ctx, base, staging); err != nil {
		return err
	}
	if _, err := admin.Exec(ctx, "ALTER DATABASE "+stagingIdent+" ALLOW_CONNECTIONS false"); err != nil {
		return fmt.Errorf("seal staging database: %w", err)
	}
	if _, err := admin.Exec(ctx,
		"ALTER DATABASE "+stagingIdent+" RENAME TO "+pgx.Identifier{name}.Sanitize(),
	); err != nil {
		return fmt.Errorf("publish template: %w", err)
	}
	return nil
}

// migrate applies every embedded migration to the named database and closes
// its connections again.
func migrate(ctx context.Context, base, name string) error {
	u, err := DatabaseURL(base, name)
	if err != nil {
		return err
	}
	s, err := store.New(ctx, u)
	if err != nil {
		return err
	}
	defer s.Close()
	if err := s.Init(ctx); err != nil {
		return fmt.Errorf("migrate %s: %w", name, err)
	}
	return nil
}
