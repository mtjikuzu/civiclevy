package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

// ownerClosureView is one owner declaration and the plain-language blockers
// the closure-requests route returns.
type ownerClosureView struct {
	Reference     string   `json:"reference"`
	Channel       string   `json:"channel"`
	Ground        string   `json:"ground"`
	EventDate     string   `json:"event_date"`
	DecisionState string   `json:"decision_state"`
	Blockers      []string `json:"blockers"`
}

// closureRequestView is the taxpayer status request returned by the status
// routes, including its closure review and ground verification state.
type closureRequestView struct {
	ReviewState         string   `json:"review_state"`
	ReviewRevision      int      `json:"review_revision"`
	ReviewReason        string   `json:"review_reason"`
	Channel             string   `json:"channel"`
	Reference           string   `json:"reference"`
	Taxpayer            string   `json:"taxpayer"`
	TargetRevision      int      `json:"target_revision"`
	PreviousState       string   `json:"previous_state"`
	ProposedState       string   `json:"proposed_state"`
	Reason              string   `json:"reason"`
	SupportingReference string   `json:"supporting_reference"`
	EventDate           string   `json:"event_date"`
	Maker               string   `json:"maker"`
	DecisionState       string   `json:"decision_state"`
	DecidedBy           string   `json:"decided_by"`
	DecisionReason      string   `json:"decision_reason"`
	EffectiveDate       string   `json:"effective_date"`
	VerificationState   string   `json:"verification_state"`
	MissingProofs       []string `json:"missing_proofs"`
	TerminalOutcome     string   `json:"terminal_outcome"`
}

// taxpayerStatusResult is the parent status view returned by a decision or a
// status read.
type taxpayerStatusResult struct {
	Taxpayer          string                `json:"taxpayer"`
	TIN               string                `json:"tin"`
	Status            string                `json:"status"`
	Revision          int                   `json:"revision"`
	Date              string                `json:"date"`
	EffectiveDate     string                `json:"effective_date"`
	Request           *closureRequestView   `json:"request"`
	StatusRequests    []closureRequestView  `json:"status_requests"`
	Archived          bool                  `json:"archived"`
	ArchivedAt        string                `json:"archived_at"`
	TerminalEventDate string                `json:"terminal_event_date"`
	TerminalOutcome   string                `json:"terminal_outcome"`
	ClosureReason     string                `json:"closure_reason"`
	ClosureEvidence   string                `json:"closure_evidence"`
	ClosureRequest    string                `json:"closure_request"`
	RetentionYears    int                   `json:"retention_years"`
	RetentionUntil    string                `json:"retention_until"`
	ReadOnly          bool                  `json:"read_only"`
	Outstanding       []outstandingView     `json:"outstanding_requests"`
	Permissions       []effectivePermission `json:"effective_permissions"`
}

type outstandingView struct {
	Kind      string `json:"kind"`
	Reference string `json:"reference"`
	State     string `json:"state"`
}

type effectivePermission struct {
	Type           string `json:"type"`
	Registration   string `json:"registration"`
	EffectiveState string `json:"effective_state"`
	Allowed        bool   `json:"allowed"`
	Reason         string `json:"reason"`
}

type closureReviewView struct {
	ReviewState    string `json:"review_state"`
	ReviewRevision int    `json:"review_revision"`
	ReviewReason   string `json:"review_reason"`
}

type balanceSnapshotView struct {
	Registration    string `json:"registration"`
	TaxType         string `json:"tax_type"`
	Currency        string `json:"currency"`
	Cutoff          string `json:"cutoff"`
	SourceRevision  string `json:"source_revision"`
	Debit           string `json:"debit"`
	Credit          string `json:"credit"`
	ReservedCredit  string `json:"reserved_credit"`
	AvailableCredit string `json:"available_credit"`
	Amount          string `json:"amount"`
	Kind            string `json:"kind"`
	ReceivedAt      string `json:"received_at"`
}

type dueWorkStep struct {
	Stage     string `json:"stage"`
	Kind      string `json:"kind"`
	Target    string `json:"target"`
	Reference string `json:"reference"`
}

type dueWorkView struct {
	Date  string        `json:"date"`
	Day   string        `json:"day"`
	Order []dueWorkStep `json:"order"`
}

type groundVerificationView struct {
	Reference          string   `json:"reference"`
	CaseReference      string   `json:"case_reference"`
	Taxpayer           string   `json:"taxpayer"`
	TIN                string   `json:"tin"`
	Ground             string   `json:"ground"`
	Source             string   `json:"source"`
	Outcome            string   `json:"outcome"`
	EvidenceItems      []string `json:"evidence_items"`
	EvidenceReferences []string `json:"evidence_references"`
	MissingProofs      []string `json:"missing_proofs"`
	EventDate          string   `json:"event_date"`
	VerifiedBy         string   `json:"verified_by"`
}

// deregistrationJourneyState is the durable state each journey step checks:
// the taxpayer row, all status requests, the type registration, the active
// closure case's clearance, reservation and filing instructions, terminal
// events, the archive, identity reservations, posted balance evidence, and
// the owner's closure-requests view.
type deregistrationJourneyState struct {
	Taxpayer         string
	Requests         string
	Types            string
	Clearance        string
	Gates            string
	Reservation      string
	Filing           string
	TerminalEvents   int64
	Archive          string
	Identity         string
	Taxpayers        int64
	BalanceSnapshots int64
	OwnerClosures    string
}

func deregistrationJourneySnapshot(t *testing.T, a *app, fx approvedTaxpayer, taxpayerRef, caseRef, ownerToken string) deregistrationJourneyState {
	t.Helper()
	queries := map[string]func() string{
		"taxpayer": func() string {
			return readJSONString(t, a.store,
				`SELECT status || ':' || revision FROM taxpayer WHERE reference = $1`, taxpayerRef)
		},
		"requests": func() string {
			return readJSONString(t, a.store,
				`SELECT COALESCE(string_agg(decision_state || ':' || channel || ':' ||
				        review_state || '/' || review_revision || ':' || verification_state, ',' ORDER BY decision_state, reference), '')
				 FROM taxpayer_status_request WHERE taxpayer = $1`, taxpayerRef)
		},
		"types": func() string {
			return readJSONString(t, a.store,
				`SELECT COALESCE(string_agg(type || '=' || state || ':' ||
				        COALESCE(to_char(effective_end, 'YYYY-MM-DD'), ''), ',' ORDER BY type, reference), '')
				 FROM type_registration WHERE taxpayer = $1`, taxpayerRef)
		},
		"clearance": func() string {
			return readJSONString(t, a.store,
				`SELECT COALESCE((SELECT state || ':' || array_to_string(blocking_reasons, ',')
				 FROM deregistration_clearance WHERE case_ref = $1), '')`, caseRef)
		},
		"gates": func() string {
			return readJSONString(t, a.store,
				`SELECT COALESCE(string_agg(outcome || ':' || reason, ',' ORDER BY gate_kind), '')
				 FROM deregistration_clearance_gate WHERE case_ref = $1`, caseRef)
		},
		"reservation": func() string {
			return readJSONString(t, a.store,
				`SELECT COALESCE(string_agg(holder_kind, ',' ORDER BY holder_kind), '')
				 FROM registration_reservation WHERE taxpayer = $1`, taxpayerRef)
		},
		"filing": func() string {
			return readJSONString(t, a.store,
				`SELECT (SELECT count(*) FROM deregistration_filing_instruction WHERE taxpayer = $1 AND instruction = 'truncate')::text || ':' ||
				        (SELECT count(*) FROM deregistration_filing_instruction WHERE taxpayer = $1 AND instruction = 'restore')::text`, taxpayerRef)
		},
		"archive": func() string {
			return readJSONString(t, a.store,
				`SELECT CASE WHEN archived_at IS NULL THEN 'active'
				        ELSE 'archived:' || COALESCE(closure_request, '') || ':' || COALESCE(to_char(terminal_event_date, 'YYYY-MM-DD'), '') END
				 FROM taxpayer WHERE reference = $1`, taxpayerRef)
		},
		"identity": func() string {
			return readJSONString(t, a.store,
				`SELECT COALESCE(string_agg(i.state, ',' ORDER BY i.state), '') FROM identity_record i JOIN taxpayer t ON t.party = i.party WHERE t.reference = $1`, taxpayerRef)
		},
	}
	state := deregistrationJourneyState{
		Taxpayer:         queries["taxpayer"](),
		Requests:         queries["requests"](),
		Types:            queries["types"](),
		Clearance:        queries["clearance"](),
		Gates:            queries["gates"](),
		Reservation:      queries["reservation"](),
		Filing:           queries["filing"](),
		TerminalEvents:   readJSONCount(t, a.store, `SELECT count(*) FROM domain_events_outbox WHERE event_type IN ('io.civiclevy.registry.deregistration_notice', 'io.civiclevy.registry.deregistration_certificate') AND data->>'target' = $1`, caseRef),
		Archive:          queries["archive"](),
		Identity:         queries["identity"](),
		Taxpayers:        readJSONCount(t, a.store, `SELECT count(*) FROM taxpayer`),
		BalanceSnapshots: readJSONCount(t, a.store, `SELECT count(*) FROM registration_balance_snapshot WHERE registration = $1`, fx.VAT.Reference),
		OwnerClosures:    ownerClosureSummary(t, a, fx.TIN, ownerToken),
	}
	return state
}

func ownerClosureSummary(t *testing.T, a *app, tin, token string) string {
	t.Helper()
	resp := journeyCall(t, a, "owner closure summary", http.MethodGet, "/api/v1/taxpayers/"+tin+"/closure-requests", token, "")
	journeyStatus(t, "owner closure summary", resp, http.StatusOK)
	var views []ownerClosureView
	journeyDecode(t, "owner closure summary", resp, &views)
	items := make([]string, 0, len(views))
	for _, view := range views {
		items = append(items, view.DecisionState+":"+strings.Join(view.Blockers, "|"))
	}
	sort.Strings(items)
	return strings.Join(items, ",")
}

func requireJourneyEqual[T comparable](t *testing.T, label string, got, want T) {
	t.Helper()
	if got != want {
		t.Fatalf("%s = %v, want %v", label, got, want)
	}
}

func requireJourneyTrue(t *testing.T, label string, ok bool) {
	t.Helper()
	if !ok {
		t.Fatal(label)
	}
}

func journeyProblemBody(t *testing.T, step string, resp httpResult, wantStatus int) api.Problem {
	t.Helper()
	journeyProblem(t, step, resp, wantStatus)
	var problem api.Problem
	journeyDecode(t, step, resp, &problem)
	return problem
}

func requireJourneyIssue(t *testing.T, label string, problem api.Problem, pointer, reason string) api.FieldError {
	t.Helper()
	for _, issue := range problem.Errors {
		if issue.Pointer == pointer && issue.Reason == reason {
			return issue
		}
	}
	t.Fatalf("%s issues = %+v, want %s reason %s", label, problem.Errors, pointer, reason)
	return api.FieldError{}
}

func balanceSnapshotBody(t *testing.T, step string, a *app, revision string) string {
	t.Helper()
	return journeyBody(t, step, map[string]any{
		"currency": "example", "cutoff": a.clock.Now().UTC().Format(time.RFC3339Nano),
		"source_revision": revision, "debit": "0", "credit": "0", "reserved_credit": "0",
	})
}

func documentaryClosureEvidence(t *testing.T, reference, eventDate string) map[string]any {
	t.Helper()
	return map[string]any{
		"source":              "documentary_evidence",
		"evidence_items":      []string{"closure_evidence"},
		"evidence_references": []string{reference},
		"event_date":          eventDate,
	}
}

// TestDeregistrationJourneyThroughProductionRoutes follows J48 end to end
// over the production router: a maker opens officer deregistration with
// confirmed documentary evidence; approval is refused while dated balance
// evidence is missing; the daily run rechecks clearance; Accounting posts the
// snapshot; the case is returned, held and resubmitted; an independent checker
// approves it into the read-only archive with one notice and one certificate
// queued and the TIN reserved. The test then proves a re-registration with the
// same identity is held without leaking the closed record and cannot be
// approved, and that a fresh registration receives a different TIN.
func TestDeregistrationJourneyThroughProductionRoutes(t *testing.T) {
	t.Parallel()
	a := startApp(t, newTestDatabase(t, "deregjourney").url)
	fx := registerTaxpayerWithVAT(t, a, registrationSetup{})
	taxpayerRef := readJSONString(t, a.store, `SELECT reference FROM taxpayer WHERE tin = $1`, fx.TIN)
	today := a.clock.Now().UTC().Format(time.DateOnly)
	tomorrow := a.clock.Now().AddDate(0, 0, 1).Format(time.DateOnly)
	retentionUntil := a.clock.Now().AddDate(10, 0, 0).Format(time.DateOnly)
	base := deregistrationJourneyState{
		Taxpayer: "active:1", Types: "vat=active:", Filing: "0:0",
		Archive: "active", Identity: "active", Taxpayers: 1,
	}
	var caseRef string
	snapshot := func(t *testing.T) deregistrationJourneyState {
		t.Helper()
		return deregistrationJourneySnapshot(t, a, fx, taxpayerRef, caseRef, testTokenApplicant1)
	}
	proposeBody := func(t *testing.T, eventDate string, verified bool) string {
		t.Helper()
		body := map[string]any{
			"revision": 1, "proposed_state": "deregistered",
			"reason": "cessation confirmed", "supporting_reference": "CESS-481",
			"event_date": eventDate,
		}
		if verified {
			body["verification"] = documentaryClosureEvidence(t, "CESS-481", eventDate)
		}
		return journeyBody(t, "propose deregistration", body)
	}
	decision := func(t *testing.T, token, action, reason string) httpResult {
		t.Helper()
		return journeyCall(t, a, action+" deregistration", http.MethodPost,
			"/api/v1/taxpayers/"+fx.TIN+"/status-requests/"+caseRef+"/"+action,
			token, journeyBody(t, action+" deregistration", map[string]any{"revision": 1, "reason": reason}))
	}
	pending := deregistrationJourneyState{
		Taxpayer:    "active:1",
		Requests:    "pending:staff:pending/1:confirmed",
		Types:       "vat=active:",
		Clearance:   "blocked:balances:balance_unavailable",
		Gates:       "failed:balance_unavailable,passed:no_open_cases,passed:no_outstanding_returns",
		Reservation: "closure", Filing: "1:0", Archive: "active", Identity: "active", Taxpayers: 1,
	}
	cleared := pending
	cleared.Clearance = "cleared:"
	cleared.Gates = "passed:zero_balance,passed:no_open_cases,passed:no_outstanding_returns"

	steps := []struct {
		name string
		act  func(t *testing.T)
		want func() deregistrationJourneyState
	}{
		{"a future-dated deregistration proposal is refused naming the date", func(t *testing.T) {
			t.Helper()
			resp := journeyCall(t, a, "propose future deregistration", http.MethodPost,
				"/api/v1/taxpayers/"+fx.TIN+"/status-requests", testTokenMakerA, proposeBody(t, tomorrow, true))
			problem := journeyProblemBody(t, "propose future deregistration", resp, http.StatusUnprocessableEntity)
			requireJourneyIssue(t, "future deregistration", problem, "/event_date", "future_date")
		}, func() deregistrationJourneyState { return base }},
		{"a maker opens deregistration with confirmed closure evidence", func(t *testing.T) {
			t.Helper()
			resp := journeyCall(t, a, "propose deregistration", http.MethodPost,
				"/api/v1/taxpayers/"+fx.TIN+"/status-requests", testTokenMakerA, proposeBody(t, today, true))
			journeyStatus(t, "propose deregistration", resp, http.StatusOK)
			var request closureRequestView
			journeyDecode(t, "propose deregistration", resp, &request)
			caseRef = request.Reference
			requireJourneyEqual(t, "proposed reference", caseRef != "", true)
			requireJourneyEqual(t, "proposed channel", request.Channel, "staff")
			requireJourneyEqual(t, "proposed state", request.ProposedState+">"+request.PreviousState, "deregistered>active")
			requireJourneyEqual(t, "proposed maker", request.Maker, "principal-maker-a")
			requireJourneyEqual(t, "proposed decision", request.DecisionState, "pending")
			requireJourneyEqual(t, "proposed review", fmt.Sprintf("%s/%d", request.ReviewState, request.ReviewRevision), "pending/1")
			requireJourneyEqual(t, "proposed verification", request.VerificationState, "confirmed")
			requireJourneyEqual(t, "proposed evidence", request.SupportingReference, "CESS-481")
			requireJourneyEqual(t, "proposed event date", request.EventDate, today)
			requireJourneyEqual(t, "proposed proof gaps", len(request.MissingProofs), 0)
		}, func() deregistrationJourneyState { return pending }},
		{"approval is refused while balance evidence is missing", func(t *testing.T) {
			t.Helper()
			resp := decision(t, testTokenCheckerA, "approve", "closure review")
			problem := journeyProblemBody(t, "approve without balance", resp, http.StatusConflict)
			issue := requireJourneyIssue(t, "approve without balance", problem, "/clearance", "clearance_blocked")
			requireJourneyEqual(t, "blocked gate", issue.Detail, "balances:balance_unavailable")
		}, func() deregistrationJourneyState { return pending }},
		{"a second closure proposal is refused while the first is pending", func(t *testing.T) {
			t.Helper()
			body := journeyBody(t, "duplicate closure", map[string]any{"ground": "closure", "event_date": today})
			resp := journeyCall(t, a, "duplicate closure", http.MethodPost,
				"/api/v1/taxpayers/"+fx.TIN+"/closure-requests", testTokenApplicant1, body)
			journeyConflict(t, "duplicate closure", resp, "/request", "closure_already_pending")
		}, func() deregistrationJourneyState { return pending }},
		{"the daily run rechecks clearance and skips the pending taxpayer for dormancy", func(t *testing.T) {
			t.Helper()
			resp := journeyCall(t, a, "daily recheck blocked", http.MethodPost, "/api/v1/due-work", testTokenService, "{}")
			journeyStatus(t, "daily recheck blocked", resp, http.StatusOK)
			var result dueWorkView
			journeyDecode(t, "daily recheck blocked", resp, &result)
			requireJourneyEqual(t, "daily recheck date", result.Date, today)
			requireJourneyEqual(t, "daily recheck order", len(result.Order), 1)
			requireJourneyEqual(t, "daily recheck stage", result.Order[0].Stage+":"+result.Order[0].Kind, "recheck_deregistration_clearance:deregistration_clearance_recheck")
			requireJourneyEqual(t, "daily recheck target", result.Order[0].Target+":"+result.Order[0].Reference, caseRef+":"+taxpayerRef)
		}, func() deregistrationJourneyState { return pending }},
		{"Accounting posts dated zero balance evidence", func(t *testing.T) {
			t.Helper()
			path := "/api/v1/registrations/" + fx.VAT.Reference + "/balance-snapshots"
			resp := journeyCall(t, a, "post balance snapshot", http.MethodPost, path, testTokenService,
				balanceSnapshotBody(t, "post balance snapshot", a, "dereg-481-balance"))
			journeyStatus(t, "post balance snapshot", resp, http.StatusOK)
			var snapshot balanceSnapshotView
			journeyDecode(t, "post balance snapshot", resp, &snapshot)
			requireJourneyEqual(t, "snapshot registration", snapshot.Registration+":"+snapshot.TaxType, fx.VAT.Reference+":vat")
			requireJourneyEqual(t, "snapshot currency", snapshot.Currency, "example")
			requireJourneyEqual(t, "snapshot source", snapshot.SourceRevision, "dereg-481-balance")
			requireJourneyEqual(t, "snapshot totals", snapshot.Amount+":"+snapshot.Kind+":"+snapshot.AvailableCredit, "0.00:none:0.00")
			requireJourneyEqual(t, "snapshot cutoff", snapshot.Cutoff, testInstant.Format(time.RFC3339))
		}, func() deregistrationJourneyState {
			state := pending
			state.BalanceSnapshots = 1
			return state
		}},
		{"the daily run clears all three gates", func(t *testing.T) {
			t.Helper()
			resp := journeyCall(t, a, "daily recheck cleared", http.MethodPost, "/api/v1/due-work", testTokenService, "{}")
			journeyStatus(t, "daily recheck cleared", resp, http.StatusOK)
			var result dueWorkView
			journeyDecode(t, "daily recheck cleared", resp, &result)
			requireJourneyEqual(t, "daily recheck order", len(result.Order), 1)
			requireJourneyEqual(t, "daily recheck target", result.Order[0].Target, caseRef)
		}, func() deregistrationJourneyState {
			state := cleared
			state.BalanceSnapshots = 1
			return state
		}},
		{"an independent checker sends the case back with a reason", func(t *testing.T) {
			t.Helper()
			body := journeyBody(t, "send back", map[string]any{"revision": 1, "reason": "Please confirm cessation date"})
			resp := journeyCall(t, a, "send back", http.MethodPost,
				"/api/v1/taxpayers/"+fx.TIN+"/status-requests/"+caseRef+"/send-back", testTokenCheckerA, body)
			journeyStatus(t, "send back", resp, http.StatusOK)
			var review closureReviewView
			journeyDecode(t, "send back", resp, &review)
			requireJourneyEqual(t, "returned review", fmt.Sprintf("%s/%d", review.ReviewState, review.ReviewRevision), "returned/2")
			requireJourneyEqual(t, "returned reason", review.ReviewReason, "Please confirm cessation date")
		}, func() deregistrationJourneyState {
			state := cleared
			state.BalanceSnapshots = 1
			state.Requests = "pending:staff:returned/2:confirmed"
			return state
		}},
		{"approval is refused while the case is returned", func(t *testing.T) {
			t.Helper()
			journeyConflict(t, "approve returned", decision(t, testTokenCheckerA, "approve", "closure review"), "/review_state", "closure_paused")
		}, func() deregistrationJourneyState {
			state := cleared
			state.BalanceSnapshots = 1
			state.Requests = "pending:staff:returned/2:confirmed"
			return state
		}},
		{"the maker holds the case for the applicant", func(t *testing.T) {
			t.Helper()
			body := journeyBody(t, "hold", map[string]any{"revision": 2, "reason": "Awaiting applicant"})
			resp := journeyCall(t, a, "hold", http.MethodPost,
				"/api/v1/taxpayers/"+fx.TIN+"/status-requests/"+caseRef+"/hold", testTokenMakerA, body)
			journeyStatus(t, "hold", resp, http.StatusOK)
			var review closureReviewView
			journeyDecode(t, "hold", resp, &review)
			requireJourneyEqual(t, "held review", fmt.Sprintf("%s/%d", review.ReviewState, review.ReviewRevision), "held/3")
			requireJourneyEqual(t, "held reason", review.ReviewReason, "Awaiting applicant")
		}, func() deregistrationJourneyState {
			state := cleared
			state.BalanceSnapshots = 1
			state.Requests = "pending:staff:held/3:confirmed"
			return state
		}},
		{"approval is refused while the case is held", func(t *testing.T) {
			t.Helper()
			journeyConflict(t, "approve held", decision(t, testTokenCheckerA, "approve", "closure review"), "/review_state", "closure_paused")
		}, func() deregistrationJourneyState {
			state := cleared
			state.BalanceSnapshots = 1
			state.Requests = "pending:staff:held/3:confirmed"
			return state
		}},
		{"the maker resubmits and clearance is rechecked immediately", func(t *testing.T) {
			t.Helper()
			resp := journeyCall(t, a, "resubmit", http.MethodPost,
				"/api/v1/taxpayers/"+fx.TIN+"/status-requests/"+caseRef+"/resubmit", testTokenMakerA,
				journeyBody(t, "resubmit", map[string]any{"revision": 3}))
			journeyStatus(t, "resubmit", resp, http.StatusOK)
			var review closureReviewView
			journeyDecode(t, "resubmit", resp, &review)
			requireJourneyEqual(t, "resubmitted review", fmt.Sprintf("%s/%d", review.ReviewState, review.ReviewRevision), "pending/4")
			requireJourneyEqual(t, "resubmitted reason", review.ReviewReason, "")
		}, func() deregistrationJourneyState {
			state := cleared
			state.BalanceSnapshots = 1
			state.Requests = "pending:staff:pending/4:confirmed"
			return state
		}},
		{"the proposing maker cannot approve and a stale revision is refused", func(t *testing.T) {
			t.Helper()
			journeyProblem(t, "maker approve", decision(t, testTokenMakerA, "approve", "self approval"), http.StatusForbidden)
			stale := journeyCall(t, a, "stale approve", http.MethodPost,
				"/api/v1/taxpayers/"+fx.TIN+"/status-requests/"+caseRef+"/approve", testTokenCheckerA,
				journeyBody(t, "stale approve", map[string]any{"revision": 9, "reason": "closure review"}))
			journeyConflict(t, "stale approve", stale, "/revision", "stale_revision")
		}, func() deregistrationJourneyState {
			state := cleared
			state.BalanceSnapshots = 1
			state.Requests = "pending:staff:pending/4:confirmed"
			return state
		}},
		{"a checker decision needs a non-blank reason", func(t *testing.T) {
			t.Helper()
			resp := journeyCall(t, a, "blank approval reason", http.MethodPost,
				"/api/v1/taxpayers/"+fx.TIN+"/status-requests/"+caseRef+"/approve", testTokenCheckerA,
				journeyBody(t, "blank approval reason", map[string]any{"revision": 1, "reason": " "}))
			problem := journeyProblemBody(t, "blank approval reason", resp, http.StatusUnprocessableEntity)
			requireJourneyIssue(t, "blank approval reason", problem, "/reason", "blank")
		}, func() deregistrationJourneyState {
			state := cleared
			state.BalanceSnapshots = 1
			state.Requests = "pending:staff:pending/4:confirmed"
			return state
		}},
		{"an independent checker approves the deregistration into archive", func(t *testing.T) {
			t.Helper()
			resp := decision(t, testTokenCheckerA, "approve", "closure review")
			journeyStatus(t, "approve deregistration", resp, http.StatusOK)
			var view taxpayerStatusResult
			journeyDecode(t, "approve deregistration", resp, &view)
			requireJourneyEqual(t, "approved status", view.Status, "deregistered")
			requireJourneyEqual(t, "archived flag", view.Archived, true)
			requireJourneyEqual(t, "archived at", view.ArchivedAt != "", true)
			requireJourneyEqual(t, "effective date", view.EffectiveDate, today)
			requireJourneyEqual(t, "terminal event date", view.TerminalEventDate, today)
			requireJourneyEqual(t, "terminal outcome", view.TerminalOutcome, "closure")
			requireJourneyEqual(t, "closure reason", view.ClosureReason, "closure review")
			requireJourneyEqual(t, "closure evidence", view.ClosureEvidence, "CESS-481")
			requireJourneyEqual(t, "closure request", view.ClosureRequest, caseRef)
			requireJourneyEqual(t, "retention", view.RetentionYears, 10)
			requireJourneyEqual(t, "retention until", view.RetentionUntil, retentionUntil)
			requireJourneyEqual(t, "read only", view.ReadOnly, true)
			requireJourneyTrue(t, "approved view has request", view.Request != nil)
			requireJourneyEqual(t, "approved decision", view.Request.DecisionState+":"+view.Request.DecidedBy+":"+view.Request.DecisionReason, "approved:principal-checker-a:closure review")
			requireJourneyEqual(t, "approved response permissions", len(view.Permissions), 0)
		}, func() deregistrationJourneyState {
			state := cleared
			state.BalanceSnapshots = 1
			state.Taxpayer = "deregistered:1"
			state.Requests = "approved:staff:pending/4:confirmed"
			state.Types = "vat=closed:" + today
			state.Reservation = ""
			state.TerminalEvents = 2
			state.Archive = "archived:" + caseRef + ":" + today
			state.Identity = "archived"
			return state
		}},
		{"the public validity answer reports the deregistration", func(t *testing.T) {
			t.Helper()
			resp := journeyCall(t, a, "public validity", http.MethodGet, "/api/v1/public/validity?number="+fx.TIN, "", "")
			journeyStatus(t, "public validity", resp, http.StatusOK)
			var answer struct {
				Valid  bool   `json:"valid"`
				Status string `json:"status"`
			}
			journeyDecode(t, "public validity", resp, &answer)
			requireJourneyEqual(t, "public validity", answer.Valid, false)
			requireJourneyEqual(t, "public status", answer.Status, "deregistered")
		}, func() deregistrationJourneyState {
			state := cleared
			state.BalanceSnapshots = 1
			state.Taxpayer = "deregistered:1"
			state.Requests = "approved:staff:pending/4:confirmed"
			state.Types = "vat=closed:" + today
			state.Reservation = ""
			state.TerminalEvents = 2
			state.Archive = "archived:" + caseRef + ":" + today
			state.Identity = "archived"
			return state
		}},
		{"a terminal taxpayer cannot be reactivated or amended", func(t *testing.T) {
			t.Helper()
			propose := journeyCall(t, a, "reactivate terminal", http.MethodPost,
				"/api/v1/taxpayers/"+fx.TIN+"/status-requests", testTokenMakerA,
				journeyBody(t, "reactivate terminal", map[string]any{
					"revision": 1, "proposed_state": "active", "reason": "reactivate",
					"supporting_reference": "CURE-481", "event_date": today,
				}))
			journeyConflict(t, "reactivate terminal", propose, "/proposed_state", "taxpayer_status_refused")
			body, err := draftBody("individual", "profile_amendment", validIndividualProfile())
			if err != nil {
				t.Fatalf("encode reactivation draft: %v", err)
			}
			amendment := journeyCall(t, a, "amend terminal", http.MethodPost,
				"/api/v1/parties/drafts", testTokenApplicant1, body)
			journeyConflict(t, "amend terminal", amendment, "/taxpayer", "taxpayer_not_active")
		}, func() deregistrationJourneyState {
			state := cleared
			state.BalanceSnapshots = 1
			state.Taxpayer = "deregistered:1"
			state.Requests = "approved:staff:pending/4:confirmed"
			state.Types = "vat=closed:" + today
			state.Reservation = ""
			state.TerminalEvents = 2
			state.Archive = "archived:" + caseRef + ":" + today
			state.Identity = "archived"
			return state
		}},
		{"re-registering the closed identity is held without leaking the old record", func(t *testing.T) {
			t.Helper()
			body, err := draftBody("individual", "full", validIndividualProfile())
			if err != nil {
				t.Fatalf("encode duplicate registration: %v", err)
			}
			created := journeyCall(t, a, "duplicate identity draft", http.MethodPost, "/api/v1/parties/drafts", testTokenApplicant2, body)
			journeyStatus(t, "duplicate identity draft", created, http.StatusCreated)
			var draft draftResponse
			journeyDecode(t, "duplicate identity draft", created, &draft)
			submitted := journeyCall(t, a, "duplicate identity submit", http.MethodPost,
				"/api/v1/registrations/"+draft.Reference+"/submit", testTokenApplicant2,
				journeyBody(t, "duplicate identity submit", map[string]any{"revision": 1}))
			journeyStatus(t, "duplicate identity submit", submitted, http.StatusOK)
			var held struct {
				State             string             `json:"state"`
				Holds             []string           `json:"holds"`
				Taxpayer          *taxpayerSummary   `json:"taxpayer"`
				Candidates        []json.RawMessage  `json:"candidates"`
				TypeRegistrations []typeRegistration `json:"type_registrations"`
			}
			journeyDecode(t, "duplicate identity submit", submitted, &held)
			requireJourneyEqual(t, "held state", held.State, "held")
			requireJourneyEqual(t, "held reason", strings.Join(held.Holds, ","), "possible_match")
			requireJourneyEqual(t, "held candidates", len(held.Candidates), 0)
			requireJourneyEqual(t, "held taxpayer", held.Taxpayer, (*taxpayerSummary)(nil))
			requireJourneyEqual(t, "held registrations", len(held.TypeRegistrations), 0)
			for _, secret := range []string{fx.TIN, fx.Party, fx.Reference, taxpayerRef} {
				requireJourneyTrue(t, "closed record leaked "+secret, !strings.Contains(string(submitted.Body), secret))
			}
		}, func() deregistrationJourneyState {
			state := cleared
			state.BalanceSnapshots = 1
			state.Taxpayer = "deregistered:1"
			state.Requests = "approved:staff:pending/4:confirmed"
			state.Types = "vat=closed:" + today
			state.Reservation = ""
			state.TerminalEvents = 2
			state.Archive = "archived:" + caseRef + ":" + today
			state.Identity = "archived"
			return state
		}},
		{"approving the held duplicate is refused and a fresh registration gets a new TIN", func(t *testing.T) {
			t.Helper()
			duplicateRef := readJSONString(t, a.store,
				`SELECT reference FROM party_application WHERE owner = 'principal-applicant-2' ORDER BY created_at DESC LIMIT 1`)
			refused := journeyCall(t, a, "approve held duplicate", http.MethodPost,
				"/api/v1/registrations/"+duplicateRef+"/approve", testTokenCheckerA, mustApprove(1))
			journeyConflict(t, "approve held duplicate", refused, "/holds", "duplicate_hold")
			requireJourneyEqual(t, "duplicate still held", readJSONString(t, a.store,
				`SELECT state FROM party_application WHERE reference = $1`, duplicateRef), "held")
			requireJourneyEqual(t, "no taxpayer allocated to duplicate", readJSONCount(t, a.store,
				`SELECT count(*) FROM taxpayer WHERE tin = $1`, fx.TIN), int64(1))

			freshBody, err := draftBody("organisation", "full", validOrganisationProfile())
			if err != nil {
				t.Fatalf("encode fresh registration: %v", err)
			}
			created := journeyCall(t, a, "fresh registration draft", http.MethodPost, "/api/v1/parties/drafts", testTokenMakerA, freshBody)
			journeyStatus(t, "fresh registration draft", created, http.StatusCreated)
			var draft draftResponse
			journeyDecode(t, "fresh registration draft", created, &draft)
			submitted := journeyCall(t, a, "fresh registration submit", http.MethodPost,
				"/api/v1/registrations/"+draft.Reference+"/submit", testTokenMakerA,
				journeyBody(t, "fresh registration submit", map[string]any{"revision": 1}))
			journeyStatus(t, "fresh registration submit", submitted, http.StatusOK)
			approved := journeyCall(t, a, "fresh registration approve", http.MethodPost,
				"/api/v1/registrations/"+draft.Reference+"/approve", testTokenCheckerA, mustApprove(1))
			journeyStatus(t, "fresh registration approve", approved, http.StatusOK)
			var completed applicationResponse
			journeyDecode(t, "fresh registration approve", approved, &completed)
			requireJourneyTrue(t, "fresh registration completed", completed.State == "completed" && completed.Taxpayer != nil)
			requireJourneyEqual(t, "fresh status", completed.Taxpayer.Status, "active")
			requireJourneyEqual(t, "fresh TIN differs from reserved TIN", completed.Taxpayer.TIN != fx.TIN, true)
			requireJourneyEqual(t, "reserved TIN stays terminal", readJSONString(t, a.store,
				`SELECT status FROM taxpayer WHERE tin = $1`, fx.TIN), "deregistered")
		}, func() deregistrationJourneyState {
			state := cleared
			state.BalanceSnapshots = 1
			state.Taxpayer = "deregistered:1"
			state.Requests = "approved:staff:pending/4:confirmed"
			state.Types = "vat=closed:" + today
			state.Reservation = ""
			state.TerminalEvents = 2
			state.Archive = "archived:" + caseRef + ":" + today
			state.Identity = "archived"
			state.Taxpayers = 2
			return state
		}},
	}
	for _, step := range steps {
		t.Logf("%s", step.name)
		step.act(t)
		want := step.want()
		if got := snapshot(t); got != want {
			t.Fatalf("%s state = %+v, want %+v", step.name, got, want)
		}
	}
}

// TestOwnerClosureJourneyThroughProductionRoutes follows J49 end to end over
// the production router: the owner declares closure and sees the plain
// blocking action; approval is refused before an officer confirms; Accounting
// posts dated balance evidence and the daily recheck clears the blocker; the
// owner withdraws and filing restoration is queued once; the owner declares
// again, an officer confirms the documentary evidence, an independent checker
// approves into archive, and a late withdrawal is refused.
func TestOwnerClosureJourneyThroughProductionRoutes(t *testing.T) {
	t.Parallel()
	a := startApp(t, newTestDatabase(t, "ownerclosurejourney").url)
	fx := registerTaxpayerWithVAT(t, a, registrationSetup{})
	taxpayerRef := readJSONString(t, a.store, `SELECT reference FROM taxpayer WHERE tin = $1`, fx.TIN)
	today := a.clock.Now().UTC().Format(time.DateOnly)
	tomorrow := a.clock.Now().AddDate(0, 0, 1).Format(time.DateOnly)
	retentionUntil := a.clock.Now().AddDate(10, 0, 0).Format(time.DateOnly)
	base := deregistrationJourneyState{
		Taxpayer: "active:1", Types: "vat=active:", Filing: "0:0",
		Archive: "active", Identity: "active", Taxpayers: 1,
	}
	var caseRef string
	snapshot := func(t *testing.T) deregistrationJourneyState {
		t.Helper()
		return deregistrationJourneySnapshot(t, a, fx, taxpayerRef, caseRef, testTokenApplicant1)
	}
	ownerClosure := func(t *testing.T, eventDate string) httpResult {
		t.Helper()
		return journeyCall(t, a, "owner closure", http.MethodPost,
			"/api/v1/taxpayers/"+fx.TIN+"/closure-requests", testTokenApplicant1,
			journeyBody(t, "owner closure", map[string]any{"ground": "closure", "event_date": eventDate}))
	}
	blocked := deregistrationJourneyState{
		Taxpayer:    "active:1",
		Requests:    "pending:owner:pending/1:blocked_missing_proof",
		Types:       "vat=active:",
		Clearance:   "blocked:balances:balance_unavailable",
		Gates:       "failed:balance_unavailable,passed:no_open_cases,passed:no_outstanding_returns",
		Reservation: "closure", Filing: "1:0", Archive: "active", Identity: "active", Taxpayers: 1,
		OwnerClosures: "pending:Your outstanding balance must be settled.",
	}
	cleared := blocked
	cleared.Clearance = "cleared:"
	cleared.Gates = "passed:zero_balance,passed:no_open_cases,passed:no_outstanding_returns"
	cleared.BalanceSnapshots = 1
	cleared.OwnerClosures = "pending:"
	withdrawn := cleared
	withdrawn.Requests = "cancelled:owner:pending/1:blocked_missing_proof"
	withdrawn.Reservation = ""
	withdrawn.Filing = "1:1"
	withdrawn.OwnerClosures = "cancelled:"
	reopened := withdrawn
	reopened.Requests = "cancelled:owner:pending/1:blocked_missing_proof,pending:owner:pending/1:blocked_missing_proof"
	reopened.Reservation = "closure"
	reopened.Filing = "2:1"
	reopened.OwnerClosures = "cancelled:,pending:"
	confirmed := reopened
	confirmed.Requests = "cancelled:owner:pending/1:blocked_missing_proof,pending:owner:pending/1:confirmed"
	archived := confirmed
	archived.Taxpayer = "deregistered:1"
	archived.Requests = "approved:owner:pending/1:confirmed,cancelled:owner:pending/1:blocked_missing_proof"
	archived.Types = "vat=closed:" + today
	archived.Reservation = ""
	archived.TerminalEvents = 2
	archived.Identity = "archived"
	archived.OwnerClosures = "approved:,cancelled:"

	steps := []struct {
		name string
		act  func(t *testing.T)
		want func() deregistrationJourneyState
	}{
		{"an owner declaration needs a ground and a non-future event date", func(t *testing.T) {
			t.Helper()
			missing := journeyCall(t, a, "closure without ground", http.MethodPost,
				"/api/v1/taxpayers/"+fx.TIN+"/closure-requests", testTokenApplicant1,
				journeyBody(t, "closure without ground", map[string]any{"event_date": today}))
			problem := journeyProblemBody(t, "closure without ground", missing, http.StatusUnprocessableEntity)
			requireJourneyIssue(t, "closure without ground", problem, "/ground", "missing")
			future := ownerClosure(t, tomorrow)
			problem = journeyProblemBody(t, "future closure", future, http.StatusUnprocessableEntity)
			requireJourneyIssue(t, "future closure", problem, "/event_date", "future_date")
		}, func() deregistrationJourneyState { return base }},
		{"another applicant cannot read or declare closure and a maker cannot declare it", func(t *testing.T) {
			t.Helper()
			read := journeyCall(t, a, "other applicant closure read", http.MethodGet,
				"/api/v1/taxpayers/"+fx.TIN+"/closure-requests", testTokenApplicant2, "")
			journeyProblem(t, "other applicant closure read", read, http.StatusNotFound)
			propose := journeyCall(t, a, "other applicant closure", http.MethodPost,
				"/api/v1/taxpayers/"+fx.TIN+"/closure-requests", testTokenApplicant2,
				journeyBody(t, "other applicant closure", map[string]any{"ground": "closure", "event_date": today}))
			journeyProblem(t, "other applicant closure", propose, http.StatusNotFound)
			maker := journeyCall(t, a, "maker owner closure", http.MethodPost,
				"/api/v1/taxpayers/"+fx.TIN+"/closure-requests", testTokenMakerA,
				journeyBody(t, "maker owner closure", map[string]any{"ground": "closure", "event_date": today}))
			journeyProblem(t, "maker owner closure", maker, http.StatusForbidden)
		}, func() deregistrationJourneyState { return base }},
		{"the owner requests closure and sees the plain outstanding blocker", func(t *testing.T) {
			t.Helper()
			resp := ownerClosure(t, today)
			journeyStatus(t, "owner closure", resp, http.StatusOK)
			var view ownerClosureView
			journeyDecode(t, "owner closure", resp, &view)
			caseRef = view.Reference
			requireJourneyEqual(t, "closure reference", caseRef != "", true)
			requireJourneyEqual(t, "closure channel", view.Channel, "owner")
			requireJourneyEqual(t, "closure ground", view.Ground+":"+view.EventDate, "closure:"+today)
			requireJourneyEqual(t, "closure decision", view.DecisionState, "pending")
			requireJourneyEqual(t, "closure blockers", strings.Join(view.Blockers, "|"), "Your outstanding balance must be settled.")
		}, func() deregistrationJourneyState { return blocked }},
		{"approval is refused until an officer confirms the owner request", func(t *testing.T) {
			t.Helper()
			resp := journeyCall(t, a, "approve unconfirmed owner closure", http.MethodPost,
				"/api/v1/taxpayers/"+fx.TIN+"/status-requests/"+caseRef+"/approve", testTokenCheckerA,
				journeyBody(t, "approve unconfirmed owner closure", map[string]any{"revision": 1, "reason": "closure review"}))
			journeyConflict(t, "approve unconfirmed owner closure", resp, "/review_state", "confirmation_required")
		}, func() deregistrationJourneyState { return blocked }},
		{"Accounting posts dated zero balance evidence", func(t *testing.T) {
			t.Helper()
			path := "/api/v1/registrations/" + fx.VAT.Reference + "/balance-snapshots"
			resp := journeyCall(t, a, "post owner balance snapshot", http.MethodPost, path, testTokenService,
				balanceSnapshotBody(t, "post owner balance snapshot", a, "owner-491-balance"))
			journeyStatus(t, "post owner balance snapshot", resp, http.StatusOK)
			var snapshot balanceSnapshotView
			journeyDecode(t, "post owner balance snapshot", resp, &snapshot)
			requireJourneyEqual(t, "owner snapshot", snapshot.Registration+":"+snapshot.TaxType+":"+snapshot.SourceRevision, fx.VAT.Reference+":vat:owner-491-balance")
		}, func() deregistrationJourneyState {
			state := blocked
			state.BalanceSnapshots = 1
			return state
		}},
		{"the daily recheck clears the owner's blocker", func(t *testing.T) {
			t.Helper()
			resp := journeyCall(t, a, "daily recheck owner", http.MethodPost, "/api/v1/due-work", testTokenService, "{}")
			journeyStatus(t, "daily recheck owner", resp, http.StatusOK)
			var result dueWorkView
			journeyDecode(t, "daily recheck owner", resp, &result)
			requireJourneyEqual(t, "daily recheck order", len(result.Order), 1)
			requireJourneyEqual(t, "daily recheck target", result.Order[0].Target+":"+result.Order[0].Reference, caseRef+":"+taxpayerRef)
		}, func() deregistrationJourneyState { return cleared }},
		{"a stale revision cannot withdraw the closure", func(t *testing.T) {
			t.Helper()
			resp := journeyCall(t, a, "stale owner withdrawal", http.MethodPost,
				"/api/v1/taxpayers/"+fx.TIN+"/closure-requests/"+caseRef+"/withdraw", testTokenApplicant1,
				journeyBody(t, "stale owner withdrawal", map[string]any{"revision": 2, "reason": "continuing"}))
			journeyConflict(t, "stale owner withdrawal", resp, "/revision", "stale_revision")
		}, func() deregistrationJourneyState { return cleared }},
		{"the owner withdraws before decision and filing restoration is queued once", func(t *testing.T) {
			t.Helper()
			resp := journeyCall(t, a, "owner withdrawal", http.MethodPost,
				"/api/v1/taxpayers/"+fx.TIN+"/closure-requests/"+caseRef+"/withdraw", testTokenApplicant1,
				journeyBody(t, "owner withdrawal", map[string]any{"revision": 1, "reason": "continuing"}))
			journeyStatus(t, "owner withdrawal", resp, http.StatusOK)
			var view ownerClosureView
			journeyDecode(t, "owner withdrawal", resp, &view)
			requireJourneyEqual(t, "withdrawn decision", view.DecisionState, "cancelled")
			requireJourneyEqual(t, "withdrawn blockers", len(view.Blockers), 0)
			replay := journeyCall(t, a, "owner withdrawal replay", http.MethodPost,
				"/api/v1/taxpayers/"+fx.TIN+"/closure-requests/"+caseRef+"/withdraw", testTokenApplicant1,
				journeyBody(t, "owner withdrawal replay", map[string]any{"revision": 1, "reason": "continuing"}))
			journeyStatus(t, "owner withdrawal replay", replay, http.StatusOK)
		}, func() deregistrationJourneyState { return withdrawn }},
		{"the owner declares closure again while clearance is already clear", func(t *testing.T) {
			t.Helper()
			resp := ownerClosure(t, today)
			journeyStatus(t, "second owner closure", resp, http.StatusOK)
			var view ownerClosureView
			journeyDecode(t, "second owner closure", resp, &view)
			requireJourneyEqual(t, "second closure reference", view.Reference != "" && view.Reference != caseRef, true)
			caseRef = view.Reference
			requireJourneyEqual(t, "second closure decision", view.DecisionState, "pending")
			requireJourneyEqual(t, "second closure blockers", len(view.Blockers), 0)
		}, func() deregistrationJourneyState { return reopened }},
		{"an officer confirms the documentary closure evidence", func(t *testing.T) {
			t.Helper()
			body := journeyBody(t, "owner closure confirmation", map[string]any{
				"revision": 1, "ground": "closure",
				"source":              "documentary_evidence",
				"evidence_items":      []string{"closure_evidence"},
				"evidence_references": []string{"PROOF-491"},
				"event_date":          today,
			})
			path := "/api/v1/taxpayers/" + fx.TIN + "/status-requests/" + caseRef + "/verification"
			resp := journeyCall(t, a, "owner closure confirmation", http.MethodPost, path, testTokenMakerA, body)
			journeyStatus(t, "owner closure confirmation", resp, http.StatusOK)
			var verification groundVerificationView
			journeyDecode(t, "owner closure confirmation", resp, &verification)
			requireJourneyEqual(t, "confirmation case", verification.CaseReference+":"+verification.TIN, caseRef+":"+fx.TIN)
			requireJourneyEqual(t, "confirmation outcome", verification.Outcome+":"+verification.Ground+":"+verification.Source, "confirmed:closure:documentary_evidence")
			requireJourneyEqual(t, "confirmation evidence", strings.Join(verification.EvidenceReferences, ","), "PROOF-491")
			requireJourneyEqual(t, "confirmation gaps", len(verification.MissingProofs), 0)
			requireJourneyEqual(t, "confirmation officer", verification.VerifiedBy, "principal-maker-a")
			read := journeyCall(t, a, "owner closure verification read", http.MethodGet, path, testTokenApplicant1, "")
			journeyStatus(t, "owner closure verification read", read, http.StatusOK)
		}, func() deregistrationJourneyState { return confirmed }},
		{"an independent checker approves the confirmed owner closure into archive", func(t *testing.T) {
			t.Helper()
			resp := journeyCall(t, a, "approve owner closure", http.MethodPost,
				"/api/v1/taxpayers/"+fx.TIN+"/status-requests/"+caseRef+"/approve", testTokenCheckerA,
				journeyBody(t, "approve owner closure", map[string]any{"revision": 1, "reason": "closure review"}))
			journeyStatus(t, "approve owner closure", resp, http.StatusOK)
			var view taxpayerStatusResult
			journeyDecode(t, "approve owner closure", resp, &view)
			requireJourneyEqual(t, "approved status", view.Status, "deregistered")
			requireJourneyEqual(t, "archived flag", view.Archived, true)
			requireJourneyEqual(t, "effective date", view.EffectiveDate, today)
			requireJourneyEqual(t, "terminal outcome", view.TerminalOutcome, "closure")
			requireJourneyEqual(t, "closure evidence", view.ClosureEvidence, caseRef)
			requireJourneyEqual(t, "closure request", view.ClosureRequest, caseRef)
			requireJourneyEqual(t, "retention", view.RetentionYears, 10)
			requireJourneyEqual(t, "retention until", view.RetentionUntil, retentionUntil)
			requireJourneyEqual(t, "read only", view.ReadOnly, true)
			requireJourneyTrue(t, "owner closure view has request", view.Request != nil)
			requireJourneyEqual(t, "owner closure decision", view.Request.Channel+":"+view.Request.Maker+":"+view.Request.DecisionState+":"+view.Request.DecidedBy,
				"owner:principal-applicant-1:approved:principal-checker-a")
		}, func() deregistrationJourneyState {
			state := archived
			state.Archive = "archived:" + caseRef + ":" + today
			return state
		}},
		{"the owner cannot withdraw a decided closure", func(t *testing.T) {
			t.Helper()
			resp := journeyCall(t, a, "late owner withdrawal", http.MethodPost,
				"/api/v1/taxpayers/"+fx.TIN+"/closure-requests/"+caseRef+"/withdraw", testTokenApplicant1,
				journeyBody(t, "late owner withdrawal", map[string]any{"revision": 1, "reason": "too late"}))
			journeyConflict(t, "late owner withdrawal", resp, "/request", "closure_already_decided")
		}, func() deregistrationJourneyState {
			state := archived
			state.Archive = "archived:" + caseRef + ":" + today
			return state
		}},
	}
	for _, step := range steps {
		t.Logf("%s", step.name)
		step.act(t)
		if got := snapshot(t); got != step.want() {
			t.Fatalf("%s state = %+v, want %+v", step.name, got, step.want())
		}
	}
}
