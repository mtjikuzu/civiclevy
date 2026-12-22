package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/micro"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

const fieldToken = "maker-a"

func fieldJourney(t *testing.T) (string, *store.Store, http.Handler) {
	t.Helper()
	dir := kit(t)
	if _, err := invoke(dir, answers, "capture"); err != nil {
		t.Fatal(err)
	}
	keys, err := invoke(dir, "", "public-key")
	if err != nil {
		t.Fatal(err)
	}
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	st := storetest.New(t)
	svc := party.NewService(st, pack, audit.NewWriter(c), c)
	if err = svc.SetFieldKeys(keys); err != nil {
		t.Fatal(err)
	}
	resolver := auth.NewSyntheticResolver(map[string]auth.Principal{fieldToken: {ID: "officer-1", Roles: []auth.Role{auth.RoleMaker}, Office: "A", Offices: []auth.Office{"A"}}})
	return dir, st, server.New(c, server.ReadinessFunc(func(context.Context) error { return nil }), slog.New(slog.DiscardHandler), resolver, server.WithRoute("/api/v1/parties/", party.NewHandler(svc)))
}

func checkFieldCapture(t *testing.T, st *store.Store, ref string, want int) {
	t.Helper()
	for _, check := range []struct {
		query string
		args  []any
		want  int
	}{
		{"SELECT count(*) FROM party_application", nil, want},
		{"SELECT count(*) FROM party_application WHERE reference=$1 AND state='draft' AND source='assisted' AND maker='officer-1' AND office='A' AND revision=1", []any{ref}, want},
		{"SELECT count(*) FROM history_record WHERE target=$1 AND action='draft_created'", []any{ref}, want},
		{"SELECT count(*) FROM field_packet", nil, want},
		{"SELECT count(*) FROM taxpayer", nil, 0},
	} {
		var n int
		if err := st.QueryRow(t.Context(), check.query, check.args...).Scan(&n); err != nil || n != check.want {
			t.Fatalf("%s: got %d want %d (%v)", check.query, n, check.want, err)
		}
	}
}

func reconnectFieldKit(t *testing.T, dir string, h http.Handler, lose bool) (string, string) {
	t.Helper()
	var response bytes.Buffer
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		response.Write(rec.Body.Bytes())
		if lose {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	}))
	var out bytes.Buffer
	err := syncOnce(t.Context(), dir, srv.URL, fieldToken, &out)
	srv.Close()
	if (err != nil) != lose {
		t.Fatal(err, response.String())
	}
	var receipt micro.Receipt
	if json.Unmarshal(response.Bytes(), &receipt) != nil || receipt.Reference == "" {
		t.Fatal(response.String())
	}
	return receipt.Reference, out.String()
}

func TestE14hLostReplyReconnectReturnsSameReferenceAndClearsQueue(t *testing.T) {
	t.Parallel()
	dir, st, h := fieldJourney(t)
	var ref string
	for _, step := range []struct {
		lose    bool
		pending string
	}{{true, "1 pending\n"}, {false, "0 pending\n"}} {
		received, output := reconnectFieldKit(t, dir, h, step.lose)
		if step.lose {
			ref = received
		} else if ref != received || !strings.Contains(output, ref) {
			t.Fatal("reference changed or missing")
		}
		checkFieldCapture(t, st, ref, 1)
		if status, err := invoke(dir, "", "status"); err != nil || status != step.pending {
			t.Fatal(status, err)
		}
	}
}

func TestE14hAlteredPacketFailsWithoutDraftOrTIN(t *testing.T) {
	t.Parallel()
	dir, st, h := fieldJourney(t)
	queue := filepath.Join(dir, "queue")
	files, err := os.ReadDir(queue)
	if err != nil || len(files) != 1 {
		t.Fatal(err)
	}
	path := filepath.Join(queue, files[0].Name())
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, local := range []bool{false, true} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body micro.Envelope
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				t.Error("invalid envelope")
				return
			}
			body.Signed[0] ^= 1
			raw, _ := json.Marshal(body)
			r.Body = io.NopCloser(bytes.NewReader(raw))
			h.ServeHTTP(w, r)
		}))
		if local {
			data[0] ^= 1
			if err = os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		err = syncOnce(t.Context(), dir, srv.URL, fieldToken, io.Discard)
		srv.Close()
		expected := "invalid signed packet"
		if local {
			expected = "cannot verify queued packet"
		}
		if err == nil || !strings.Contains(err.Error(), expected) || strings.Contains(err.Error(), "Lovelace") {
			t.Fatal("unsafe or missing error")
		}
		if _, err = os.Stat(path); err != nil {
			t.Fatal(err)
		}
		checkFieldCapture(t, st, "", 0)
	}
}

func TestFieldSyncAutomaticallyRetriesAndRequiresMatchingReceipt(t *testing.T) {
	t.Parallel()
	dir := kit(t)
	if _, err := invoke(dir, answers, "capture"); err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("Idempotency-Key")
		switch attempts.Add(1) {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		case 2:
			id = "different"
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"id": id, "reference": "draft-abcdefghijklmnopqrstuvwxyz"})
	}))
	defer srv.Close()
	for _, step := range []struct {
		attempts int32
		pending  string
		success  bool
	}{{2, "1 pending\n", false}, {3, "0 pending\n", true}} {
		out, err := invoke(dir, "", "sync", "-server", srv.URL, "-principal", fieldToken)
		if attempts.Load() != step.attempts || (err == nil) != step.success {
			t.Fatal(attempts.Load(), err, out)
		}
		if status, err := invoke(dir, "", "status"); err != nil || status != step.pending {
			t.Fatal(status, err)
		}
	}
}

func TestFieldReceiptRequiresPacketAndDraftReference(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ data, want string }{
		{`{"id":"one","reference":"draft-abc"}`, "draft-abc"},
		{`{"id":"two","reference":"draft-abc"}`, ""},
		{`{"id":"one","reference":"draft-"}`, ""},
		{`{"id":"one","reference":"draft-abc\nextra"}`, ""},
		{`{"id":"one"`, ""},
	} {
		ref, err := acknowledgedReference([]byte(tc.data), "one")
		if ref != tc.want || (err == nil) != (tc.want != "") {
			t.Fatal(tc.data, ref, err)
		}
	}
}

func TestFieldSyncRejectsInvalidSettingsBeforeReadingQueue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args   []string
		reason string
	}{
		{[]string{"sync"}, "expected -server"},
		{[]string{"sync", "-server"}, "flag needs an argument"},
		{[]string{"sync", "-server", "http://registry.example.test", "-principal", fieldToken}, "HTTPS"},
		{[]string{"sync", "-server", "https://name@registry.example.test", "-principal", fieldToken}, "HTTPS"},
	} {
		if _, err := invoke("", "", tc.args...); err == nil || !strings.Contains(err.Error(), tc.reason) {
			t.Fatal(tc.args, err)
		}
	}
}

func TestFieldSyncRetainsPacketOnRedirectAndCancellation(t *testing.T) {
	t.Parallel()
	dir := kit(t)
	if _, err := invoke(dir, answers, "capture"); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			t.Error("followed redirect")
		}
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	for _, cancel := range []bool{false, true} {
		ctx, stop := context.WithCancel(t.Context())
		if cancel {
			stop()
		}
		err := synchronize(ctx, dir, []string{"-server", srv.URL, "-principal", fieldToken}, io.Discard)
		stop()
		if err == nil || cancel != errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if status, err := invoke(dir, "", "status"); err != nil || status != "1 pending\n" {
			t.Fatal(status, err)
		}
	}
}
