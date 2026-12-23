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

// e6bPost sends a migration route request with a synthetic principal and a
// fixed request ID, through the same server stack production mounts.
func e6bPost(t *testing.T, env *testEnv, path, token, contentType, requestID, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set(auth.SyntheticPrincipalHeader, token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if requestID != "" {
		req.Header.Set("X-Request-Id", requestID)
	}
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	return rec
}

func e6bDecode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %T from %q: %v", out, rec.Body.String(), err)
	}
	return out
}

// e6bScreen screens rows through the screen route as the service principal.
func e6bScreen(t *testing.T, env *testEnv, rows []RowInput) ScreenResult {
	t.Helper()
	rec := e6bPost(t, env, pathScreen, tokenService, "application/json", "req-screen", jsonBatch(t, rows))
	assertStatus(t, rec, http.StatusOK)
	return e6bDecode[ScreenResult](t, rec)
}

func e6bRelease(t *testing.T, env *testEnv, token, reference string, status int) ReleaseResult {
	t.Helper()
	rec := e6bPost(t, env, pathRelease, token, "application/json", "req-release-"+token,
		mustJSON(t, ReleaseRequest{Reference: reference}))
	assertStatus(t, rec, status)
	if status != http.StatusOK {
		return ReleaseResult{}
	}
	return e6bDecode[ReleaseResult](t, rec)
}

func e6bCSV(rows []RowInput) string {
	lines := make([]string, 0, len(rows))
	for i, row := range rows {
		lines = append(lines, csvLine(fmt.Sprint(i+1), derefTrim(row.TIN), derefTrim(row.Kind), derefTrim(row.Issuer),
			derefTrim(row.DocumentKind), derefTrim(row.DocumentNumber), derefTrim(row.OfficialName)))
	}
	return csvBatch(lines...)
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

// TestE6bScreeningQuarantinesTwoOfTen drives E6b case 1 through the screen
// route in both batch formats: 10 records with 2 lacking evidence leave 2
// dormant, unverified quarantine records outside the active count.
func TestE6bScreeningQuarantinesTwoOfTen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, contentType, format string
		body                      func([]RowInput) string
	}{
		{"json", "application/json", FormatJSON, func(rows []RowInput) string { return jsonBatch(t, rows) }},
		{"csv", "text/csv", FormatCSV, e6bCSV},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newTestEnv(t)
			rows, missingTin, incompleteNameTin := e6bTenRows(t, env)
			rec := e6bPost(t, env, pathScreen, tokenMakerA, tc.contentType, "req-e6b-ten-"+tc.name, tc.body(rows))
			assertStatus(t, rec, http.StatusOK)
			result := e6bDecode[ScreenResult](t, rec)
			requireE6b(t, "format", result.Format, tc.format)
			requireE6b(t, "total/admitted/quarantined/active",
				fmt.Sprint(result.Total, result.Admitted, result.Quarantined, result.ActiveCount), "10 8 2 8")
			assertE6bRowStatuses(t, result.Rows)
			assertE6bQuarantineStored(t, env, e6bQuarantineRow(t, result, 9))
			assertE6bQuarantineStored(t, env, e6bQuarantineRow(t, result, 10))
			assertIssue(t, result.Issues, 9, FieldDocumentNumber, ReasonMissing)
			assertIssue(t, result.Issues, 10, FieldDocumentNumber, ReasonMissing)
			assertE6bScreeningCounts(t, env)
			requireE6b(t, "screening audit correlation", fmt.Sprint(scalarInt(t, env.store,
				`SELECT count(*) FROM audit_record WHERE target = 'migration-screening' AND request_id = $1 AND actor = 'principal-maker-a'`,
				"req-e6b-ten-"+tc.name)), "1")
			requireE6b(t, "quarantined TINs in taxpayer", fmt.Sprint(scalarInt(t, env.store,
				`SELECT count(*) FROM taxpayer WHERE tin IN ($1, $2)`, missingTin, incompleteNameTin)), "0")
			count, err := env.svc.ActiveRegisterCount(t.Context())
			requireE6b(t, "active register count", fmt.Sprint(count, err), "8 <nil>")
		})
	}
}

func requireE6b(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s = %q, want %q", what, got, want)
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
	result := e6bScreen(t, env, rows)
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

// TestE6bReleaseThroughRoute drives release through its route: a corrected
// record with complete evidence and no duplicate enters the active register;
// missing evidence, a registered TIN or a registered identity keeps it
// dormant and unverified, with a release_blocked refusal audited.
func TestE6bReleaseThroughRoute(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// admitted, when set, is screened first as an active record.
		admitted                func(env *testEnv, tin string) *RowInput
		correction              string
		released                bool
		issueField, issueReason string
		active, tinTaxpayers    int64
		identities              int64
	}{
		{name: "complete evidence and no duplicate", correction: e6bNumber(31), released: true, active: 1, tinTaxpayers: 1, identities: 1},
		{name: "missing identity evidence", issueField: FieldDocumentNumber, issueReason: ReasonMissing},
		{name: "duplicate TIN", correction: e6bNumber(42), issueField: FieldTIN, issueReason: ReasonAlreadyRegistered, active: 1, tinTaxpayers: 1,
			admitted: func(_ *testEnv, tin string) *RowInput {
				row := validInput(tin, e6bNumber(41), "Ada Lovelace")
				return &row
			}},
		{name: "duplicate identity", correction: e6bNumber(51), issueField: FieldDocumentNumber, issueReason: ReasonAlreadyRegistered, active: 1, identities: 1,
			admitted: func(env *testEnv, _ string) *RowInput {
				row := validInput(testTIN(t, env.pack, 521), e6bNumber(51), "Ada Lovelace")
				return &row
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newTestEnv(t)
			tin := testTIN(t, env.pack, 401)
			rows := []RowInput{}
			if tc.admitted != nil {
				rows = append(rows, *tc.admitted(env, tin))
			}
			rows = append(rows, e6bRowMissingDocument(e6bPartialRow(tin, "Grace Hopper")))
			screened := e6bScreen(t, env, rows)
			requireE6b(t, "screened quarantined", fmt.Sprint(screened.Quarantined), "1")
			q := e6bQuarantineRow(t, screened, len(rows))
			if tc.correction != "" {
				e6bCorrectDraft(t, env, q.DraftReference, tc.correction)
			}

			released := e6bRelease(t, env, tokenMakerA, q.QuarantineReference, http.StatusOK)
			requireE6b(t, "released", fmt.Sprint(released.Released), fmt.Sprint(tc.released))
			requireE6b(t, "result active count", fmt.Sprint(released.ActiveCount), fmt.Sprint(tc.active))
			wantState := map[bool]string{true: StateReleased, false: StateQuarantined}[tc.released]
			state, verified, dormant, taxpayerRef := e6bQuarantineState(t, env, q.QuarantineReference)
			requireE6b(t, "stored quarantine state/verified/dormant",
				fmt.Sprint(state, verified, dormant), fmt.Sprint(wantState, tc.released, !tc.released))
			requireE6b(t, "stored taxpayer reference", taxpayerRef, released.TaxpayerReference)
			requireE6b(t, "result state/verified/dormant",
				fmt.Sprint(released.State, released.Verified, released.Dormant), fmt.Sprint(wantState, tc.released, !tc.released))
			if tc.released {
				requireE6b(t, "released TIN", released.TIN, tin)
				requireE6b(t, "issues", fmt.Sprint(len(released.Issues)), "0")
			} else {
				assertIssue(t, released.Issues, 0, tc.issueField, tc.issueReason)
			}
			for _, check := range []struct {
				what, query string
				args        []any
				want        int64
			}{
				{"active taxpayers for the TIN", `SELECT count(*) FROM taxpayer WHERE tin = $1 AND status = 'active'`,
					[]any{tin}, tc.tinTaxpayers},
				{"active register", `SELECT count(*) FROM taxpayer WHERE status = 'active'`, nil, tc.active},
				{"active identities for the corrected number", `SELECT count(*) FROM identity_record WHERE state = 'active' AND number = $1`,
					[]any{tc.correction}, tc.identities},
				{"release history", `SELECT count(*) FROM history_record WHERE target = $1 AND action = 'migration_released' AND previous_state = 'quarantined' AND next_state = 'released' AND correlation_reference = $2`,
					[]any{q.QuarantineReference, "req-release-" + tokenMakerA}, map[bool]int64{true: 1}[tc.released]},
				{"released_at stamp", `SELECT count(*) FROM quarantine_record WHERE reference = $1 AND released_at IS NOT NULL`,
					[]any{q.QuarantineReference}, map[bool]int64{true: 1}[tc.released]},
				{"release_blocked refusal", `SELECT count(*) FROM audit_record WHERE action = 'refusal' AND target = 'migration-quarantine' AND reason = 'release_blocked' AND request_id = $1`,
					[]any{"req-release-" + tokenMakerA}, map[bool]int64{false: 1}[tc.released]},
			} {
				requireE6b(t, check.what, fmt.Sprint(scalarInt(t, env.store, check.query, check.args...)), fmt.Sprint(check.want))
			}
		})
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

// TestE6bRouteRefusals covers the refusal paths of the screen and release
// routes and checks that a refused request leaves the register unchanged.
func TestE6bRouteRefusals(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	body := jsonBatch(t, []RowInput{e6bRowMissingDocument(
		e6bPartialRow(testTIN(t, env.pack, 601), "Grace Hopper"))})
	pending := e6bQuarantineRow(t, e6bScreen(t, env, []RowInput{e6bRowMissingDocument(
		e6bPartialRow(testTIN(t, env.pack, 602), "Grace Hopper"))}), 1)
	releasedTIN := testTIN(t, env.pack, 603)
	done := e6bQuarantineRow(t, e6bScreen(t, env, []RowInput{e6bRowMissingDocument(
		e6bPartialRow(releasedTIN, "Grace Hopper"))}), 1)
	e6bCorrectDraft(t, env, done.DraftReference, e6bNumber(61))
	e6bRelease(t, env, tokenMakerA, done.QuarantineReference, http.StatusOK)
	release := func(reference string) string { return mustJSON(t, ReleaseRequest{Reference: reference}) }
	before := businessCounts(t, env.store)

	for _, tc := range []struct {
		name, path, token, contentType, body string
		status                               int
		refusal                              string
	}{
		{"screen without principal", pathScreen, "", "application/json", body, http.StatusUnauthorized, ""},
		{"screen by applicant", pathScreen, tokenOwner, "application/json", body, http.StatusForbidden, "migration-screening"},
		{"screen by auditor", pathScreen, tokenAuditor, "application/json", body, http.StatusForbidden, "migration-screening"},
		{"screen from unknown office", pathScreen, tokenMakerUnknownOffice, "application/json", body, http.StatusForbidden, "migration-screening"},
		{"screen malformed batch", pathScreen, tokenMakerA, "application/json", "{", http.StatusBadRequest, "migration-screening"},
		{"screen unsupported media", pathScreen, tokenMakerA, "text/plain", body, http.StatusBadRequest, ""},
		{"release without principal", pathRelease, "", "application/json", release(pending.QuarantineReference), http.StatusUnauthorized, ""},
		{"release by applicant", pathRelease, tokenOwner, "application/json", release(pending.QuarantineReference), http.StatusForbidden, "migration-quarantine"},
		{"release from unknown office", pathRelease, tokenMakerUnknownOffice, "application/json", release(pending.QuarantineReference), http.StatusForbidden, "migration-quarantine"},
		{"release unknown reference", pathRelease, tokenMakerA, "application/json", release("missing"), http.StatusNotFound, "migration-quarantine"},
		{"release blank reference", pathRelease, tokenMakerA, "application/json", release(" "), http.StatusBadRequest, ""},
		{"release unknown field", pathRelease, tokenMakerA, "application/json", `{"reference":"x","tin":"1"}`, http.StatusBadRequest, ""},
		{"release twice", pathRelease, tokenMakerA, "application/json", release(done.QuarantineReference), http.StatusConflict, "migration-quarantine"},
	} {
		requestID := "req-refusal-" + strings.ReplaceAll(tc.name, " ", "-")
		rec := e6bPost(t, env, tc.path, tc.token, tc.contentType, requestID, tc.body)
		if rec.Code != tc.status {
			t.Fatalf("%s: status = %d, want %d; body=%s", tc.name, rec.Code, tc.status, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/problem+json") {
			t.Fatalf("%s: content type = %q, want problem JSON", tc.name, ct)
		}
		want := int64(0)
		if tc.refusal != "" {
			want = 1
		}
		requireE6b(t, tc.name+" refusal audit", fmt.Sprint(scalarInt(t, env.store,
			`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND request_id = $1 AND target = $2`,
			requestID, tc.refusal)), fmt.Sprint(want))
	}
	if after := businessCounts(t, env.store); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("refused requests changed business rows: before %v after %v", before, after)
	}
	state, verified, dormant, _ := e6bQuarantineState(t, env, pending.QuarantineReference)
	requireE6b(t, "pending quarantine after refusals", fmt.Sprint(state, verified, dormant), fmt.Sprint(StateQuarantined, false, true))
	requireE6b(t, "released TIN taxpayers", fmt.Sprint(scalarInt(t, env.store,
		`SELECT count(*) FROM taxpayer WHERE tin = $1`, releasedTIN)), "1")
}

// TestE6bServiceRefusalsAndStoreErrors keeps the branches the routes cannot
// reach: principals the synthetic resolver never issues and a closed store.
func TestE6bServiceRefusalsAndStoreErrors(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	body := []byte(jsonBatch(t, []RowInput{e6bRowMissingDocument(
		e6bPartialRow(testTIN(t, env.pack, 601), "Grace Hopper"))}))

	t.Run("screening authorization", func(t *testing.T) {
		t.Parallel()
		checkScreenAuthorization(t, env, body)
	})

	t.Run("release by zero principal", func(t *testing.T) {
		t.Parallel()
		q := e6bQuarantineRow(t, e6bScreen(t, env, []RowInput{e6bRowMissingDocument(
			e6bPartialRow(testTIN(t, env.pack, 604), "Grace Hopper"))}), 1)
		if _, err := env.svc.Release(t.Context(), auth.Principal{}, "req", q.QuarantineReference); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("Release forbidden error = %v", err)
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
