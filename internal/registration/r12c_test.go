package registration

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

type r12cMember struct {
	app     Application
	tin     string
	party   string
	pass    string
	passEnd string
}

func r12cProfile() map[string]any {
	profile := validIndividual()
	profile["import_intent"] = true
	profile["export_intent"] = true
	profile["annual_turnover"] = "500000.00"
	profile["expected_refund"] = "0.00"
	return profile
}

func r12cFlagProfile() map[string]any {
	profile := r12cProfile()
	profile["expected_refund"] = "50000.00"
	return profile
}

func enquiryPath(recipient, tin string) string {
	return "/api/v1/trader-enquiries/" + recipient + "/" + tin
}

func r12cActivateCustoms(t *testing.T, s *testServer, tin string) TypeRegistration {
	t.Helper()
	active := activateTypes(t, s, tin, fixedInstant.Format(time.DateOnly), "customs_excise")
	reg, ok := active["customs_excise"]
	if !ok {
		t.Fatal("customs membership was not activated")
	}
	return reg
}

func r12cApprovePendingCustoms(t *testing.T, s *testServer, tin, taxpayerRef string) TypeRegistration {
	t.Helper()
	ref := scalarString(t, s.store,
		`SELECT reference FROM type_registration WHERE taxpayer = $1 AND type = 'customs_excise' AND state = 'pending'`,
		taxpayerRef)
	approve := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, ref, "approve"),
		approveBody(t, 1), "")
	assertStatus(t, approve, http.StatusOK)
	reg := decodeTypeRegistration(t, approve)
	if reg.State != TypeRegistrationStateActive {
		t.Fatalf("pending customs membership = %+v, want active", reg)
	}
	return reg
}

// r12cPassMember creates a full active customs member that also carries a live
// trading pass. The light application supplies the pass and the conversion
// creates the permanent TIN; the pass is restored live for the enquiry cases.
func r12cPassMember(t *testing.T, s *testServer) r12cMember {
	t.Helper()
	profile := r12cProfile()
	light := lightEntry()
	lightProfile := light["profile"].(map[string]any)
	lightProfile["import_intent"] = true
	lightProfile["export_intent"] = true
	light["profile"] = lightProfile
	rec := s.request(t, tokenOwner, http.MethodPost, lightPath, mustJSON(t, light), "")
	assertStatus(t, rec, http.StatusOK)
	pending := decodeApp(t, rec)
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(pending.Reference), approveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusOK)
	lightApp := decodeApp(t, approveRec)
	if lightApp.Pass == nil {
		t.Fatal("light approval returned no pass")
	}
	convertRec := s.request(t, tokenOwner, http.MethodPost, conversionPath(lightApp),
		conversionBody(t, lightApp.Pass.Revision, profile), "")
	assertStatus(t, convertRec, http.StatusOK)
	conversion := decodeApp(t, convertRec)
	convertApprove := s.request(t, tokenCheckerA, http.MethodPost, approvePath(conversion.Reference), approveBody(t, 1), "")
	assertStatus(t, convertApprove, http.StatusOK)
	done := decodeApp(t, convertApprove)
	if done.Taxpayer == nil {
		t.Fatal("conversion returned no taxpayer")
	}
	r12cApprovePendingCustoms(t, s, done.Taxpayer.TIN, done.TaxpayerRef)
	if _, err := s.store.Exec(t.Context(),
		`UPDATE trading_pass SET state = 'live', successor = NULL WHERE party = $1`, done.Party); err != nil {
		t.Fatalf("restore live pass: %v", err)
	}
	return r12cMember{app: done, tin: done.Taxpayer.TIN, party: done.Party,
		pass: lightApp.Pass.Identifier, passEnd: lightApp.Pass.Ends}
}

func r12cStandardMember(t *testing.T, s *testServer) Application {
	t.Helper()
	app := approveNewProfile(t, s, "individual", r12cProfile())
	if app.Taxpayer == nil {
		t.Fatal("approved standard member has no taxpayer")
	}
	return app
}

func r12cFlaggedMember(t *testing.T, s *testServer) Application {
	t.Helper()
	s.svc.riskReceiver.set(riskDeliveryFaultAck)
	app := approveNewProfile(t, s, "individual", r12cFlagProfile())
	if app.Taxpayer == nil || app.Risk == nil || !app.Risk.IsReview() {
		t.Fatalf("flagged member approval = %+v risk=%+v", app.Taxpayer, app.Risk)
	}
	r12cActivateCustoms(t, s, app.Taxpayer.TIN)
	return app
}

func decodeEnquiryBody(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode enquiry body %q: %v", string(body), err)
	}
	return out
}

func assertNoKeys(t *testing.T, body map[string]any, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if _, ok := body[key]; ok {
			t.Fatalf("response contains forbidden key %q: %+v", key, body)
		}
	}
}

func assertEnquiryFields(t *testing.T, got map[string]any, want map[string]string) {
	t.Helper()
	for key, value := range want {
		if got[key] != value {
			t.Fatalf("field %q = %v, want %q; body=%+v", key, got[key], value, got)
		}
	}
}

func TestR12cCase1FullActiveCustomsMemberBothRecipients(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	m := r12cPassMember(t, s)
	customsRec := s.request(t, tokenService, http.MethodGet, enquiryPath(EnquiryRecipientCustoms, m.tin), "", "")
	assertStatus(t, customsRec, http.StatusOK)
	singleRec := s.request(t, tokenService, http.MethodGet, enquiryPath(EnquiryRecipientSingleWindow, m.tin), "", "")
	assertStatus(t, singleRec, http.StatusOK)
	customs := decodeEnquiryBody(t, customsRec.Body.Bytes())
	single := decodeEnquiryBody(t, singleRec.Body.Bytes())
	assertEnquiryFields(t, customs, map[string]string{
		"trader_id":             m.tin,
		"identifier_kind":       "tin",
		"issuer":                "HOME",
		"official_display_name": "Ada Lovelace",
		"import_role":           "importer",
		"export_role":           "exporter",
		"eligibility":           "eligible",
		"pass_end":              m.passEnd,
		"review_indication":     "standard",
		"outcome":               "eligible",
	})
	assertEnquiryFields(t, single, map[string]string{
		"trader_id":         m.tin,
		"identifier_kind":   "tin",
		"issuer":            "HOME",
		"eligibility":       "eligible",
		"pass_end":          m.passEnd,
		"review_indication": "standard",
		"outcome":           "eligible",
	})
	assertNoKeys(t, single, "official_display_name", "import_role", "export_role")
	if strings.Contains(singleRec.Body.String(), "official_display_name") ||
		strings.Contains(singleRec.Body.String(), "import_role") ||
		strings.Contains(singleRec.Body.String(), "export_role") {
		t.Fatalf("single-window body leaked customs-only keys: %s", singleRec.Body.String())
	}
	if single["recipient"] != EnquiryRecipientSingleWindow || customs["recipient"] != EnquiryRecipientCustoms {
		t.Fatalf("recipients = %+v / %+v", customs["recipient"], single["recipient"])
	}
}

func TestR12cCase2ExpiredPassRestricted(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	m := r12cPassMember(t, s)
	if _, err := s.store.Exec(t.Context(),
		`UPDATE trading_pass SET state = 'expired', starts = '2026-11-01', ends = '2026-12-01' WHERE party = $1`,
		m.party); err != nil {
		t.Fatalf("expire pass: %v", err)
	}
	for _, recipient := range []string{EnquiryRecipientCustoms, EnquiryRecipientSingleWindow} {
		rec := s.request(t, tokenService, http.MethodGet, enquiryPath(recipient, m.tin), "", "")
		assertStatus(t, rec, http.StatusOK)
		body := decodeEnquiryBody(t, rec.Body.Bytes())
		assertEnquiryFields(t, body, map[string]string{
			"trader_id": m.tin, "eligibility": "restricted", "outcome": "restricted",
			"reason": EnquiryReasonExpiredPass,
		})
		assertNoKeys(t, body, "official_display_name", "import_role", "export_role",
			"review_indication", "pass_end", "identifier_kind", "issuer")
		second := s.request(t, tokenService, http.MethodGet, enquiryPath(recipient, m.tin), "", "")
		if second.Body.String() != rec.Body.String() {
			t.Fatalf("repeated %s response changed: %s vs %s", recipient, rec.Body.String(), second.Body.String())
		}
	}
}

func TestR12cCase3SuspendedParentRestricted(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	m := r12cPassMember(t, s)
	suspendParent(t, s, m.tin, "compliance suspension")
	for _, recipient := range []string{EnquiryRecipientCustoms, EnquiryRecipientSingleWindow} {
		rec := s.request(t, tokenService, http.MethodGet, enquiryPath(recipient, m.tin), "", "")
		assertStatus(t, rec, http.StatusOK)
		body := decodeEnquiryBody(t, rec.Body.Bytes())
		assertEnquiryFields(t, body, map[string]string{
			"trader_id": m.tin, "eligibility": "restricted", "outcome": "restricted",
			"reason": EnquiryReasonSuspendedParent,
		})
		assertNoKeys(t, body, "official_display_name", "import_role", "export_role",
			"review_indication", "pass_end", "identifier_kind", "issuer")
	}
}

func TestR12cCase4(t *testing.T) {
	t.Parallel()
	t.Run("missing membership", func(t *testing.T) {
		t.Parallel()
		s := newTestServer(t)
		app := r12cStandardMember(t, s)
		rec := s.request(t, tokenService, http.MethodGet, enquiryPath(EnquiryRecipientCustoms, app.Taxpayer.TIN), "", "")
		assertStatus(t, rec, http.StatusOK)
		body := decodeEnquiryBody(t, rec.Body.Bytes())
		assertEnquiryFields(t, body, map[string]string{
			"trader_id": app.Taxpayer.TIN, "eligibility": "restricted", "outcome": "restricted",
			"reason": EnquiryReasonMissingCustomsMembership,
		})
		assertNoKeys(t, body, "official_display_name", "import_role", "export_role", "review_indication")

		single := s.request(t, tokenService, http.MethodGet,
			enquiryPath(EnquiryRecipientSingleWindow, app.Taxpayer.TIN), "", "")
		assertStatus(t, single, http.StatusOK)
		singleBody := decodeEnquiryBody(t, single.Body.Bytes())
		assertEnquiryFields(t, singleBody, map[string]string{
			"trader_id": app.Taxpayer.TIN, "eligibility": "eligible", "outcome": "eligible",
		})
		assertNoKeys(t, singleBody, "official_display_name", "import_role", "export_role")
	})
	t.Run("inactive membership", func(t *testing.T) {
		t.Parallel()
		s := newTestServer(t)
		app := r12cStandardMember(t, s)
		active := r12cActivateCustoms(t, s, app.Taxpayer.TIN)
		proposeAndApproveStatus(t, s, app.Taxpayer.TIN, active.Reference,
			TypeStatusProposalSuspended, "compliance suspension", nil)
		rec := s.request(t, tokenService, http.MethodGet,
			enquiryPath(EnquiryRecipientCustoms, app.Taxpayer.TIN), "", "")
		assertStatus(t, rec, http.StatusOK)
		body := decodeEnquiryBody(t, rec.Body.Bytes())
		assertEnquiryFields(t, body, map[string]string{
			"trader_id": app.Taxpayer.TIN, "eligibility": "restricted", "outcome": "restricted",
			"reason": EnquiryReasonMissingCustomsMembership,
		})
		assertNoKeys(t, body, "official_display_name", "import_role", "export_role", "review_indication")
	})
}

func TestR12cCase5FlaggedUnacknowledgedAlertRequiresReview(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := r12cFlaggedMember(t, s)
	if app.RiskDelivery == nil {
		t.Fatal("flagged member has no review delivery")
	}
	delivery := readRiskDelivery(t, s, app.RiskDelivery.EventReference)
	assertDeliveryAttempt(t, delivery, riskDeliveryPending, 1, "")
	if delivery.ReceiptReference != "" || delivery.AcknowledgedAt != nil {
		t.Fatalf("alert unexpectedly acknowledged: %+v", delivery)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM review_delivery_receipt`); got != 0 {
		t.Fatalf("receipt rows = %d, want 0", got)
	}
	for _, recipient := range []string{EnquiryRecipientCustoms, EnquiryRecipientSingleWindow} {
		rec := s.request(t, tokenService, http.MethodGet,
			enquiryPath(recipient, app.Taxpayer.TIN), "", "")
		assertStatus(t, rec, http.StatusOK)
		body := decodeEnquiryBody(t, rec.Body.Bytes())
		assertEnquiryFields(t, body, map[string]string{
			"trader_id": app.Taxpayer.TIN, "eligibility": EnquiryOutcomeReviewRequired,
			"review_indication": EnquiryOutcomeReviewRequired,
			"outcome":           EnquiryOutcomeReviewRequired,
		})
		assertNoKeys(t, body, "review_reasons")
		if recipient == EnquiryRecipientSingleWindow {
			assertNoKeys(t, body, "official_display_name", "import_role", "export_role")
		} else {
			assertEnquiryFields(t, body, map[string]string{
				"official_display_name": "Ada Lovelace", "import_role": "importer", "export_role": "exporter",
			})
		}
	}
}

func TestR12cCase6AcknowledgedAlertStillRequiresReview(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	app := r12cFlaggedMember(t, s)
	if app.RiskDelivery == nil {
		t.Fatal("flagged member has no review delivery")
	}
	first := readRiskDelivery(t, s, app.RiskDelivery.EventReference)
	assertDeliveryAttempt(t, first, riskDeliveryPending, 1, "")
	s.svc.riskReceiver.set("")
	mc.Set(fixedInstant.Add(60 * time.Second))
	result, err := restartRiskService(s).ProcessDueRiskDeliveries(t.Context(), servicePrincipal, "r12c-ack")
	if err != nil {
		t.Fatalf("process due risk deliveries: %v", err)
	}
	if result.Processed != 1 {
		t.Fatalf("processed deliveries = %+v, want 1", result)
	}
	delivery := readRiskDelivery(t, s, app.RiskDelivery.EventReference)
	assertDeliveryAttempt(t, delivery, riskDeliveryAcknowledged, 2, "")
	if delivery.ReceiptReference == "" || delivery.AcknowledgedAt == nil {
		t.Fatalf("alert not acknowledged: %+v", delivery)
	}
	for _, recipient := range []string{EnquiryRecipientCustoms, EnquiryRecipientSingleWindow} {
		rec := s.request(t, tokenService, http.MethodGet,
			enquiryPath(recipient, app.Taxpayer.TIN), "", "")
		assertStatus(t, rec, http.StatusOK)
		body := decodeEnquiryBody(t, rec.Body.Bytes())
		assertEnquiryFields(t, body, map[string]string{
			"trader_id": app.Taxpayer.TIN, "eligibility": EnquiryOutcomeReviewRequired,
			"review_indication": EnquiryOutcomeReviewRequired,
			"outcome":           EnquiryOutcomeReviewRequired,
		})
	}
}

func TestR12cUnknownRecipientRejectedWithClearError(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := r12cStandardMember(t, s)
	rec := s.request(t, tokenService, http.MethodGet,
		enquiryPath("bank", app.Taxpayer.TIN), "", "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	problem := decodeProblem(t, rec)
	issue, ok := findIssue(problem.Errors, "/recipient")
	if !ok || issue.Reason != "unknown_recipient" {
		t.Fatalf("unknown recipient errors = %+v", problem.Errors)
	}
	emptyRec := s.request(t, tokenService, http.MethodGet,
		"/api/v1/trader-enquiries?tin="+app.Taxpayer.TIN, "", "")
	assertStatus(t, emptyRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, emptyRec).Errors, "/recipient"); !ok || issue.Reason != reasonMissing {
		t.Fatalf("missing recipient errors = %+v", decodeProblem(t, emptyRec).Errors)
	}
}

func TestR12cNotFoundTINLeaksNoFieldNames(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	rec := s.request(t, tokenService, http.MethodGet,
		enquiryPath(EnquiryRecipientCustoms, "000000024"), "", "")
	assertStatus(t, rec, http.StatusNotFound)
	body := rec.Body.String()
	for _, field := range []string{"trader_id", "identifier_kind", "issuer", "official_display_name",
		"import_role", "export_role", "eligibility", "pass_end", "review_indication"} {
		if strings.Contains(body, field) {
			t.Fatalf("not-found body leaked field %q: %s", field, body)
		}
	}
	if _, err := s.svc.TraderEnquiry(t.Context(), auth.Principal{}, "req-empty",
		EnquiryRecipientCustoms, "000000024"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("empty actor error = %v, want forbidden", err)
	}
	if _, err := s.svc.TraderEnquiry(t.Context(), servicePrincipal, "req-bad",
		EnquiryRecipientCustoms, "not-a-tin"); err == nil {
		t.Fatal("unknown identifier succeeded")
	} else {
		var validation *party.ValidationError
		if !errors.As(err, &validation) {
			t.Fatalf("unknown identifier error = %v, want validation", err)
		}
	}
	if _, err := s.svc.EnquireTrader(t.Context(), servicePrincipal, "req-notfound",
		EnquiryRecipientCustoms, "000000024"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing TIN error = %v, want not found", err)
	}
}

func TestR12cRepeatedCallsIdenticalAndQueryAlias(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	m := r12cPassMember(t, s)
	pathA := "/api/v1/enquiries/" + EnquiryRecipientCustoms + "/" + m.tin
	first := s.request(t, tokenService, http.MethodGet, pathA, "", "")
	assertStatus(t, first, http.StatusOK)
	second := s.request(t, tokenService, http.MethodGet, pathA, "", "")
	assertStatus(t, second, http.StatusOK)
	if first.Body.String() != second.Body.String() {
		t.Fatalf("repeated enquiry differs: %s vs %s", first.Body.String(), second.Body.String())
	}
	query := s.request(t, tokenService, http.MethodGet,
		"/api/v1/trader-enquiries?recipient=single-window&tin="+m.tin, "", "")
	assertStatus(t, query, http.StatusOK)
	body := decodeEnquiryBody(t, query.Body.Bytes())
	assertEnquiryFields(t, body, map[string]string{
		"trader_id": m.tin, "eligibility": "eligible", "recipient": EnquiryRecipientSingleWindow,
	})
	taxpayerPath := s.request(t, tokenService, http.MethodGet,
		"/api/v1/taxpayers/"+m.tin+"/enquiries/"+EnquiryRecipientCustoms, "", "")
	assertStatus(t, taxpayerPath, http.StatusOK)
	pathBody := decodeEnquiryBody(t, taxpayerPath.Body.Bytes())
	assertEnquiryFields(t, pathBody, map[string]string{
		"trader_id": m.tin, "official_display_name": "Ada Lovelace",
	})
}

func TestR12cConvertedPassTINEnquiryIgnoresRetiredPass(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	m := r12cPassMember(t, s)
	if _, err := s.store.Exec(t.Context(),
		`UPDATE trading_pass SET state = 'converted', successor = $2 WHERE party = $1`,
		m.party, m.app.TaxpayerRef); err != nil {
		t.Fatalf("retire pass: %v", err)
	}
	rec := s.request(t, tokenService, http.MethodGet, enquiryPath(EnquiryRecipientCustoms, m.tin), "", "")
	assertStatus(t, rec, http.StatusOK)
	body := decodeEnquiryBody(t, rec.Body.Bytes())
	assertEnquiryFields(t, body, map[string]string{
		"trader_id": m.tin, "eligibility": "eligible", "outcome": "eligible",
	})
	assertNoKeys(t, body, "pass_end")
}

func TestR12cLiveAndExpiredPassIdentifierEnquiry(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	rec := s.request(t, tokenOwner, http.MethodPost, lightPath, mustJSON(t, lightEntry()), "")
	assertStatus(t, rec, http.StatusOK)
	pending := decodeApp(t, rec)
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(pending.Reference), approveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusOK)
	app := decodeApp(t, approveRec)
	if app.Pass == nil {
		t.Fatal("light pass missing")
	}
	customs := s.request(t, tokenService, http.MethodGet,
		enquiryPath(EnquiryRecipientCustoms, app.Pass.Identifier), "", "")
	assertStatus(t, customs, http.StatusOK)
	body := decodeEnquiryBody(t, customs.Body.Bytes())
	assertEnquiryFields(t, body, map[string]string{
		"trader_id": app.Pass.Identifier, "identifier_kind": "pass",
		"eligibility": "eligible", "pass_end": app.Pass.Ends,
	})
	assertNoKeys(t, body, "official_display_name", "import_role", "export_role")
	if _, err := s.store.Exec(t.Context(),
		`UPDATE trading_pass SET state = 'expired', starts = '2026-11-01', ends = '2026-12-01' WHERE identifier = $1`,
		app.Pass.Identifier); err != nil {
		t.Fatalf("expire light pass: %v", err)
	}
	expired := s.request(t, tokenService, http.MethodGet,
		enquiryPath(EnquiryRecipientSingleWindow, app.Pass.Identifier), "", "")
	assertStatus(t, expired, http.StatusOK)
	expiredBody := decodeEnquiryBody(t, expired.Body.Bytes())
	assertEnquiryFields(t, expiredBody, map[string]string{
		"trader_id": app.Pass.Identifier, "eligibility": "restricted", "reason": EnquiryReasonExpiredPass,
	})
	assertNoKeys(t, expiredBody, "pass_end", "review_indication", "official_display_name")
}

func TestR12cDisabledGrantWithholdsFields(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	m := r12cPassMember(t, s)
	grant := r12cEnquiryGrant(t, s, EnquiryRecipientCustoms)
	grant.Enabled = false
	rec := s.request(t, tokenService, http.MethodGet, enquiryPath(EnquiryRecipientCustoms, m.tin), "", "")
	assertStatus(t, rec, http.StatusOK)
	body := decodeEnquiryBody(t, rec.Body.Bytes())
	assertEnquiryFields(t, body, map[string]string{
		"trader_id": m.tin, "eligibility": "restricted", "outcome": "restricted", "reason": "disabled",
	})
	assertNoKeys(t, body, "official_display_name", "import_role", "export_role", "pass_end", "review_indication")
}

func r12cEnquiryGrant(t *testing.T, s *testServer, recipient string) *countrypack.Grant {
	t.Helper()
	for i := range s.pack.Grants {
		grant := &s.pack.Grants[i]
		if grant.Recipient == recipient && grant.Purpose == enquiryPurpose {
			return grant
		}
	}
	t.Fatalf("enquiry grant for %s missing", recipient)
	return nil
}

func TestR12cCrosswalkAndGrantUnitRules(t *testing.T) {
	t.Parallel()
	if _, err := enquiryCrosswalk.project(map[string]string{"unknown": "x"}, []string{"trader_id"}); err == nil {
		t.Fatal("unknown canonical field should error")
	}
	fields, err := enquiryCrosswalk.project(map[string]string{
		"trader_id": "T", "display_name": "Name", "eligibility": "eligible",
	}, []string{"trader_id", "eligibility"})
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	if fields["trader_id"] != "T" || fields["eligibility"] != "eligible" {
		t.Fatalf("projected = %+v", fields)
	}
	if _, ok := fields["official_display_name"]; ok {
		t.Fatalf("ungranted field projected: %+v", fields)
	}
	enquiry := TraderEnquiry{Recipient: EnquiryRecipientCustoms, Outcome: EnquiryOutcomeEligible,
		Fields: map[string]string{"trader_id": "T"}}
	data, err := json.Marshal(enquiry)
	if err != nil {
		t.Fatalf("marshal enquiry: %v", err)
	}
	var decoded TraderEnquiry
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal enquiry: %v", err)
	}
	if decoded.Recipient != enquiry.Recipient || decoded.Outcome != enquiry.Outcome ||
		decoded.Fields["trader_id"] != "T" {
		t.Fatalf("round trip = %+v", decoded)
	}
	if err := json.Unmarshal([]byte(`{"trader_id":1}`), &decoded); err != nil {
		t.Fatalf("unmarshal non-string value: %v", err)
	}
	now := fixedInstant
	valid := countrypack.Grant{Enabled: true, ValidFrom: "2026-01-01", ValidUntil: "2036-01-01"}
	cases := []struct {
		name  string
		grant countrypack.Grant
		want  string
	}{
		{name: "valid", grant: valid, want: ""},
		{name: "disabled", grant: countrypack.Grant{Enabled: false, ValidFrom: "2026-01-01", ValidUntil: "2036-01-01"}, want: "disabled"},
		{name: "expired", grant: countrypack.Grant{Enabled: true, ValidFrom: "2020-01-01", ValidUntil: "2021-01-01"}, want: "expired"},
		{name: "future", grant: countrypack.Grant{Enabled: true, ValidFrom: "2030-01-01", ValidUntil: "2031-01-01"}, want: "not_yet_valid"},
		{name: "invalid dates", grant: countrypack.Grant{Enabled: true, ValidFrom: "bad", ValidUntil: "2031-01-01"}, want: "invalid_dates"},
	}
	for _, tc := range cases {
		if got := enquiryGrantValidity(tc.grant, now); got != tc.want {
			t.Fatalf("%s grant validity = %q, want %q", tc.name, got, tc.want)
		}
	}
	pass := TradingPass{Starts: "2026-12-01", Ends: "2027-01-01", State: passLive}
	passCases := []struct {
		name    string
		pass    *TradingPass
		viaPass bool
		want    string
	}{
		{name: "nil", pass: nil, want: ""},
		{name: "live", pass: &pass, want: ""},
		{name: "expired", pass: &TradingPass{Starts: "2026-12-01", Ends: "2027-01-01", State: passExpired}, want: EnquiryReasonExpiredPass},
		{name: "revoked", pass: &TradingPass{Starts: "2026-12-01", Ends: "2027-01-01", State: passRevoked}, want: EnquiryReasonPassRevoked},
		{name: "not started", pass: &TradingPass{Starts: "2027-01-01", Ends: "2027-02-01", State: passLive}, want: EnquiryReasonPassNotStarted},
		{name: "converted tin", pass: &TradingPass{State: passConverted}, want: ""},
		{name: "converted pass", pass: &TradingPass{State: passConverted}, viaPass: true, want: EnquiryReasonPassConverted},
		{name: "unknown", pass: &TradingPass{State: "odd"}, viaPass: true, want: EnquiryReasonPassUnusable},
	}
	for _, tc := range passCases {
		if got := enquiryPassRestriction(tc.pass, tc.viaPass, now); got != tc.want {
			t.Fatalf("%s pass restriction = %q, want %q", tc.name, got, tc.want)
		}
	}
}
