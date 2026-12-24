package wiring

import (
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

func TestFilingYearEndPeriodOverCapIsRefusedMarksViewStaleAndDeadLetters(t *testing.T) {
	t.Parallel()
	_, registry, filingStore := openModuleStores(t)
	const (
		registration = "typereg-yearend-dead"
		taxpayer     = "taxpayer-yearend-dead"
	)
	if _, err := filingStore.Exec(t.Context(),
		`INSERT INTO registration_view
		 (registration_reference, taxpayer_reference, tax_type, effective_start,
		  frequency, fiscal_year_end, state, parent_state, view_state, revision)
		 VALUES ($1, $2, 'income_tax', '2026-03-01', 'annual', '02-28', 'active', 'active', 'ready', 1)`,
		registration, taxpayer); err != nil {
		t.Fatalf("seed income registration view: %v", err)
	}
	eventID := insertRawRegistryEvent(t, registry, rawRegistryEvent{
		ID: "evt-yearend-over-cap", Type: filing.EventTypeYearEndChange,
		Subject: "taxpayer:" + taxpayer,
		Data: map[string]any{
			"schema_id": "TransitionData", "schema_version": 1,
			"action": "year_end_change", "target": taxpayer,
			"target_kind": "taxpayer", "revision": 2,
			"previous_state": "active", "next_state": "active",
			"changed_fields":         []string{"/profile/financial_year_end"},
			"registration_reference": registration,
			"taxpayer_reference":     taxpayer,
			"previous_year_end":      "02-28",
			"new_year_end":           "10-31",
			"effective_date":         "2026-12-15",
			"taxpayer_revision":      2,
			"destination":            "filing",
		},
	})
	dispatcher := buildFilingDispatcher(t, registry, filingStore, map[string]string{
		"CIVICLEVY_DELIVERY_MAX_ATTEMPTS": "1",
	})
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("DispatchDue: %v", err)
	}
	if result.DeadLettered != 1 {
		t.Fatalf("DispatchDue result = %+v, want one dead letter", result)
	}
	letters, err := dispatcher.ListDeadLetters(t.Context(), filing.Destination)
	if err != nil {
		t.Fatalf("list dead letters: %v", err)
	}
	var letter delivery.DeadLetter
	for _, candidate := range letters {
		if candidate.EventID == eventID {
			letter = candidate
		}
	}
	if letter.EventID == "" || !strings.Contains(letter.LastError, filing.ErrYearEndPeriodTooLong.Error()) {
		t.Fatalf("dead letter = %+v, want error naming %s", letter, filing.ErrYearEndPeriodTooLong.Error())
	}
	var viewState string
	if err := filingStore.QueryRow(t.Context(),
		`SELECT view_state FROM registration_view WHERE registration_reference = $1`,
		registration).Scan(&viewState); err != nil {
		t.Fatalf("read view state: %v", err)
	}
	if viewState != filing.ViewStale {
		t.Fatalf("view state = %q, want stale", viewState)
	}
	var inboxRows, obligations int
	if err := filingStore.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM inbox_event), (SELECT count(*) FROM obligation)`).
		Scan(&inboxRows, &obligations); err != nil {
		t.Fatalf("read refused state: %v", err)
	}
	if inboxRows != 0 || obligations != 0 {
		t.Fatalf("refused year end inbox=%d obligations=%d, want 0 and 0", inboxRows, obligations)
	}
	record, found, err := dispatcher.Delivery(t.Context(), filing.Destination, eventID)
	if err != nil || !found || record.State != delivery.StateDeadLettered {
		t.Fatalf("delivery = %+v found=%v err=%v, want dead-lettered", record, found, err)
	}
}
