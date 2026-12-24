package registration

import (
	"encoding/json"
	"testing"
)

func TestF3fFrequencyApprovalFactCarriesFilingFields(t *testing.T) {
	t.Parallel()
	f := proposeFrequency(t, tokenOwner)
	f.act(t, tokenSupervisor, "recommend", 1, 200)
	f.act(t, commissionerToken, "approve", 2, 200)
	ref := f.path[len(frequencyPath)+1:]
	var raw string
	if err := f.store.QueryRow(t.Context(),
		`SELECT data::text FROM domain_events_outbox
		 WHERE event_type = $1 AND subject = $2`,
		"io.civiclevy.registry.frequency_approve", ref).Scan(&raw); err != nil {
		t.Fatalf("query frequency approval event: %v", err)
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		t.Fatalf("decode frequency approval event: %v", err)
	}
	if data["registration_reference"] != f.reg.Reference ||
		data["taxpayer_reference"] != f.reg.Taxpayer ||
		data["effective_date"] != "2026-07-01" ||
		data["filing_cadence"] != "monthly" ||
		data["revision"] != float64(3) {
		t.Fatalf("frequency approval fact = %v", data)
	}
}
