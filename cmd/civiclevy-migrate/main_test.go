package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
)

func TestMigrationCommands(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args        []string
		path, media string
		status      int
	}{
		{[]string{"-source", "test file", "-csv", "preview"}, "preview?source=test+file", "text/csv", 200},
		{[]string{"resolve"}, "resolve", "application/json", 403},
		{[]string{"import"}, "import", "application/json", 200},
		{[]string{"reconcile"}, "reconcile", "application/json", 200},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, err := io.ReadAll(r.Body)
			if err != nil || string(b) != "body" || r.Method != "POST" || r.RequestURI != "/api/v1/migrations/"+tc.path || r.Header.Get("Content-Type") != tc.media || r.Header.Get(auth.SyntheticPrincipalHeader) != "maker-a" {
				t.Errorf("unexpected request %v", r)
			}
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, "response")
		}))
		t.Cleanup(srv.Close)
		var output bytes.Buffer
		err := run(t.Context(), append([]string{"-url", srv.URL, "-principal", "maker-a"}, tc.args...), strings.NewReader("body"), &output)
		if (err == nil) != (tc.status == 200) || output.String() != "response" {
			t.Fatal(err, output.String())
		}
	}
	if run(t.Context(), []string{"-csv", "import"}, nil, io.Discard) == nil {
		t.Fatal("accepted CSV for import command")
	}
}
