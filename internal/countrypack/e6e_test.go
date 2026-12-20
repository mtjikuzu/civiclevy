package countrypack

import (
	"testing"
)

func TestE6eCompulsoryPackPolicy(t *testing.T) {
	t.Parallel()
	var nilPack *Pack
	if nilPack.HasCompulsorySource("audit") {
		t.Fatal("nil pack HasCompulsorySource = true, want false")
	}
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("Default pack = %v", err)
	}
	if !pack.HasCompulsorySource("audit") {
		t.Fatal("default pack HasCompulsorySource(audit) = false, want true")
	}
	if pack.HasCompulsorySource("not_a_source") {
		t.Fatal("default pack HasCompulsorySource(unknown) = true, want false")
	}
	if _, err := loadMutated(t, func(m map[string]any) {
		set(m, "compulsory", map[string]any{"sources": []any{}})
	}); err == nil {
		t.Fatal("pack without compulsory sources = nil error, want error")
	} else {
		assertNamedFailure(t, err, "compulsory.sources", "")
	}
	if _, err := loadMutated(t, func(m map[string]any) {
		compulsory := obj(m, "compulsory")
		sources := arr(compulsory, "sources")
		first := sources[0].(map[string]any)
		set(compulsory, "sources", append(sources, map[string]any{"code": first["code"], "label": "Dup"}))
	}); err == nil {
		t.Fatal("pack with duplicate compulsory source = nil error, want error")
	} else {
		assertNamedFailure(t, err, "compulsory.sources", "")
	}
	if enabled, ok := pack.GrantEnabled("missing grant"); ok || enabled {
		t.Fatalf("GrantEnabled(missing) = %v, %v, want false, false", enabled, ok)
	}
}

func TestE6ePackLoadMalformedJSON(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	if _, err := Load([]byte("{"), nil); err == nil {
		t.Fatal("Load malformed JSON with nil clock = nil error, want error")
	}
	if _, err := Load(append(validPackBytes(t), []byte(" {}")...), testClock()); err == nil {
		t.Fatal("Load trailing JSON value = nil error, want error")
	}
	if _, err := Load(append(validPackBytes(t), []byte(" x")...), testClock()); err == nil {
		t.Fatal("Load trailing garbage = nil error, want error")
	}
}
