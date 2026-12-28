package testpack

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/countrypack/celguard"
)

func activeClock() clock.Clock {
	return clock.NewFixedClock(time.Date(2026, time.December, 15, 12, 0, 0, 0, time.UTC))
}

func TestDefaultSharesAndCopiesPack(t *testing.T) {
	t.Parallel()
	var cache packCache
	first, err := cache.defaultPack(activeClock())
	if err != nil {
		t.Fatalf("Default = %v", err)
	}
	first.Edition = "MUTATED"
	first.Sectors = append(first.Sectors, countrypack.Sector{Code: "9999", Label: "Mutated"})
	first.Notices["mutated"] = countrypack.NoticeFamily{}

	second, err := cache.defaultPack(activeClock())
	if err != nil {
		t.Fatalf("second Default = %v", err)
	}
	if second.Edition == "MUTATED" {
		t.Fatal("Default returned a shared pack")
	}
	for _, sector := range second.Sectors {
		if sector.Code == "9999" {
			t.Fatal("Default shared the sectors slice")
		}
	}
	if _, ok := second.Notices["mutated"]; ok {
		t.Fatal("Default shared the notices map")
	}

	future := clock.NewFixedClock(time.Date(2036, time.January, 1, 12, 0, 0, 0, time.UTC))
	if _, err := cache.defaultPack(future); err == nil || !strings.Contains(err.Error(), "edition") {
		t.Fatalf("inactive Default error = %v, want edition failure", err)
	}
}

func TestDefaultReturnsIndependentPacks(t *testing.T) {
	t.Parallel()
	first, err := Default(activeClock())
	if err != nil {
		t.Fatalf("Default = %v", err)
	}
	first.Edition = "MUTATED"
	second, err := Default(activeClock())
	if err != nil {
		t.Fatalf("second Default = %v", err)
	}
	if second.Edition == "MUTATED" {
		t.Fatal("Default returned a shared pack")
	}
}

func TestDefaultRetriesAfterFailedLoad(t *testing.T) {
	t.Parallel()
	var cache packCache
	future := clock.NewFixedClock(time.Date(2036, time.January, 1, 12, 0, 0, 0, time.UTC))
	if _, err := cache.defaultPack(future); err == nil {
		t.Fatal("Default with inactive clock succeeded")
	}
	if _, err := cache.defaultPack(activeClock()); err != nil {
		t.Fatalf("Default after failed load = %v", err)
	}
}

func TestCheckClockRejectsInvalidPacks(t *testing.T) {
	t.Parallel()
	base := &countrypack.Pack{
		ValidFrom:  "2026-01-01",
		ValidUntil: "2026-12-31",
		Timezone:   "UTC",
		Notices: map[string]countrypack.NoticeFamily{
			"notice": {Templates: []countrypack.NoticeTemplate{
				{EffectiveFrom: "2026-01-01"},
			}},
		},
	}
	at := time.Date(2026, time.June, 1, 12, 0, 0, 0, time.UTC)
	if err := checkClock(base, at); err != nil {
		t.Fatalf("valid pack rejected: %v", err)
	}

	badFrom := *base
	badFrom.ValidFrom = "not-a-date"
	if err := checkClock(&badFrom, at); err == nil || !strings.Contains(err.Error(), "validFrom") {
		t.Fatalf("invalid validFrom error = %v", err)
	}
	badUntil := *base
	badUntil.ValidUntil = "not-a-date"
	if err := checkClock(&badUntil, at); err == nil || !strings.Contains(err.Error(), "validUntil") {
		t.Fatalf("invalid validUntil error = %v", err)
	}
	reversed := *base
	reversed.ValidUntil = "2025-12-31"
	if err := checkClock(&reversed, at); err == nil || !strings.Contains(err.Error(), "after") {
		t.Fatalf("reversed range error = %v", err)
	}
	inactive := *base
	inactive.ValidFrom = "2027-01-01"
	inactive.ValidUntil = "2027-12-31"
	if err := checkClock(&inactive, at); err == nil || !strings.Contains(err.Error(), "edition") {
		t.Fatalf("inactive edition error = %v", err)
	}
	missingNotice := *base
	missingNotice.Notices = map[string]countrypack.NoticeFamily{
		"notice": {Templates: []countrypack.NoticeTemplate{{EffectiveFrom: "2026-01-01", EffectiveUntil: "2026-02-01"}}},
	}
	if err := checkClock(&missingNotice, at); err == nil || !strings.Contains(err.Error(), "notices") {
		t.Fatalf("inactive notice error = %v", err)
	}
}

func TestCloneCoversEveryValueKind(t *testing.T) {
	t.Parallel()
	var nilPack *countrypack.Pack
	if clonePack(nilPack) != nil {
		t.Fatal("clone of nil pack is non-nil")
	}
	if cloneValue(reflect.Value{}) != (reflect.Value{}) {
		t.Fatal("clone of invalid value is non-zero")
	}

	type fixture struct {
		Pointer  *int
		NilPtr   *int
		Slice    []*int
		NilSlice []int
		Array    [2]*int
		Map      map[string]*int
		NilMap   map[string]int
		Any      any
		NilAny   any
		Guard    celguard.Guard
		GuardPtr *celguard.Guard
	}
	one, two := 1, 2
	guard := &celguard.Guard{Name: "g", Expression: "true"}
	in := fixture{
		Pointer:  &one,
		Slice:    []*int{&one, &two},
		Array:    [2]*int{&one, &two},
		Map:      map[string]*int{"one": &one},
		Any:      &one,
		Guard:    *guard,
		GuardPtr: guard,
	}
	out := cloneValue(reflect.ValueOf(in)).Interface().(fixture)
	if out.Pointer == in.Pointer || *out.Pointer != 1 {
		t.Fatalf("pointer not cloned: %v", out.Pointer)
	}
	if out.NilPtr != nil || out.NilSlice != nil || out.NilMap != nil || out.NilAny != nil {
		t.Fatal("nil values changed")
	}
	if out.Slice[0] == in.Slice[0] || *out.Slice[1] != 2 || out.Array[0] == in.Array[0] {
		t.Fatal("slice or array pointers shared")
	}
	if out.Map["one"] == in.Map["one"] || *out.Map["one"] != 1 {
		t.Fatal("map values shared")
	}
	if out.Any.(*int) == in.Any.(*int) {
		t.Fatal("interface value shared")
	}
	if out.GuardPtr != guard || out.Guard.Name != guard.Name {
		t.Fatal("immutable guard not shared")
	}

	*out.Pointer = 9
	*out.Slice[0] = 8
	*out.Array[1] = 7
	*out.Map["one"] = 6
	if one != 1 || two != 2 {
		t.Fatal("mutating clone changed the original")
	}
}
