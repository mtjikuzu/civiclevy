package countrypack

import (
	"bytes"
	"testing"
)

func TestE10aPackLoadRejectsMalformedInput(t *testing.T) {
	t.Parallel()
	if _, err := Load([]byte(`{"name":`), nil); err == nil {
		t.Fatal("Load truncated JSON = nil, want error")
	}
	if _, err := Load(append(validPackBytes(t), []byte(` {"extra":true}`)...), testClock()); err == nil {
		t.Fatal("Load trailing JSON value = nil, want error")
	}
	if _, err := Load(append(validPackBytes(t), []byte(` !`)...), testClock()); err == nil {
		t.Fatal("Load trailing garbage = nil, want error")
	}
	pack, err := Load(validPackBytes(t), nil)
	if err != nil {
		t.Fatalf("Load with nil clock: %v", err)
	}
	if enabled, found := pack.GrantEnabled("no-such-grant"); found || enabled {
		t.Fatalf("GrantEnabled unknown = %v, %v; want false, false", enabled, found)
	}
	if bytes.Equal(validPackBytes(t), nil) {
		t.Fatal("pack bytes unexpectedly empty")
	}
}
