package migration

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func e6bActor(token string) auth.Principal {
	switch token {
	case tokenMakerA:
		return auth.Principal{
			ID: domain.PrincipalID("principal-maker-a"), Roles: []auth.Role{auth.RoleMaker},
			Office: auth.Office("A"), Offices: []auth.Office{"A"},
		}
	case tokenService:
		return auth.Principal{
			ID: domain.PrincipalID("principal-service"), Roles: []auth.Role{auth.RoleService},
			Office: auth.Office("A"), Offices: []auth.Office{"A"},
		}
	default:
		return auth.Principal{}
	}
}

func e6bDraftRequest(t *testing.T, env *testEnv, token, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.Header.Set(auth.SyntheticPrincipalHeader, token)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	return rec
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal JSON: %v", err)
	}
	return string(data)
}

func e6bDecodeDraft(t *testing.T, rec *httptest.ResponseRecorder) party.Draft {
	t.Helper()
	var draft party.Draft
	if err := json.Unmarshal(rec.Body.Bytes(), &draft); err != nil {
		t.Fatalf("decode draft %q: %v", rec.Body.String(), err)
	}
	return draft
}

func e6bPartialRow(tin, name string) RowInput {
	return RowInput{
		TIN:          strPtr(tin),
		Kind:         strPtr("individual"),
		Issuer:       strPtr("HOME"),
		DocumentKind: strPtr("card"),
		OfficialName: strPtr(name),
	}
}

func e6bRowMissingDocument(row RowInput) RowInput {
	row.DocumentNumber = nil
	return row
}

func scalarInt(t *testing.T, st *store.Store, query string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := st.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatalf("scalarInt %q: %v", query, err)
	}
	return n
}

func e6bScreen(t *testing.T, env *testEnv, token string, rows []RowInput) ScreenResult {
	t.Helper()
	result, err := env.svc.Screen(t.Context(), e6bActor(token), "req-screen-"+token, FormatJSON,
		[]byte(jsonBatch(t, rows)))
	if err != nil {
		t.Fatalf("Screen error: %v", err)
	}
	return result
}

func e6bQuarantineRow(t *testing.T, result ScreenResult, row int) ScreenRow {
	t.Helper()
	for _, item := range result.Rows {
		if item.Row == row {
			if item.QuarantineReference == "" || item.DraftReference == "" {
				t.Fatalf("row %d lacks quarantine or draft reference: %+v", row, item)
			}
			return item
		}
	}
	t.Fatalf("row %d missing from screen result %+v", row, result.Rows)
	return ScreenRow{}
}

func e6bQuarantineState(t *testing.T, env *testEnv, reference string) (state string, verified, dormant bool, taxpayerRef string) {
	t.Helper()
	if err := env.store.QueryRow(t.Context(),
		`SELECT state, verified, dormant, taxpayer_reference FROM quarantine_record WHERE reference = $1`,
		reference,
	).Scan(&state, &verified, &dormant, &taxpayerRef); err != nil {
		t.Fatalf("load quarantine state %s: %v", reference, err)
	}
	return state, verified, dormant, taxpayerRef
}

func e6bTenRows(t *testing.T, env *testEnv) ([]RowInput, string, string) {
	t.Helper()
	rows := make([]RowInput, 0, 10)
	for i := 1; i <= 8; i++ {
		rows = append(rows, validInput(testTIN(t, env.pack, int64(100+i*10)),
			e6bNumber(i), "Complete Holder "+string(rune('A'+i))))
	}
	missingTin := testTIN(t, env.pack, 1000)
	incompleteNameTin := testTIN(t, env.pack, 1010)
	rows = append(rows,
		e6bRowMissingDocument(validInput(missingTin, e6bNumber(9), "Missing Number")),
		RowInput{TIN: strPtr(incompleteNameTin), Kind: strPtr("individual"),
			Issuer: strPtr("HOME"), DocumentKind: strPtr("card")},
	)
	return rows, missingTin, incompleteNameTin
}

func assertE6bRowStatuses(t *testing.T, rows []ScreenRow) {
	t.Helper()
	for i, row := range rows {
		want := StatusAdmitted
		if i >= 8 {
			want = StatusQuarantined
		}
		if row.Status != want {
			t.Fatalf("row %d status = %q, want %q", row.Row, row.Status, want)
		}
	}
}

func assertE6bQuarantineStored(t *testing.T, env *testEnv, q ScreenRow) {
	t.Helper()
	state, verified, dormant, taxpayerRef := e6bQuarantineState(t, env, q.QuarantineReference)
	if state != StateQuarantined || verified || !dormant || taxpayerRef != "" {
		t.Fatalf("quarantine %s state=%q verified=%v dormant=%v taxpayer=%q",
			q.QuarantineReference, state, verified, dormant, taxpayerRef)
	}
	if got := scalarInt(t, env.store,
		`SELECT count(*) FROM party_application WHERE reference = $1 AND state = 'draft' AND purpose = 'full' AND source = 'assisted'`,
		q.DraftReference); got != 1 {
		t.Fatalf("quarantine draft %s rows = %d, want 1", q.DraftReference, got)
	}
}

func assertE6bScreeningCounts(t *testing.T, env *testEnv) {
	t.Helper()
	for _, tc := range []struct {
		query string
		want  int64
	}{
		{`SELECT count(*) FROM taxpayer WHERE status = 'active'`, 8},
		{`SELECT count(*) FROM identity_record WHERE state = 'active'`, 8},
		{`SELECT count(*) FROM quarantine_record`, 2},
		{`SELECT count(*) FROM history_record WHERE action = 'migration_quarantined'`, 2},
		{`SELECT count(*) FROM audit_record WHERE action = 'protected_read' AND target = 'migration-screening'`, 1},
	} {
		if got := scalarInt(t, env.store, tc.query); got != tc.want {
			t.Fatalf("%s = %d, want %d", tc.query, got, tc.want)
		}
	}
}

func TestE6bScreeningQuarantinesTwoOfTen(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	rows, missingTin, incompleteNameTin := e6bTenRows(t, env)
	result := e6bScreen(t, env, tokenMakerA, rows)
	if result.Total != 10 || result.Admitted != 8 || result.Quarantined != 2 || result.ActiveCount != 8 {
		t.Fatalf("screen result = total %d admitted %d quarantined %d active %d; want 10/8/2/8; issues=%+v rows=%+v",
			result.Total, result.Admitted, result.Quarantined, result.ActiveCount, result.Issues, result.Rows)
	}
	assertE6bRowStatuses(t, result.Rows)
	assertE6bQuarantineStored(t, env, e6bQuarantineRow(t, result, 9))
	assertE6bQuarantineStored(t, env, e6bQuarantineRow(t, result, 10))
	assertIssue(t, result.Issues, 9, FieldDocumentNumber, ReasonMissing)
	assertIssue(t, result.Issues, 10, FieldDocumentNumber, ReasonMissing)
	assertE6bScreeningCounts(t, env)
	if got := scalarInt(t, env.store,
		`SELECT count(*) FROM taxpayer WHERE tin IN ($1, $2)`,
		missingTin, incompleteNameTin); got != 0 {
		t.Fatalf("quarantined TINs in taxpayer = %d, want 0", got)
	}
}

func TestE6bResumeQuarantinedCorrectionByReference(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	validTIN := testTIN(t, env.pack, 301)
	quarantinedTIN := testTIN(t, env.pack, 302)
	rows := []RowInput{
		validInput(validTIN, e6bNumber(21), "Ada Lovelace"),
		e6bPartialRow(quarantinedTIN, "Grace Hopper"),
	}
	result := e6bScreen(t, env, tokenService, rows)
	if result.Admitted != 1 || result.Quarantined != 1 || result.ActiveCount != 1 {
		t.Fatalf("screen result = %+v", result)
	}
	q := e6bQuarantineRow(t, result, 2)

	// Another authorised session reads the same draft reference and sees the
	// same stored partial correction.
	readRec := e6bDraftRequest(t, env, tokenCheckerA, http.MethodGet,
		"/api/v1/parties/drafts/"+q.DraftReference, "")
	assertStatus(t, readRec, http.StatusOK)
	readDraft := e6bDecodeDraft(t, readRec)
	if readDraft.Reference != q.DraftReference || readDraft.Revision != 1 {
		t.Fatalf("resumed draft = %q rev %d, want %q rev 1", readDraft.Reference, readDraft.Revision, q.DraftReference)
	}
	if readDraft.Profile.GivenNames == nil || *readDraft.Profile.GivenNames != "Grace" ||
		readDraft.Profile.FamilyName == nil || *readDraft.Profile.FamilyName != "H." ||
		readDraft.Profile.Identity == nil || readDraft.Profile.Identity.DocumentNumber != nil ||
		readDraft.Profile.Identity.DocumentKind == nil || *readDraft.Profile.Identity.DocumentKind != "card" {
		t.Fatalf("resumed partial profile = %+v", readDraft.Profile)
	}

	// Another authorised maker session resumes the same reference and saves a
	// partial correction on it.
	correctionBody := mustJSON(t, map[string]any{
		"revision": 1,
		"profile": map[string]any{
			"given_names": "Grace",
			"family_name": "Hopper",
			"identity": map[string]any{
				"document_kind":   "card",
				"issuing_country": "HOME",
				"document_number": e6bNumber(22),
			},
		},
	})
	reviseRec := e6bDraftRequest(t, env, tokenMakerA, http.MethodPut,
		"/api/v1/parties/drafts/"+q.DraftReference, correctionBody)
	assertStatus(t, reviseRec, http.StatusOK)
	revised := e6bDecodeDraft(t, reviseRec)
	if revised.Reference != q.DraftReference || revised.Revision != 2 ||
		revised.Profile.Identity == nil || revised.Profile.Identity.DocumentNumber == nil ||
		*revised.Profile.Identity.DocumentNumber != "*****0022" {
		t.Fatalf("revised draft = %+v", revised)
	}
	againRec := e6bDraftRequest(t, env, tokenCheckerA, http.MethodGet,
		"/api/v1/parties/drafts/"+q.DraftReference, "")
	assertStatus(t, againRec, http.StatusOK)
	again := e6bDecodeDraft(t, againRec)
	if again.Reference != q.DraftReference || again.Revision != 2 ||
		again.Profile.Identity == nil || again.Profile.Identity.DocumentNumber == nil ||
		*again.Profile.Identity.DocumentNumber != "*****0022" {
		t.Fatalf("second resume draft = %+v", again)
	}

	if got := scalarInt(t, env.store,
		`SELECT count(*) FROM quarantine_record WHERE reference = $1 AND draft_reference = $2 AND state = 'quarantined' AND NOT verified AND dormant`,
		q.QuarantineReference, q.DraftReference); got != 1 {
		t.Fatalf("quarantine record after resume = %d, want 1", got)
	}
	if got := scalarInt(t, env.store,
		`SELECT count(*) FROM taxpayer WHERE tin = $1`, quarantinedTIN); got != 0 {
		t.Fatalf("taxpayer rows for quarantined TIN after resume = %d, want 0", got)
	}
	if got := scalarInt(t, env.store,
		`SELECT count(*) FROM quarantine_record WHERE tin = $1`, quarantinedTIN); got != 1 {
		t.Fatalf("quarantine rows for TIN = %d, want exactly 1", got)
	}
	if got := scalarInt(t, env.store, `SELECT count(*) FROM taxpayer`); got != 1 {
		t.Fatalf("taxpayer rows after resume = %d, want 1", got)
	}
	if got := scalarInt(t, env.store,
		`SELECT count(*) FROM identity_record WHERE number = $1`, e6bNumber(22)); got != 0 {
		t.Fatalf("corrected identity admitted before release = %d, want 0", got)
	}
}

func TestE6bReleaseWithCompleteEvidenceAndNoDuplicate(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	tin := testTIN(t, env.pack, 401)
	result := e6bScreen(t, env, tokenService, []RowInput{
		e6bRowMissingDocument(e6bPartialRow(tin, "Grace Hopper")),
	})
	if result.Admitted != 0 || result.Quarantined != 1 || result.ActiveCount != 0 {
		t.Fatalf("screen result = %+v", result)
	}
	q := e6bQuarantineRow(t, result, 1)
	e6bCorrectDraft(t, env, q.DraftReference, e6bNumber(31))

	released, err := env.svc.Release(t.Context(), e6bActor(tokenMakerA), "req-release", q.QuarantineReference)
	if err != nil {
		t.Fatalf("Release error: %v", err)
	}
	if !released.Released || released.State != StateReleased || !released.Verified ||
		released.Dormant || released.ActiveCount != 1 || released.TIN != tin ||
		released.TaxpayerReference == "" || len(released.Issues) != 0 {
		t.Fatalf("release result = %+v", released)
	}
	state, verified, dormant, taxpayerRef := e6bQuarantineState(t, env, q.QuarantineReference)
	if state != StateReleased || !verified || dormant || taxpayerRef != released.TaxpayerReference {
		t.Fatalf("stored quarantine = state %q verified %v dormant %v taxpayer %q",
			state, verified, dormant, taxpayerRef)
	}
	if got := scalarInt(t, env.store,
		`SELECT count(*) FROM quarantine_record WHERE reference = $1 AND released_at IS NOT NULL`,
		q.QuarantineReference); got != 1 {
		t.Fatalf("released_at rows = %d, want 1", got)
	}
	if got := scalarInt(t, env.store,
		`SELECT count(*) FROM taxpayer WHERE tin = $1 AND status = 'active'`, tin); got != 1 {
		t.Fatalf("active taxpayer rows for released TIN = %d, want 1", got)
	}
	if got := scalarInt(t, env.store,
		`SELECT count(*) FROM identity_record WHERE state = 'active' AND number = $1`, e6bNumber(31)); got != 1 {
		t.Fatalf("active identity rows = %d, want 1", got)
	}
	if got := scalarInt(t, env.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'migration_released' AND previous_state = 'quarantined' AND next_state = 'released'`,
		q.QuarantineReference); got != 1 {
		t.Fatalf("release history rows = %d, want 1", got)
	}
	count, err := env.svc.ActiveRegisterCount(t.Context())
	if err != nil || count != 1 {
		t.Fatalf("ActiveRegisterCount = %d, %v; want 1", count, err)
	}
}

func e6bCorrectDraft(t *testing.T, env *testEnv, draftReference, number string) {
	t.Helper()
	body := mustJSON(t, map[string]any{
		"revision": 1,
		"profile": map[string]any{
			"given_names": "Grace",
			"family_name": "Hopper",
			"identity": map[string]any{
				"document_kind":   "card",
				"issuing_country": "HOME",
				"document_number": number,
			},
		},
	})
	rec := e6bDraftRequest(t, env, tokenMakerA, http.MethodPut,
		"/api/v1/parties/drafts/"+draftReference, body)
	assertStatus(t, rec, http.StatusOK)
}

func TestE6bReleaseBlockedByIdentityEvidenceOrDuplicateChecks(t *testing.T) {
	t.Parallel()
	t.Run("missing identity evidence remains quarantined", e6bReleaseMissingEvidence)
	t.Run("duplicate TIN remains quarantined", e6bReleaseDuplicateTIN)
	t.Run("duplicate identity remains quarantined", e6bReleaseDuplicateIdentity)
}

func e6bReleaseMissingEvidence(t *testing.T) {
	t.Helper()
	t.Parallel()
	env := newTestEnv(t)
	tin := testTIN(t, env.pack, 501)
	result := e6bScreen(t, env, tokenService, []RowInput{
		e6bRowMissingDocument(e6bPartialRow(tin, "Grace Hopper")),
	})
	q := e6bQuarantineRow(t, result, 1)
	released, err := env.svc.Release(t.Context(), e6bActor(tokenMakerA), "req-rel-1", q.QuarantineReference)
	if err != nil {
		t.Fatalf("Release error: %v", err)
	}
	if released.Released || released.State != StateQuarantined || released.Verified ||
		!released.Dormant || released.ActiveCount != 0 {
		t.Fatalf("blocked release = %+v", released)
	}
	assertIssue(t, released.Issues, 0, FieldDocumentNumber, ReasonMissing)
	state, verified, dormant, taxpayerRef := e6bQuarantineState(t, env, q.QuarantineReference)
	if state != StateQuarantined || verified || !dormant || taxpayerRef != "" {
		t.Fatalf("stored quarantine after blocked release = state %q verified %v dormant %v taxpayer %q",
			state, verified, dormant, taxpayerRef)
	}
	if got := scalarInt(t, env.store, `SELECT count(*) FROM taxpayer`); got != 0 {
		t.Fatalf("taxpayer rows after blocked release = %d, want 0", got)
	}
	if got := scalarInt(t, env.store,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND target = 'migration-quarantine' AND reason = 'release_blocked'`); got != 1 {
		t.Fatalf("release refusal audit rows = %d, want 1", got)
	}
}

func e6bReleaseDuplicateTIN(t *testing.T) {
	t.Helper()
	t.Parallel()
	env := newTestEnv(t)
	tin := testTIN(t, env.pack, 511)
	result := e6bScreen(t, env, tokenService, []RowInput{
		validInput(tin, e6bNumber(41), "Ada Lovelace"),
		e6bRowMissingDocument(e6bPartialRow(tin, "Ada Lovelace")),
	})
	if result.Admitted != 1 || result.Quarantined != 1 {
		t.Fatalf("screen result = %+v", result)
	}
	q := e6bQuarantineRow(t, result, 2)
	e6bCorrectDraft(t, env, q.DraftReference, e6bNumber(42))
	released, err := env.svc.Release(t.Context(), e6bActor(tokenMakerA), "req-rel-2", q.QuarantineReference)
	if err != nil {
		t.Fatalf("Release error: %v", err)
	}
	if released.Released || released.ActiveCount != 1 {
		t.Fatalf("duplicate TIN release = %+v", released)
	}
	assertIssue(t, released.Issues, 0, FieldTIN, ReasonAlreadyRegistered)
	state, verified, dormant, _ := e6bQuarantineState(t, env, q.QuarantineReference)
	if state != StateQuarantined || verified || !dormant {
		t.Fatalf("quarantine after duplicate TIN release = %q/%v/%v", state, verified, dormant)
	}
	if got := scalarInt(t, env.store, `SELECT count(*) FROM taxpayer WHERE tin = $1`, tin); got != 1 {
		t.Fatalf("taxpayer rows for duplicated TIN = %d, want 1", got)
	}
}

func e6bReleaseDuplicateIdentity(t *testing.T) {
	t.Helper()
	t.Parallel()
	env := newTestEnv(t)
	tin1 := testTIN(t, env.pack, 521)
	tin2 := testTIN(t, env.pack, 522)
	result := e6bScreen(t, env, tokenService, []RowInput{
		validInput(tin1, e6bNumber(51), "Ada Lovelace"),
		e6bRowMissingDocument(e6bPartialRow(tin2, "Ada Lovelace")),
	})
	if result.Admitted != 1 || result.Quarantined != 1 {
		t.Fatalf("screen result = %+v", result)
	}
	q := e6bQuarantineRow(t, result, 2)
	e6bCorrectDraft(t, env, q.DraftReference, e6bNumber(51))
	released, err := env.svc.Release(t.Context(), e6bActor(tokenMakerA), "req-rel-3", q.QuarantineReference)
	if err != nil {
		t.Fatalf("Release error: %v", err)
	}
	if released.Released || released.ActiveCount != 1 {
		t.Fatalf("duplicate identity release = %+v", released)
	}
	assertIssue(t, released.Issues, 0, FieldDocumentNumber, ReasonAlreadyRegistered)
	state, verified, dormant, _ := e6bQuarantineState(t, env, q.QuarantineReference)
	if state != StateQuarantined || verified || !dormant {
		t.Fatalf("quarantine after duplicate identity release = %q/%v/%v", state, verified, dormant)
	}
	if got := scalarInt(t, env.store,
		`SELECT count(*) FROM identity_record WHERE number = $1 AND state = 'active'`, e6bNumber(51)); got != 1 {
		t.Fatalf("active identity rows for duplicated number = %d, want 1", got)
	}
}

func TestE6bReleaseAuthorizationConflictAndErrors(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	body := []byte(jsonBatch(t, []RowInput{e6bRowMissingDocument(
		e6bPartialRow(testTIN(t, env.pack, 601), "Grace Hopper"))}))

	t.Run("screening authorization", func(t *testing.T) {
		t.Parallel()
		checkScreenAuthorization(t, env, body)
	})

	t.Run("malformed screen batch", func(t *testing.T) {
		t.Parallel()
		if _, err := env.svc.Screen(t.Context(), e6bActor(tokenMakerA), "req", FormatJSON, []byte("{")); !errors.Is(err, ErrMalformedBatch) {
			t.Fatalf("malformed Screen error = %v", err)
		}
	})

	t.Run("release not found and unauthorized", func(t *testing.T) {
		t.Parallel()
		if _, err := env.svc.Release(t.Context(), e6bActor(tokenMakerA), "req", "missing"); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("Release missing error = %v", err)
		}
		result := e6bScreen(t, env, tokenService, []RowInput{e6bRowMissingDocument(
			e6bPartialRow(testTIN(t, env.pack, 602), "Grace Hopper"))})
		q := e6bQuarantineRow(t, result, 1)
		if _, err := env.svc.Release(t.Context(), auth.Principal{}, "req", q.QuarantineReference); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("Release forbidden error = %v", err)
		}
	})

	t.Run("release twice conflicts", func(t *testing.T) {
		t.Parallel()
		tin := testTIN(t, env.pack, 603)
		result := e6bScreen(t, env, tokenService, []RowInput{
			e6bRowMissingDocument(e6bPartialRow(tin, "Grace Hopper")),
		})
		q := e6bQuarantineRow(t, result, 1)
		e6bCorrectDraft(t, env, q.DraftReference, e6bNumber(61))
		if _, err := env.svc.Release(t.Context(), e6bActor(tokenMakerA), "req", q.QuarantineReference); err != nil {
			t.Fatalf("first Release error = %v", err)
		}
		if _, err := env.svc.Release(t.Context(), e6bActor(tokenMakerA), "req2", q.QuarantineReference); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("second Release error = %v, want conflict", err)
		}
	})

	t.Run("closed store errors propagate", func(t *testing.T) {
		t.Parallel()
		checkClosedStoreErrors(t, body)
	})
}

func e6bNumber(i int) string {
	return fmt.Sprintf("%09d", i)
}

func checkScreenAuthorization(t *testing.T, env *testEnv, body []byte) {
	t.Helper()
	for name, actor := range map[string]auth.Principal{
		"zero actor":          {},
		"applicant forbidden": {ID: domain.PrincipalID("principal-owner"), Roles: []auth.Role{auth.RoleApplicant}},
		"service outside scope": {ID: domain.PrincipalID("svc"), Roles: []auth.Role{auth.RoleService},
			Office: auth.Office("B"), Offices: []auth.Office{"A"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := env.svc.Screen(t.Context(), actor, "req", FormatJSON, body); !errors.Is(err, domain.ErrForbidden) {
				t.Fatalf("Screen forbidden error = %v", err)
			}
		})
	}
}

func checkClosedStoreErrors(t *testing.T, body []byte) {
	t.Helper()
	closedEnv := newTestEnv(t)
	closedEnv.store.Close()
	if _, err := closedEnv.svc.Screen(t.Context(), e6bActor(tokenMakerA), "req", FormatJSON, body); err == nil {
		t.Fatal("Screen on closed store = nil, want error")
	}
	if _, err := closedEnv.svc.Release(t.Context(), e6bActor(tokenMakerA), "req", "ref"); err == nil {
		t.Fatal("Release on closed store = nil, want error")
	}
	if _, err := closedEnv.svc.ActiveRegisterCount(t.Context()); err == nil {
		t.Fatal("ActiveRegisterCount on closed store = nil, want error")
	}
}
