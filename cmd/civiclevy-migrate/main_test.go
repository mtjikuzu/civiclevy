package main

import (
	"bytes"
	"errors"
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
		{[]string{"-csv", "screen"}, "screen", "text/csv", 200},
		{[]string{"screen"}, "screen", "application/json", 200},
		{[]string{"release"}, "release", "application/json", 409},
		{[]string{"screen-operators"}, "screen-operators", "application/json", 200},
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
	for _, args := range [][]string{{"-csv", "import"}, {"-csv", "release"}, {"-csv", "screen-operators"}, {"-source", "legacy", "screen"}} {
		if run(t.Context(), args, nil, io.Discard) == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("write refused") }

func TestMigrationRefusesBadInvocationsAndUnreachableRegistries(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"unknown flag":         {"-unknown", "preview"},
		"no operation":         nil,
		"unknown operation":    {"purge"},
		"two operations":       {"preview", "import"},
		"source outside it":    {"-source", "legacy", "import"},
		"csv outside preview":  {"-csv", "resolve"},
		"unparsable endpoint":  {"-url", "http://[::1", "preview"},
		"control in endpoint":  {"-url", "http://127.0.0.1:8080\x7f", "preview"},
		"unreachable registry": {"-url", "http://127.0.0.1:1", "preview"},
	} {
		var output bytes.Buffer
		if err := run(t.Context(), args, strings.NewReader("body"), &output); err == nil || output.Len() != 0 {
			t.Errorf("%s: err=%v output=%q", name, err, output.String())
		}
	}
}

func TestMigrationDoesNotFollowRedirects(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/migrations/import" {
			t.Errorf("redirect followed to %s", r.URL.Path)
		}
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	err := run(t.Context(), []string{"-url", srv.URL, "import"}, strings.NewReader("body"), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "302") {
		t.Fatalf("redirect = %v", err)
	}
}

func TestMigrationReportsAnUnreadableOrUnwritableResponse(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "response")
	}))
	t.Cleanup(srv.Close)
	if err := run(t.Context(), []string{"-url", srv.URL, "import"}, strings.NewReader("body"), failingWriter{}); err == nil {
		t.Fatal("a response that could not be written was reported as delivered")
	}
	truncated := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, "short")
	}))
	t.Cleanup(truncated.Close)
	var output bytes.Buffer
	if err := run(t.Context(), []string{"-url", truncated.URL, "import"}, strings.NewReader("body"), &output); err == nil {
		t.Fatal("a truncated response was reported as delivered")
	}
}

func TestMigrationSendsNoSourceQueryByDefault(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.Header.Get(auth.SyntheticPrincipalHeader) != "" {
			t.Errorf("unexpected query %q or principal %q", r.URL.RawQuery, r.Header.Get(auth.SyntheticPrincipalHeader))
		}
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)
	var output bytes.Buffer
	if err := run(t.Context(), []string{"-url", srv.URL, "preview"}, strings.NewReader("body"), &output); err != nil || output.String() != "ok" {
		t.Fatal(err, output.String())
	}
}

func TestExecuteReturnsTheExitCode(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/migrations/release" {
			w.WriteHeader(http.StatusConflict)
		}
	}))
	t.Cleanup(srv.Close)
	for args, want := range map[string]int{"import": 0, "release": 1, "purge": 1} {
		if got := execute(t.Context(), []string{"-url", srv.URL, args}, strings.NewReader("body"), io.Discard); got != want {
			t.Errorf("%s exited %d, want %d", args, got, want)
		}
	}
}
