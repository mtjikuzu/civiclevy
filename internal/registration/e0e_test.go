package registration

import (
	"errors"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestVATApprovalRechecksChangedThresholdAndSubmissionReplays(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000081", "Kira", "Kilo", "500000.00", []any{})
	today := fixedInstant.Format(isoDateLayout)
	tin := app.Taxpayer.TIN
	batch := createLaterTypeBatch(t, s, tokenOwner, tin, map[string]any{"type": "vat", "voluntary": true, "requested_start": today})
	ref := batch.Registrations[0].Reference
	requireEqual(t, "submitted decisions", scalarInt(t, s.store, "SELECT count(*) FROM vat_decision WHERE target=$1", ref), 1)
	original := s.pack.Checksum()
	oldRow := s.pack.Taxes.VAT.Edition
	next := *s.pack
	next.Edition = "SECOND-EDITION"
	next.Taxes.VAT.DirectFrom = "600000.00"
	next.Taxes.VAT.Edition = "revised"
	s.svc.pack = &next
	r7cApproveTodayVAT(t, s, tin, ref, today)
	for _, step := range []struct{ phase, row, checksum, outcome string }{
		{vatSubmission, oldRow, original, countrypack.TaxOutcomeDirectlyEligible},
		{vatApproval, next.Taxes.VAT.Edition, next.Checksum(), countrypack.TaxOutcomeVoluntaryOnly},
		{"activation", next.Taxes.VAT.Edition, next.Checksum(), countrypack.TaxOutcomeVoluntaryOnly},
	} {
		t.Log(step.phase)
		id := scalarInt(t, s.store, `SELECT id FROM vat_decision WHERE target=$1 AND phase=$2 AND row_id=$3 AND checksum=$4 AND evaluation_day=$5 AND input_revision=1 AND rule_id='tax.vat'
 AND input_reference=$6`, ref, step.phase, step.row, step.checksum, today, app.Party)
		got, err := ReplayVATDecision(t.Context(), s.store, id)
		if err != nil {
			t.Fatal(err)
		}
		requireEqual(t, "replayed outcome", got.Outcome, step.outcome)
	}
	requireEqual(t, "pack editions", scalarInt(t, s.store, "SELECT count(*) FROM pack_archive"), 2)

	for _, query := range []string{
		"UPDATE pack_archive SET edition=edition",
		"DELETE FROM vat_decision",
		"TRUNCATE vat_decision",
	} {
		if _, err := s.store.Exec(t.Context(), query); err == nil {
			t.Errorf("allowed mutation %s", query)
		}
	}
	if _, err := ReplayVATDecision(t.Context(), s.store, -1); !errors.Is(err, countrypack.ErrReplayUnavailable) {
		t.Fatalf("missing record: %v", err)
	}
}

func TestOnboardingVATRefusalRetainsSubmittedBasis(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.addCivilRecord("000000081", "Kira Kilo")
	profile := individualWith("000000081", "Kira", "Kilo")
	profile["annual_turnover"] = "500000.00"
	draft := createDraftWithSelections(t, s, profile, []any{map[string]any{"type": "vat"}})
	verifiedTurnoverProof(t, s, draft.Reference)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	requireEqual(t, "submitted basis", scalarInt(t, s.store, "SELECT count(*) FROM vat_decision WHERE target=$1", draft.Reference), 1)
	next := *s.pack
	next.Taxes.VAT.VoluntaryFrom = "600000.00"
	next.Taxes.VAT.DirectFrom = "700000.00"
	s.svc.pack = &next
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	requireEqual(t, "no accounts", scalarInt(t, s.store, "SELECT count(*) FROM type_registration"), 0)
	for _, step := range []struct{ phase, outcome string }{
		{vatSubmission, countrypack.TaxOutcomeDirectlyEligible},
		{vatApproval, countrypack.TaxOutcomeRefused},
	} {
		id := scalarInt(t, s.store, `SELECT id FROM vat_decision WHERE target=$1 AND input_reference=$1 AND phase=$2`, draft.Reference, step.phase)
		got, err := ReplayVATDecision(t.Context(), s.store, id)
		if err != nil {
			t.Fatal(err)
		}
		requireEqual(t, step.phase, got.Outcome, step.outcome)
	}
}

func TestVATRequestRollsBackWhenBasisCannotBeSaved(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000081", "Kira", "Kilo", "500000.00", []any{})
	choices := []countrypack.TaxChoice{{Type: countrypack.TaxTypeVAT}}
	req := RequestTaxTypesRequest{Selections: &choices}
	for _, step := range []struct{ name, block, restore string }{
		{"edition", "ALTER TABLE pack_archive ADD CONSTRAINT block_write CHECK (false)", "ALTER TABLE pack_archive DROP CONSTRAINT block_write"},
		{"decision", "ALTER TABLE vat_decision ADD CONSTRAINT block_write CHECK (false)", "ALTER TABLE vat_decision DROP CONSTRAINT block_write"},
	} {
		t.Log(step.name)
		if _, err := s.store.Exec(t.Context(), step.block); err != nil {
			t.Fatal(err)
		}
		_, err := s.svc.RequestTaxTypes(t.Context(), testPrincipals()[tokenOwner], step.name, app.Taxpayer.TIN, req)
		var dbErr *pgconn.PgError
		if !errors.As(err, &dbErr) || dbErr.ConstraintName != "block_write" {
			t.Fatalf("expected write refusal, got %v", err)
		}
		requireEqual(t, "no pending account", scalarInt(t, s.store, "SELECT count(*) FROM type_registration"), 0)
		requireEqual(t, "no decision", scalarInt(t, s.store, "SELECT count(*) FROM vat_decision"), 0)
		requireEqual(t, "no orphan edition", scalarInt(t, s.store, "SELECT count(*) FROM pack_archive"), 0)
		if _, err := s.store.Exec(t.Context(), step.restore); err != nil {
			t.Fatal(err)
		}
	}
}
