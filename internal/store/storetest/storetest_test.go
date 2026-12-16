package storetest

import (
	"strings"
	"testing"
)

func TestDatabaseNameSanitizes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "plain", in: "TestFoo", want: "civiclevy_test_testfoo"},
		{name: "slash path", in: "TestFoo/Bar", want: "civiclevy_test_testfoo_bar"},
		{name: "spaces and case", in: "Test Foo/Baz Q", want: "civiclevy_test_test_foo_baz_q"},
		{name: "punctuation", in: "A.B-C", want: "civiclevy_test_a_b_c"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := DatabaseName(tt.in); got != tt.want {
				t.Fatalf("DatabaseName(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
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
