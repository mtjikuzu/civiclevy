package accounting_test

import (
	"io/fs"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestAccountingMigrations(t *testing.T) {
	t.Parallel()
	entries, err := fs.ReadDir(accounting.Migrations(), ".")
	if err != nil {
		t.Fatalf("read accounting migrations: %v", err)
	}
	want := []string{
		"00001_accounting_schema_roles.sql",
		"00002_accounting_journal.sql",
		"00003_accounting_outbox.sql",
		"00004_registration_view.sql",
		"00005_accounts.sql",
		"00006_job_run.sql",
		"00007_registration_fill.sql",
		"00008_ledger_journal.sql",
		"00009_account_chain.sql",
		"00010_accounting_period.sql",
		"00011_period_total.sql",
		"00012_request.sql",
		"00013_instruction.sql",
		"00014_voucher_counter.sql",
		"00015_request_vote.sql",
		"00016_assessment.sql",
		"00017_adjustment.sql",
		"00018_credit.sql",
		"00019_charge.sql",
		"00020_revenue_budget.sql",
		"00021_receipt.sql",
		"00022_credit_reservation.sql",
		"00023_receipt_fx.sql",
		"00024_problem_payment.sql",
		"00025_suspense_item.sql",
		"00026_allocation.sql",
		"00027_payment_extension.sql",
		"00028_bank_statement.sql",
		"00029_hold.sql",
		"00030_cash_reference.sql",
		"00031_earmark.sql",
		"00032_account_snapshot.sql",
		"00033_suspense_clearance.sql",
		"00034_bank_match.sql",
		"00035_credit_sweep.sql",
		"00036_bank_notifications.sql",
		"00037_charge_relief.sql",
		"00038_reconciliation_difference.sql",
		"00039_report_snapshot.sql",
		"00040_bank_match_manual.sql",
		"00041_journal_lock.sql",
		"00042_hold_placement.sql",
		"00043_recalculation_done.sql",
		"00044_problem_payment_reversal.sql",
		"00045_statement_issue.sql",
		"00046_bank_reconciliation.sql",
		"00047_accounting_import_progress.sql",
		"00048_refund_verification_hold.sql",
		"00054_import_check.sql",
		"00057_problem_closure.sql",
		"00060_statement_credential.sql",
		"00063_period_seal.sql",
		"00066_write_off.sql",
		"00069_refund_reservation.sql",
		"00073_chain_verification.sql",
		"00076_refund_set_off.sql",
		"00077_fiscal_year_close.sql",
		"00080_fiscal_year_lock.sql",
		"00081_simulation_cutover.sql",
		"00082_refund_payable.sql",
		"00085_refund_settlement.sql",
		"00086_refund_interest.sql",
		"00091_plan_marker.sql",
		"00093_plan_unwind.sql",
		"00098_bank_line_references.sql",
		"00099_bank_entry_matching.sql",
		"00100_refund_reservation_reduction.sql",
		"00102_refund_interest_intervals.sql",
		"00103_verification_deposit.sql",
		"00104_non_tax_receipt.sql",
		"00105_refund_agency_offset.sql",
		"00106_problem_return_evidence.sql",
	}
	if len(entries) != len(want) {
		t.Fatalf("accounting migrations = %v, want %v", entries, want)
	}
	for i, entry := range entries {
		if entry.Name() != want[i] {
			t.Fatalf("accounting migration %d = %q, want %q", i, entry.Name(), want[i])
		}
	}
	if accounting.Schema != "accounting" || accounting.RuntimeRole != "civiclevy_accounting_runtime" ||
		accounting.VersionTable != "accounting.goose_db_version" {
		t.Fatalf("accounting constants = %q/%q/%q",
			accounting.Schema, accounting.RuntimeRole, accounting.VersionTable)
	}
}

// The shared template applies the SQL migrations without runtime grants.
func TestAccountingInitializesWithoutReplayingMigrations(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	url := storetest.AccountingURL(t)
	st, err := accounting.OpenStore(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	before := migrationHistory(t, st)
	for range 2 {
		if err := st.Init(ctx); err != nil {
			t.Fatal(err)
		}
		if version, err := st.SchemaVersion(ctx); err != nil || version != 106 {
			t.Fatalf("Accounting version = %d, %v, want 106", version, err)
		}
		if after := migrationHistory(t, st); after != before {
			t.Fatalf("Accounting migration history changed from %s to %s", before, after)
		}
		var canRead bool
		if err := st.QueryRow(ctx, "SELECT has_schema_privilege('core', 'USAGE')").Scan(&canRead); err != nil || !canRead {
			t.Fatalf("Accounting core access = %t, %v", canRead, err)
		}
	}
}

func migrationHistory(t *testing.T, st *store.Store) string {
	t.Helper()
	var history string
	err := st.QueryRow(t.Context(), `SELECT json_agg(v ORDER BY id)::text FROM accounting.goose_db_version v`).Scan(&history)
	if err != nil {
		t.Fatal(err)
	}
	return history
}
