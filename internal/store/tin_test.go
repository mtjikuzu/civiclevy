package store_test

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestTINStatusDistinguishesUnassignedFromUnavailable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := newTestStore(t, integrationURL(t))
	if err := s.Init(ctx); err != nil {
		t.Fatal(err)
	}
	const tin = "000000012"
	if status, err := store.TINStatus(ctx, s, tin); err != nil || status != "" {
		t.Fatalf("unassigned TIN: %q, %v", status, err)
	}
	if _, err := s.Exec(ctx, `INSERT INTO taxpayer(reference,party,tin,registered_on,status,created_at)
 VALUES ('holder','party-original',$1,DATE '2026-01-01','deceased',TIMESTAMPTZ '2026-01-01 00:00:00Z')`, tin); err != nil {
		t.Fatal(err)
	}
	if status, err := store.TINStatus(ctx, s, tin); err != nil || status != "deceased" {
		t.Fatalf("reserved TIN: %q, %v", status, err)
	}
	s.Close()
	if _, err := store.TINStatus(ctx, s, tin); err == nil {
		t.Fatal("failed lookup must not indicate an available TIN")
	}
}
