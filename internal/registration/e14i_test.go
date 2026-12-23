package registration

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const validityPath = "/api/v1/public/validity?number="

func validityServer(t *testing.T) (*testServer, *mutableClock) {
	t.Helper()
	c := &mutableClock{at: fixedInstant}
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	return newTestServerAt(t, pack, c), c
}

func checkValidity(t *testing.T, s *testServer, number string, want map[string]any) {
	t.Helper()
	rec := s.request(t, "", http.MethodGet, validityPath+number, "", "")
	assertStatus(t, rec, http.StatusOK)
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if want["effective_date"] != nil {
		checkConsultation(t, s, number, rec.Body.Bytes())
		delete(got, "answer_time")
		delete(got, "consultation_reference")
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("public reply %s, want %v", rec.Body, want)
	}
}

func TestE14iBusinessAndVATThroughSuspensionAndDeregistration(t *testing.T) {
	t.Parallel()
	s, c := validityServer(t)
	profile := validOrganisation()
	profile["annual_turnover"] = "1000000.00"
	tp := approveBranchCompany(t, s, profile).Taxpayer
	vat := activateTypes(t, s, tp.TIN, "2026-12-15", "vat")["vat"]
	want := map[string]any{"valid": true, "status": "active", "name": profile["registered_name"], "effective_date": vat.EffectiveStart}
	checkValidity(t, s, vat.FIN, want)
	want["effective_date"] = tp.RegisteredOn
	checkValidity(t, s, tp.TIN, want)
	proposeAndApproveStatus(t, s, tp.TIN, vat.Reference, TypeStatusProposalSuspended, "temporary suspension", nil)
	checkValidity(t, s, tp.TIN, want)
	want["valid"] = false
	want["status"] = "suspended"
	checkValidity(t, s, vat.FIN, want)
	c.Set(time.Date(2027, 6, 18, 12, 0, 0, 0, time.UTC))
	proposeAndApproveStatus(t, s, tp.TIN, vat.Reference, TypeStatusProposalClose, "cessation", map[string]any{"supporting_reference": "CLOSE-01", "event_date": "2027-06-18"})
	want["status"] = "deregistered"
	want["cessation_date"] = "2027-06-18"
	checkValidity(t, s, vat.FIN, want)
	// Durable trail: every consultation is audited with its answer and without the queried numbers or the
	// name, and the deregistration the last reply reports is stored with its history row.
	requireEqual(t, "audited answers", publicLookupAudits(t, s), "active,active,active,suspended,deregistered")
	assertNoRowMentions(t, s, vat.FIN, tp.TIN, profile["registered_name"].(string))
	wantRows(t, "suspension history", historyRows(t, s, vat.Reference, "type_registration_suspended"), 1)
	wantRows(t, "closure history", historyRows(t, s, vat.Reference, "type_registration_closed"), 1)
	wantRows(t, "stored closure", scalarInt(t, s.store, `SELECT count(*) FROM type_registration WHERE reference = $1 AND state = 'closed' AND terminal_event_date = '2027-06-18'`, vat.Reference), 1)
}

func TestE14iIndividualDeregisteredJune18OnlyValidityAndStatus(t *testing.T) {
	t.Parallel()
	s, c := validityServer(t)
	tin := approveIndividual(t, s).Taxpayer.TIN
	checkValidity(t, s, tin, map[string]any{"valid": true, "status": "active"})
	c.Set(time.Date(2027, 6, 18, 12, 0, 0, 0, time.UTC))
	e8fDeregister(t, s, tin, "2027-06-18")
	checkValidity(t, s, tin, map[string]any{"valid": false, "status": "deregistered"})
	// Durable trail: both consultations are audited by answer only, and the stored taxpayer is deregistered
	// with its effective date, which the public reply withheld.
	requireEqual(t, "audited answers", publicLookupAudits(t, s), "active,deregistered")
	assertNoRowMentions(t, s, tin)
	wantRows(t, "deregistration history", scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE action = 'taxpayer_deregistered' AND next_state = 'deregistered'`), 1)
	wantRows(t, "stored status", scalarInt(t, s.store, `SELECT count(*) FROM taxpayer WHERE tin = $1 AND status = 'deregistered'`, tin), 1)
}

func TestE14iInvalidQueriesAndLimit(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	for _, q := range []string{"private", "private&number=second", "&name=private", "PAYE-private"} {
		rec := s.request(t, "", http.MethodGet, validityPath+q, "", "")
		assertStatus(t, rec, http.StatusUnprocessableEntity)
		if strings.Contains(rec.Body.String(), "private") {
			t.Fatal(rec.Body)
		}
	}
	tin, _, err := s.pack.TINRule().Issue(42)
	if err != nil {
		t.Fatal(err)
	}
	for i := 4; i < s.pack.PublicLookup.PerClientPerMinute; i++ {
		checkValidity(t, s, tin, map[string]any{"valid": false, "status": "inactive"})
	}
	rec := s.request(t, "", http.MethodGet, validityPath+tin, "", "")
	assertStatus(t, rec, http.StatusTooManyRequests)
	if rec.Header().Get("Retry-After") != "60" {
		t.Fatal(rec.Header())
	}
}
