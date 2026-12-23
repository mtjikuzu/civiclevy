package migration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/auth"
)

const (
	stageURL     = "/api/v1/migrations/preview?source=legacy"
	importURL    = "/api/v1/migrations/import"
	resolveURL   = "/api/v1/migrations/resolve"
	commitBody   = `{"source":"legacy"}`
	distinctBody = `{"source":"legacy","cluster":1,"decision":"distinct","reason":"verified separately"}`
)

func (e *testEnv) postBatch(t *testing.T, path, token, body string, status int) string {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), "POST", path, strings.NewReader(body))
	req.Header.Set(auth.SyntheticPrincipalHeader, token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	assertStatus(t, rec, status)
	return rec.Body.String()
}

func (e *testEnv) inputs(t *testing.T, n int) []RowInput {
	t.Helper()
	rows := make([]RowInput, n)
	for i := range rows {
		rows[i] = validInput(testTIN(t, e.pack, int64(100+i*10)), fmt.Sprintf("%09d", i+1), "Test Person")
	}
	return rows
}

func (e *testEnv) checkSQL(t *testing.T, q string) {
	t.Helper()
	var ok bool
	if err := e.store.QueryRow(t.Context(), q).Scan(&ok); err != nil || !ok {
		t.Fatalf("%s: %v, %v", q, ok, err)
	}
}

// checkCount asserts how many rows a durable-evidence query returns.
func (e *testEnv) checkCount(t *testing.T, what, from string, want int) {
	t.Helper()
	var got int
	if err := e.store.QueryRow(t.Context(), "SELECT count(*) FROM "+from).Scan(&got); err != nil || got != want {
		t.Fatalf("%s: got %d, want %d (%v)", what, got, want, err)
	}
}

const (
	completedEvents = "domain_events_outbox WHERE event_type='io.civiclevy.registry.migration_completed'"
	adminHistory    = "history_record WHERE action='%s'"
)

func (e *testEnv) checkHistory(t *testing.T, action string, want int) {
	t.Helper()
	e.checkCount(t, action+" history", fmt.Sprintf(adminHistory, action), want)
}

func TestE11dResumeRetainsCommittedIdentifiers(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t)
	body := jsonBatch(t, e.inputs(t, 5))
	e.postBatch(t, stageURL, tokenMakerA, body, 200)
	e.executeSQL(t, `CREATE FUNCTION interrupt_import() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF NEW.number='000000003' THEN RAISE EXCEPTION 'interrupted'; END IF; RETURN NEW; END $$;
 CREATE TRIGGER interrupt_import BEFORE INSERT ON identity_record FOR EACH ROW EXECUTE FUNCTION interrupt_import()`)
	e.postBatch(t, importURL, tokenMakerA, commitBody, 500)
	e.executeSQL(t, "DROP TRIGGER interrupt_import ON identity_record")
	e.checkSQL(t, "SELECT count(*)=2 FROM taxpayer")
	e.executeSQL(t, "CREATE TABLE before_resume AS SELECT * FROM taxpayer")
	e.postBatch(t, stageURL, tokenMakerA, body, 200)
	e.postBatch(t, importURL, tokenMakerA, commitBody, 200)
	e.postBatch(t, importURL, tokenMakerA, commitBody, 200)
	e.checkSQL(t, "SELECT count(*)=5 AND count(b.reference)=2 FROM taxpayer LEFT JOIN before_resume b USING(reference,party,tin)")
	e.postBatch(t, stageURL, tokenMakerA, jsonBatch(t, e.inputs(t, 2)), 409)
	// Durable lifecycle: five distinct admissions and completion events across the interruption and the
	// resume, each recorded once, so the resume re-imported nothing.
	e.checkCount(t, "completion events", completedEvents, 5)
	e.checkCount(t, "distinct completion subjects", "(SELECT DISTINCT subject FROM "+completedEvents+") d", 5)
	e.checkHistory(t, "migration_admitted", 5)
	e.checkHistory(t, "migration_row_admitted", 5)
}

func (e *testEnv) executeSQL(t *testing.T, q string) {
	t.Helper()
	if _, err := e.store.Exec(t.Context(), q); err != nil {
		t.Fatal(err)
	}
}

func TestE11dQuarantineAndLateClaim(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t)
	rows := e.inputs(t, 2)
	rows[0].DocumentNumber = nil
	e.postBatch(t, stageURL, tokenMakerA, jsonBatch(t, rows), 200)
	seedRegisteredTIN(t, e.store, *rows[1].TIN)
	out := e.postBatch(t, importURL, tokenMakerA, commitBody, 200)
	if !strings.Contains(out, "already_registered") || strings.Contains(out, "secret") {
		t.Fatal(out)
	}
	e.checkSQL(t, "SELECT count(*)=1 FROM quarantine_record WHERE dormant AND NOT verified AND source='legacy'")
	e.checkSQL(t, "SELECT count(*)=1 AND bool_and(party='secret-party') FROM taxpayer")
	// Durable lifecycle: the incomplete identity is a quarantine record with its reason in history, the
	// claimed TIN is a failed row, and neither produced an admission or a completion event.
	e.checkCount(t, "quarantine history", "history_record WHERE action='migration_quarantined' AND reason='document_number:missing'", 1)
	e.checkHistory(t, "migration_row_quarantined", 1)
	e.checkHistory(t, "migration_row_failed", 1)
	e.checkHistory(t, "migration_admitted", 0)
	e.checkCount(t, "completion events", completedEvents, 0)
	e.checkHistory(t, "migration_run_finished", 1)
}

func (e *testEnv) stagePair(t *testing.T) {
	t.Helper()
	rows := e.inputs(t, 2)
	rows[0].OfficialName = strPtr("Marianne")
	rows[1].OfficialName = strPtr("Darianne")
	for i := range rows {
		rows[i].BirthDate = strPtr("1990-01-02")
	}
	var out PreviewResult
	if err := json.Unmarshal([]byte(e.postBatch(t, stageURL, tokenMakerA, jsonBatch(t, rows), 200)), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Clusters) != 1 || out.Clusters[0].Score != 92 || fmt.Sprint(out.Clusters[0].Rows) != "[1 2]" || out.Clusters[0].Status != "open" {
		t.Fatal(out)
	}
}

func TestE11dCorroborated92BlocksCommit(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t)
	e.stagePair(t)
	e.postBatch(t, importURL, tokenMakerA, commitBody, 409)
	e.checkSQL(t, "SELECT count(*)=0 FROM taxpayer")
	// The blocked commit is an audited conflict; nothing started, was admitted or was announced.
	e.checkCount(t, "conflict audit", "audit_record WHERE reason='batch_conflict' AND actor='principal-maker-a'", 1)
	e.checkHistory(t, "migration_started", 0)
	e.checkHistory(t, "migration_admitted", 0)
	e.checkCount(t, "completion events", completedEvents, 0)
}

func TestE11dDistinctWithReasonInHistory(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t)
	e.stagePair(t)
	e.postBatch(t, resolveURL, tokenCheckerA, distinctBody, 200)
	e.postBatch(t, importURL, tokenMakerA, commitBody, 200)
	e.checkSQL(t, "SELECT count(*)=2 FROM party JOIN taxpayer ON taxpayer.party=party.reference")
	e.checkSQL(t, "SELECT count(*)=1 FROM history_record WHERE reason='verified separately' AND actor='principal-checker-a'")
	e.checkCount(t, "stored decision", "migration_cluster WHERE decision='distinct' AND reason='verified separately' AND decided_by='principal-checker-a' AND decided_by<>uploader", 1)
	// Durable lifecycle: one resolution, then two admissions, two row records, two completion events and
	// one finished run.
	e.checkHistory(t, "migration_cluster_resolved", 1)
	e.checkHistory(t, "migration_admitted", 2)
	e.checkHistory(t, "migration_row_admitted", 2)
	e.checkCount(t, "completion events", completedEvents, 2)
	e.checkHistory(t, "migration_run_finished", 1)
}

func TestE11dUploaderCannotDecide(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t)
	e.stagePair(t)
	e.postBatch(t, resolveURL, tokenMakerA, distinctBody, 403)
	e.postBatch(t, resolveURL, tokenCheckerA, `{"source":"legacy","cluster":1,"decision":"distinct"}`, 400)
	e.postBatch(t, importURL, tokenMakerA, commitBody, 409)
	// Each refusal is audited with its actor and reason, no resolution was recorded and nothing was imported.
	e.checkCount(t, "separation audit", "audit_record WHERE action='refusal' AND reason='forbidden' AND actor='principal-maker-a'", 1)
	e.checkCount(t, "missing reason audit", "audit_record WHERE action='refusal' AND reason='invalid_batch' AND actor='principal-checker-a'", 1)
	e.checkCount(t, "open cluster", "migration_cluster WHERE decision='open' AND decided_by IS NULL", 1)
	e.checkHistory(t, "migration_cluster_resolved", 0)
	e.checkHistory(t, "migration_admitted", 0)
	e.checkCount(t, "completion events", completedEvents, 0)
}

func TestE11dRetryOnlyUnavailableRow(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t)
	e.postBatch(t, stageURL, tokenMakerA, jsonBatch(t, e.inputs(t, 3)), 200)
	e.executeSQL(t, `CREATE FUNCTION unavailable() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF NEW.number='000000002' THEN RAISE lock_not_available; END IF; RETURN NEW; END $$;
 CREATE TRIGGER unavailable BEFORE INSERT ON identity_record FOR EACH ROW EXECUTE FUNCTION unavailable()`)
	out := e.postBatch(t, importURL, tokenMakerA, `{"source":"legacy","limit":2}`, 200)
	if !strings.Contains(out, "check_unavailable") {
		t.Fatal(out)
	}
	e.executeSQL(t, "DROP TRIGGER unavailable ON identity_record")
	e.postBatch(t, importURL, tokenMakerA, `{"source":"legacy","failed_only":true}`, 200)
	e.checkSQL(t, "SELECT array_agg(attempts ORDER BY row_no)=ARRAY[1,2,0] FROM migration_row")
	e.checkSQL(t, "SELECT count(*)=2 FROM taxpayer")
	// Durable lifecycle: two runs, one failed row recorded, two admissions and two completion events; the
	// retry did not re-admit the row that had already succeeded.
	e.checkHistory(t, "migration_started", 2)
	e.checkHistory(t, "migration_run_finished", 2)
	e.checkHistory(t, "migration_row_failed", 1)
	e.checkHistory(t, "migration_admitted", 2)
	e.checkCount(t, "completion events", completedEvents, 2)
}

func TestE11dResolveConnectedRowsAndKeepExactErrors(t *testing.T) {
	t.Parallel()
	for _, decision := range []string{exclude, keepOne} {
		t.Run(decision, func(t *testing.T) {
			t.Parallel()
			e := newTestEnv(t)
			rows := e.inputs(t, 5)
			rows[0].Address = strPtr("South Road")
			rows[1].Address = strPtr("south  road")
			rows[1].CompanyNumber = strPtr("ACME")
			rows[2].CompanyNumber = strPtr("acme")
			rows[3].Address = rows[0].Address
			rows[3].DocumentNumber = rows[0].DocumentNumber
			rows[4].Address = rows[0].Address
			rows[4].OfficialName = strPtr("XYZ")
			rows[0].RowKey = "first"
			body := jsonBatch(t, rows)
			preview := e.postBatch(t, stageURL, tokenMakerA, body, 200)
			if !strings.Contains(preview, `"rows":[1,2,3]`) {
				t.Fatal(preview)
			}
			e.postBatch(t, resolveURL, tokenCheckerA, `{"source":"legacy","cluster":1,"decision":"exclude","rows":[4]}`, 400)
			selected := "[2,3]"
			if decision == keepOne {
				selected = "[1]"
			}
			input := fmt.Sprintf(`{"source":"legacy","cluster":1,"decision":%q,"rows":%s}`, decision, selected)
			e.postBatch(t, resolveURL, tokenCheckerA, input, 200)
			e.postBatch(t, resolveURL, tokenCheckerA, input, 409)
			replay := e.postBatch(t, stageURL, tokenMakerA, body, 200)
			if !strings.Contains(replay, `"status":"`+decision+`"`) {
				t.Fatal(replay)
			}
			out := e.postBatch(t, importURL, tokenMakerA, commitBody, 200)
			if strings.Count(out, skipped) != 2 || !strings.Contains(out, ReasonDuplicateInBatch) {
				t.Fatal(out)
			}
			e.checkSQL(t, "SELECT count(*)=1 FROM migration_row WHERE row_key='first' AND status='admitted'")
			e.checkSQL(t, "SELECT count(*)=2 FROM taxpayer")
		})
	}
}

func TestE11dRejectInvalidCommands(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t)
	e.postBatch(t, importURL, tokenMakerA, commitBody, 404)
	e.postBatch(t, importURL, tokenOwner, commitBody, 403)
	e.postBatch(t, importURL, tokenMakerA, "{", 400)
	e.postBatch(t, importURL, tokenMakerA, "{}", 400)
	rows := e.inputs(t, 2)
	rows[0].RowKey = "2"
	e.postBatch(t, stageURL, tokenMakerA, jsonBatch(t, rows), 400)
	rows[0].RowKey = "first"
	e.postBatch(t, stageURL, tokenMakerA, jsonBatch(t, rows), 200)
	e.postBatch(t, importURL, tokenMakerA, `{"source":"legacy","limit":-1}`, 400)
	e.postBatch(t, resolveURL, tokenService, distinctBody, 403)
	e.executeSQL(t, "UPDATE migration_batch SET pack_version='old'")
	e.postBatch(t, importURL, tokenMakerA, commitBody, 409)
	e.postBatch(t, stageURL, tokenMakerA, jsonBatch(t, rows), 409)
}

func TestE11dCSVKeysAndEvidence(t *testing.T) {
	t.Parallel()
	data := csvLine("row", "tin", "kind", "issuer", "document_kind", "document_number", "official_name", "row_key", "birth_date", "company_number", "address") +
		csvLine("12", "000001004", "individual", "HOME", "card", "000000011", "Example", "first", "1990-01-01", "ACME", "Street")
	rows, err := parseBatch(FormatCSV, []byte(data))
	if err != nil || len(rows) != 1 || rows[0].key() != "first" || len(evidence(rows[0])) != 3 {
		t.Fatal(rows, err)
	}
}

func TestE11dConcurrentClaimsAndUnexpectedFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ code, constraint, field string }{
		{"23505", "taxpayer_tin_key", FieldTIN}, {"23505", "identity_record_blocking_key", FieldDocumentNumber}, {"23505", "other", ""}, {"40001", "", ""},
	} {
		issue, ok := attemptIssue(&pgconn.PgError{Code: tc.code, ConstraintName: tc.constraint}, 2)
		if ok != (tc.field != "") || issue.Field != tc.field {
			t.Fatal(issue, ok)
		}
	}
	if _, ok := attemptIssue(context.Canceled, 2); ok {
		t.Fatal("cancellation must abort the attempt")
	}
}
