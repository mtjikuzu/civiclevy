package party

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/server"
)

const createPath = "/api/v1/parties/drafts"

func TestE12jOpenFullApplicationIncludingReturnedConflictsByReference(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	d := createDraft(t, s, tokenOwner, "individual", purposeFull, map[string]any{})
	for _, state := range []string{"draft", "submitted", "held", "returned"} {
		setApplicationState(t, s, d.Reference, state)
		rec := s.request(t, tokenOwner, http.MethodPost, createPath, createBody(t, "organisation", purposeFull, map[string]any{}), "")
		assertStatus(t, rec, http.StatusConflict)
		if !strings.Contains(decodeProblem(t, rec).Detail, d.Reference) {
			t.Fatalf("%s conflict missing reference", state)
		}
	}
	createDraft(t, s, tokenOther, "individual", purposeFull, map[string]any{})
	for range 6 {
		createDraft(t, s, tokenMakerA, "individual", purposeFull, map[string]any{})
	}
}

func setApplicationState(t *testing.T, s *testServer, ref, state string) {
	t.Helper()
	if _, err := s.store.Exec(t.Context(), "UPDATE party_application SET state=$1 WHERE reference=$2", state, ref); err != nil {
		t.Fatal(err)
	}
}

func restartParty(s *testServer, elapsed time.Duration) {
	c := clock.NewFixedClock(fixedInstant.Add(elapsed))
	svc := NewService(s.store, s.svc.pack, audit.NewWriter(c), c)
	s.handler = server.New(c, server.ReadinessFunc(func(context.Context) error { return nil }), slog.New(slog.DiscardHandler), testResolver(), server.WithRoute("/api/v1/parties/", NewHandler(svc)))
}

func TestE12jSixthCreateWithinHourRefusedAcrossRestartWithoutDraft(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	for range 5 {
		d := createDraft(t, s, tokenOwner, "individual", purposeFull, map[string]any{})
		setApplicationState(t, s, d.Reference, "cancelled")
	}
	body := createBody(t, "individual", purposeFull, map[string]any{})
	for range 2 {
		rec := s.request(t, tokenOwner, http.MethodPost, createPath, body, "")
		assertStatus(t, rec, http.StatusTooManyRequests)
		if got := rec.Header().Get("Retry-After"); got != fixedInstant.Add(time.Hour).Format(http.TimeFormat) {
			t.Fatalf("retry time = %q", got)
		}
		if n := scalarInt(t, s.store, "SELECT count(*) FROM party_application"); n != 5 {
			t.Fatalf("stored %d applications", n)
		}
		restartParty(s, time.Minute)
	}
	restartParty(s, time.Hour)
	createDraft(t, s, tokenOwner, "individual", purposeFull, map[string]any{})
}

func TestE12jConcurrentCreatesStoreOneDraft(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	body := createBody(t, "individual", purposeFull, map[string]any{})
	results := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { results <- s.request(t, tokenOwner, http.MethodPost, createPath, body, "") }()
	}
	a, b := <-results, <-results
	if b.Code == http.StatusCreated {
		a, b = b, a
	}
	assertStatus(t, a, http.StatusCreated)
	assertStatus(t, b, http.StatusConflict)
	if !strings.Contains(decodeProblem(t, b).Detail, decodeDraft(t, a).Reference) {
		t.Fatal("missing concurrent draft reference")
	}
}

func TestE12jRollingLimitUsesPackAndCountsIdempotentCreateOnce(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.svc.pack.ApplicationCreates.Maximum = 2
	s.svc.pack.ApplicationCreates.WindowMinutes = 15
	body := createBody(t, "individual", purposeFull, map[string]any{})
	first := s.request(t, tokenOwner, http.MethodPost, createPath, body, "first-create")
	assertStatus(t, first, http.StatusCreated)
	replay := s.request(t, tokenOwner, http.MethodPost, createPath, body, "first-create")
	assertStatus(t, replay, http.StatusCreated)
	if first.Body.String() != replay.Body.String() {
		t.Fatal("create replay changed")
	}
	setApplicationState(t, s, decodeDraft(t, first).Reference, "cancelled")
	restartParty(s, 10*time.Minute)
	second := createDraft(t, s, tokenOwner, "individual", purposeFull, map[string]any{})
	setApplicationState(t, s, second.Reference, "rejected")
	limited := s.request(t, tokenOwner, http.MethodPost, createPath, body, "")
	assertStatus(t, limited, http.StatusTooManyRequests)
	if got := limited.Header().Get("Retry-After"); got != fixedInstant.Add(15*time.Minute).Format(http.TimeFormat) {
		t.Fatalf("retry time = %q", got)
	}
	createDraft(t, s, tokenOther, "individual", purposeFull, map[string]any{})
	restartParty(s, 15*time.Minute)
	createDraft(t, s, tokenOwner, "individual", purposeFull, map[string]any{})
}
