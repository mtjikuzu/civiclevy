package accounting

import (
	"errors"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func beforeSimulationCutover(t *testing.T) assessmentFixture {
	t.Helper()
	files := Migrations()
	names, err := fs.Glob(files, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	previous := fstest.MapFS{}
	for _, name := range names {
		if name >= "00075_" {
			break
		}
		sql, err := fs.ReadFile(files, name)
		if err != nil {
			t.Fatal(err)
		}
		previous[name] = &fstest.MapFile{Data: sql}
	}
	st, err := OpenStore(t.Context(), storetest.FreshModuleURL(t, Schema, previous))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	f := assessmentFixture{Fixtures: acctest.New(t)}
	f.setupAssessmentStore(t, f.Clock, st)
	return f
}

func simulationEvidence(t *testing.T, st *Store) string {
	t.Helper()
	var rows string
	err := st.QueryRow(t.Context(), `SELECT jsonb_build_array(
		(SELECT jsonb_agg(j ORDER BY id) FROM journal j),
		(SELECT jsonb_agg(a ORDER BY handoff_reference) FROM handoff_acknowledgement a))::text`).Scan(&rows)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func requireCutoverBlocked(t *testing.T, st *Store, before string) {
	t.Helper()
	if err := st.Init(t.Context()); err == nil || !strings.Contains(err.Error(), "accounting import incomplete") {
		t.Fatalf("migration before import completed = %v", err)
	}
	var unchanged bool
	err := st.QueryRow(t.Context(), `SELECT has_table_privilege('accounting.journal','INSERT')
		AND has_table_privilege('accounting.handoff_acknowledgement','INSERT')
		AND NOT EXISTS (SELECT FROM accounting.goose_db_version WHERE version_id=75)`).Scan(&unchanged)
	if err != nil || !unchanged || simulationEvidence(t, st) != before {
		t.Fatalf("failed migration changed evidence, grants or version: %v", err)
	}
}

func TestSimulationCutoverRequiresCompleteImportAndPreservesEvidence(t *testing.T) {
	t.Parallel()
	f := beforeSimulationCutover(t)
	history, acks := buildImportHandoffs(t, f, 1, 2)
	writeImportAcknowledgements(t, f.store, acks[:1])
	before := simulationEvidence(t, f.store)
	requireCutoverBlocked(t, f.store, before)
	_, err := f.receiver().Import(t.Context(), history)
	requireImportSuccess(t, err, "initial import")

	// A finished watermark alone cannot cover a later acknowledgement.
	writeImportAcknowledgements(t, f.store, acks[1:])
	before = simulationEvidence(t, f.store)
	requireCutoverBlocked(t, f.store, before)
	_, err = f.receiver().Import(t.Context(), history)
	requireImportSuccess(t, err, "catch-up import")
	if _, err := f.store.Exec(t.Context(), "UPDATE import_progress SET state='stopped'"); err != nil {
		t.Fatal(err)
	}
	requireCutoverBlocked(t, f.store, before)
	_, err = f.receiver().Import(t.Context(), history)
	requireImportSuccess(t, err, "final import")
	if err := f.store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"INSERT INTO accounting.journal DEFAULT VALUES",
		"INSERT INTO accounting.handoff_acknowledgement DEFAULT VALUES",
	} {
		if _, err := f.store.Exec(t.Context(), query); !permissionDeniedForCutover(err) {
			t.Fatalf("%s = %v, want insufficient privilege", query, err)
		}
	}
	if simulationEvidence(t, f.store) != before {
		t.Fatal("simulation evidence changed across cutover")
	}
}

func permissionDeniedForCutover(err error) bool {
	pg, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pg.Code == "42501"
}
