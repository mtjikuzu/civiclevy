package wiring

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/registration"
)

func TestF4lKnownTINsQueryAnswersOnlyKnownOrNot(t *testing.T) {
	t.Parallel()
	_, registry, _ := openModuleStores(t)
	at := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	for _, row := range []struct{ reference, party, tin string }{
		{"taxpayer-f4l-known", "party-f4l-known", "000000012"},
		{"taxpayer-f4l-other", "party-f4l-other", "000000024"},
	} {
		if _, err := registry.Exec(t.Context(),
			`INSERT INTO taxpayer (reference, party, tin, registered_on, status, created_at)
			 VALUES ($1, $2, $3, '2026-12-15', 'active', $4)`,
			row.reference, row.party, row.tin, at); err != nil {
			t.Fatalf("seed taxpayer: %v", err)
		}
	}
	port := newFilingKnownTINs(registration.NewKnownTINsQuery(registry))
	if port == nil {
		t.Fatal("newFilingKnownTINs returned nil for a registry query")
	}
	got, err := port.KnownTINs(t.Context(),
		[]string{"000000012", "000000036", "000000012"})
	if err != nil {
		t.Fatalf("KnownTINs: %v", err)
	}
	if len(got) != 2 || !got["000000012"] || got["000000036"] {
		t.Fatalf("KnownTINs = %+v, want only 000000012 known and 000000036 unknown", got)
	}
	if _, leaked := got["000000024"]; leaked {
		t.Fatalf("KnownTINs returned an unrequested TIN: %+v", got)
	}
	empty, err := port.KnownTINs(t.Context(), nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty KnownTINs = %+v, %v; want empty map", empty, err)
	}
	if newFilingKnownTINs(nil) != nil {
		t.Fatal("newFilingKnownTINs(nil) is not nil")
	}
	if _, err := registration.NewKnownTINsQuery(nil).KnownTINs(t.Context(),
		[]string{"000000012"}); err == nil {
		t.Fatal("nil registry store query succeeded")
	}
	if _, err := (filingKnownTINs{}).KnownTINs(t.Context(),
		[]string{"000000012"}); err == nil {
		t.Fatal("adapter without query succeeded")
	}
}
