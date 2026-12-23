package registration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func e8bMandatePath(tin string) string {
	return "/api/v1/taxpayers/" + tin + "/mandates"
}

func e8bApproveAs(t *testing.T, s *testServer, token string, profile map[string]any) Application {
	t.Helper()
	draft := createDraft(t, s, token, "individual", "full", profile)
	assertStatus(t, submitDraft(t, s, token, draft.Reference, 1, ""), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.Taxpayer == nil {
		t.Fatalf("approved application has no taxpayer: %+v", app)
	}
	return app
}

func mustGetMandate(t *testing.T, s *testServer, token, tin, reference string) []byte {
	t.Helper()
	rec := s.request(t, token, http.MethodGet, e8bMandatePath(tin)+"/"+reference, "", "")
	assertStatus(t, rec, http.StatusOK)
	return rec.Body.Bytes()
}

func decodeJSONBytes(body []byte, out any) error {
	return json.Unmarshal(body, out)
}

var _ = httptest.NewRecorder

func e8bRegisterAgent(t *testing.T, s *testServer, token, tin, practice string) RepresentativeAgent {
	t.Helper()
	const kind = "tax_practitioner"
	if practice != "" {
		e8aSeedPractice(t, s, kind, practice, true)
	}
	body := map[string]any{"kind": kind}
	if practice != "" {
		body["practice_number"] = practice
	}
	rec := s.request(t, token, http.MethodPost, e8aPath(tin), mustJSON(t, body), "")
	assertStatus(t, rec, http.StatusOK)
	return e8aDecodeAgent(t, rec.Body.Bytes())
}

func decodeMandate(t *testing.T, body []byte) RepresentativeMandate {
	t.Helper()
	var m RepresentativeMandate
	if err := decodeJSONBytes(body, &m); err != nil {
		t.Fatalf("decode mandate %q: %v", string(body), err)
	}
	return m
}

// TestE8bCase1OfferAcceptedScopeVisibleToBothParties covers case 1: an offer for
// VAT and PAYE from 1 May accepted on 3 May begins authority on 3 May and both
// parties can read its scope.
func TestE8bCase1OfferAcceptedScopeVisibleToBothParties(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e8aTestPack(t))
	mc := useMutableClock(t, s)
	client := e8aApprove(t, s, e12eProfile("000000002", "Ada", "Lovelace"))
	repToken := tokenOther
	rep := e8bApproveAs(t, s, repToken, e12eProfile("000000009", "Grace", "Hopper"))
	agent := e8bRegisterAgent(t, s, repToken, rep.Taxpayer.TIN, "PR-000001")

	mc.Set(time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC))
	offerRec := s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(client.Taxpayer.TIN),
		mustJSON(t, map[string]any{
			"representative": agent.Reference,
			"actions":        []string{"read_profile", "file_vat_return"},
			"tax_types":      []string{"vat", "paye"},
			"valid_from":     "2026-05-01",
			"valid_until":    "2026-07-01",
		}), "")
	assertStatus(t, offerRec, http.StatusOK)
	offered := decodeMandate(t, offerRec.Body.Bytes())
	if offered.State != MandateStateOffered || offered.Client != client.TaxpayerRef ||
		offered.Representative != rep.TaxpayerRef || len(offered.Actions) != 2 ||
		len(offered.TaxTypes) != 2 || offered.ValidFrom != "2026-05-01" || offered.ValidUntil != "2026-07-01" {
		t.Fatalf("offered mandate = %+v", offered)
	}

	mc.Set(time.Date(2026, 5, 3, 10, 0, 0, 0, time.UTC))
	acceptRec := s.request(t, repToken, http.MethodPost,
		e8bMandatePath(client.Taxpayer.TIN)+"/"+offered.Reference+"/accept", `{}`, "")
	assertStatus(t, acceptRec, http.StatusOK)
	accepted := decodeMandate(t, acceptRec.Body.Bytes())
	if accepted.State != MandateStateAccepted || accepted.EffectiveStart != "2026-05-03" ||
		accepted.EffectiveState != MandateStateAccepted || accepted.AcceptedAt == nil ||
		!accepted.AcceptedAt.Equal(time.Date(2026, 5, 3, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("accepted mandate = %+v", accepted)
	}

	clientView := decodeMandate(t, mustGetMandate(t, s, tokenOwner, client.Taxpayer.TIN, offered.Reference))
	if clientView.State != MandateStateAccepted || clientView.EffectiveStart != "2026-05-03" ||
		len(clientView.TaxTypes) != 2 || clientView.TaxTypes[0] != "vat" || clientView.TaxTypes[1] != "paye" {
		t.Fatalf("client mandate view = %+v", clientView)
	}
	repView := decodeMandate(t, mustGetMandate(t, s, repToken, client.Taxpayer.TIN, offered.Reference))
	if repView.State != MandateStateAccepted || repView.EffectiveStart != "2026-05-03" ||
		len(repView.Actions) != 2 || repView.Actions[0] != "read_profile" || repView.Actions[1] != "file_vat_return" {
		t.Fatalf("representative mandate view = %+v", repView)
	}

	if got := scalarString(t, s.store,
		`SELECT state || ':' || revision || ':' || to_char(valid_from, 'YYYY-MM-DD')
		 FROM representative_mandate WHERE reference = $1`, offered.Reference); got != "accepted:2:2026-05-01" {
		t.Fatalf("fresh mandate row = %q", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'mandate_accepted'`,
		offered.Reference); got != 1 {
		t.Fatalf("mandate accepted history rows = %d, want 1", got)
	}
}

// TestE8bCase2ExclusiveEndExpiresAtReadAndDailyRunRecordsOnce covers case 2: an
// exclusive end of 1 July is expired when read on 1 July before the daily run,
// and repeated daily runs record exactly one expiry.
func TestE8bCase2ExclusiveEndExpiresAtReadAndDailyRunRecordsOnce(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e8aTestPack(t))
	mc := useMutableClock(t, s)
	client := e8aApprove(t, s, e12eProfile("000000002", "Ada", "Lovelace"))
	repToken := tokenOther
	rep := e8bApproveAs(t, s, repToken, e12eProfile("000000009", "Grace", "Hopper"))
	agent := e8bRegisterAgent(t, s, repToken, rep.Taxpayer.TIN, "PR-000001")

	mc.Set(time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC))
	offerRec := s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(client.Taxpayer.TIN),
		mustJSON(t, map[string]any{
			"representative": agent.Reference,
			"actions":        []string{"read_profile"},
			"tax_types":      []string{"vat"},
			"valid_from":     "2026-05-01",
			"valid_until":    "2026-07-01",
		}), "")
	assertStatus(t, offerRec, http.StatusOK)
	mandate := decodeMandate(t, offerRec.Body.Bytes())
	acceptRec := s.request(t, repToken, http.MethodPost,
		e8bMandatePath(client.Taxpayer.TIN)+"/"+mandate.Reference+"/accept", `{}`, "")
	assertStatus(t, acceptRec, http.StatusOK)

	mc.Set(time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC))
	readBody := mustGetMandate(t, s, tokenOwner, client.Taxpayer.TIN, mandate.Reference)
	readView := decodeMandate(t, readBody)
	if readView.State != MandateStateExpired || readView.EffectiveState != MandateStateExpired {
		t.Fatalf("read mandate on exclusive end = %+v, want expired", readView)
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM representative_mandate WHERE reference = $1`, mandate.Reference); got != MandateStateAccepted {
		t.Fatalf("stored state before daily run = %q, want still accepted", got)
	}

	first := r9bRunDailyHTTP(t, s)
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'mandate_expired'`, mandate.Reference); got != 1 {
		t.Fatalf("expiry history rows after first run = %d, want 1", got)
	}
	if got := scalarString(t, s.store,
		`SELECT state || ':' || end_reason FROM representative_mandate WHERE reference = $1`, mandate.Reference); got != "expired:valid_until_reached" {
		t.Fatalf("fresh mandate row after first run = %q", got)
	}
	steps := countExpiredMandateSteps(first, mandate.Reference)
	if steps != 1 {
		t.Fatalf("expiry order steps after first run = %d, want 1; order=%+v", steps, first.Order)
	}

	second := r9bRunDailyHTTP(t, s)
	if countExpiredMandateSteps(second, mandate.Reference) != 0 {
		t.Fatalf("repeated run recorded another expiry: %+v", second.Order)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'mandate_expired'`, mandate.Reference); got != 1 {
		t.Fatalf("expiry history rows after repeated run = %d, want 1", got)
	}
}

// TestE8bOfferResponseIncludesClientTINRepresentativeTINAndRoleState proves the
// POST /mandates response carries the same identity fields as GET /mandates so
// a screen can render the offered card without refreshing.
func TestE8bOfferResponseIncludesClientTINRepresentativeTINAndRoleState(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e8aTestPack(t))
	mc := useMutableClock(t, s)
	client := e8aApprove(t, s, e12eProfile("000000002", "Ada", "Lovelace"))
	rep := e8bApproveAs(t, s, tokenOther, e12eProfile("000000009", "Grace", "Hopper"))
	agent := e8bRegisterAgent(t, s, tokenOther, rep.Taxpayer.TIN, "PR-000001")
	mc.Set(time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC))

	rec := s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(client.Taxpayer.TIN),
		mustJSON(t, map[string]any{
			"representative": agent.Reference,
			"actions":        []string{"read_profile"},
			"tax_types":      []string{"vat"},
			"valid_from":     "2026-05-01",
			"valid_until":    "2026-07-01",
		}), "")
	assertStatus(t, rec, http.StatusOK)
	offered := decodeMandate(t, rec.Body.Bytes())
	if offered.ClientTIN != client.Taxpayer.TIN || offered.RepresentativeTIN != rep.Taxpayer.TIN ||
		offered.RepresentativeRoleState != RepresentativeStateVerified {
		t.Fatalf("offered mandate identity = client_tin %q representative_tin %q role_state %q",
			offered.ClientTIN, offered.RepresentativeTIN, offered.RepresentativeRoleState)
	}
	stored := decodeMandate(t, mustGetMandate(t, s, tokenOwner, client.Taxpayer.TIN, offered.Reference))
	if offered.ClientTIN != stored.ClientTIN || offered.RepresentativeTIN != stored.RepresentativeTIN ||
		offered.RepresentativeRoleState != stored.RepresentativeRoleState {
		t.Fatalf("offer identity %+v differs from stored identity %+v", offered, stored)
	}
}

func countExpiredMandateSteps(result DueWorkResult, reference string) int {
	count := 0
	for _, step := range result.Order {
		if step.Target == reference && step.Kind == ActionMandateExpired {
			count++
		}
	}
	return count
}
