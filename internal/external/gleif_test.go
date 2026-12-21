package external

import (
	"testing"
	"testing/fstest"
)

func TestLocalGLEIFOnlyReturnsConsistentSnapshots(t *testing.T) {
	t.Parallel()
	const lei = "TEST00SYNTHETICAAA22"
	files := fstest.MapFS{}
	dir := LocalGLEIF{Files: files}
	for _, key := range []string{lei, "TEST00SYNTHETICAAA23"} {
		if _, ok := dir.Lookup(key); ok {
			t.Fatal("unexpected record")
		}
	}
	for _, record := range []string{
		`{`, `{"lei":"TEST00SYNTHETICBBB80","legal_name":"Wrong entity"}`,
		`{"lei":"TEST00SYNTHETICAAA22","legal_name":" "}`,
		`{"lei":"TEST00SYNTHETICAAA22","legal_name":"Test","direct_parent_lei":"TEST00SYNTHETICAAA22"}`,
		`{"lei":"TEST00SYNTHETICAAA22","legal_name":"Test","ultimate_parent_lei":"TEST00SYNTHETICBBB81"}`,
	} {
		files[lei+".json"] = &fstest.MapFile{Data: []byte(record)}
		if _, ok := dir.Lookup(lei); ok {
			t.Fatalf("accepted %s", record)
		}
	}
	files[lei+".json"] = &fstest.MapFile{Data: []byte(`{"lei":"TEST00SYNTHETICAAA22","legal_name":"Test","ultimate_parent_lei":"TEST00SYNTHETICBBB80"}`)}
	if m, ok := dir.Lookup(lei); !ok || m.LEI != lei || m.UltimateParentLEI != "TEST00SYNTHETICBBB80" {
		t.Fatalf("metadata = %+v", m)
	}
}
