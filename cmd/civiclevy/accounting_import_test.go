package main

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestAccountingImportCommand(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	for _, url := range []string{"", "://bad", storetest.URL(t)} {
		if start(t.Context(), func(string) string { return url }, &out, "accounting-import") != 1 || out.Len() != 0 {
			t.Fatalf("unexpected success or partial output %q", out.String())
		}
	}
	url := storetest.MigratedURL(t)
	// Deployment startup supplies the Accounting grants on the core job tables.
	st, err := accounting.OpenStore(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}
	if start(t.Context(), func(string) string { return url }, &out, "accounting-import") != 0 {
		t.Fatal("import command failed")
	}
	var run accounting.JobRun
	if err := json.Unmarshal(out.Bytes(), &run); err != nil || run.Kind != "import" || run.State != "finished" || run.Processed != 0 {
		t.Fatalf("empty import = %s, %v", out.String(), err)
	}
}
