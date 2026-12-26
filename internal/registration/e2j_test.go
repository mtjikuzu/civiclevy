package registration

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/outbound"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func e2jLoadYearEndEvent(t *testing.T, s *testServer, amendment string) outbox.Event {
	t.Helper()
	var raw []byte
	err := s.store.QueryRow(t.Context(),
		`SELECT envelope FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'request_reference' = $2
		 ORDER BY id LIMIT 1`,
		outbox.EventType(outbox.ActionYearEndChange), amendment).Scan(&raw)
	if err != nil {
		t.Fatalf("load year end outbox event: %v", err)
	}
	var event outbox.Event
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatalf("decode year end outbox event: %v", err)
	}
	return event
}

func TestE2jApprovedYearEndChangeReachesFilingTransitionalInstruction(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	base := e2gCompanyProfile("6201", "02-28", "1 Main St")
	approved := e2gApproveCompany(t, s, base)
	amendment := e2gCompanyAmendment(t, s, e2gCompanyProfile("6201", "12-31", "1 Main St"))

	first := s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment), approveBody(t, 1), "e2j-approve")
	assertStatus(t, first, http.StatusOK)
	replay := s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment), approveBody(t, 1), "e2j-approve")
	assertStatus(t, replay, http.StatusOK)
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'request_reference' = $2`,
		outbox.EventType(outbox.ActionYearEndChange), amendment); got != 1 {
		t.Fatalf("year end outbox events = %d, want 1", got)
	}

	event := e2jLoadYearEndEvent(t, s, amendment)
	if event.Data.PreviousYearEnd != "02-28" || event.Data.NewYearEnd != "12-31" ||
		event.Data.TaxpayerRevision != 2 || event.Data.Revision != 2 ||
		event.Data.TaxpayerReference != approved.TaxpayerRef ||
		event.Data.RequestReference != amendment || event.Data.Destination != outbound.DestinationFiling ||
		event.Subject != outbox.YearEndChangeSubject(approved.TaxpayerRef) {
		t.Fatalf("year end outbox event = %+v", event)
	}

}

func TestE2jRolledBackApprovalDeliversNoFilingInstruction(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	base := e2gCompanyProfile("6201", "02-28", "1 Main St")
	e2gApproveCompany(t, s, base)
	amendment := e2gCompanyAmendment(t, s, e2gCompanyProfile("6201", "12-31", "1 Main St"))
	installTriggerFailure(t, s.store, "fail_e2j_approval", ActionApproved)

	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment), approveBody(t, 1), "")
	assertStatus(t, rec, http.StatusInternalServerError)
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'request_reference' = $2`,
		outbox.EventType(outbox.ActionYearEndChange), amendment); got != 0 {
		t.Fatalf("year end outbox events after rollback = %d, want 0", got)
	}
}
