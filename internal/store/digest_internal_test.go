package store

import (
	"errors"
	"io/fs"
	"testing"
	"testing/fstest"
)

func TestMigrationsDigestMatchesEmbeddedSet(t *testing.T) {
	t.Parallel()
	got, err := MigrationsDigest()
	if err != nil {
		t.Fatalf("MigrationsDigest: %v", err)
	}
	want, err := DigestMigrations(defaultMigrations)
	if err != nil {
		t.Fatalf("DigestMigrations: %v", err)
	}
	if got != want || len(got) != 64 {
		t.Fatalf("MigrationsDigest = %q, want 64-hex %q", got, want)
	}
}

func TestDigestMigrationsTracksNamesAndContents(t *testing.T) {
	t.Parallel()
	base := fstest.MapFS{
		"00001_a.sql": {Data: []byte("CREATE TABLE a ();")},
		"00002_b.sql": {Data: []byte("CREATE TABLE b ();")},
	}
	digest := func(fsys fs.FS) string {
		t.Helper()
		d, err := DigestMigrations(fsys)
		if err != nil {
			t.Fatalf("DigestMigrations: %v", err)
		}
		return d
	}
	want := digest(base)

	withDir := fstest.MapFS{
		"00001_a.sql":    base["00001_a.sql"],
		"00002_b.sql":    base["00002_b.sql"],
		"nested/ignored": {Data: []byte("x")},
	}
	if got := digest(withDir); got != want {
		t.Fatalf("digest with a subdirectory = %q, want %q (directories ignored)", got, want)
	}

	changed := fstest.MapFS{
		"00001_a.sql": base["00001_a.sql"],
		"00002_b.sql": {Data: []byte("CREATE TABLE b (id int);")},
	}
	if digest(changed) == want {
		t.Fatal("digest unchanged after editing a migration body")
	}

	renamed := fstest.MapFS{
		"00001_a.sql": base["00001_a.sql"],
		"00003_b.sql": base["00002_b.sql"],
	}
	if digest(renamed) == want {
		t.Fatal("digest unchanged after renaming a migration")
	}

	// Moving bytes between a name and a body must not collide.
	shifted := fstest.MapFS{"ab": {Data: []byte("c")}}
	if digest(shifted) == digest(fstest.MapFS{"a": {Data: []byte("bc")}}) {
		t.Fatal("digest collides when bytes move between name and body")
	}
}

type failingFS struct {
	fstest.MapFS
	readDirErr bool
}

var errInjected = errors.New("injected")

func (f failingFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if f.readDirErr {
		return nil, errInjected
	}
	return f.MapFS.ReadDir(name)
}

func (f failingFS) ReadFile(string) ([]byte, error) {
	return nil, errInjected
}

func TestDigestMigrationsReportsReadErrors(t *testing.T) {
	t.Parallel()
	files := fstest.MapFS{"00001_a.sql": {Data: []byte("x")}}
	if _, err := DigestMigrations(failingFS{MapFS: files, readDirErr: true}); !errors.Is(err, errInjected) {
		t.Fatalf("DigestMigrations with failing ReadDir = %v, want injected error", err)
	}
	if _, err := DigestMigrations(failingFS{MapFS: files}); !errors.Is(err, errInjected) {
		t.Fatalf("DigestMigrations with failing ReadFile = %v, want injected error", err)
	}
}
