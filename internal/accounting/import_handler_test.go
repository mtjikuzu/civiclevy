package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestImportReadRequiresAccountingRoleAndAudits(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	h := NewImportHandler(f.store, f.Clock)
	for _, role := range []auth.Role{auth.RoleApplicant, auth.RoleMaker} {
		body := progressResponse(t.Context(), t, h, http.MethodGet, ImportPath, role, http.StatusForbidden)
		if body == "" {
			t.Fatal("empty forbidden body")
		}
	}
	body := progressResponse(t.Context(), t, h, http.MethodGet, ImportPath, officer, http.StatusOK)
	var got ImportProgress
	if err := json.Unmarshal([]byte(body), &got); err != nil || got != (ImportProgress{State: importPending}) {
		t.Fatalf("initial progress = %s, %v", body, err)
	}
	var denied, success int
	err := f.store.QueryRow(t.Context(), `SELECT
		count(*) FILTER (WHERE outcome='denied'), count(*) FILTER (WHERE outcome='success')
		FROM core.audit_record WHERE actor='reader' AND request_id='example-request'
		  AND target_kind='accounting_import'`).Scan(&denied, &success)
	if err != nil || denied != 2 || success != 1 {
		t.Fatalf("audit denied=%d success=%d, %v", denied, success, err)
	}
}

func TestImportReadReturnsRecordedProgress(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	h := NewImportHandler(f.store, f.Clock)
	want := ImportProgress{
		State: running, HandoffReference: "HO-000010",
		JournalReference: "JRN-000010", HandoffsImported: 10, EntriesImported: 12, Revision: 4,
	}
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO import_progress
			(singleton, handoff_reference, journal_reference, handoffs_imported, entries_imported, state, revision)
			VALUES (true, $1, $2, $3, $4, $5, $6)`,
			want.HandoffReference, want.JournalReference, want.HandoffsImported,
			want.EntriesImported, want.State, want.Revision)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	body := progressResponse(t.Context(), t, h, http.MethodGet, ImportPath, officer, http.StatusOK)
	var got ImportProgress
	if err := json.Unmarshal([]byte(body), &got); err != nil || got != want {
		t.Fatalf("progress = %s, want %+v, %v", body, want, err)
	}
}

func TestImportReadRejectsUnsupportedRequests(t *testing.T) {
	t.Parallel()
	h := NewImportHandler(nil, nil)
	progressResponse(t.Context(), t, h, http.MethodGet, ImportPath, "", http.StatusUnauthorized)
	w := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, ImportPath, nil)
	h.ServeHTTP(w, req)
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("POST = %d allow=%q", w.Code, w.Header().Get("Allow"))
	}
	if _, err := (jobReader{}).readImport(t.Context(), auth.Principal{}, "id"); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unavailable read = %v", err)
	}
}
