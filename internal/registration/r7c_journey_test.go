package registration

import (
	"net/http"
	"strings"
	"testing"
)

func TestR7cFutureVATJourney(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	start := fixedInstant.AddDate(0, 0, 30)
	due := start.Format(isoDateLayout)
	profile := validIndividual()
	profile["annual_turnover"] = "500000.00"
	selections := []any{map[string]any{"type": "vat", "requested_start": due}}

	// The VAT row itself reserves the type, starting at application completion.
	checkApplication := func(state, reference string) {
		t.Helper()
		requireEqual(t, "application state", scalarString(t, s.store,
			`SELECT state FROM party_application WHERE reference = $1`, reference), state)
		requireEqual(t, "VAT rows", scalarInt(t, s.store, `SELECT count(*) FROM type_registration WHERE type = 'vat'`), 0)
		requireEqual(t, "type history", scalarInt(t, s.store,
			`SELECT count(*) FROM history_record WHERE target LIKE 'typereg-%'`), 0)
		requireEqual(t, "type events", scalarInt(t, s.store,
			`SELECT count(*) FROM domain_events_outbox WHERE data->>'target_kind' = 'type-registration'`), 0)
	}
	draft := createDraftWithSelections(t, s, profile, selections)
	requireEqual(t, "draft selections", len(draft.Selections), 1)
	requireEqual(t, "draft type", draft.Selections[0].Type, "vat")
	requireEqual(t, "draft start", draft.Selections[0].RequestedStart, due)
	checkApplication(StateDraft, draft.Reference)
	verifiedTurnoverProof(t, s, draft.Reference)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	checkApplication(StateSubmitted, draft.Reference)

	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), approveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	requireEqual(t, "application state", app.State, StateCompleted)
	requireTrue(t, "missing taxpayer", app.Taxpayer != nil)
	requireEqual(t, "application registrations", len(app.TypeRegistrations), 1)
	tin, ref := app.Taxpayer.TIN, app.TypeRegistrations[0].Reference
	checkVAT := func(state, effective string, actions ...string) {
		t.Helper()
		requireEqual(t, "VAT rows", scalarInt(t, s.store, `SELECT count(*) FROM type_registration WHERE type = 'vat'`), 1)
		requireEqual(t, "original VAT reservation", scalarInt(t, s.store,
			`SELECT count(*) FROM type_registration WHERE taxpayer = $1 AND type = 'vat' AND reference = $2
			 AND source_application = $3 AND requested_start = $4::date AND state = $5
			 AND COALESCE(to_char(effective_start, 'YYYY-MM-DD'), '') = $6`,
			app.TaxpayerRef, ref, draft.Reference, due, state, effective), 1)
		requireEqual(t, "VAT history", scalarString(t, s.store,
			`SELECT string_agg(action, ',' ORDER BY id) FROM history_record WHERE target = $1`, ref), strings.Join(actions, ","))
		requireEqual(t, "VAT notices", scalarInt(t, s.store,
			`SELECT count(*) FROM domain_events_outbox WHERE data->>'target' = $1 AND right(data->>'action', 7) = '_notice'`, ref), int64(len(actions)))
		// Creation emits a notice. Only changes from an existing state emit transitions.
		requireEqual(t, "VAT transitions", scalarString(t, s.store,
			`SELECT COALESCE(string_agg(data->>'action', ',' ORDER BY id), '') FROM domain_events_outbox
			 WHERE data->>'target' = $1 AND right(data->>'action', 7) <> '_notice'`, ref), strings.Join(actions[1:], ","))
		for _, action := range actions {
			typeNoticeEvent(t, s, app, app.TypeRegistrations[0], action)
		}
	}
	checkVAT(TypeRegistrationStatePending, "", ActionTypeRegistrationRequested)
	rec = s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, ref, "approve"), approveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	requireEqual(t, "approval state", decodeTypeRegistration(t, rec).State, TypeRegistrationStateApproved)
	checkVAT(TypeRegistrationStateApproved, due, ActionTypeRegistrationRequested, ActionTypeRegistrationApproved)

	overlap := []any{map[string]any{"type": "vat", "requested_start": start.AddDate(0, 0, 1).Format(isoDateLayout)}}
	rec = s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(tin), requestTaxTypesBody(t, overlap), "")
	assertStatus(t, rec, http.StatusConflict)
	checkVAT(TypeRegistrationStateApproved, due, ActionTypeRegistrationRequested, ActionTypeRegistrationApproved)

	for _, step := range []struct {
		name      string
		offset    int
		state     string
		activated int
	}{
		{"early", -1, TypeRegistrationStateApproved, 0},
		{"due", 0, TypeRegistrationStateActive, 1},
		{"replay", 0, TypeRegistrationStateActive, 0},
	} {
		clk.Set(start.AddDate(0, 0, step.offset))
		day := clk.Now().Format(isoDateLayout)
		t.Logf("%s on %s", step.name, day)
		result := r7cRunDueWork(t, s, "")
		requireEqual(t, "due work date", result.Date, day)
		requireEqual(t, "activation count", result.ActivatedCount, step.activated)
		requireEqual(t, "activation list length", len(result.Activated), step.activated)
		for _, reg := range result.Activated {
			requireEqual(t, "activated reference", reg.Reference, ref)
			requireEqual(t, "activated state", reg.State, TypeRegistrationStateActive)
		}
		actions := []string{ActionTypeRegistrationRequested, ActionTypeRegistrationApproved}
		if step.state == TypeRegistrationStateActive {
			actions = append(actions, ActionTypeRegistrationActivated)
		}
		checkVAT(step.state, due, actions...)
	}
}
