package filing_test

import (
	"io/fs"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
)

func TestFilingMigrationsEmbedSchemaConstants(t *testing.T) {
	t.Parallel()
	if filing.Schema != "filing" || filing.RuntimeRole != "civiclevy_filing_runtime" ||
		filing.VersionTable != "filing.goose_db_version" {
		t.Fatalf("Filing constants = %q/%q/%q",
			filing.Schema, filing.RuntimeRole, filing.VersionTable)
	}
	entries, err := fs.ReadDir(filing.Migrations(), ".")
	if err != nil {
		t.Fatalf("read Filing migrations: %v", err)
	}
	want := []string{
		"00001_filing_schema_roles.sql",
		"00002_filing_inbox_event.sql",
		"00003_filing_outbox.sql",
		"00004_registration_view.sql",
		"00005_core_schema_access.sql",
		"00006_obligation.sql",
		"00007_derivation_comparison.sql",
		"00008_request.sql",
		"00009_return.sql",
		"00010_request_decision.sql",
		"00011_extension_override.sql",
		"00012_group_extension_member.sql",
		"00013_obligation_final_period.sql",
		"00014_return_version.sql",
		"00015_group_extension_extension_rows.sql",
		"00016_obligation_cancel_final.sql",
		"00017_return_original_unique.sql",
		"00018_performance_snapshot.sql",
		"00019_return_channel.sql",
		"00020_derivation_authority_fact.sql",
		"00021_assessment.sql",
		"00022_filing_receipt.sql",
		"00023_mandate_view.sql",
		"00024_relief_hold_view.sql",
		"00025_post_filing_finding.sql",
		"00026_deemed_assessment.sql",
		"00027_filing_notice.sql",
		"00028_paper_document.sql",
		"00029_non_filer_case.sql",
		"00030_liability_handoff.sql",
		"00031_print_event.sql",
		"00032_return_schedule_row.sql",
		"00033_paper_intake_correction.sql",
		"00034_prepopulated_return.sql",
		"00035_filing_receipt_revocation.sql",
		"00036_post_filing_finding_detail.sql",
		"00037_submission_batch.sql",
		"00038_correction_item.sql",
		"00039_liability_handoff_refund_hold.sql",
		"00044_filing_reminder.sql",
		"00045_return_attachment.sql",
		"00046_schedule_upload.sql",
		"00047_handoff_requested_at.sql",
		"00048_electronic_filing_waiver.sql",
		"00049_request_vote_round.sql",
		"00050_review_clearance.sql",
		"00051_paper_batch.sql",
		"00052_paper_barcode_decoding.sql",
		"00053_paper_batch_custody.sql",
		"00055_paper_batch_exclusion.sql",
		"00056_capture_attempt.sql",
		"00057_capture_discrepancy.sql",
		"00058_assessment_issue.sql",
		"00059_performance_snapshot_channel.sql",
	}
	if len(entries) != len(want) {
		t.Fatalf("Filing migrations = %v, want %v", entries, want)
	}
	for i, entry := range entries {
		if entry.Name() != want[i] {
			t.Fatalf("Filing migration %d = %q, want %q", i, entry.Name(), want[i])
		}
	}
}
