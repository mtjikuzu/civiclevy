package migration

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestE11cCase1PreviewByRowNoWrites(t *testing.T) {
	t.Parallel()
	formats := []struct {
		name        string
		contentType string
		rows        func(t *testing.T, env *testEnv) string
		format      string
	}{
		{
			name:        "json",
			contentType: "application/json",
			rows: func(t *testing.T, env *testEnv) string {
				t.Helper()
				return jsonBatch(t, case1Rows(t, env))
			},
			format: FormatJSON,
		},
		{
			name:        "csv",
			contentType: "text/csv",
			rows: func(t *testing.T, env *testEnv) string {
				t.Helper()
				tins := case1TINs(t, env)
				return csvBatch(
					csvLine("1", tins[0], "individual", "HOME", "card", "000000011", "Ada Lovelace"),
					csvLine("2", "BADTIN", "individual", "HOME", "card", "000000012", "Grace Hopper"),
					csvLine("3", tins[1], "individual", "HOME", "card", "000000013", "Alan Turing"),
					csvLine("4", tins[2], "individual", "HOME", "card", "000000011", "Katherine Johnson"),
				)
			},
			format: FormatCSV,
		},
	}

	for _, tc := range formats {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertE11cCase1Format(t, tc.name, tc.contentType, tc.rows, tc.format)
		})
	}
}

type e11cCase1Format struct {
	name        string
	contentType string
	rows        func(t *testing.T, env *testEnv) string
	format      string
}

func assertE11cCase1Format(t *testing.T, name, contentType string, rows func(t *testing.T, env *testEnv) string, format string) {
	t.Helper()
	env := newTestEnv(t)
	before := businessCounts(t, env.store)
	rec := env.preview(t, tokenMakerA, contentType, rows(t, env))
	assertStatus(t, rec, http.StatusOK)
	assertE11cCase1Result(t, decodePreview(t, rec), format)
	after := businessCounts(t, env.store)
	for table, beforeCount := range before {
		if after[table] != beforeCount {
			t.Errorf("business table %s changed from %d to %d", table, beforeCount, after[table])
		}
	}
	var auditCount int64
	if err := env.store.QueryRow(t.Context(),
		`SELECT count(*) FROM audit_record WHERE action = 'protected_read' AND target = 'migration-preview'`,
	).Scan(&auditCount); err != nil {
		t.Fatalf("count preview audit records: %v", err)
	}
	if auditCount != 1 {
		t.Fatalf("preview audit records = %d, want 1", auditCount)
	}
}

func assertE11cCase1Result(t *testing.T, result PreviewResult, format string) {
	t.Helper()
	if result.Format != format || result.Total != 4 {
		t.Fatalf("result format/total = %q/%d, want %q/4", result.Format, result.Total, format)
	}
	if !result.CheckedAt.Equal(fixedInstant) {
		t.Fatalf("checked_at = %v, want %v", result.CheckedAt, fixedInstant)
	}
	if result.Passed != 2 || result.Failed != 2 {
		t.Fatalf("passed/failed = %d/%d, want 2/2; issues=%+v", result.Passed, result.Failed, result.Issues)
	}
	statuses := map[int]string{}
	for _, row := range result.Rows {
		statuses[row.Row] = row.Status
	}
	if statuses[1] != StatusPassed || statuses[2] != StatusFailed ||
		statuses[3] != StatusPassed || statuses[4] != StatusFailed {
		t.Fatalf("row statuses = %v, want row 2 and row 4 failed", statuses)
	}
	assertIssue(t, result.Issues, 2, FieldTIN, ReasonMalformedTIN)
	repeat := assertIssue(t, result.Issues, 4, FieldDocumentNumber, ReasonDuplicateInBatch)
	if !strings.Contains(repeat.Detail, "row 1") {
		t.Fatalf("repeat detail = %q, want row 1 named", repeat.Detail)
	}
}

func case1TINs(t *testing.T, env *testEnv) [3]string {
	t.Helper()
	return [3]string{testTIN(t, env.pack, 1), testTIN(t, env.pack, 3), testTIN(t, env.pack, 4)}
}

func case1Rows(t *testing.T, env *testEnv) []RowInput {
	t.Helper()
	tins := case1TINs(t, env)
	return []RowInput{
		validInput(tins[0], "000000011", "Ada Lovelace"),
		{ // Row 2: malformed TIN.
			TIN:            strPtr("BADTIN"),
			Kind:           strPtr("individual"),
			Issuer:         strPtr("HOME"),
			DocumentKind:   strPtr("card"),
			DocumentNumber: strPtr("000000012"),
			OfficialName:   strPtr("Grace Hopper"),
		},
		validInput(tins[1], "000000013", "Alan Turing"),
		validInput(tins[2], "000000011", "Katherine Johnson"), // Row 4 repeats row 1's identifier.
	}
}

func TestE11cCase2ValidRowsConflictSafe(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	seedRegisteredIdentity(t, env.store, env.pack, "000000021")
	tin1 := testTIN(t, env.pack, 1)
	tin2 := testTIN(t, env.pack, 2)
	tin3 := testTIN(t, env.pack, 3)
	rows := []RowInput{
		validInput(tin1, "000000022", "Ada Lovelace"),
		validInput(tin2, "000000021", "Grace Hopper"),
		validInput(tin3, "000000023", "Alan Turing"),
	}

	t.Run("json", func(t *testing.T) {
		t.Parallel()
		rec := env.preview(t, tokenService, "application/json", jsonBatch(t, rows))
		assertStatus(t, rec, http.StatusOK)
		assertSafeConflict(t, rec.Body.String(), rec.Body.Bytes(), decodePreview(t, rec))
	})
	t.Run("csv", func(t *testing.T) {
		t.Parallel()
		body := csvBatch(
			csvLine("1", tin1, "individual", "HOME", "card", "000000022", "Ada Lovelace"),
			csvLine("2", tin2, "individual", "HOME", "card", "000000021", "Grace Hopper"),
			csvLine("3", tin3, "individual", "HOME", "card", "000000023", "Alan Turing"),
		)
		rec := env.preview(t, tokenService, "text/csv", body)
		assertStatus(t, rec, http.StatusOK)
		assertSafeConflict(t, rec.Body.String(), rec.Body.Bytes(), decodePreview(t, rec))
	})
}

func assertSafeConflict(t *testing.T, body string, raw []byte, result PreviewResult) {
	t.Helper()
	_ = raw
	if result.Passed != 2 || result.Failed != 1 {
		t.Fatalf("passed/failed = %d/%d, want 2/1; issues=%+v", result.Passed, result.Failed, result.Issues)
	}
	assertIssue(t, result.Issues, 2, FieldDocumentNumber, ReasonAlreadyRegistered)
	for _, secret := range []string{
		"Hidden Holder Name", "secret-party", "secret-application", "secret-lineage", "identity-secret-ref",
	} {
		if strings.Contains(body, secret) {
			t.Fatalf("preview body disclosed %q: %s", secret, body)
		}
	}
}

func assertIssue(t *testing.T, issues []PreviewIssue, row int, field, reason string) PreviewIssue {
	t.Helper()
	for _, issue := range issues {
		if issue.Row == row && issue.Field == field && issue.Reason == reason {
			if issue.Detail == "" {
				t.Fatalf("issue row %d %s %s has empty detail", row, field, reason)
			}
			return issue
		}
	}
	t.Fatalf("missing issue row=%d field=%q reason=%q in %+v", row, field, reason, issues)
	return PreviewIssue{}
}

func TestPreviewDetectsDuplicatesAndRequiredFields(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	tin1 := testTIN(t, env.pack, 10)
	tin2 := testTIN(t, env.pack, 11)
	seedRegisteredTIN(t, env.store, tin1)
	rows := []RowInput{
		validInput(tin1, "000000031", "Ada Lovelace"),     // registered TIN
		validInput(tin2, "000000032", "Grace Hopper"),     // valid
		validInput(tin2, "000000032", "Duplicate Number"), // duplicate TIN and identifier
		{TIN: strPtr(tin1), Kind: strPtr("bad"), Issuer: strPtr("HOME"),
			DocumentKind: strPtr("card"), DocumentNumber: strPtr("000000033"),
			OfficialName: strPtr("Bad Kind")}, // registered TIN and invalid kind
		{TIN: strPtr(""), Kind: strPtr("individual"), Issuer: strPtr("HOME"),
			DocumentKind: strPtr("card"), DocumentNumber: strPtr("000000034"),
			OfficialName: strPtr("Missing TIN")}, // missing TIN
		{TIN: strPtr(testTIN(t, env.pack, 12)), Kind: strPtr("individual"),
			DocumentKind: strPtr("card"), DocumentNumber: strPtr("000000035"),
			OfficialName: strPtr("Missing Issuer")}, // missing issuer
		{TIN: strPtr(testTIN(t, env.pack, 13)), Kind: strPtr("individual"),
			Issuer: strPtr("HOME"), DocumentNumber: strPtr("000000036"),
			OfficialName: strPtr("Missing Document Kind")}, // missing document kind
		{TIN: strPtr(testTIN(t, env.pack, 14)), Kind: strPtr("individual"),
			Issuer: strPtr("HOME"), DocumentKind: strPtr("card"),
			OfficialName: strPtr("Missing Number")}, // missing document number
		{TIN: strPtr(testTIN(t, env.pack, 15)), Kind: strPtr("individual"),
			Issuer: strPtr("HOME"), DocumentKind: strPtr("card"),
			DocumentNumber: strPtr("000000037")}, // missing official name
		{TIN: strPtr(testTIN(t, env.pack, 16)), Kind: strPtr("individual"),
			Issuer: strPtr("HOME"), DocumentKind: strPtr("card"),
			DocumentNumber: strPtr("00000001!"), OfficialName: strPtr("Bad Number")}, // invalid number
	}
	rec := env.preview(t, tokenMakerA, "application/json", jsonBatch(t, rows))
	assertStatus(t, rec, http.StatusOK)
	result := decodePreview(t, rec)
	if result.Total != len(rows) || result.Passed != 1 || result.Failed != len(rows)-1 {
		t.Fatalf("counts = total %d passed %d failed %d; issues=%+v", result.Total, result.Passed, result.Failed, result.Issues)
	}
	assertIssue(t, result.Issues, 1, FieldTIN, ReasonAlreadyRegistered)
	assertIssue(t, result.Issues, 3, FieldTIN, ReasonDuplicateInBatch)
	assertIssue(t, result.Issues, 3, FieldDocumentNumber, ReasonDuplicateInBatch)
	assertIssue(t, result.Issues, 4, FieldTIN, ReasonAlreadyRegistered)
	assertIssue(t, result.Issues, 4, FieldDocumentNumber, ReasonInvalidIdentifier)
	assertIssue(t, result.Issues, 5, FieldTIN, ReasonMissing)
	assertIssue(t, result.Issues, 6, FieldIssuer, ReasonMissing)
	assertIssue(t, result.Issues, 7, FieldDocumentKind, ReasonMissing)
	assertIssue(t, result.Issues, 8, FieldDocumentNumber, ReasonMissing)
	assertIssue(t, result.Issues, 9, FieldOfficialName, ReasonMissing)
	assertIssue(t, result.Issues, 10, FieldDocumentNumber, ReasonInvalidIdentifier)
}

func TestPreviewRejectsMalformedBatches(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	cases := []struct {
		name        string
		contentType string
		body        string
	}{
		{"malformed json", "application/json", "{"},
		{"trailing json", "application/json", `{"rows":[]} {}`},
		{"unknown json field", "application/json", `{"rows":[{"unknown":"x"}]}`},
		{"empty csv", "text/csv", ""},
		{"csv header missing column", "text/csv", "row,tin\n1,000000012\n"},
		{"csv duplicate header count", "text/csv", "row,tin,kind,issuer,extra,other,more\n"},
		{"csv bad quote", "text/csv", "row,tin,kind,issuer,document_kind,document_number,official_name\n1,\"unterminated"},
		{"csv short record", "text/csv", "row,tin,kind,issuer,document_kind,document_number,official_name\n1,000000012\n"},
		{"unsupported media type", "application/xml", "<rows/>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := env.preview(t, tokenMakerA, tc.contentType, tc.body)
			assertStatus(t, rec, http.StatusBadRequest)
		})
	}
}

func TestPreviewCSVAcceptsOptionalFieldsAndFallsBackToPosition(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	tin := testTIN(t, env.pack, 20)
	body := csvBatch(csvLine("bad", tin, "organisation", "HOME", "company_number", "000000041", "Example Org"))
	rec := env.preview(t, tokenMakerA, "application/csv", body)
	assertStatus(t, rec, http.StatusOK)
	result := decodePreview(t, rec)
	if result.Total != 1 || result.Passed != 1 || result.Failed != 0 || len(result.Issues) != 0 {
		t.Fatalf("csv result = %+v", result)
	}
	if result.Rows[0].Row != 1 || result.Rows[0].Status != StatusPassed {
		t.Fatalf("csv fallback row = %+v", result.Rows)
	}
}

func TestPreviewHandlerAuthorizationAndErrors(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	validBody := jsonBatch(t, []RowInput{validInput(testTIN(t, env.pack, 30), "000000051", "Ada Lovelace")})

	t.Run("unauthenticated", func(t *testing.T) {
		t.Parallel()
		rec := env.preview(t, "", "application/json", validBody)
		assertStatus(t, rec, http.StatusUnauthorized)
	})
	t.Run("applicant forbidden", func(t *testing.T) {
		t.Parallel()
		rec := env.preview(t, tokenOwner, "application/json", validBody)
		assertStatus(t, rec, http.StatusForbidden)
	})
	t.Run("auditor forbidden", func(t *testing.T) {
		t.Parallel()
		rec := env.preview(t, tokenAuditor, "application/json", validBody)
		assertStatus(t, rec, http.StatusForbidden)
	})
	t.Run("maker unknown office forbidden", func(t *testing.T) {
		t.Parallel()
		rec := env.preview(t, tokenMakerUnknownOffice, "application/json", validBody)
		assertStatus(t, rec, http.StatusForbidden)
	})
	t.Run("checker allowed", func(t *testing.T) {
		t.Parallel()
		rec := env.preview(t, tokenCheckerA, "application/json", validBody)
		assertStatus(t, rec, http.StatusOK)
	})
	t.Run("missing content type", func(t *testing.T) {
		t.Parallel()
		rec := env.preview(t, tokenMakerA, "", validBody)
		assertStatus(t, rec, http.StatusBadRequest)
	})
	t.Run("malformed content type", func(t *testing.T) {
		t.Parallel()
		rec := env.preview(t, tokenMakerA, "text/csv; charset=", validBody)
		assertStatus(t, rec, http.StatusBadRequest)
	})
	t.Run("large body", func(t *testing.T) {
		t.Parallel()
		large := `{"rows":[{"official_name":"` + strings.Repeat("a", 1<<20) + `"}]}`
		rec := env.preview(t, tokenMakerA, "application/json", large)
		assertStatus(t, rec, http.StatusRequestEntityTooLarge)
	})
	t.Run("method not allowed", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, pathPreview, nil)
		req.Header.Set(auth.SyntheticPrincipalHeader, tokenMakerA)
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)
		assertStatus(t, rec, http.StatusMethodNotAllowed)
		if allow := rec.Header().Get("Allow"); allow != http.MethodPost {
			t.Fatalf("Allow = %q, want POST", allow)
		}
	})
	t.Run("unknown route", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/migrations/other", nil)
		req.Header.Set(auth.SyntheticPrincipalHeader, tokenMakerA)
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)
		assertStatus(t, rec, http.StatusNotFound)
	})
}

func TestPreviewHandlerDirectCallsCoverSafeErrors(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	h := NewHandler(env.svc)

	t.Run("no principal", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, pathPreview, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		assertStatus(t, rec, http.StatusUnauthorized)
	})
	t.Run("nil body", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, pathPreview, nil)
		req = req.WithContext(auth.WithPrincipal(req.Context(), auth.Principal{
			ID: domain.PrincipalID("principal-maker-a"), Roles: []auth.Role{auth.RoleMaker},
			Office: auth.Office("A"), Offices: []auth.Office{"A"},
		}))
		req.Header.Set("Content-Type", "application/json")
		req.Body = nil
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		assertStatus(t, rec, http.StatusBadRequest)
	})
	t.Run("safe detail", func(t *testing.T) {
		t.Parallel()
		for status, want := range map[int]string{
			http.StatusBadRequest:            "invalid request body",
			http.StatusUnauthorized:          "authentication required",
			http.StatusForbidden:             "forbidden",
			http.StatusRequestEntityTooLarge: "request body too large",
			http.StatusInternalServerError:   "request failed",
		} {
			if got := safeDetail(status); got != want {
				t.Errorf("safeDetail(%d) = %q, want %q", status, got, want)
			}
		}
	})
}

func TestPreviewServiceDirectAuthorizationAndZeroActor(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	body := []byte(jsonBatch(t, []RowInput{validInput(testTIN(t, env.pack, 40), "000000061", "Ada Lovelace")}))

	cases := []struct {
		name      string
		actor     auth.Principal
		wantError error
	}{
		{"zero actor", auth.Principal{}, domain.ErrForbidden},
		{"service office outside scope", auth.Principal{
			ID: domain.PrincipalID("svc"), Roles: []auth.Role{auth.RoleService},
			Office: auth.Office("B"), Offices: []auth.Office{"A"},
		}, domain.ErrForbidden},
		{"service without office", auth.Principal{
			ID: domain.PrincipalID("svc"), Roles: []auth.Role{auth.RoleService},
		}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := env.svc.Preview(t.Context(), tc.actor, "req", FormatJSON, body)
			if tc.wantError == nil {
				if err != nil {
					t.Fatalf("Preview error = %v, want nil", err)
				}
				return
			}
			if !errorsIs(err, tc.wantError) {
				t.Fatalf("Preview error = %v, want %v", err, tc.wantError)
			}
		})
	}
}

func errorsIs(err, target error) bool {
	return errors.Is(err, target)
}

func TestParseBatchUnsupportedFormat(t *testing.T) {
	t.Parallel()
	if _, err := parseBatch("xml", []byte("<rows/>")); err == nil {
		t.Fatal("parseBatch xml = nil, want error")
	}
}

func TestPreviewServiceClosedStoreReturnsError(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.svc.store.Close()
	body := []byte(jsonBatch(t, []RowInput{validInput(testTIN(t, env.pack, 50), "000000071", "Ada Lovelace")}))
	if _, err := env.svc.Preview(t.Context(), auth.Principal{
		ID: domain.PrincipalID("principal-maker-a"), Roles: []auth.Role{auth.RoleMaker},
		Office: auth.Office("A"), Offices: []auth.Office{"A"},
	}, "req", FormatJSON, body); err == nil {
		t.Fatal("Preview on closed store = nil, want error")
	}
}
