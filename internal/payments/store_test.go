package payments_test

import (
	"context"
	"errors"
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

const (
	filingRuntimeRole   = "civiclevy_filing_runtime"
	wantPaymentsVersion = 213
)

func TestPaymentsMigrations(t *testing.T) {
	t.Parallel()
	entries, err := fs.ReadDir(payments.Migrations(), ".")
	if err != nil {
		t.Fatalf("read payments migrations: %v", err)
	}
	want := []string{
		"00001_payments_outbox.sql",
		"00002_payments_module_boundary.sql",
		"00003_job_run.sql",
		"00004_instruction.sql",
		"00005_approval.sql",
		"00006_liability_fact.sql",
		"00007_payout_account.sql",
		"00008_report_snapshot.sql",
		"00010_payment_order.sql",
		"00011_agency_claim.sql",
		"00012_payout_account_check.sql",
		"00016_tourist_claim.sql",
		"00017_refund_claim.sql",
		"00019_third_party_payout_account.sql",
		"00020_payout_account_cooling.sql",
		"00021_till.sql",
		"00022_border_check.sql",
		"00023_refund_operator.sql",
		"00024_sender_family.sql",
		"00040_refund_reservation.sql",
		"00044_payment_order_line.sql",
		"00045_payout_account_provider_check.sql",
		"00046_plan_request.sql",
		"00047_provider_event.sql",
		"00056_refund_clock_pause.sql",
		"00058_refund_risk_score.sql",
		"00060_refund_claim_withdrawal.sql",
		"00061_tourist_claim_batch.sql",
		"00062_refund_claim_approval.sql",
		"00063_payment.sql",
		"00064_non_tax_order.sql",
		"00065_plan_activation.sql",
		"00066_plan_acceptance_evidence.sql",
		"00067_refund_interest_notice.sql",
		"00068_refund_information_request.sql",
		"00069_refund_verification.sql",
		"00070_assessment_refunds.sql",
		"00071_refund_set_off.sql",
		"00072_order_expiry.sql",
		"00073_payment_clearance.sql",
		"00074_payment_cancellation.sql",
		"00075_refund_desk_verification.sql",
		"00077_plan_completion.sql",
		"00078_agency_offset.sql",
		"00079_refund_reduction.sql",
		"00080_refund_funding.sql",
		"00082_circuit_breaker.sql",
		"00083_plan_watch.sql",
		"00084_counter_payment.sql",
		"00085_bank_line.sql",
		"00087_payment_part_outcome.sql",
		"00088_enrichment_request.sql",
		"00089_payout_account_link.sql",
		"00091_bank_report_kind.sql",
		"00093_payout_batch.sql",
		"00094_plan_termination.sql",
		"00098_till_shortage.sql",
		"00099_parity_check.sql",
		"00100_payment_initiation.sql",
		"00101_payment_receipt.sql",
		"00102_unmatched_bank_line.sql",
		"00103_payment_problem_report.sql",
		"00104_plan_down_payment.sql",
		"00105_cheque.sql",
		"00107_payout_batch_file.sql",
		"00108_deposit_slip.sql",
		"00109_receipt_copy.sql",
		"00110_payment_payer_number.sql",
		"00111_cheque_dishonour.sql",
		"00112_payout_release.sql",
		"00113_tourist_payout.sql",
		"00114_payout_status_file.sql",
		"00115_operator_reimbursement.sql",
		"00116_payout_account_micro_deposit.sql",
		"00117_payout_outcome.sql",
		"00211_tourist_card_evidence.sql",
		"00212_payout_recovery.sql",
		"00213_payout_status_evidence.sql",
	}
	assertMigrationNames(t, entries, want)
	if payments.Schema != "payments" || payments.RuntimeRole != "civiclevy_payments_runtime" ||
		payments.VersionTable != "payments.goose_db_version" {
		t.Fatalf("payments constants = %q/%q/%q",
			payments.Schema, payments.RuntimeRole, payments.VersionTable)
	}
}

func assertMigrationNames(t *testing.T, entries []fs.DirEntry, want []string) {
	t.Helper()
	if len(entries) != len(want) {
		t.Fatalf("payments migrations = %v, want %v", entries, want)
	}
	for i, entry := range entries {
		if entry.Name() != want[i] {
			t.Fatalf("payments migration %d = %q, want %q", i, entry.Name(), want[i])
		}
	}
}

func TestPaymentsInitializesWithoutReplayingMigrations(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, err := payments.OpenStore(ctx, storetest.MigratedURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	assertCoreReadable(t, st)
	before := migrationHistory(t, st)
	for range 2 {
		if err := st.Init(ctx); err != nil {
			t.Fatal(err)
		}
		if version := schemaVersion(t, st); version != wantPaymentsVersion {
			t.Fatalf("payments version = %d, want %d", version, wantPaymentsVersion)
		}
		if after := migrationHistory(t, st); after != before {
			t.Fatalf("payments migration history changed from %s to %s", before, after)
		}
		assertCoreReadable(t, st)
	}
}

func TestPaymentsRuntimeRoleBoundary(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := storetest.MigratedURL(t)
	st, err := payments.OpenStore(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.Init(ctx); err != nil {
		t.Fatal(err)
	}
	assertPaymentsSession(t, st)
	var count int
	if err := st.QueryRow(ctx, `SELECT count(*) FROM payments.outbox`).Scan(&count); err != nil {
		t.Fatalf("Payments role reads its outbox: %v", err)
	}
	assertOtherModuleTablesRefused(t, st)
	admin := connectAdmin(t, base)
	assertPaymentsOwnershipAndRoles(t, admin)
	assertPaymentsTableGrants(t, admin)
	assertPaymentsCoreAccess(t, admin, st)
}

func assertPaymentsSession(t *testing.T, st *store.Store) {
	t.Helper()
	var currentUser, schema, path string
	err := st.QueryRow(t.Context(),
		`SELECT current_user, current_schema(), current_setting('search_path')`,
	).Scan(&currentUser, &schema, &path)
	if err != nil {
		t.Fatalf("Payments session identity: %v", err)
	}
	if currentUser != payments.RuntimeRole || schema != payments.Schema ||
		path != "payments, core" {
		t.Fatalf("Payments session = %s/%s/%s", currentUser, schema, path)
	}
}

func assertOtherModuleTablesRefused(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := t.Context()
	rows, err := st.Query(ctx, `
		SELECT schemaname, tablename FROM pg_tables
		WHERE schemaname IN ('accounting', 'filing', 'registry')
		ORDER BY schemaname, tablename`)
	if err != nil {
		t.Fatalf("list other module tables: %v", err)
	}
	var tables []string
	for rows.Next() {
		var schema, table string
		if err := rows.Scan(&schema, &table); err != nil {
			rows.Close()
			t.Fatalf("scan table: %v", err)
		}
		tables = append(tables, pgx.Identifier{schema, table}.Sanitize())
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate tables: %v", err)
	}
	if len(tables) == 0 {
		t.Fatal("other module schemas have no tables to inspect")
	}
	for _, qualified := range tables {
		var one int
		err := st.QueryRow(ctx, "SELECT 1 FROM "+qualified+" LIMIT 1").Scan(&one)
		if !permissionDenied(err) {
			t.Fatalf("Payments role SELECT from %s = %v, want permission denied",
				qualified, err)
		}
	}
}

func assertPaymentsOwnershipAndRoles(t *testing.T, admin *pgx.Conn) {
	t.Helper()
	owner := queryString(t, admin,
		`SELECT pg_get_userbyid(nspowner) FROM pg_namespace WHERE nspname = 'payments'`)
	if owner != "civiclevy_owner" {
		t.Fatalf("payments schema owner = %q, want civiclevy_owner", owner)
	}
	for _, role := range []string{
		"civiclevy_runtime", filingRuntimeRole, "civiclevy_accounting_runtime",
	} {
		if queryBool(t, admin,
			`SELECT has_schema_privilege($1, 'payments', 'USAGE')`, role) {
			t.Fatalf("%s has USAGE on payments", role)
		}
		if queryBool(t, admin,
			`SELECT has_table_privilege($1, 'payments.outbox', 'SELECT')`, role) {
			t.Fatalf("%s can read payments.outbox", role)
		}
	}
	if !queryBool(t, admin,
		`SELECT has_schema_privilege($1, 'core', 'USAGE')`, payments.RuntimeRole) {
		t.Fatal("Payments role has no USAGE on core")
	}
	for _, schema := range []string{"accounting", "filing", "registry", "public"} {
		if queryBool(t, admin,
			`SELECT has_schema_privilege($1, $2, 'USAGE')`, payments.RuntimeRole, schema) {
			t.Fatalf("Payments role has USAGE on %s", schema)
		}
	}
}

func assertPaymentsTableGrants(t *testing.T, admin *pgx.Conn) {
	t.Helper()
	for _, tc := range []struct {
		table, privilege string
		want             bool
	}{
		{"payments.outbox", "SELECT", true},
		{"payments.outbox", "INSERT", true},
		{"payments.outbox", "UPDATE", false},
		{"payments.instruction", "SELECT", true},
		{"payments.instruction", "INSERT", true},
		{"payments.instruction", "UPDATE", true},
		{"payments.instruction", "DELETE", false},
		{"payments.event_delivery", "UPDATE", true},
		{"payments.approval", "SELECT", true},
		{"payments.approval", "INSERT", true},
		{"payments.approval", "UPDATE", false},
		{"payments.approval", "DELETE", false},
		{"payments.approval_vote", "SELECT", true},
		{"payments.approval_vote", "INSERT", true},
		{"payments.approval_vote", "UPDATE", false},
		{"payments.approval_vote", "DELETE", false},
		{"payments.liability_fact", "SELECT", true},
		{"payments.liability_fact", "INSERT", true},
		{"payments.liability_fact", "UPDATE", true},
		{"payments.report_snapshot", "SELECT", true},
		{"payments.report_snapshot", "INSERT", true},
		{"payments.report_snapshot", "UPDATE", true},
		{"payments.report_snapshot", "DELETE", false},
		{"payments.payout_account_check", "SELECT", true},
		{"payments.payout_account_check", "INSERT", true},
		{"payments.payout_account_check", "UPDATE", false},
		{"payments.payout_account_check", "DELETE", false},
		{"payments.agency_claim", "SELECT", true},
		{"payments.agency_claim", "INSERT", true},
		{"payments.agency_claim", "UPDATE", true},
		{"payments.agency_claim", "DELETE", false},
		{"payments.agency_offset", "SELECT", true},
		{"payments.agency_offset", "INSERT", true},
		{"payments.agency_offset", "DELETE", false},
		{"payments.payment_order", "SELECT", true},
		{"payments.payment_order", "INSERT", true},
		{"payments.payment_order", "UPDATE", true},
		{"payments.payment_order", "DELETE", false},
		{"payments.refund_claim", "SELECT", true},
		{"payments.refund_claim", "INSERT", true},
		{"payments.refund_claim", "UPDATE", false},
		{"payments.refund_claim", "DELETE", false},
		{"payments.till", "SELECT", true},
		{"payments.till", "INSERT", true},
		{"payments.till", "UPDATE", false},
		{"payments.till", "DELETE", false},
		{"payments.till_session", "SELECT", true},
		{"payments.till_session", "INSERT", true},
		{"payments.till_session", "UPDATE", true},
		{"payments.till_session", "DELETE", false},
		{"payments.counter_payment", "SELECT", true},
		{"payments.counter_payment", "INSERT", true},
		{"payments.counter_payment", "UPDATE", false},
		{"payments.counter_payment", "DELETE", false},
		{"payments.cheque_strike", "SELECT", true},
		{"payments.cheque_strike", "INSERT", true},
		{"payments.cheque_strike", "UPDATE", false},
		{"payments.cheque_strike", "DELETE", false},
		{"payments.till_shortage", "SELECT", true},
		{"payments.till_shortage", "INSERT", true},
		{"payments.till_shortage", "UPDATE", true},
		{"payments.till_shortage", "DELETE", false},
		{"payments.cheque", "SELECT", true},
		{"payments.cheque", "INSERT", true},
		{"payments.cheque", "UPDATE", true},
		{"payments.cheque", "DELETE", false},
		{"payments.border_check", "SELECT", true},
		{"payments.border_check", "INSERT", true},
		{"payments.border_check", "UPDATE", false},
		{"payments.border_check", "DELETE", false},
		{"payments.tourist_claim", "SELECT", true},
		{"payments.tourist_claim", "INSERT", true},
		{"payments.tourist_claim", "UPDATE", false},
		{"payments.tourist_claim", "DELETE", false},
		{"payments.tourist_payout", "SELECT", true},
		{"payments.tourist_payout", "INSERT", true},
		{"payments.tourist_payout", "UPDATE", false},
		{"payments.tourist_payout", "DELETE", false},
		{"payments.refund_operator", "SELECT", true},
		{"payments.refund_operator", "INSERT", true},
		{"payments.refund_operator", "UPDATE", true},
		{"payments.refund_operator", "DELETE", true},
		{"payments.sender_family", "SELECT", true},
		{"payments.sender_family", "INSERT", false},
		{"payments.sender_family", "UPDATE", false},
		{"payments.sender_family", "DELETE", false},
		{"payments.sender_family_adoption", "SELECT", true},
		{"payments.sender_family_adoption", "INSERT", true},
		{"payments.sender_family_adoption", "UPDATE", false},
		{"payments.sender_family_adoption", "DELETE", false},
		{"payments.refund_set_off", "SELECT", true},
		{"payments.refund_set_off", "INSERT", true},
		{"payments.refund_set_off", "UPDATE", false},
		{"payments.refund_set_off", "DELETE", false},
		{"payments.refund_funding", "SELECT", true},
		{"payments.refund_funding", "INSERT", true},
		{"payments.refund_funding", "UPDATE", false},
		{"payments.refund_funding", "DELETE", false},
		{"payments.refund_funding_claim", "SELECT", true},
		{"payments.refund_funding_claim", "INSERT", true},
		{"payments.refund_funding_claim", "UPDATE", false},
		{"payments.refund_funding_claim", "DELETE", false},
		{"payments.refund_reservation", "SELECT", true},
		{"payments.refund_reservation", "INSERT", true},
		{"payments.refund_reservation", "UPDATE", false},
		{"payments.refund_reservation", "DELETE", false},
		{"payments.refund_verification", "SELECT", true},
		{"payments.refund_verification", "INSERT", true},
		{"payments.refund_verification", "DELETE", false},
		{"payments.payment_order_line", "SELECT", true},
		{"payments.payment_order_line", "INSERT", true},
		{"payments.payment_order_line", "UPDATE", false},
		{"payments.payment_order_line", "DELETE", false},
		{"payments.plan", "SELECT", true},
		{"payments.plan", "INSERT", true},
		{"payments.plan", "UPDATE", true},
		{"payments.plan", "DELETE", false},
		{"payments.plan_cover", "SELECT", true},
		{"payments.plan_cover", "INSERT", true},
		{"payments.plan_cover", "UPDATE", false},
		{"payments.plan_cover", "DELETE", false},
		{"payments.plan_instalment", "SELECT", true},
		{"payments.plan_instalment", "INSERT", true},
		{"payments.plan_instalment", "UPDATE", true},
		{"payments.plan_instalment", "DELETE", false},
		{"payments.plan_termination", "SELECT", true},
		{"payments.plan_termination", "INSERT", true},
		{"payments.plan_termination", "UPDATE", true},
		{"payments.plan_termination", "DELETE", false},
		{"payments.provider_event", "SELECT", true},
		{"payments.provider_event", "INSERT", true},
		{"payments.provider_event", "UPDATE", false},
		{"payments.provider_event", "DELETE", false},
		{"payments.risk_score", "SELECT", true},
		{"payments.risk_score", "INSERT", true},
		{"payments.risk_score", "UPDATE", false},
		{"payments.risk_score", "DELETE", false},
		{"payments.refund_clock_pause", "SELECT", true},
		{"payments.refund_clock_pause", "INSERT", true},
		{"payments.refund_clock_pause", "UPDATE", false},
		{"payments.refund_clock_pause", "DELETE", false},
		{"payments.payment", "SELECT", true},
		{"payments.payment", "INSERT", true},
		{"payments.payment", "UPDATE", true},
		{"payments.payment", "DELETE", false},
		{"payments.payment_part", "SELECT", true},
		{"payments.payment_part", "INSERT", true},
		{"payments.payment_part", "UPDATE", false},
		{"payments.payment_part", "DELETE", false},
		{"payments.bank_line", "SELECT", true},
		{"payments.bank_line", "INSERT", true},
		{"payments.bank_line", "UPDATE", false},
		{"payments.bank_line", "DELETE", false},
		{"payments.payment_part_outcome", "SELECT", true},
		{"payments.payment_part_outcome", "INSERT", true},
		{"payments.payment_part_outcome", "UPDATE", true},
		{"payments.payment_part_outcome", "DELETE", false},
		{"payments.payment_part_allocation", "SELECT", true},
		{"payments.payment_part_allocation", "INSERT", true},
		{"payments.payment_part_allocation", "UPDATE", false},
		{"payments.payment_part_allocation", "DELETE", false},
		{"payments.payment_suspense_clearance", "SELECT", true},
		{"payments.payment_suspense_clearance", "INSERT", true},
		{"payments.payment_suspense_clearance", "UPDATE", false},
		{"payments.payment_suspense_clearance", "DELETE", false},
		{"payments.receipt", "SELECT", true},
		{"payments.receipt", "INSERT", true},
		{"payments.receipt", "UPDATE", false},
		{"payments.receipt", "DELETE", false},
		{"payments.payment_problem_report", "SELECT", true},
		{"payments.payment_problem_report", "INSERT", true},
		{"payments.payment_problem_report", "UPDATE", true},
		{"payments.payment_problem_report", "DELETE", false},
		{"payments.refund_interest_notice", "SELECT", true},
		{"payments.refund_interest_notice", "INSERT", true},
		{"payments.refund_interest_notice", "UPDATE", false},
		{"payments.refund_interest_notice", "DELETE", false},
		{"payments.refund_information_request", "SELECT", true},
		{"payments.refund_information_request", "INSERT", true},
		{"payments.refund_information_request", "UPDATE", false},
		{"payments.refund_information_request", "DELETE", false},
		{"payments.circuit_breaker", "SELECT", true},
		{"payments.circuit_breaker", "INSERT", true},
		{"payments.circuit_breaker", "UPDATE", false},
		{"payments.circuit_breaker", "DELETE", false},
		{"payments.enrichment_request", "SELECT", true},
		{"payments.enrichment_request", "INSERT", true},
		{"payments.enrichment_request", "UPDATE", false},
		{"payments.enrichment_request", "DELETE", false},
		{"payments.payout_batch", "SELECT", true},
		{"payments.payout_batch", "INSERT", true},
		{"payments.payout_batch", "UPDATE", false},
		{"payments.payout_batch", "DELETE", false},
		{"payments.payout_instruction", "SELECT", true},
		{"payments.payout_instruction", "INSERT", true},
		{"payments.payout_instruction", "UPDATE", false},
		{"payments.payout_instruction", "DELETE", false},
		{"payments.payout_status_file", "SELECT", true},
		{"payments.payout_status_file", "INSERT", true},
		{"payments.payout_status_file", "UPDATE", false},
		{"payments.payout_status_file", "DELETE", false},
		{"payments.payout_status_file_line", "SELECT", true},
		{"payments.payout_status_file_line", "INSERT", true},
		{"payments.payout_status_file_line", "UPDATE", false},
		{"payments.payout_status_file_line", "DELETE", false},
		{"payments.payout_verification_deposit", "SELECT", true},
		{"payments.payout_verification_deposit", "INSERT", true},
		{"payments.payout_verification_deposit", "UPDATE", false},
		{"payments.payout_verification_deposit", "DELETE", false},
		{"payments.goose_db_version", "SELECT", true},
		{"payments.goose_db_version", "INSERT", false},
	} {
		got := queryBool(t, admin,
			`SELECT has_table_privilege($1, $2, $3)`,
			payments.RuntimeRole, tc.table, tc.privilege)
		if got != tc.want {
			t.Fatalf("%s %s = %t, want %t", tc.table, tc.privilege, got, tc.want)
		}
	}
	if !queryBool(t, admin,
		`SELECT has_column_privilege($1, 'payments.approval', 'state', 'UPDATE')`,
		payments.RuntimeRole) {
		t.Fatal("Payments role cannot close payments.approval")
	}
	if queryBool(t, admin,
		`SELECT has_column_privilege($1, 'payments.payout_account_check', 'evidence_sha256', 'UPDATE')`,
		payments.RuntimeRole) {
		t.Fatal("Payments role can change a recorded letter digest")
	}
	for _, tc := range []struct {
		table, column string
		want          bool
	}{
		{"payments.tourist_claim", "state", true},
		{"payments.tourist_claim", "reason", true},
		{"payments.tourist_claim", "traveller_document_cipher", false},
		{"payments.tourist_payout", "state", true},
		{"payments.tourist_payout", "confirmed_at", true},
		{"payments.tourist_payout", "revision", true},
		{"payments.tourist_payout", "evidence_sha256", false},
		{"payments.tourist_payout", "amount_minor", false},
		{"payments.border_check", "state", true},
		{"payments.border_check", "inspection_officer", true},
		{"payments.border_check", "officer", false},
		{"payments.refund_clock_pause", "closed_at", true},
		{"payments.refund_clock_pause", "reason", false},
		{"payments.refund_claim", "cancellation_pending", true},
		{"payments.refund_claim", "amount_minor", true},
		{"payments.refund_claim", "taxpayer", false},
		{"payments.refund_information_request", "evidence_sha256", true},
		{"payments.refund_information_request", "responded_at", true},
		{"payments.refund_information_request", "responded_by", true},
		{"payments.refund_information_request", "description", false},
		{"payments.refund_information_request", "request_number", false},
		{"payments.enrichment_request", "state", true},
		{"payments.enrichment_request", "answer", true},
		{"payments.enrichment_request", "resolved_at", true},
		{"payments.enrichment_request", "revision", true},
		{"payments.enrichment_request", "claim_reference", false},
		{"payments.enrichment_request", "timeout_action", false},
		{"payments.risk_score", "lane", true},
		{"payments.payout_batch", "state", true},
		{"payments.payout_batch", "withdrawn_by", true},
		{"payments.payout_batch", "withdrawn_at", true},
		{"payments.payout_batch", "revision", true},
		{"payments.payout_batch", "prepared_by", false},
		{"payments.payout_batch", "total_minor", false},
		{"payments.payout_batch", "file_bytes", false},
		{"payments.payout_batch", "file_sha256", false},
		{"payments.payout_batch", "instruction_count", false},
		{"payments.payout_batch", "control_sum_minor", false},
		{"payments.payout_instruction", "state", true},
		{"payments.payout_instruction", "amount_minor", false},
		{"payments.payout_instruction", "claim_reference", false},
		{"payments.payout_instruction", "verification_deposit_reference", false},
		{"payments.payout_account_check", "code_attempts", true},
		{"payments.payout_account_check", "code_hash", false},
		{"payments.payout_account_check", "amount_minor", false},
		{"payments.payout_account_check", "expires_on", false},
		{"payments.payout_status_file", "applied", false},
		{"payments.payout_status_file", "file_sha256", false},
	} {
		if got := queryBool(t, admin,
			`SELECT has_column_privilege($1, $2, $3, 'UPDATE')`,
			payments.RuntimeRole, tc.table, tc.column); got != tc.want {
			t.Fatalf("%s.%s UPDATE = %t, want %t", tc.table, tc.column, got, tc.want)
		}
	}
	for _, column := range []string{"state", "switched_at", "revision"} {
		if !queryBool(t, admin,
			`SELECT has_column_privilege($1, 'payments.sender_family', $2, 'UPDATE')`,
			payments.RuntimeRole, column) {
			t.Fatalf("Payments role cannot update payments.sender_family.%s", column)
		}
	}
}

func assertPaymentsCoreAccess(t *testing.T, admin *pgx.Conn, st *store.Store) {
	t.Helper()
	assertCoreReadable(t, st)
	// Compare each grant, including append-only limits and future objects,
	// with the Filing runtime role that shares the same core boundary.
	const differences = `WITH objects AS (
		SELECT oid, nspacl AS acl FROM pg_namespace WHERE nspname = 'core'
		UNION ALL SELECT oid, relacl FROM pg_class WHERE relnamespace = 'core'::regnamespace
		UNION ALL SELECT oid, proacl FROM pg_proc WHERE pronamespace = 'core'::regnamespace
		UNION ALL SELECT oid, defaclacl FROM pg_default_acl WHERE defaclnamespace = 'core'::regnamespace
	)
	SELECT count(*) FROM (
		SELECT oid, privilege_type, is_grantable FROM objects, aclexplode(acl)
		WHERE grantee IN ($1::regrole, $2::regrole)
		GROUP BY oid, privilege_type, is_grantable
		HAVING count(DISTINCT grantee) <> 2
	) AS unmatched`
	if n := queryCount(t, admin, differences, payments.RuntimeRole, filingRuntimeRole); n != 0 {
		t.Errorf("Payments and Filing differ on %d core privileges", n)
	}
}

func assertCoreReadable(t *testing.T, st *store.Store) {
	t.Helper()
	var count int
	for _, table := range []string{
		"core.audit_record", "core.job_run", "core.idempotency_record",
	} {
		if err := st.QueryRow(t.Context(), "SELECT count(*) FROM "+table).Scan(&count); err != nil {
			t.Fatalf("Payments role reads %s: %v", table, err)
		}
	}
}

func TestPaymentsContinuesSimulationMigrationAndKeepsOutbox(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	url := storetest.URL(t)
	registry, err := store.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.Init(ctx); err != nil {
		registry.Close()
		t.Fatal(err)
	}
	registry.Close()

	legacy := openLegacyStore(t, url)
	if version := schemaVersion(t, legacy); version != 1 {
		t.Fatalf("simulation version = %d, want 1", version)
	}
	versionOne := migrationRow(t, legacy, 1)
	if _, err := legacy.Exec(ctx, `INSERT INTO payments.outbox
		(event_id, specversion, event_type, source, subject, revision, sequence,
		 event_time, data, envelope)
		VALUES ('evt-sim', '1.0', 'io.civiclevy.payments.payment_cleared',
		 'urn:civiclevy:payments', 'PAY-SIM', 0, 1, '2027-01-01T00:00:00Z',
		 '{"schema_id":"PaymentCleared","schema_version":1}'::jsonb,
		 '{"id":"evt-sim"}'::jsonb)`); err != nil {
		t.Fatalf("insert simulation outbox row: %v", err)
	}

	module, err := payments.OpenStore(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(module.Close)
	if err := module.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if version := schemaVersion(t, module); version != wantPaymentsVersion {
		t.Fatalf("module version = %d, want %d", version, wantPaymentsVersion)
	}
	if after := migrationRow(t, module, 1); after != versionOne {
		t.Fatalf("migration 1 history changed from %+v to %+v", versionOne, after)
	}
	if next := migrationRow(t, module, 2); next.id <= versionOne.id {
		t.Fatalf("migration 2 id = %d, want after migration 1 id %d",
			next.id, versionOne.id)
	}
	assertOutboxRowKept(t, module)
	assertCoreReadable(t, module)
}

func openLegacyStore(t *testing.T, url string) *store.Store {
	t.Helper()
	data, err := fs.ReadFile(payments.Migrations(), "00001_payments_outbox.sql")
	if err != nil {
		t.Fatal(err)
	}
	files := fstest.MapFS{
		"00001_payments_outbox.sql": &fstest.MapFile{Data: data},
	}
	legacy, err := store.New(t.Context(), url,
		store.WithSchema(payments.Schema),
		store.WithRuntimeRole(payments.RuntimeRole),
		store.WithVersionTable(payments.VersionTable),
		store.WithMigrations(files),
		store.WithSchemaBootstrap(payments.Schema),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(legacy.Close)
	if err := legacy.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	return legacy
}

func assertOutboxRowKept(t *testing.T, st *store.Store) {
	t.Helper()
	var eventID, subject, schemaID, schemaVersion string
	err := st.QueryRow(t.Context(), `SELECT event_id, subject,
		data->>'schema_id', data->>'schema_version'
		FROM payments.outbox WHERE event_id = 'evt-sim'`).Scan(
		&eventID, &subject, &schemaID, &schemaVersion)
	if err != nil {
		t.Fatalf("read simulation outbox row: %v", err)
	}
	if eventID != "evt-sim" || subject != "PAY-SIM" ||
		schemaID != "PaymentCleared" || schemaVersion != "1" {
		t.Fatalf("kept outbox row = %s/%s/%s/%s",
			eventID, subject, schemaID, schemaVersion)
	}
}

type migrationVersion struct {
	id int64
	at string
}

func migrationRow(t *testing.T, st *store.Store, version int64) migrationVersion {
	t.Helper()
	var row migrationVersion
	err := st.QueryRow(t.Context(), `
		SELECT id, tstamp::text FROM payments.goose_db_version
		WHERE version_id = $1 AND is_applied`, version).Scan(&row.id, &row.at)
	if err != nil {
		t.Fatalf("read migration %d: %v", version, err)
	}
	return row
}

func schemaVersion(t *testing.T, st *store.Store) int64 {
	t.Helper()
	version, err := st.SchemaVersion(t.Context())
	if err != nil {
		t.Fatalf("SchemaVersion: %v", err)
	}
	return version
}

func migrationHistory(t *testing.T, st *store.Store) string {
	t.Helper()
	var history string
	err := st.QueryRow(t.Context(),
		`SELECT json_agg(v ORDER BY id)::text FROM payments.goose_db_version v`,
	).Scan(&history)
	if err != nil {
		t.Fatal(err)
	}
	return history
}

func connectAdmin(t *testing.T, raw string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func queryString(t *testing.T, conn *pgx.Conn, query string, args ...any) string {
	t.Helper()
	var value string
	if err := conn.QueryRow(t.Context(), query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

func queryBool(t *testing.T, conn *pgx.Conn, query string, args ...any) bool {
	t.Helper()
	var value bool
	if err := conn.QueryRow(t.Context(), query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

func queryCount(t *testing.T, conn *pgx.Conn, query string, args ...any) int64 {
	t.Helper()
	var value int64
	if err := conn.QueryRow(t.Context(), query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

func permissionDenied(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42501"
}
