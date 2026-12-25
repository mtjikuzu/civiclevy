package filing_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

func TestF1mRefusesSecondReturnForFiledObligation(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1lPrepareCleanDraft(t, handler)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, "f1m-first-original"), http.StatusCreated)
	before := f1lSnapshot(t, st)

	reopened := f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		"/api/v1/obligations/ob-1/returns", "")
	f1mAssertReturnAlreadyFiled(t, reopened, opened.Reference)
	if got := f1lSnapshot(t, st); got != before {
		t.Fatalf("refused open changed stored state: before=%s after=%s", before, got)
	}

	second := f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, "f1m-second-original")
	f1mAssertReturnAlreadyFiled(t, second, opened.Reference)
	if got := f1lSnapshot(t, st); got != before {
		t.Fatalf("refused second original changed stored state: before=%s after=%s", before, got)
	}
}

func f1mAssertReturnAlreadyFiled(t *testing.T, rec *httptest.ResponseRecorder, ref string) {
	t.Helper()
	f1iAssertProblem(t, rec, http.StatusConflict, "/return", "return_already_filed")
	var problem api.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode return_already_filed problem: %v; body=%s", err, rec.Body.String())
	}
	for _, issue := range problem.Errors {
		if issue.Pointer == "/return" && issue.Reason == "return_already_filed" &&
			strings.Contains(issue.Detail, ref) {
			return
		}
	}
	t.Fatalf("problem errors = %+v, want /return return_already_filed naming %s",
		problem.Errors, ref)
}

func TestF1mDatabaseRefusesSecondReturnAndSecondOriginal(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1lPrepareCleanDraft(t, handler)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, "f1m-db-guard"), http.StatusCreated)
	before := f1lSnapshot(t, st)

	_, err := st.Exec(t.Context(),
		`INSERT INTO tax_return (reference, obligation, registration_reference, return_type)
		 VALUES ('return-direct-second', 'ob-1', 'typereg-1', 'vat_monthly')`)
	f1mAssertUniqueViolation(t, err, "tax_return_obligation_key")
	if got := f1lSnapshot(t, st); got != before {
		t.Fatalf("refused second return row changed stored state: before=%s after=%s", before, got)
	}

	_, err = st.Exec(t.Context(),
		`INSERT INTO return_version
		 ("return", version_no, state, channel, definition_code, definition_version,
		  content, content_digest, submitted_by, filed_at, filed_on)
		 VALUES ($1, 2, 'posted', 'api', 'vat_monthly', 1, '{"fields":{}}'::jsonb,
		         repeat('a', 64), 'principal-owner', '2027-01-05T09:00:00Z', '2027-01-05')`,
		opened.Reference)
	f1mAssertUniqueViolation(t, err, "return_version_one_original_key")
	if got := f1lSnapshot(t, st); got != before {
		t.Fatalf("refused second original row changed stored state: before=%s after=%s", before, got)
	}
}

func f1mAssertUniqueViolation(t *testing.T, err error, constraint string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" || pgErr.ConstraintName != constraint {
		t.Fatalf("direct insert error = %v, want unique violation constraint %s", err, constraint)
	}
}
