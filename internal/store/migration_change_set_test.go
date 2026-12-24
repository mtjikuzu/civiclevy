package store_test

import (
	"io/fs"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

func migrationsThrough(t *testing.T, version int) fstest.MapFS {
	t.Helper()
	entries, err := fs.ReadDir(defaultMigrations, ".")
	if err != nil {
		t.Fatalf("read embedded migrations: %v", err)
	}
	previous := fstest.MapFS{}
	for _, entry := range entries {
		prefix, _, _ := strings.Cut(entry.Name(), "_")
		number, parseErr := strconv.Atoi(prefix)
		if parseErr != nil {
			t.Fatalf("migration %s has invalid version: %v", entry.Name(), parseErr)
		}
		if number > version {
			continue
		}
		data, readErr := fs.ReadFile(defaultMigrations, entry.Name())
		if readErr != nil {
			t.Fatalf("read migration %s: %v", entry.Name(), readErr)
		}
		previous[entry.Name()] = &fstest.MapFile{Data: data}
	}
	return previous
}

func assertSchemaCondition(t *testing.T, st *store.Store, query, failure string) {
	t.Helper()
	var ok bool
	if err := st.QueryRow(t.Context(), query).Scan(&ok); err != nil {
		t.Fatalf("check %s: %v", failure, err)
	}
	if !ok {
		t.Fatal(failure)
	}
}

type schemaCondition struct {
	query   string
	failure string
}

func assertSchemaConditions(t *testing.T, st *store.Store, conditions ...schemaCondition) {
	t.Helper()
	for _, condition := range conditions {
		assertSchemaCondition(t, st, condition.query, condition.failure)
	}
}

func assertSchemaVersion(t *testing.T, st *store.Store, want int64) {
	t.Helper()
	version, err := st.SchemaVersion(t.Context())
	if err != nil {
		t.Fatalf("SchemaVersion: %v", err)
	}
	if version != want {
		t.Fatalf("schema version = %d, want %d", version, want)
	}
}

func assertCurrentMigrationSchema(t *testing.T, st *store.Store) {
	t.Helper()
	assertSchemaVersion(t, st, expectedSchemaVersion(t))
	assertSchemaCondition(t, st, `SELECT to_regclass('entity_metadata_snapshot') IS NOT NULL`,
		"entity metadata table missing after applying migration 84")
	assertSchemaCondition(t, st, `SELECT count(*) = 2 FROM information_schema.columns
		WHERE table_schema = 'registry' AND table_name = 'legal_referral'
		AND column_name IN ('attachment_digests', 'withdrawal_reason')`,
		"legal dossier columns missing after applying migration 82")
	assertSchemaCondition(t, st, `SELECT to_regclass('migration_batch') IS NOT NULL
		AND to_regclass('migration_cluster') IS NOT NULL
		AND to_regclass('migration_row') IS NOT NULL`,
		"migration import tables missing after applying migration 80")
	assertSchemaCondition(t, st, `SELECT to_regclass('representative_role_request') IS NOT NULL
		AND to_regclass('representative_agent_practice_active') IS NOT NULL`,
		"representative role lifecycle missing after applying migration 83")
}

func upgradeSchemaFrom(t *testing.T, version int) *store.Store {
	t.Helper()
	url := integrationURL(t)
	previous := migrationsThrough(t, version)
	before, err := store.New(t.Context(), url, store.WithMigrations(previous), store.WithoutRuntimeRole())
	if err != nil {
		t.Fatalf("New previous schema: %v", err)
	}
	if err := before.Init(t.Context()); err != nil {
		before.Close()
		t.Fatalf("Init previous schema: %v", err)
	}
	assertSchemaVersion(t, before, int64(version))
	before.Close()

	after, err := store.New(t.Context(), url)
	if err != nil {
		t.Fatalf("New current schema: %v", err)
	}
	t.Cleanup(after.Close)
	if err := after.Init(t.Context()); err != nil {
		t.Fatalf("Init current schema: %v", err)
	}
	assertCurrentMigrationSchema(t, after)
	return after
}

func TestBusinessSuccessionMigrationAppliesFromVersion80(t *testing.T) {
	t.Parallel()
	after := upgradeSchemaFrom(t, 80)
	assertSchemaCondition(t, after, `SELECT to_regclass('business_succession') IS NOT NULL
 AND EXISTS (SELECT FROM information_schema.columns WHERE table_name='taxpayer' AND column_name='taken_over_by')`,
		"succession record or takeover link missing after upgrading from migration 80")
}

func TestProfileChangeSetMigrationAppliesFromPreviousSchema(t *testing.T) {
	t.Parallel()
	after := upgradeSchemaFrom(t, 29)
	assertSchemaConditions(t, after,
		schemaCondition{
			query:   `SELECT to_regclass('profile_change_set') IS NOT NULL AND to_regclass('profile_field_change') IS NOT NULL`,
			failure: "profile change tables missing after applying migration 30",
		},
		schemaCondition{
			query:   `SELECT to_regclass('amendment_tier_route') IS NOT NULL AND to_regclass('contact_alert') IS NOT NULL AND to_regclass('refund_payout') IS NOT NULL`,
			failure: "amendment tier tables missing after applying migration 32",
		},
		schemaCondition{
			query:   `SELECT to_regclass('walk_in_authority') IS NOT NULL AND to_regclass('shared_bank_request') IS NOT NULL AND to_regclass('risk_signal') IS NOT NULL`,
			failure: "E2f authority tables missing after applying migration 33",
		},
		schemaCondition{
			query:   `SELECT to_regclass('outbound_request') IS NOT NULL`,
			failure: "outbound_request table missing after applying migration 34",
		},
		schemaCondition{
			query:   `SELECT to_regclass('suspension_case') IS NOT NULL AND to_regclass('suspension_check') IS NOT NULL AND to_regclass('filing_instruction') IS NOT NULL`,
			failure: "suspension case tables missing after applying migration 36",
		},
		schemaCondition{
			query:   `SELECT to_regclass('suspension_expiry_notice') IS NOT NULL`,
			failure: "suspension expiry table missing after applying migration 37",
		},
		schemaCondition{
			query:   `SELECT to_regclass('deregistration_ground_verification') IS NOT NULL`,
			failure: "deregistration ground verification table missing after applying migration 38",
		},
		schemaCondition{
			query:   `SELECT to_regclass('deregistration_filing_instruction') IS NOT NULL`,
			failure: "deregistration filing instruction table missing after applying migration 39",
		},
		schemaCondition{
			query: `SELECT to_regclass('deregistration_clearance') IS NOT NULL
			 AND to_regclass('deregistration_clearance_gate') IS NOT NULL
			 AND to_regclass('deregistration_refund_request') IS NOT NULL`,
			failure: "deregistration clearance tables missing after applying migration 40",
		},
		schemaCondition{
			query:   `SELECT to_regclass('issued_credential') IS NOT NULL AND to_regclass('credential_status_index') IS NOT NULL`,
			failure: "issued_credential table or status sequence missing after upgrade",
		},
		schemaCondition{
			query:   `SELECT to_regclass('year_end_filing_instruction') IS NOT NULL`,
			failure: "year_end_filing_instruction table missing after applying migration 42",
		},
		schemaCondition{
			query: `SELECT to_regclass('profile_effective_interval') IS NOT NULL
			 AND to_regclass('profile_effective_change') IS NOT NULL`,
			failure: "profile effective tables missing after applying migration 43",
		},
		schemaCondition{
			query:   `SELECT to_regclass('mutation_audit') IS NOT NULL`,
			failure: "mutation_audit table missing after applying migration 44",
		},
		schemaCondition{
			query: `SELECT EXISTS (
				SELECT 1 FROM information_schema.columns
				WHERE table_name = 'amendment_tier_route' AND column_name = 'clearance_source'
			)`,
			failure: "tier change clearance column missing after applying migration 45",
		},
		schemaCondition{
			query: `SELECT EXISTS (
				SELECT 1 FROM information_schema.columns
				WHERE table_name = 'type_registration_status_request' AND column_name = 'owner'
			)`,
			failure: "suspension request owner column missing after applying migration 46",
		},
		schemaCondition{
			query:   `SELECT to_regclass('suspension_extension') IS NOT NULL AND to_regclass('suspension_referral') IS NOT NULL`,
			failure: "suspension expiry review tables missing after applying migration 47",
		},
		schemaCondition{
			query:   `SELECT to_regclass('filing_schedule_projection') IS NOT NULL`,
			failure: "filing schedule projection table missing after applying migration 48",
		},
		schemaCondition{
			query: `SELECT to_regclass('terminal_ground_evidence') IS NOT NULL
			    AND to_regclass('case_linked_party') IS NOT NULL`,
			failure: "terminal ground evidence tables missing after applying migration 49",
		},
		schemaCondition{
			query: `SELECT EXISTS (
				SELECT 1 FROM information_schema.columns
				WHERE table_name = 'type_registration' AND column_name = 'archived_at'
			) AND EXISTS (
				SELECT 1 FROM information_schema.columns
				WHERE table_name = 'deregistration_clearance' AND column_name = 'cleared_at'
			)`,
			failure: "type closure archive columns missing after applying migration 50",
		},
		schemaCondition{
			query: `SELECT EXISTS (
				SELECT 1 FROM information_schema.columns
				WHERE table_name = 'review_candidate' AND column_name = 'score'
			) AND EXISTS (
				SELECT 1 FROM information_schema.columns
				WHERE table_name = 'review_candidate' AND column_name = 'match_band'
			) AND EXISTS (
				SELECT 1 FROM information_schema.columns
				WHERE table_name = 'review_candidate' AND column_name = 'field_scores'
			)`,
			failure: "name match score columns missing after applying migration 51",
		},
		schemaCondition{
			query:   `SELECT to_regclass('filing_registration_start') IS NOT NULL`,
			failure: "compulsory registration table missing after applying migration 57",
		},
		schemaCondition{
			query:   `SELECT to_regclass('quarantine_record') IS NOT NULL`,
			failure: "quarantine record table missing after applying migration 58",
		},
		schemaCondition{
			query:   `SELECT to_regclass('representative_agent') IS NOT NULL`,
			failure: "representative agent table missing after applying migration 60",
		},
		schemaCondition{
			query:   `SELECT to_regclass('filing_back_period') IS NOT NULL`,
			failure: "filing back period table missing after applying migration 69",
		},
	)
}

func TestSuspensionCaseMigrationAppliesFromVersion35(t *testing.T) {
	t.Parallel()
	after := upgradeSchemaFrom(t, 35)
	assertSchemaConditions(t, after,
		schemaCondition{
			query: `SELECT to_regclass('suspension_case') IS NOT NULL
			    AND to_regclass('suspension_check') IS NOT NULL
			    AND to_regclass('filing_instruction') IS NOT NULL`,
			failure: "suspension case tables missing after applying migration 36",
		},
		schemaCondition{
			query:   `SELECT to_regclass('suspension_expiry_notice') IS NOT NULL`,
			failure: "suspension expiry table missing after applying migration 37",
		},
		schemaCondition{
			query:   `SELECT to_regclass('deregistration_ground_verification') IS NOT NULL`,
			failure: "deregistration ground verification table missing after applying migration 38",
		},
		schemaCondition{
			query:   `SELECT to_regclass('deregistration_filing_instruction') IS NOT NULL`,
			failure: "deregistration filing instruction table missing after applying migration 39",
		},
	)
}
