package idempotency

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func principal() auth.Principal {
	return auth.Principal{
		ID:    domain.PrincipalID("principal-1"),
		Roles: []auth.Role{auth.RoleApplicant},
	}
}

func newRequest(t *testing.T, method, body, key string, p auth.Principal) *http.Request {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, "/applications", strings.NewReader(body))
	if key != "" {
		req.Header.Set(HeaderKey, key)
	}
	req = req.WithContext(auth.WithPrincipal(req.Context(), p))
	return req
}

func okHandler(status int, body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
}

// storeWithPoolLimit provisions a migrated store whose pool is capped at
// maxConns connections, exposing whether any code path holds a connection
// while waiting for another.
func storeWithPoolLimit(t *testing.T, maxConns int) *store.Store {
	t.Helper()
	u, err := url.Parse(storetest.URL(t))
	if err != nil {
		t.Fatalf("parse test database URL: %v", err)
	}
	q := u.Query()
	q.Set("pool_max_conns", strconv.Itoa(maxConns))
	u.RawQuery = q.Encode()

	s, err := store.New(t.Context(), u.String())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	t.Cleanup(s.Close)
	if err := s.Init(t.Context()); err != nil {
		t.Fatalf("store.Init: %v", err)
	}
	return s
}

func TestReplaySameKeySameContent(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	handler := New(s).Handler(okHandler(http.StatusCreated, "created"))

	first := httptest.NewRecorder()
	handler.ServeHTTP(first, newRequest(t, http.MethodPost, `{"purpose":"full"}`, "key-1", principal()))

	second := httptest.NewRecorder()
	handler.ServeHTTP(second, newRequest(t, http.MethodPost, `{"purpose":"full"}`, "key-1", principal()))

	if first.Code != http.StatusCreated || second.Code != http.StatusCreated {
		t.Fatalf("statuses = %d, %d; want created both", first.Code, second.Code)
	}
	if first.Body.String() != "created" || second.Body.String() != "created" {
		t.Fatalf("bodies = %q, %q; want replayed body", first.Body.String(), second.Body.String())
	}
	if second.Header().Get("Content-Type") != "text/plain" {
		t.Fatalf("replayed Content-Type = %q, want text/plain", second.Header().Get("Content-Type"))
	}
}

func TestReplayRefreshFailsClosedWithoutChangingReceipt(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	var executions, refreshes int
	handler := New(s).WithReplayRefresh(func(_ context.Context, body []byte) ([]byte, error) {
		refreshes++
		if string(body) != "original" {
			t.Fatalf("stored receipt: %q", body)
		}
		if refreshes == 1 {
			return nil, errors.New("state unavailable")
		}
		return []byte("current"), nil
	}).Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		executions++
		w.Header().Set("Content-Length", "8")
		_, _ = w.Write([]byte("original"))
	}))
	for _, tc := range []struct {
		body   string
		status int
		want   string
	}{
		{"same", http.StatusOK, "original"},
		{"different", http.StatusConflict, ""},
		{"same", http.StatusInternalServerError, ""},
		{"same", http.StatusOK, "current"},
		{"same", http.StatusOK, "current"},
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, newRequest(t, http.MethodPost, tc.body, "refresh", principal()))
		if rec.Code != tc.status || (tc.want != "" && rec.Body.String() != tc.want) {
			t.Fatalf("response %d: %s", rec.Code, rec.Body.String())
		}
		if tc.want != "original" && (rec.Header().Get("Content-Length") != "" || strings.Contains(rec.Body.String(), "original")) {
			t.Fatal("stale response")
		}
	}
	if executions != 1 || refreshes != 3 {
		t.Fatalf("executions=%d refreshes=%d", executions, refreshes)
	}
}

func TestConflictSameKeyDifferentContent(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	handler := New(s).Handler(okHandler(http.StatusCreated, "created"))

	first := httptest.NewRecorder()
	handler.ServeHTTP(first, newRequest(t, http.MethodPost, `{"purpose":"full"}`, "key-1", principal()))

	second := httptest.NewRecorder()
	handler.ServeHTTP(second, newRequest(t, http.MethodPost, `{"purpose":"light"}`, "key-1", principal()))

	if first.Code != http.StatusCreated {
		t.Fatalf("first status = %d, want created", first.Code)
	}
	if second.Code != http.StatusConflict {
		t.Fatalf("second status = %d, want conflict", second.Code)
	}
	if ct := second.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("conflict Content-Type = %q, want application/problem+json", ct)
	}
}

func TestKeyReuseWithDifferentQueryIsConflict(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	handler := New(s).Handler(okHandler(http.StatusCreated, "created"))

	firstReq := newRequest(t, http.MethodPost, `{"purpose":"full"}`, "key-1", principal())
	firstReq.URL.RawQuery = "office=A"
	first := httptest.NewRecorder()
	handler.ServeHTTP(first, firstReq)

	secondReq := newRequest(t, http.MethodPost, `{"purpose":"full"}`, "key-1", principal())
	secondReq.URL.RawQuery = "office=B"
	second := httptest.NewRecorder()
	handler.ServeHTTP(second, secondReq)

	if first.Code != http.StatusCreated {
		t.Fatalf("first status = %d, want created", first.Code)
	}
	if second.Code != http.StatusConflict {
		t.Fatalf("second status = %d, want conflict (different query is different content)", second.Code)
	}
}

func TestInProgressDuplicateReturns409WithRetryAfter(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)

	started := make(chan struct{})
	release := make(chan struct{})
	handler := New(s).Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("created"))
	}))

	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, newRequest(t, http.MethodPost, `{"purpose":"full"}`, "key-1", principal()))
		firstDone <- rec
	}()

	<-started
	second := httptest.NewRecorder()
	handler.ServeHTTP(second, newRequest(t, http.MethodPost, `{"purpose":"full"}`, "key-1", principal()))

	if second.Code != http.StatusConflict {
		t.Fatalf("in-progress duplicate status = %d, want 409", second.Code)
	}
	if second.Header().Get("Retry-After") == "" {
		t.Fatal("in-progress duplicate is missing Retry-After header")
	}
	if ct := second.Header().Get("Content-Type"); ct != api.ProblemMediaType {
		t.Fatalf("in-progress duplicate Content-Type = %q, want %q", ct, api.ProblemMediaType)
	}

	close(release)
	first := <-firstDone
	if first.Code != http.StatusCreated {
		t.Fatalf("first status = %d, want created", first.Code)
	}
}

func TestServerErrorNotStoredAndRetryReexecutes(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)

	var runs atomic.Int32
	handler := New(s).Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		runs.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	}))

	first := httptest.NewRecorder()
	handler.ServeHTTP(first, newRequest(t, http.MethodPost, `{"purpose":"full"}`, "key-1", principal()))
	second := httptest.NewRecorder()
	handler.ServeHTTP(second, newRequest(t, http.MethodPost, `{"purpose":"full"}`, "key-1", principal()))

	if first.Code != http.StatusInternalServerError || second.Code != http.StatusInternalServerError {
		t.Fatalf("statuses = %d, %d; want 500 both", first.Code, second.Code)
	}
	if got := runs.Load(); got != 2 {
		t.Fatalf("handler ran %d times, want 2 (a 5xx is not stored)", got)
	}
}

func TestCompletionFailureDoesNotAllowReexecution(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)

	var runs atomic.Int32
	m := New(s)
	m.completeStep = func(context.Context, string, string, *httptest.ResponseRecorder) error {
		return errors.New("injected completion failure")
	}
	handler := m.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		runs.Add(1)
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("created"))
	}))

	first := httptest.NewRecorder()
	handler.ServeHTTP(first, newRequest(t, http.MethodPost, `{"purpose":"full"}`, "key-1", principal()))
	second := httptest.NewRecorder()
	handler.ServeHTTP(second, newRequest(t, http.MethodPost, `{"purpose":"full"}`, "key-1", principal()))

	if first.Code != http.StatusCreated {
		t.Fatalf("first status = %d, want 201 (handler response still returned)", first.Code)
	}
	if second.Code != http.StatusConflict {
		t.Fatalf("second status = %d, want 409 (in-progress row blocks re-execution)", second.Code)
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("handler ran %d times, want exactly 1 (completion failure must not allow re-execution)", got)
	}
}

func TestConcurrentDuplicatesExecuteHandlerOnce(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)

	var runs atomic.Int32
	start := make(chan struct{})
	handler := New(s).Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		runs.Add(1)
		time.Sleep(50 * time.Millisecond)
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("created"))
	}))

	recs := make([]*httptest.ResponseRecorder, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, newRequest(t, http.MethodPost, `{"purpose":"full"}`, "shared-key", principal()))
			recs[i] = rec
		}(i)
	}
	close(start)
	wg.Wait()

	if got := runs.Load(); got != 1 {
		t.Fatalf("handler ran %d times, want exactly 1", got)
	}
	created := 0
	for i, rec := range recs {
		switch rec.Code {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
		default:
			t.Fatalf("request %d status = %d, want 201 or 409", i, rec.Code)
		}
	}
	if created == 0 {
		t.Fatal("no request observed the committed handler response")
	}
}

func TestMiddlewareHoldsNoTransactionWhileHandlerRuns(t *testing.T) {
	t.Parallel()
	s := storeWithPoolLimit(t, 1)

	var ran atomic.Int32
	handler := New(s).Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ran.Add(1)
		// The handler needs its own connection. If the middleware still held a
		// transaction while the handler ran, this acquire would deadlock on a
		// one-connection pool.
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if err := s.WithTx(ctx, func(_ context.Context, _ pgx.Tx) error {
			return nil
		}); err != nil {
			t.Errorf("handler store.WithTx failed: %v", err)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("created"))
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, newRequest(t, http.MethodPost, `{"purpose":"full"}`, "key-1", principal()))

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want created", rec.Code)
	}
	if got := ran.Load(); got != 1 {
		t.Fatalf("handler ran %d times, want 1", got)
	}
}

func TestBodyOverLimitReturns413(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)

	var runs atomic.Int32
	handler := New(s).Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		runs.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))

	req := newRequest(t, http.MethodPost, strings.Repeat("a", api.MaxRequestBytes+1), "key-1", principal())
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status = %d, want 413", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != api.ProblemMediaType {
		t.Fatalf("Content-Type = %q, want %q", ct, api.ProblemMediaType)
	}
	if got := runs.Load(); got != 0 {
		t.Fatalf("handler ran %d times, want 0 (body rejected before execute)", got)
	}
}

func TestNonMutatingPassesThrough(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	var runs atomic.Int32
	handler := New(s).Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		runs.Add(1)
		w.WriteHeader(http.StatusOK)
	}))

	req := newRequest(t, http.MethodGet, "", "key-1", principal())
	handler.ServeHTTP(httptest.NewRecorder(), req)
	handler.ServeHTTP(httptest.NewRecorder(), req)

	if got := runs.Load(); got != 2 {
		t.Fatalf("GET handler ran %d times, want 2 (no idempotency)", got)
	}
}

func TestMutatingWithoutKeyPassesThrough(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	var runs atomic.Int32
	handler := New(s).Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		runs.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))

	req := newRequest(t, http.MethodPost, `{"purpose":"full"}`, "", principal())
	handler.ServeHTTP(httptest.NewRecorder(), req)
	handler.ServeHTTP(httptest.NewRecorder(), req)

	if got := runs.Load(); got != 2 {
		t.Fatalf("POST without key handler ran %d times, want 2", got)
	}
}

func TestKeysScopedToPrincipal(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	var runs atomic.Int32
	handler := New(s).Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		runs.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))

	other := principal()
	other.ID = domain.PrincipalID("principal-2")

	handler.ServeHTTP(httptest.NewRecorder(), newRequest(t, http.MethodPost, `{"purpose":"full"}`, "key-1", principal()))
	handler.ServeHTTP(httptest.NewRecorder(), newRequest(t, http.MethodPost, `{"purpose":"full"}`, "key-1", other))

	if got := runs.Load(); got != 2 {
		t.Fatalf("same key under different principals ran %d times, want 2", got)
	}
}

func TestHashRequestStableAndDistinct(t *testing.T) {
	t.Parallel()
	a := hashRequest(http.MethodPost, "/x", "", []byte("same"))
	b := hashRequest(http.MethodPost, "/x", "", []byte("same"))
	c := hashRequest(http.MethodPost, "/x", "", []byte("different"))
	d := hashRequest(http.MethodPost, "/y", "", []byte("same"))
	e := hashRequest(http.MethodPost, "/x", "q=1", []byte("same"))

	if a != b {
		t.Fatalf("same inputs hashed differently: %q vs %q", a, b)
	}
	if a == c {
		t.Fatal("different bodies produced the same hash")
	}
	if a == d {
		t.Fatal("different paths produced the same hash")
	}
	if a == e {
		t.Fatal("different query strings produced the same hash")
	}
}

func TestForbiddenReplayDoesNotReturnStoredReceipt(t *testing.T) {
	t.Parallel()
	m := New(storetest.NewRegistry(t)).WithReplayRefresh(func(context.Context, []byte) ([]byte, error) { return nil, domain.ErrForbidden })
	h := m.Handler(okHandler(http.StatusOK, "private receipt"))
	for _, want := range []int{http.StatusOK, http.StatusForbidden} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, newRequest(t, http.MethodPost, "{}", "same-key", principal()))
		if rec.Code != want {
			t.Fatalf("status %d, want %d", rec.Code, want)
		}
		if want == http.StatusForbidden && strings.Contains(rec.Body.String(), "private receipt") {
			t.Fatal("leaked cached receipt")
		}
	}
}

func TestOneTimeFieldsExcludedFromStoredResponse(t *testing.T) {
	t.Parallel()
	m := New(nil).WithoutReplayFields("secret")
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Length", "34")
	rec.Body.WriteString(`{"secret":"once","reference":"ok"}`)
	stored, err := m.replayRecord(rec)
	if err != nil || stored.Body.String() != `{"reference":"ok"}` || stored.Header().Get("Content-Length") != "" ||
		!strings.Contains(rec.Body.String(), "once") || rec.Header().Get("Content-Length") == "" {
		t.Fatalf("response=%v replay=%v error=%v", rec, stored, err)
	}
	rec.Body.Reset()
	rec.Body.WriteString("malformed")
	if _, err := m.replayRecord(rec); err == nil {
		t.Fatal("invalid JSON accepted for storage")
	}
}

func TestReservationRollbackAllowsClientRetry(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistryAdmin(t)
	_, err := st.Exec(t.Context(), `
		CREATE FUNCTION abort_reservation() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			RAISE serialization_failure;
		END $$;
		CREATE TRIGGER abort_reservation BEFORE INSERT ON idempotency_record
		FOR EACH ROW EXECUTE FUNCTION abort_reservation()`)
	if err != nil {
		t.Fatal(err)
	}
	var calls int
	handler := New(st).Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("{}"))
	}))
	post := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, newRequest(t, http.MethodPost, "{}", "retry-reservation", principal()))
		return rec
	}
	first := post()
	if calls != 0 || first.Code != http.StatusServiceUnavailable || first.Header().Get("Retry-After") != "1" ||
		!strings.Contains(first.Body.String(), "transaction_retry") {
		t.Fatalf("reservation failure = %d %s, calls = %d", first.Code, first.Body, calls)
	}
	if _, err := st.Exec(t.Context(), "DROP TRIGGER abort_reservation ON idempotency_record"); err != nil {
		t.Fatal(err)
	}
	if retry, replay := post(), post(); retry.Code != http.StatusCreated || replay.Code != retry.Code || calls != 1 {
		t.Fatalf("retry = %d, replay = %d, calls = %d", retry.Code, replay.Code, calls)
	}
}

func TestRetryAfterCrashBeforeResponseStorage(t *testing.T) {
	t.Parallel()
	for _, point := range []string{"reserved", "written", "committed"} {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			st := storetest.NewRegistry(t)
			interruptCrashProbe(t, st, point)
			checkCrashRetries(t, st)
		})
	}
}

func postCrashProbe(t *testing.T, st *store.Store, kill string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	handler := New(st).Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if kill == "reserved" {
			panic(http.ErrAbortHandler)
		}
		err := st.WithTx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "INSERT INTO technical_write_probe (note) VALUES ('one command')")
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if kill == "written" {
			panic(http.ErrAbortHandler)
		}
		if kill == "committed" {
			st.AfterCommit(r.Context(), func(context.Context) { panic(http.ErrAbortHandler) })
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("receipt"))
	}))
	handler.ServeHTTP(rec, newRequest(t, http.MethodPost, "{}", "lost", principal()))
	return rec
}

func interruptCrashProbe(t *testing.T, st *store.Store, point string) {
	t.Helper()
	defer func() {
		if got, _ := recover().(error); !errors.Is(got, http.ErrAbortHandler) {
			t.Fatalf("interruption = %v", got)
		}
	}()
	postCrashProbe(t, st, point)
}

func checkCrashRetries(t *testing.T, st *store.Store) {
	t.Helper()
	if _, err := st.Exec(t.Context(), "UPDATE idempotency_record SET created_at=now()-interval '2 days'"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if rec := postCrashProbe(t, st, ""); rec.Code != http.StatusCreated || rec.Body.String() != "receipt" {
			t.Fatalf("retry = %d %s", rec.Code, rec.Body)
		}
	}
	if count, err := st.CountRows(t.Context()); err != nil || count != 1 {
		t.Fatalf("committed writes = %d, %v", count, err)
	}
}

func TestExpiredReservationCannotDisplaceActiveCommand(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	ctx := t.Context()
	owner := reservation{principal: string(principal().ID), key: "held"}
	hash := hashRequest(http.MethodPost, "/applications", "", []byte("{}"))
	err := st.QueryRow(ctx, `INSERT INTO idempotency_record (principal,key,request_hash,created_at)
		VALUES ($1,$2,$3,now()-interval '1 day') RETURNING created_at`,
		owner.principal, owner.key, hash).Scan(&owner.created)
	if err != nil {
		t.Fatal(err)
	}
	post := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		New(st).Handler(okHandler(http.StatusCreated, "receipt")).ServeHTTP(rec,
			newRequest(t, http.MethodPost, body, owner.key, principal()))
		return rec
	}
	err = st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := owner.lock(ctx, tx); err != nil {
			return err
		}
		if rec := post("{}"); rec.Code != http.StatusConflict || rec.Header().Get("Retry-After") != "1" {
			t.Errorf("active reservation displaced: %d %s", rec.Code, rec.Body)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec := post("changed"); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "idempotency_key_conflict") {
		t.Fatalf("content mismatch: %d %s", rec.Code, rec.Body)
	}
	if rec := post("{}"); rec.Code != http.StatusCreated {
		t.Fatalf("takeover: %d %s", rec.Code, rec.Body)
	}
	if err := st.WithTx(ctx, owner.lock); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("displaced owner reacquired the reservation: %v", err)
	}
}
