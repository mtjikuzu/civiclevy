// Package idempotency provides net/http middleware that honours the
// Idempotency-Key header on mutating requests. A stored response is replayed
// for the same key and content; the same key with different content is a 409.
// Keys are scoped to the principal and concurrent duplicates are serialised by
// the database, never an in-process mutex.
package idempotency

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// HeaderKey is the idempotency key request header.
const HeaderKey = "Idempotency-Key"

// retryAfterSeconds is the Retry-After delay reported when an in-progress
// reservation is still open for a key.
const retryAfterSeconds = "1"

// recordState is the lifecycle state of an idempotency record.
type recordState string

const (
	stateInProgress recordState = "in_progress"
	stateCompleted  recordState = "completed"
)

// Middleware stores and replays idempotent responses.
type Middleware struct {
	omitFields []string
	store      *store.Store
	refresh    func(context.Context, []byte) ([]byte, error)
	// completeStep, when non-nil, replaces the completion database step. Tests
	// inject it to simulate a failure after the handler succeeded.
	completeStep func(ctx context.Context, principal, key string, rec *httptest.ResponseRecorder) error
}

// New returns a Middleware backed by s.
func New(s *store.Store) *Middleware {
	return &Middleware{store: s}
}

// WithReplayRefresh updates time-sensitive fields on successful replays only.
// It never re-executes the original command or changes its stored response.
func (m *Middleware) WithReplayRefresh(refresh func(context.Context, []byte) ([]byte, error)) *Middleware {
	m.refresh = refresh
	return m
}

// WithoutReplayFields removes top-level, single-use JSON fields before storage.
// Only the first caller receives the complete response. Invalid JSON leaves
// the reservation in progress so no sensitive fallback body can be saved.
func (m *Middleware) WithoutReplayFields(names ...string) *Middleware {
	m.omitFields = names
	return m
}

func (m *Middleware) replayRecord(rec *httptest.ResponseRecorder) (*httptest.ResponseRecorder, error) {
	if len(m.omitFields) == 0 || rec.Code >= http.StatusBadRequest {
		return rec, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &fields); err != nil {
		return nil, err
	}
	for _, name := range m.omitFields {
		delete(fields, name)
	}
	body, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	safe := httptest.NewRecorder()
	safe.Code = rec.Code
	maps.Copy(safe.Header(), rec.Header())
	safe.Header().Del("Content-Length")
	safe.Body = bytes.NewBuffer(body)
	return safe, nil
}

// Handler wraps next. Mutating requests without an Idempotency-Key and all
// non-mutating requests pass through unchanged.
func (m *Middleware) Handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get(HeaderKey)
		if !isMutating(r.Method) || key == "" {
			next.ServeHTTP(w, r)
			return
		}
		principal, ok := auth.PrincipalFrom(r.Context())
		if !ok {
			writeUnauthorized(w, r)
			return
		}
		body, ok := readIdempotentBody(w, r)
		if !ok {
			return
		}
		requestHash := hashRequest(r.Method, r.URL.Path, r.URL.RawQuery, body)
		owner := reservation{principal: string(principal.ID), key: key}
		if m.reserveOrReplay(w, r, &owner, requestHash) {
			return
		}
		m.executeAndStore(w, r, next, owner)
	})
}

func writeUnauthorized(w http.ResponseWriter, r *http.Request) {
	api.WriteProblem(w, r, api.Problem{
		Type:   api.TypeBlank,
		Title:  http.StatusText(http.StatusUnauthorized),
		Status: http.StatusUnauthorized,
		Detail: "authentication required",
	})
}

func writeBodyTooLarge(w http.ResponseWriter, r *http.Request) {
	api.WriteProblem(w, r, api.Problem{
		Type:   api.TypeBlank,
		Title:  http.StatusText(http.StatusRequestEntityTooLarge),
		Status: http.StatusRequestEntityTooLarge,
		Detail: "request body too large",
	})
}

func readIdempotentBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := readBody(r)
	if err == nil {
		return body, true
	}
	if errors.Is(err, api.ErrBodyTooLarge) {
		writeBodyTooLarge(w, r)
		return nil, false
	}
	internalError(w, r)
	return nil, false
}

type reservation struct {
	principal, key string
	created        time.Time
	accessed       bool
}

// reserveOrReplay reserves the key or replays a stored response, reporting
// whether it wrote a response.
func (m *Middleware) reserveOrReplay(w http.ResponseWriter, r *http.Request, owner *reservation, requestHash string) bool {
	err := m.store.WithTx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return owner.reserve(ctx, tx, requestHash)
	})
	if err == nil {
		return false
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		api.WriteErrorProblem(w, r, err)
		return true
	}
	stored, state, lerr := m.lookup(r.Context(), owner.principal, owner.key)
	if lerr != nil {
		api.WriteErrorProblem(w, r, lerr)
		return true
	}
	m.replay(w, r, stored, state, requestHash)
	return true
}

var errServerResponse = errors.New("command returned a server error")

func (m *Middleware) executeAndStore(w http.ResponseWriter, r *http.Request, next http.Handler, owner reservation) {
	rec := httptest.NewRecorder()
	err := m.store.WithCommand(r.Context(), owner.lock, func(ctx context.Context) error {
		next.ServeHTTP(rec, r.WithContext(ctx))
		if rec.Code >= http.StatusInternalServerError {
			return errServerResponse
		}
		return m.complete(ctx, owner.principal, owner.key, rec)
	})
	if errors.Is(err, errServerResponse) {
		m.release(r.Context(), owner)
	} else if err != nil {
		api.LoggerFrom(r.Context()).ErrorContext(r.Context(),
			"complete idempotency record failed", slog.Any("error", err))
		// A handler that never touched the database has no transaction to
		// roll back. Preserve its original response on a recorder failure.
		if owner.accessed {
			api.WriteErrorProblem(w, r, err)
			return
		}
	}
	writeStored(w, recorderToStored(rec))
}

func (m *Middleware) release(ctx context.Context, owner reservation) {
	_, err := m.store.Exec(ctx, `DELETE FROM idempotency_record
		WHERE principal=$1 AND key=$2 AND created_at=$3 AND state='in_progress'`,
		owner.principal, owner.key, owner.created)
	if err != nil {
		api.LoggerFrom(ctx).ErrorContext(ctx, "delete idempotency reservation failed", slog.Any("error", err))
	}
}

func (m *Middleware) complete(ctx context.Context, principal, key string, rec *httptest.ResponseRecorder) error {
	rec, err := m.replayRecord(rec)
	if err != nil {
		return err
	}
	if m.completeStep != nil {
		return m.completeStep(ctx, principal, key, rec)
	}
	return m.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return storeComplete(ctx, tx, principal, key, rec)
	})
}

func (m *Middleware) lookup(ctx context.Context, principal, key string) (storedResponse, recordState, error) {
	var stored storedResponse
	var state recordState
	err := m.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		s, st, ok, err := lookup(ctx, tx, principal, key)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("idempotency record disappeared after duplicate key")
		}
		stored, state = s, st
		return nil
	})
	return stored, state, err
}

func (m *Middleware) replay(w http.ResponseWriter, r *http.Request, stored storedResponse, state recordState, requestHash string) {
	if stored.requestHash != requestHash {
		api.WriteErrorProblem(w, r, domain.NewConflict(
			domain.ReasonIdempotencyKeyConflict, "/idempotency_key",
			"Idempotency-Key reused with different request content"))
		return
	}
	switch state {
	case stateCompleted:
		if m.refresh != nil && stored.status == http.StatusOK {
			body, err := m.refresh(r.Context(), stored.body)
			if errors.Is(err, domain.ErrForbidden) {
				api.WriteProblem(w, r, api.Problem{Type: api.TypeBlank, Title: http.StatusText(http.StatusForbidden), Status: http.StatusForbidden, Detail: "access denied", Instance: api.RequestID(r.Context())})
				return
			}
			if err != nil {
				internalError(w, r)
				return
			}
			stored.body = body
			stored.headers.Del("Content-Length")
		}
		writeStored(w, stored)
	case stateInProgress:
		w.Header().Set("Retry-After", retryAfterSeconds)
		api.WriteErrorProblem(w, r, domain.NewConflict(
			domain.ReasonIdempotencyInProgress, "/idempotency_key",
			"Idempotency-Key request is still being processed"))
	default:
		internalError(w, r)
	}
}

func isMutating(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

func readBody(r *http.Request) ([]byte, error) {
	r.Body = http.MaxBytesReader(nil, r.Body, api.RequestLimit(r))
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return nil, api.ErrBodyTooLarge
		}
		return nil, err
	}
	_ = r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(body))
	return body, nil
}

func internalError(w http.ResponseWriter, r *http.Request) {
	api.WriteProblem(w, r, api.Problem{
		Type:   api.TypeBlank,
		Title:  http.StatusText(http.StatusInternalServerError),
		Status: http.StatusInternalServerError,
		Detail: "internal server error",
	})
}

type storedResponse struct {
	requestHash string
	status      int
	headers     http.Header
	body        []byte
}

func recorderToStored(rec *httptest.ResponseRecorder) storedResponse {
	return storedResponse{
		status:  rec.Code,
		headers: rec.Header().Clone(),
		body:    rec.Body.Bytes(),
	}
}

func lookup(ctx context.Context, tx pgx.Tx, principal, key string) (storedResponse, recordState, bool, error) {
	var s storedResponse
	var headersJSON []byte
	var state string
	err := tx.QueryRow(ctx,
		`SELECT request_hash, state, status, headers, body
		 FROM idempotency_record WHERE principal = $1 AND key = $2`,
		principal, key,
	).Scan(&s.requestHash, &state, &s.status, &headersJSON, &s.body)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedResponse{}, "", false, nil
	}
	if err != nil {
		return storedResponse{}, "", false, err
	}
	if recordState(state) == stateCompleted {
		var headers map[string][]string
		if err := json.Unmarshal(headersJSON, &headers); err != nil {
			return storedResponse{}, "", false, err
		}
		s.headers = http.Header(headers)
	}
	return s, recordState(state), true, nil
}

// A short lease covers the gap before the service first accesses the store.
// Once locked, even a long-running command cannot be displaced. The lock,
// its business writes and the replay record all end in the same commit.
func (o *reservation) reserve(ctx context.Context, tx pgx.Tx, requestHash string) error {
	err := tx.QueryRow(ctx, `INSERT INTO idempotency_record (principal, key, request_hash, state)
		VALUES ($1, $2, $3, 'in_progress') ON CONFLICT DO NOTHING RETURNING created_at`,
		o.principal, o.key, requestHash).Scan(&o.created)
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	return tx.QueryRow(ctx, `UPDATE idempotency_record SET created_at=now()
		WHERE (principal,key) IN (
			SELECT principal,key FROM idempotency_record
			WHERE principal=$1 AND key=$2 AND request_hash=$3 AND state='in_progress'
			AND created_at <= now() - interval '1 second' FOR UPDATE SKIP LOCKED
		) RETURNING created_at`, o.principal, o.key, requestHash).Scan(&o.created)
}

func (o *reservation) lock(ctx context.Context, tx pgx.Tx) error {
	o.accessed = true
	var owned bool
	return tx.QueryRow(ctx, `SELECT true FROM idempotency_record
		WHERE principal=$1 AND key=$2 AND created_at=$3 AND state='in_progress' FOR UPDATE`,
		o.principal, o.key, o.created).Scan(&owned)
}

func storeComplete(ctx context.Context, tx pgx.Tx, principal, key string, rec *httptest.ResponseRecorder) error {
	headersJSON, err := json.Marshal(map[string][]string(rec.Header()))
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx,
		`UPDATE idempotency_record
		 SET state = 'completed', status = $1, headers = $2, body = $3
		 WHERE principal = $4 AND key = $5 AND state = 'in_progress'`,
		rec.Code, headersJSON, rec.Body.Bytes(), principal, key,
	)
	return err
}

func writeStored(w http.ResponseWriter, s storedResponse) {
	for k, vs := range s.headers {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(s.status)
	_, _ = w.Write(s.body)
}

func hashRequest(method, path, rawQuery string, body []byte) string {
	h := sha256.New()
	h.Write([]byte(method))
	h.Write([]byte{0})
	h.Write([]byte(path))
	h.Write([]byte{0})
	h.Write([]byte(rawQuery))
	h.Write([]byte{0})
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}
