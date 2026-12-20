package delivery

import (
	"reflect"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
)

func TestFilterJSONProjectsDataPrefixedScalarsAndNestedArrayObjects(t *testing.T) {
	t.Parallel()
	assertDataPrefixedScalar(t)
	assertArrayObjectProjection(t)
	assertEmptyNestedProjectionRemoved(t)
}

func assertDataPrefixedScalar(t *testing.T) {
	t.Helper()
	grant := auth.Principal{Fields: []string{"/data/nested/leaf"}}
	got := filterJSON(grant, "", map[string]any{
		"nested": map[string]any{"leaf": "kept", "hidden": "dropped"},
		"other":  "dropped",
	})
	want := map[string]any{"nested": map[string]any{"leaf": "kept"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("filterJSON = %v, want %v", got, want)
	}
}

func assertArrayObjectProjection(t *testing.T) {
	t.Helper()
	grant := auth.Principal{Fields: []string{"/items/0/name"}}
	got := filterJSON(grant, "", map[string]any{
		"items": []any{
			map[string]any{"name": "first", "secret": "hidden"},
			map[string]any{"name": "second"},
		},
	})
	want := map[string]any{"items": []any{map[string]any{"name": "first"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("filterJSON = %v, want %v", got, want)
	}
}

func assertEmptyNestedProjectionRemoved(t *testing.T) {
	t.Helper()
	grant := auth.Principal{Fields: []string{"/allowed"}}
	got := filterJSON(grant, "", map[string]any{
		"allowed": "kept",
		"nested":  map[string]any{"secret": "hidden"},
	})
	want := map[string]any{"allowed": "kept"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("filterJSON = %v, want %v", got, want)
	}
}
