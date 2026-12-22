package migration

import (
	"encoding/json"
	"strings"
	"testing"
)

const reconcileURL = "/api/v1/migrations/reconcile"

func (e *testEnv) manifest(t *testing.T, rows []RowInput) string {
	t.Helper()
	var preview struct{ Manifest json.RawMessage }
	body := e.postBatch(t, stageURL, tokenMakerA, jsonBatch(t, rows), 200)
	if err := json.Unmarshal([]byte(body), &preview); err != nil || preview.Manifest == nil {
		t.Fatalf("missing source manifest: %v", err)
	}
	return string(preview.Manifest)
}

func TestE11hAccountForFiveRowsAndRetryWithoutDuplicate(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t)
	rows := e.inputs(t, 5)
	rows[0].Address = strPtr("South Road")
	rows[1].Address = rows[0].Address
	rows[2].DocumentNumber = nil
	rows[4].RowKey = "private-key"
	manifest := e.manifest(t, rows)
	e.postBatch(t, resolveURL, tokenCheckerA, `{"source":"legacy","cluster":1,"decision":"keep_one","rows":[1]}`, 200)
	e.executeSQL(t, `CREATE FUNCTION unavailable() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF NEW.number='000000005' THEN RAISE lock_not_available; END IF; RETURN NEW; END $$;
 CREATE TRIGGER unavailable BEFORE INSERT ON identity_record FOR EACH ROW EXECUTE FUNCTION unavailable()`)
	e.postBatch(t, importURL, tokenMakerA, commitBody, 200)
	report := e.postBatch(t, reconcileURL, tokenCheckerA, manifest, 200)
	for _, want := range []string{`"total":5`, `"admitted":2`, `"quarantined":1`, `"skipped":1`, `"failed":1`, `"complete":false`, `"row_key":"private-key","reason":"failed"`, `"cutoff":"2026-12-15T12:00:00Z"`} {
		if !strings.Contains(report, want) {
			t.Fatalf("missing %s in %s", want, report)
		}
	}
	aggregate := e.postBatch(t, reconcileURL, tokenService, strings.TrimSuffix(manifest, "}")+`,"aggregate_only":true}`, 200)
	for _, secret := range []string{"private-key", "legacy", "fingerprint", "row_key", "taxpayer-", *rows[0].TIN} {
		if strings.Contains(aggregate, secret) {
			t.Fatal(aggregate)
		}
	}
	e.executeSQL(t, "DROP TRIGGER unavailable ON identity_record")
	e.postBatch(t, importURL, tokenMakerA, `{"source":"legacy","failed_only":true}`, 200)
	report = e.postBatch(t, reconcileURL, tokenCheckerA, manifest, 200)
	if !strings.Contains(report, `"complete":true`) || !strings.Contains(report, `"admitted":3`) {
		t.Fatal(report)
	}
	e.checkSQL(t, "SELECT count(*)=3 FROM taxpayer")
	e.checkSQL(t, "SELECT count(*)=3 FROM audit_record WHERE action='protected_read' AND reason='migration_reconcile'")
	e.executeSQL(t, "UPDATE quarantine_record SET source_row=4")
	if out := e.postBatch(t, reconcileURL, tokenCheckerA, manifest, 200); !strings.Contains(out, "quarantine_mismatch") {
		t.Fatal(out)
	}
}

func TestE11hMatchingTotalsCannotHideDiscrepancies(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t)
	rows := e.inputs(t, 2)
	rows[0].RowKey = "original"
	manifest := e.manifest(t, rows)
	e.postBatch(t, reconcileURL, tokenOwner, manifest, 403)
	verify := func(body, reason string) {
		t.Helper()
		out := e.postBatch(t, reconcileURL, tokenMakerA, body, 200)
		if !strings.Contains(out, `"complete":false`) || !strings.Contains(out, reason) {
			t.Fatal(out)
		}
	}
	verify(manifest, "pending")
	e.postBatch(t, importURL, tokenMakerA, commitBody, 200)
	e.executeSQL(t, "CREATE TABLE original_taxpayers AS SELECT * FROM taxpayer")
	verify(strings.Replace(manifest, "original", "absent", 1), `"row_key":"absent","reason":"missing_row"`)
	verify(strings.Replace(manifest, `"count":2`, `"count":3`, 1), "count_mismatch")
	verify(strings.Replace(manifest, `"fingerprint":"`, `"fingerprint":"bad`, 1), "fingerprint_mismatch")
	verify(strings.Replace(manifest, "original", "2", 1), "duplicate_key")
	e.executeSQL(t, "UPDATE migration_row SET reference=(SELECT reference FROM migration_row WHERE row_no=2) WHERE row_no=1")
	verify(manifest, `"row_key":"original","reason":"duplicate_target"`)
	e.executeSQL(t, "UPDATE migration_row SET status='skipped',reference='' WHERE row_no=2")
	verify(manifest, `"row_key":"original","reason":"tin_mismatch"`)
	verify(manifest, "skip_mismatch")
	e.checkSQL(t, "SELECT NOT EXISTS(TABLE taxpayer EXCEPT TABLE original_taxpayers) AND NOT EXISTS(TABLE original_taxpayers EXCEPT TABLE taxpayer)")
	e.executeSQL(t, "UPDATE migration_batch SET office='B'")
	e.postBatch(t, reconcileURL, tokenMakerA, manifest, 403)
}
