package registration

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type r13aEventRow struct {
	id               int64
	action, outcome  string
	actor, office    string
	channel, purpose string
	target, kind     string
	reason, corr     string
}

type r13aWant struct {
	action, outcome, actor, office, channel, purpose, targetKind, reason string
}

func r13aRequest(t *testing.T, s *testServer, token, method, path, body, requestID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set(auth.SyntheticPrincipalHeader, token)
	}
	if requestID != "" {
		req.Header.Set("X-Request-Id", requestID)
	}
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)
	return rec
}

func r13aMember(t *testing.T, s *testServer, token, number, given, family string) Application {
	t.Helper()
	s.addCivilRecord(number, given+" "+family)
	profile := individualWith(number, given, family)
	draft := createDraft(t, s, token, "individual", "full", profile)
	submitRec := submitDraft(t, s, token, draft.Reference, 1, "")
	assertStatus(t, submitRec, http.StatusOK)
	if state := decodeApp(t, submitRec).State; state != StateSubmitted {
		t.Fatalf("submitted state = %q, want submitted", state)
	}
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), approveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.Taxpayer == nil || app.Party == "" {
		t.Fatalf("approved member missing taxpayer: %+v", app)
	}
	return app
}

func r13aEvent(t *testing.T, s *testServer, correlation string) r13aEventRow {
	t.Helper()
	var row r13aEventRow
	err := s.store.QueryRow(t.Context(),
		`SELECT id, action, outcome, actor, office, channel, purpose, target, target_kind,
		        reason, correlation_reference
		 FROM history_record
		 WHERE correlation_reference = $1 AND action IN ('protected_read', 'refusal')
		 ORDER BY id LIMIT 1`, correlation,
	).Scan(&row.id, &row.action, &row.outcome, &row.actor, &row.office, &row.channel,
		&row.purpose, &row.target, &row.kind, &row.reason, &row.corr)
	if err != nil {
		t.Fatalf("read event for correlation %q: %v", correlation, err)
	}
	return row
}

func r13aAssertEvent(t *testing.T, s *testServer, correlation string, want r13aWant) r13aEventRow {
	t.Helper()
	row := r13aEvent(t, s, correlation)
	if row.action != want.action || row.outcome != want.outcome || row.actor != want.actor ||
		row.office != want.office || row.channel != want.channel || row.purpose != want.purpose ||
		row.kind != want.targetKind || row.reason != want.reason || row.corr != correlation {
		t.Fatalf("event row = %+v, want %+v", row, want)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record
		 WHERE request_id = $1 AND action = $2 AND outcome = $3 AND actor = $4 AND office = $5
		   AND channel = $6 AND purpose = $7 AND target_kind = $8 AND reason = $9`,
		correlation, want.action, want.outcome, want.actor, want.office, want.channel,
		want.purpose, want.targetKind, want.reason); got != 1 {
		t.Fatalf("audit_record rows for %q = %d, want 1", correlation, got)
	}
	return row
}

func r13aRowText(t *testing.T, s *testServer, id int64) string {
	t.Helper()
	return scalarString(t, s.store, `SELECT row_to_json(h)::text FROM history_record h WHERE id = $1`, id)
}

func r13aAssertNoText(t *testing.T, text string, forbidden ...string) {
	t.Helper()
	for _, value := range forbidden {
		if value == "" {
			continue
		}
		if strings.Contains(text, value) {
			t.Fatalf("audit event contains sensitive value %q: %s", value, text)
		}
	}
}

func r13aAssertPair(t *testing.T, s *testServer, okID, deniedID int64, okReq, deniedReq string) {
	t.Helper()
	if okID == deniedID {
		t.Fatal("permitted and denied events collapsed into one row")
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record
		 WHERE correlation_reference IN ($1, $2) AND action IN ('protected_read', 'refusal')`,
		okReq, deniedReq); got != 2 {
		t.Fatalf("event rows for pair = %d, want 2", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(DISTINCT outcome) FROM history_record
		 WHERE correlation_reference IN ($1, $2) AND action IN ('protected_read', 'refusal')`,
		okReq, deniedReq); got != 2 {
		t.Fatalf("distinct outcomes for pair = %d, want 2", got)
	}
}

func r13aAssertAuditCount(t *testing.T, s *testServer, correlation string, want int64) {
	t.Helper()
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE request_id = $1`, correlation); got != want {
		t.Fatalf("audit_record rows for %q = %d, want %d", correlation, got, want)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE correlation_reference = $1 AND action IN ('protected_read', 'refusal')`,
		correlation); got != want {
		t.Fatalf("history event rows for %q = %d, want %d", correlation, got, want)
	}
}

func TestR13aCase1Reads(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	permitted := r13aMember(t, s, tokenOwner, "000000002", "Ada", "Lovelace")
	forbidden := r13aMember(t, s, tokenOther, "000000009", "Grace", "Hopper")
	checkerB := auth.Principal{
		ID:      domain.PrincipalID("principal-checker-b"),
		Roles:   []auth.Role{auth.RoleChecker},
		Office:  auth.Office("B"),
		Offices: []auth.Office{"B"},
	}
	makerA := auth.Principal{
		ID:      domain.PrincipalID("principal-maker-a"),
		Roles:   []auth.Role{auth.RoleMaker},
		Office:  auth.Office("A"),
		Offices: []auth.Office{"A"},
	}
	forbiddenValues := []string{
		forbidden.Taxpayer.TIN, forbidden.Party, forbidden.TaxpayerRef,
		"Grace", "Hopper", "000000009",
	}

	// Detail read: permitted taxpayer detail vs denied lookup of another taxpayer.
	view, err := s.svc.LookupByTIN(t.Context(), checkerAPrincipal, "r13a-detail-ok", permitted.Taxpayer.TIN)
	if err != nil {
		t.Fatalf("permitted detail read: %v", err)
	}
	if view.Taxpayer.TIN != permitted.Taxpayer.TIN {
		t.Fatalf("detail read returned %+v", view)
	}
	detailOK := r13aAssertEvent(t, s, "r13a-detail-ok", r13aWant{
		action: "protected_read", outcome: "success", actor: "principal-checker-a",
		office: "A", channel: "staff", purpose: "read_detail",
		targetKind: "taxpayer-lookup", reason: "taxpayer_lookup",
	})
	if _, err := s.svc.LookupByTIN(t.Context(), checkerB, "r13a-detail-denied", forbidden.Taxpayer.TIN); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("forbidden detail lookup error = %v, want not found", err)
	}
	detailDenied := r13aAssertEvent(t, s, "r13a-detail-denied", r13aWant{
		action: "refusal", outcome: "denied", actor: "principal-checker-b",
		office: "B", channel: "staff", purpose: "read_detail",
		targetKind: "taxpayer-lookup", reason: "not_found",
	})
	r13aAssertPair(t, s, detailOK.id, detailDenied.id, "r13a-detail-ok", "r13a-detail-denied")
	r13aAssertNoText(t, r13aRowText(t, s, detailOK.id), forbiddenValues...)
	r13aAssertNoText(t, r13aRowText(t, s, detailDenied.id), forbiddenValues...)

	// Search read: review queue search with query text that must never be stored.
	searchRec := r13aRequest(t, s, tokenCheckerA, http.MethodGet,
		"/api/v1/registrations/review-queue?q=SearchSecretXYZ", "", "r13a-search-ok")
	assertStatus(t, searchRec, http.StatusOK)
	searchOK := r13aAssertEvent(t, s, "r13a-search-ok", r13aWant{
		action: "protected_read", outcome: "success", actor: "principal-checker-a",
		office: "A", channel: "staff", purpose: "read_search",
		targetKind: "review-queue", reason: "review_queue_read",
	})
	if _, err := s.svc.ReviewQueue(t.Context(), makerA, "r13a-search-denied"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("forbidden search error = %v, want forbidden", err)
	}
	searchDenied := r13aAssertEvent(t, s, "r13a-search-denied", r13aWant{
		action: "refusal", outcome: "denied", actor: "principal-maker-a",
		office: "A", channel: "staff", purpose: "read_search",
		targetKind: "review-queue", reason: "forbidden",
	})
	r13aAssertPair(t, s, searchOK.id, searchDenied.id, "r13a-search-ok", "r13a-search-denied")
	r13aAssertNoText(t, r13aRowText(t, s, searchOK.id), append(forbiddenValues, "SearchSecretXYZ")...)
	r13aAssertNoText(t, r13aRowText(t, s, searchDenied.id), append(forbiddenValues, "SearchSecretXYZ")...)

	// History read: permitted status/history read vs denied read of another taxpayer.
	if _, err := s.svc.TaxpayerStatusAsOf(t.Context(), checkerAPrincipal, "r13a-history-ok", permitted.Taxpayer.TIN, ""); err != nil {
		t.Fatalf("permitted history read: %v", err)
	}
	historyOK := r13aAssertEvent(t, s, "r13a-history-ok", r13aWant{
		action: "protected_read", outcome: "success", actor: "principal-checker-a",
		office: "A", channel: "staff", purpose: "read_history",
		targetKind: "taxpayer-status", reason: "taxpayer_status_read",
	})
	if _, err := s.svc.TaxpayerStatusAsOf(t.Context(), checkerB, "r13a-history-denied", forbidden.Taxpayer.TIN, ""); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("forbidden history read error = %v, want not found", err)
	}
	historyDenied := r13aAssertEvent(t, s, "r13a-history-denied", r13aWant{
		action: "refusal", outcome: "denied", actor: "principal-checker-b",
		office: "B", channel: "staff", purpose: "read_history",
		targetKind: "taxpayer-status", reason: "not_found",
	})
	r13aAssertPair(t, s, historyOK.id, historyDenied.id, "r13a-history-ok", "r13a-history-denied")
	r13aAssertNoText(t, r13aRowText(t, s, historyOK.id), forbiddenValues...)
	r13aAssertNoText(t, r13aRowText(t, s, historyDenied.id), forbiddenValues...)

	// Recipient read: permitted enquiry and denied enquiry must not store the
	// taxpayer identifier, pass identifier or recipient identifier.
	recipientRec := r13aRequest(t, s, tokenService, http.MethodGet,
		"/api/v1/trader-enquiries/single_window/"+permitted.Taxpayer.TIN, "", "r13a-recipient-ok")
	assertStatus(t, recipientRec, http.StatusOK)
	recipientOK := r13aAssertEvent(t, s, "r13a-recipient-ok", r13aWant{
		action: "protected_read", outcome: "success", actor: "principal-service",
		office: "A", channel: "service", purpose: "read_recipient",
		targetKind: "trader-enquiry", reason: "trader_enquiry_read",
	})
	if _, err := s.svc.TraderEnquiry(t.Context(), auth.Principal{}, "r13a-recipient-denied",
		EnquiryRecipientCustoms, forbidden.Taxpayer.TIN); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("denied recipient read error = %v, want forbidden", err)
	}
	recipientDenied := r13aAssertEvent(t, s, "r13a-recipient-denied", r13aWant{
		action: "refusal", outcome: "denied", actor: "",
		office: "unassigned", channel: "none", purpose: "read_recipient",
		targetKind: "trader-enquiry", reason: "forbidden",
	})
	r13aAssertPair(t, s, recipientOK.id, recipientDenied.id, "r13a-recipient-ok", "r13a-recipient-denied")
	recipientSensitive := make([]string, 0, len(forbiddenValues)+3)
	recipientSensitive = append(recipientSensitive, forbiddenValues...)
	recipientSensitive = append(recipientSensitive, permitted.Taxpayer.TIN, "single_window", "customs")
	r13aAssertNoText(t, r13aRowText(t, s, recipientOK.id), recipientSensitive...)
	r13aAssertNoText(t, r13aRowText(t, s, recipientDenied.id), recipientSensitive...)
}

func TestR13aCase2Reads(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		table   string
		path    func(Application) string
		token   string
		request string
	}{
		{
			name: "detail_audit", table: "audit_record",
			path:  func(app Application) string { return "/api/v1/taxpayers/" + app.Taxpayer.TIN },
			token: tokenCheckerA, request: "r13a-unavailable-detail",
		},
		{
			name: "search_history", table: "history_record",
			path:  func(Application) string { return "/api/v1/registrations/review-queue" },
			token: tokenCheckerA, request: "r13a-unavailable-search",
		},
		{
			name: "history_audit", table: "audit_record",
			path:  func(app Application) string { return "/api/v1/taxpayers/" + app.Taxpayer.TIN + "/status" },
			token: tokenCheckerA, request: "r13a-unavailable-history",
		},
		{
			name: "recipient_history", table: "history_record",
			path: func(app Application) string {
				return "/api/v1/trader-enquiries/single_window/" + app.Taxpayer.TIN
			},
			token: tokenService, request: "r13a-unavailable-recipient",
		},
	}
	for index, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			member := r13aMember(t, s, tokenOwner, "000000002", "Ada", "Lovelace")
			installR7bTriggerFailure(t, s, fmt.Sprintf("fail_r13a_read_audit_%d", index),
				tc.table, "protected_read")

			rec := r13aRequest(t, s, tc.token, http.MethodGet, tc.path(member), "", tc.request)
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500; body=%s", rec.Code, rec.Body.String())
			}
			problem := decodeProblem(t, rec)
			if problem.Status != http.StatusInternalServerError || problem.Detail != "internal server error" ||
				problem.Errors != nil {
				t.Fatalf("problem = %+v, want safe internal error", problem)
			}
			body := rec.Body.String()
			r13aAssertNoText(t, body, member.Taxpayer.TIN, member.Party, member.TaxpayerRef,
				"Ada", "Lovelace", "000000002", "BANKREF12345")
			r13aAssertAuditCount(t, s, tc.request, 0)
		})
	}
}

func r13aBusinessSnapshot(t *testing.T, s *testServer, reference string) string {
	t.Helper()
	return scalarString(t, s.store,
		`SELECT jsonb_build_object(
		   'applications', (SELECT count(*) FROM party_application),
		   'versions', (SELECT count(*) FROM party_application_version),
		   'contributors', (SELECT count(*) FROM party_application_contributor),
		   'decisions', (SELECT count(*) FROM registration_decision),
		   'parties', (SELECT count(*) FROM party),
		   'taxpayers', (SELECT count(*) FROM taxpayer),
		   'identities', (SELECT count(*) FROM identity_record),
		   'business_history', (SELECT count(*) FROM history_record
		                        WHERE action NOT IN ('protected_read', 'refusal')),
		   'state', (SELECT state FROM party_application WHERE reference = $1),
		   'revision', (SELECT revision FROM party_application WHERE reference = $1)
		 )::text`, reference)
}

func TestR13aCase2Writes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		failTable string
		status    int
		recorded  int64
		requestID string
	}{
		{name: "audit_ok", status: http.StatusForbidden, recorded: 1, requestID: "r13a-denied-write-ok"},
		{name: "audit_fail", failTable: "audit_record", status: http.StatusInternalServerError, recorded: 0, requestID: "r13a-denied-write-audit-fail"},
		{name: "history_fail", failTable: "history_record", status: http.StatusInternalServerError, recorded: 0, requestID: "r13a-denied-write-history-fail"},
	}
	for index, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			reference := completeSubmittedIndividual(t, s)
			before := r13aBusinessSnapshot(t, s, reference)
			if tc.failTable != "" {
				installR7bTriggerFailure(t, s, fmt.Sprintf("fail_r13a_write_%d", index),
					tc.failTable, "refusal")
			}
			rec := r13aRequest(t, s, tokenOwner, http.MethodPost, approvePath(reference),
				approveBody(t, 1), tc.requestID)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tc.status, rec.Body.String())
			}
			if after := r13aBusinessSnapshot(t, s, reference); after != before {
				t.Fatalf("denied write changed business state\nbefore=%s\nafter=%s", before, after)
			}
			r13aAssertAuditCount(t, s, tc.requestID, tc.recorded)
			if tc.recorded == 1 {
				row := r13aAssertEvent(t, s, tc.requestID, r13aWant{
					action: "refusal", outcome: "failed", actor: "principal-owner",
					office: "A", channel: "self_service", purpose: "registration_decision",
					targetKind: "registration-application", reason: "forbidden",
				})
				r13aAssertNoText(t, r13aRowText(t, s, row.id), "Ada", "Lovelace", "000000002")
			}
		})
	}
}
