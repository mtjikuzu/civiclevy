package storetest

import (
	"strings"
	"testing"
)

func isHex8(s string) bool {
	if len(s) != 8 {
		return false
	}
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return true
}

func splitName(t *testing.T, name string) (suffix, testPart string) {
	t.Helper()
	if !strings.HasPrefix(name, "civiclevy_test_") {
		t.Fatalf("DatabaseName = %q, want civiclevy_test_ prefix", name)
	}
	rest := strings.TrimPrefix(name, "civiclevy_test_")
	parts := strings.SplitN(rest, "_", 2)
	if len(parts) != 2 {
		t.Fatalf("DatabaseName = %q, want unique suffix and test-name part", name)
	}
	if !isHex8(parts[0]) {
		t.Fatalf("DatabaseName suffix %q is not 8 hex chars", parts[0])
	}
	return parts[0], parts[1]
}

func TestDatabaseNameSanitizes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "plain", in: "TestFoo", want: "testfoo"},
		{name: "slash path", in: "TestFoo/Bar", want: "testfoo_bar"},
		{name: "spaces and case", in: "Test Foo/Baz Q", want: "test_foo_baz_q"},
		{name: "punctuation", in: "A.B-C", want: "a_b_c"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, got := splitName(t, DatabaseName(tt.in))
			if got != tt.want {
				t.Fatalf("DatabaseName(%q) test part = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestDatabaseNameUniquePerCall(t *testing.T) {
	t.Parallel()
	first := DatabaseName("TestFoo")
	second := DatabaseName("TestFoo")
	if first == second {
		t.Fatalf("DatabaseName called twice returned the same name %q", first)
	}
	suffix1, part1 := splitName(t, first)
	suffix2, part2 := splitName(t, second)
	if suffix1 == suffix2 {
		t.Fatalf("DatabaseName suffixes equal: %q", suffix1)
	}
	if part1 != "testfoo" || part2 != "testfoo" {
		t.Fatalf("DatabaseName test parts = %q, %q, want testfoo", part1, part2)
	}
}

func TestDatabaseNameTruncatesLongName(t *testing.T) {
	t.Parallel()
	long := "Test" + strings.Repeat("VeryLongName", 10)
	name := DatabaseName(long)
	if len(name) > 63 {
		t.Fatalf("DatabaseName length = %d, want <= 63: %q", len(name), name)
	}
	if len(name) != 63 {
		t.Fatalf("DatabaseName length = %d, want 63 for a long test name", len(name))
	}
	suffix, part := splitName(t, name)
	if !isHex8(suffix) {
		t.Fatalf("DatabaseName suffix %q was truncated", suffix)
	}
	if part != sanitizeName(long)[:len(part)] {
		t.Fatalf("DatabaseName test part %q is not a prefix of the sanitized test name", part)
	}
	if part == sanitizeName(long) {
		t.Fatal("DatabaseName did not truncate the long test-name part")
	}
}

func TestDatabaseURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		base    string
		db      string
		want    string
		wantErr bool
	}{
		{
			name: "socket base",
			base: "postgres:///postgres?host=/var/run/postgresql",
			db:   "civiclevy_test_x",
			want: "postgres:///civiclevy_test_x?host=/var/run/postgresql",
		},
		{
			name: "host base",
			base: "postgres://postgres@localhost:5432/postgres?sslmode=disable",
			db:   "db_2",
			want: "postgres://postgres@localhost:5432/db_2?sslmode=disable",
		},
		{name: "malformed base", base: "://not-a-url", db: "x", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := DatabaseURL(tt.base, tt.db)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("DatabaseURL(%q) = %q, want error", tt.base, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("DatabaseURL(%q) error = %v", tt.base, err)
			}
			if got != tt.want {
				t.Fatalf("DatabaseURL(%q, %q) = %q, want %q", tt.base, tt.db, got, tt.want)
			}
		})
	}
}

func TestRandomSuffixIsHex(t *testing.T) {
	t.Parallel()
	s := randomSuffix()
	if len(s) != 8 {
		t.Fatalf("randomSuffix length = %d, want 8", len(s))
	}
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdef", r) {
			t.Fatalf("randomSuffix %q contains non-hex rune %q", s, r)
		}
	}
}

func TestNewProvisionsMigratedStore(t *testing.T) {
	t.Parallel()
	s := New(t)

	if err := s.Ready(t.Context()); err != nil {
		t.Fatalf("Ready after New = %v, want nil", err)
	}
}

func TestURLBuildsFreshDatabase(t *testing.T) {
	t.Parallel()
	u := URL(t)

	if !strings.Contains(u, "civiclevy_test_") {
		t.Fatalf("URL = %q, want civiclevy_test_ database", u)
	}
}

func TestProvisionMalformedBase(t *testing.T) {
	t.Parallel()
	if _, err := provision(t, "://not-a-url"); err == nil {
		t.Fatal("provision with malformed base = nil, want error")
	}
}

func TestProvisionUnreachableBase(t *testing.T) {
	t.Parallel()
	if _, err := provision(t, "postgres://nobody@127.0.0.1:1/nope?sslmode=disable"); err == nil {
		t.Fatal("provision against a closed port = nil, want error")
	}
}

func TestCreateDatabaseUnreachable(t *testing.T) {
	t.Parallel()
	base := "postgres://nobody@127.0.0.1:1/nope?sslmode=disable"
	if err := createDatabase(t.Context(), base, "civiclevy_test_x"); err == nil {
		t.Fatal("createDatabase against a closed port = nil, want error")
	}
}

func TestDropDatabaseUnreachable(t *testing.T) {
	t.Parallel()
	base := "postgres://nobody@127.0.0.1:1/nope?sslmode=disable"
	if err := dropDatabase(t.Context(), base, "civiclevy_test_x"); err == nil {
		t.Fatal("dropDatabase against a closed port = nil, want error")
	}
}
