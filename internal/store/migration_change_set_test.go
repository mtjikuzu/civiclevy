package store

import (
	"io/fs"
	"testing"
	"testing/fstest"
)

func TestProfileChangeSetMigrationAppliesFromPreviousSchema(t *testing.T) {
	t.Parallel()
	url := integrationURL(t)
	previous := fstest.MapFS{}
	entries, err := fs.ReadDir(defaultMigrations, ".")
	if err != nil {
		t.Fatalf("read embedded migrations: %v", err)
	}
	for _, entry := range entries {
		if entry.Name() == "00030_profile_change_set.sql" ||
			entry.Name() == "00031_replacement_document.sql" ||
			entry.Name() == "00032_amendment_tier_routing.sql" ||
			entry.Name() == "00033_e2f_walk_in_shared_bank.sql" ||
			entry.Name() == "00034_outbound_request.sql" ||
			entry.Name() == "00035_suspension_return_monitor.sql" ||
			entry.Name() == "00036_suspension_case.sql" ||
			entry.Name() == "00037_suspension_expiry.sql" ||
			entry.Name() == "00038_deregistration_ground_verification.sql" ||
			entry.Name() == "00039_deregistration_filing_instruction.sql" ||
			entry.Name() == "00040_deregistration_clearance.sql" ||
			entry.Name() == "00041_deregistration_closure_archive.sql" ||
			entry.Name() == "00042_year_end_filing_instruction.sql" ||
			entry.Name() == "00043_profile_effective_intervals.sql" ||
			entry.Name() == "00044_mutation_audit.sql" ||
			entry.Name() == "00045_tier_change_clearance.sql" ||
			entry.Name() == "00046_suspension_request_owner.sql" ||
			entry.Name() == "00047_suspension_expiry_review.sql" ||
			entry.Name() == "00048_filing_schedule_projection.sql" ||
			entry.Name() == "00049_terminal_ground_evidence.sql" {
			continue
		}
		data, readErr := fs.ReadFile(defaultMigrations, entry.Name())
		if readErr != nil {
			t.Fatalf("read migration %s: %v", entry.Name(), readErr)
		}
		previous[entry.Name()] = &fstest.MapFile{Data: data}
	}

	before, err := New(t.Context(), url, WithMigrations(previous))
	if err != nil {
		t.Fatalf("New previous schema: %v", err)
	}
	if err := before.Init(t.Context()); err != nil {
		before.Close()
		t.Fatalf("Init previous schema: %v", err)
	}
	version, err := before.SchemaVersion(t.Context())
	if err != nil {
		before.Close()
		t.Fatalf("previous SchemaVersion: %v", err)
	}
	if version != 29 {
		before.Close()
		t.Fatalf("previous schema version = %d, want 29", version)
	}
	before.Close()

	after, err := New(t.Context(), url)
	if err != nil {
		t.Fatalf("New current schema: %v", err)
	}
	t.Cleanup(after.Close)
	if err := after.Init(t.Context()); err != nil {
		t.Fatalf("Init current schema: %v", err)
	}
	version, err = after.SchemaVersion(t.Context())
	if err != nil {
		t.Fatalf("current SchemaVersion: %v", err)
	}
	if version != 49 {
		t.Fatalf("current schema version = %d, want 49", version)
	}
	var exists bool
	if err := after.QueryRow(t.Context(),
		`SELECT to_regclass('profile_change_set') IS NOT NULL AND to_regclass('profile_field_change') IS NOT NULL`,
	).Scan(&exists); err != nil {
		t.Fatalf("check profile change tables: %v", err)
	}
	if !exists {
		t.Fatal("profile change tables missing after applying migration 30")
	}
	if err := after.QueryRow(t.Context(),
		`SELECT to_regclass('amendment_tier_route') IS NOT NULL AND to_regclass('contact_alert') IS NOT NULL AND to_regclass('refund_payout') IS NOT NULL`,
	).Scan(&exists); err != nil {
		t.Fatalf("check amendment tier tables: %v", err)
	}
	if !exists {
		t.Fatal("amendment tier tables missing after applying migration 32")
	}
	if err := after.QueryRow(t.Context(),
		`SELECT to_regclass('walk_in_authority') IS NOT NULL AND to_regclass('shared_bank_request') IS NOT NULL AND to_regclass('risk_signal') IS NOT NULL`,
	).Scan(&exists); err != nil {
		t.Fatalf("check E2f authority tables: %v", err)
	}
	if !exists {
		t.Fatal("E2f authority tables missing after applying migration 33")
	}
	if err := after.QueryRow(t.Context(),
		`SELECT to_regclass('outbound_request') IS NOT NULL`,
	).Scan(&exists); err != nil {
		t.Fatalf("check outbound request table: %v", err)
	}
	if !exists {
		t.Fatal("outbound_request table missing after applying migration 34")
	}
	if err := after.QueryRow(t.Context(),
		`SELECT to_regclass('suspension_case') IS NOT NULL AND to_regclass('suspension_check') IS NOT NULL AND to_regclass('filing_instruction') IS NOT NULL`,
	).Scan(&exists); err != nil {
		t.Fatalf("check suspension case tables: %v", err)
	}
	if !exists {
		t.Fatal("suspension case tables missing after applying migration 36")
	}
	if err := after.QueryRow(t.Context(),
		`SELECT to_regclass('suspension_expiry_notice') IS NOT NULL`,
	).Scan(&exists); err != nil {
		t.Fatalf("check suspension expiry table: %v", err)
	}
	if !exists {
		t.Fatal("suspension expiry table missing after applying migration 37")
	}
	if err := after.QueryRow(t.Context(),
		`SELECT to_regclass('deregistration_ground_verification') IS NOT NULL`,
	).Scan(&exists); err != nil {
		t.Fatalf("check deregistration ground verification table: %v", err)
	}
	if !exists {
		t.Fatal("deregistration ground verification table missing after applying migration 38")
	}
	if err := after.QueryRow(t.Context(),
		`SELECT to_regclass('deregistration_filing_instruction') IS NOT NULL`,
	).Scan(&exists); err != nil {
		t.Fatalf("check deregistration filing instruction table: %v", err)
	}
	if !exists {
		t.Fatal("deregistration filing instruction table missing after applying migration 39")
	}
	if err := after.QueryRow(t.Context(),
		`SELECT to_regclass('deregistration_clearance') IS NOT NULL
		 AND to_regclass('deregistration_clearance_gate') IS NOT NULL
		 AND to_regclass('deregistration_refund_request') IS NOT NULL`,
	).Scan(&exists); err != nil {
		t.Fatalf("check deregistration clearance tables: %v", err)
	}
	if !exists {
		t.Fatal("deregistration clearance tables missing after applying migration 40")
	}
	if err := after.QueryRow(t.Context(),
		`SELECT to_regclass('issued_credential') IS NOT NULL`,
	).Scan(&exists); err != nil {
		t.Fatalf("check issued credential table: %v", err)
	}
	if !exists {
		t.Fatal("issued_credential table missing after applying migration 41")
	}
	if err := after.QueryRow(t.Context(),
		`SELECT to_regclass('year_end_filing_instruction') IS NOT NULL`,
	).Scan(&exists); err != nil {
		t.Fatalf("check year end filing instruction table: %v", err)
	}
	if !exists {
		t.Fatal("year_end_filing_instruction table missing after applying migration 42")
	}
	if err := after.QueryRow(t.Context(),
		`SELECT to_regclass('profile_effective_interval') IS NOT NULL
		 AND to_regclass('profile_effective_change') IS NOT NULL`,
	).Scan(&exists); err != nil {
		t.Fatalf("check profile effective tables: %v", err)
	}
	if !exists {
		t.Fatal("profile effective tables missing after applying migration 43")
	}
	if err := after.QueryRow(t.Context(),
		`SELECT to_regclass('mutation_audit') IS NOT NULL`,
	).Scan(&exists); err != nil {
		t.Fatalf("check mutation audit table: %v", err)
	}
	if !exists {
		t.Fatal("mutation_audit table missing after applying migration 44")
	}
	if err := after.QueryRow(t.Context(),
		`SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_name = 'amendment_tier_route' AND column_name = 'clearance_source'
		)`,
	).Scan(&exists); err != nil {
		t.Fatalf("check tier change clearance column: %v", err)
	}
	if !exists {
		t.Fatal("tier change clearance column missing after applying migration 45")
	}
	if err := after.QueryRow(t.Context(),
		`SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_name = 'type_registration_status_request' AND column_name = 'owner'
		)`,
	).Scan(&exists); err != nil {
		t.Fatalf("check suspension request owner column: %v", err)
	}
	if !exists {
		t.Fatal("suspension request owner column missing after applying migration 46")
	}
	if err := after.QueryRow(t.Context(),
		`SELECT to_regclass('suspension_extension') IS NOT NULL AND to_regclass('suspension_referral') IS NOT NULL`,
	).Scan(&exists); err != nil {
		t.Fatalf("check suspension expiry review tables: %v", err)
	}
	if !exists {
		t.Fatal("suspension expiry review tables missing after applying migration 47")
	}
	if err := after.QueryRow(t.Context(),
		`SELECT to_regclass('filing_schedule_projection') IS NOT NULL`,
	).Scan(&exists); err != nil {
		t.Fatalf("check filing schedule projection table: %v", err)
	}
	if !exists {
		t.Fatal("filing schedule projection table missing after applying migration 48")
	}
	if err := after.QueryRow(t.Context(),
		`SELECT to_regclass('terminal_ground_evidence') IS NOT NULL
		    AND to_regclass('case_linked_party') IS NOT NULL`,
	).Scan(&exists); err != nil {
		t.Fatalf("check terminal ground evidence tables: %v", err)
	}
	if !exists {
		t.Fatal("terminal ground evidence tables missing after applying migration 49")
	}
}

func TestSuspensionCaseMigrationAppliesFromVersion35(t *testing.T) {
	t.Parallel()
	url := integrationURL(t)
	previous := fstest.MapFS{}
	entries, err := fs.ReadDir(defaultMigrations, ".")
	if err != nil {
		t.Fatalf("read embedded migrations: %v", err)
	}
	for _, entry := range entries {
		if entry.Name() == "00036_suspension_case.sql" ||
			entry.Name() == "00037_suspension_expiry.sql" ||
			entry.Name() == "00038_deregistration_ground_verification.sql" ||
			entry.Name() == "00039_deregistration_filing_instruction.sql" ||
			entry.Name() == "00040_deregistration_clearance.sql" ||
			entry.Name() == "00041_deregistration_closure_archive.sql" ||
			entry.Name() == "00042_year_end_filing_instruction.sql" ||
			entry.Name() == "00043_profile_effective_intervals.sql" ||
			entry.Name() == "00044_mutation_audit.sql" ||
			entry.Name() == "00045_tier_change_clearance.sql" ||
			entry.Name() == "00046_suspension_request_owner.sql" ||
			entry.Name() == "00047_suspension_expiry_review.sql" ||
			entry.Name() == "00048_filing_schedule_projection.sql" ||
			entry.Name() == "00049_terminal_ground_evidence.sql" {
			continue
		}
		data, readErr := fs.ReadFile(defaultMigrations, entry.Name())
		if readErr != nil {
			t.Fatalf("read migration %s: %v", entry.Name(), readErr)
		}
		previous[entry.Name()] = &fstest.MapFile{Data: data}
	}
	before, err := New(t.Context(), url, WithMigrations(previous))
	if err != nil {
		t.Fatalf("New previous schema: %v", err)
	}
	if err := before.Init(t.Context()); err != nil {
		before.Close()
		t.Fatalf("Init previous schema: %v", err)
	}
	version, err := before.SchemaVersion(t.Context())
	if err != nil {
		before.Close()
		t.Fatalf("previous SchemaVersion: %v", err)
	}
	if version != 35 {
		before.Close()
		t.Fatalf("previous schema version = %d, want 35", version)
	}
	before.Close()

	after, err := New(t.Context(), url)
	if err != nil {
		t.Fatalf("New current schema: %v", err)
	}
	t.Cleanup(after.Close)
	if err := after.Init(t.Context()); err != nil {
		t.Fatalf("Init current schema: %v", err)
	}
	version, err = after.SchemaVersion(t.Context())
	if err != nil {
		t.Fatalf("current SchemaVersion: %v", err)
	}
	if version != 49 {
		t.Fatalf("current schema version = %d, want 49", version)
	}
	var exists bool
	if err := after.QueryRow(t.Context(),
		`SELECT to_regclass('suspension_case') IS NOT NULL AND to_regclass('suspension_check') IS NOT NULL AND to_regclass('filing_instruction') IS NOT NULL`,
	).Scan(&exists); err != nil {
		t.Fatalf("check suspension case tables: %v", err)
	}
	if !exists {
		t.Fatal("suspension case tables missing after applying migration 36")
	}
	if err := after.QueryRow(t.Context(),
		`SELECT to_regclass('suspension_expiry_notice') IS NOT NULL`,
	).Scan(&exists); err != nil {
		t.Fatalf("check suspension expiry table: %v", err)
	}
	if !exists {
		t.Fatal("suspension expiry table missing after applying migration 37")
	}
	if err := after.QueryRow(t.Context(),
		`SELECT to_regclass('deregistration_ground_verification') IS NOT NULL`,
	).Scan(&exists); err != nil {
		t.Fatalf("check deregistration ground verification table: %v", err)
	}
	if !exists {
		t.Fatal("deregistration ground verification table missing after applying migration 38")
	}
	if err := after.QueryRow(t.Context(),
		`SELECT to_regclass('deregistration_filing_instruction') IS NOT NULL`,
	).Scan(&exists); err != nil {
		t.Fatalf("check deregistration filing instruction table: %v", err)
	}
	if !exists {
		t.Fatal("deregistration filing instruction table missing after applying migration 39")
	}
}
