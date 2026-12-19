// Package storetest provisions fresh, uniquely named, migrated PostgreSQL
// databases for integration tests in any package. Each database is dropped in
// t.Cleanup, so callers can run with t.Parallel.
package storetest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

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

// Setup provisions and migrates a fresh database, returning the ready store.
// It returns an error instead of failing so callers can inspect failures.
func Setup(t *testing.T) (*store.Store, error) {
	t.Helper()
	u, err := provision(t, baseURL(t))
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
	u, err := provision(t, baseURL(t))
	if err != nil {
		t.Fatalf("storetest: %v", err)
	}
	return u
}

// provision creates a uniquely named database and returns its URL, registering
// cleanup that drops it.
func provision(t *testing.T, base string) (string, error) {
	t.Helper()
	name := DatabaseName(t.Name())

	u, err := DatabaseURL(base, name)
	if err != nil {
		return "", err
	}
	if err := createDatabase(t.Context(), base, name); err != nil {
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

func createDatabase(ctx context.Context, base, name string) error {
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		return err
	}
	defer func() { _ = admin.Close(ctx) }()

	_, err = admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize())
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
