package registration

import (
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func checkConsultation(t *testing.T, s *testServer, number string, body []byte) domain.PublicValidity {
	t.Helper()
	var reply struct {
		domain.PublicValidity
		AnswerTime string `json:"answer_time"`
		Reference  string `json:"consultation_reference"`
	}
	if err := json.Unmarshal(body, &reply); err != nil {
		t.Fatal(err)
	}
	if reply.AnswerTime != s.clock.Now().In(time.UTC).Format(time.RFC3339Nano) {
		t.Fatalf("unexpected answer time %q", reply.AnswerTime)
	}
	pub, err := hex.DecodeString(s.pack.Credential.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	answer := domain.Consultation{Number: number, AnswerTime: reply.AnswerTime, Result: reply.PublicValidity}
	if !credential.VerifyConsultation(reply.Reference, pub, answer) {
		t.Fatal("invalid signed consultation")
	}
	answer.Result.Status = "inactive"
	if credential.VerifyConsultation(reply.Reference, pub, answer) {
		t.Fatal("proof accepted altered status")
	}
	return reply.PublicValidity
}

func TestE14jBuyerReceivesVerifiableVATWithinBudget(t *testing.T) {
	t.Parallel()
	s, _ := validityServer(t)
	profile := validOrganisation()
	profile["annual_turnover"] = "1000000.00"
	tp := approveBranchCompany(t, s, profile).Taxpayer
	vat := activateTypes(t, s, tp.TIN, "2026-12-15", "vat")["vat"]
	srv := httptest.NewServer(s.handler)
	defer srv.Close()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+validityPath+vat.FIN, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := srv.Client()
	start := clock.RealClock{}.Now()
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	elapsed := time.Since(start)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("lookup: %d, %v", resp.StatusCode, err)
	}
	t.Logf("VAT lookup through response body: %v", elapsed)
	if elapsed >= 200*time.Millisecond {
		t.Errorf("lookup exceeded budget: %v", elapsed)
	}
	got := checkConsultation(t, s, vat.FIN, body)
	if !got.Valid || got.Status != "active" || got.Name != profile["registered_name"] || got.Effective != vat.EffectiveStart {
		t.Fatal(got)
	}
	// The consultation is audited once, as an anonymous read of the answer, and the audit and history rows
	// hold neither the VAT number nor the disclosed name.
	requireEqual(t, "audited answers", publicLookupAudits(t, s), "active")
	assertNoRowMentions(t, s, vat.FIN, tp.TIN, profile["registered_name"].(string))
}

func TestE14jIndividualOnlyValidityAndStatus(t *testing.T) {
	t.Parallel()
	s, _ := validityServer(t)
	tin := approveIndividual(t, s).Taxpayer.TIN
	checkValidity(t, s, tin, map[string]any{"valid": true, "status": "active"})
	requireEqual(t, "audited answers", publicLookupAudits(t, s), "active")
	assertNoRowMentions(t, s, tin)
	wantRows(t, "lookup history", historyRows(t, s, "public_validity", "protected_read"), 1)
}

func TestE14jClientLimitPrecedesRetrieval(t *testing.T) {
	t.Parallel()
	s, _ := validityServer(t)
	tin := approveIndividual(t, s).Taxpayer.TIN
	for range s.pack.PublicLookup.PerClientPerMinute {
		checkValidity(t, s, tin, map[string]any{"valid": true, "status": "active"})
	}
	// A premature read would now fail instead of returning the rate-limit problem.
	if _, err := s.store.Exec(t.Context(), "ALTER TABLE taxpayer RENAME TO unavailable_taxpayer"); err != nil {
		t.Fatal(err)
	}
	rec := s.request(t, "", http.MethodGet, validityPath+tin, "", "")
	assertStatus(t, rec, http.StatusTooManyRequests)
	for _, field := range []string{tin, `"valid"`, `"name"`, `"effective_date"`, `"consultation_reference"`, `"answer_time"`, `"active"`} {
		if strings.Contains(rec.Body.String(), field) {
			t.Fatalf("throttled lookup disclosed %s", field)
		}
	}
	// Durable trail: exactly the allowed lookups were answered and audited, and the extra one is a single
	// audited denial that carries no answer.
	wantRows(t, "answered lookups", scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE target = 'public_validity' AND action = 'protected_read' AND outcome = 'success'`), int64(s.pack.PublicLookup.PerClientPerMinute))
	wantRows(t, "throttled lookups", scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE target = 'public_validity' AND action = 'refusal' AND outcome = 'denied' AND reason = 'limited'`), 1)
	wantRows(t, "throttled history", historyRows(t, s, "public_validity", "refusal"), 1)
}
