package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/filing"
)

const (
	j9AgentToken       = testTokenApplicant2
	j9AgentPrincipal   = "principal-applicant-2"
	j9PracticeKind     = "tax_practitioner"
	j9PracticeNumber   = "PR-000001"
	j9BatchesPath      = "/api/v1/return-submission-batches"
	j9PeriodStart      = "2026-12-15"
	j9FullFields       = `{"box_01_std_sales":"250000.00","box_02_output_vat":"25000.00","box_03_input_vat":"9000.00","box_04_import_vat":"1000.00","box_05_net_tax_due":"15000.00"}`
	j9MissingNetFields = `{"box_01_std_sales":"250000.00","box_02_output_vat":"25000.00","box_03_input_vat":"9000.00","box_04_import_vat":"1000.00"}`
)

func j9EIDClaims(index int) map[string]any {
	given := []string{"Bia", "Cia", "Dia", "Eia", "Fia", "Gia", "Hia"}[index-1]
	family := []string{"Filer", "Maker", "Taker", "Baker", "Raker", "Saker", "Laker"}[index-1]
	document := fmt.Sprintf("%09d", 800000000+index)
	claims := eidClaims(document, given, family, "1990-01-01")
	claims["principal"] = "principal-applicant-1"
	return claims
}

func j9Fields(t *testing.T, raw string) map[string]json.RawMessage {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		t.Fatalf("decode batch item fields: %v", err)
	}
	return fields
}

func j9BatchItem(t *testing.T, tin, rawFields string) filing.SubmissionBatchItemInput {
	t.Helper()
	return filing.SubmissionBatchItemInput{
		TIN: tin, ReturnType: "vat_monthly", PeriodStart: j9PeriodStart,
		Fields: j9Fields(t, rawFields),
	}
}

func j9AssertProblemIssue(t *testing.T, step string, resp httpResult,
	status int, pointer, reason string,
) {
	t.Helper()
	problem := journeyProblemResponse(t, step, resp, status)
	for _, issue := range problem.Errors {
		if issue.Pointer == pointer && issue.Reason == reason && issue.Detail != "" {
			return
		}
	}
	t.Fatalf("%s: errors = %+v, want %s %s with detail",
		step, problem.Errors, pointer, reason)
}

func j9DrainInbound(t *testing.T, a *app, wantInbox, wantViews int64) {
	t.Helper()
	for attempt := range 5 {
		a.dispatchPass(t)
		inbox := readJSONCount(t, a.filingStore,
			`SELECT count(*) FROM filing.inbox_event`)
		views := readJSONCount(t, a.filingStore,
			`SELECT count(*) FROM filing.registration_view WHERE view_state = 'ready'`)
		if inbox >= wantInbox && views >= wantViews {
			return
		}
		if attempt == 4 {
			t.Fatalf("inbound events never drained: inbox=%d want %d views=%d want %d",
				inbox, wantInbox, views, wantViews)
		}
		a.clock.Set(a.clock.Now().UTC().Add(2 * time.Minute))
	}
}

func j9WaitPosted(t *testing.T, a *app, returnRef string) {
	t.Helper()
	for attempt := range 6 {
		a.dispatchPass(t)
		if readJSONString(t, a.filingStore,
			`SELECT state FROM filing.return_version WHERE "return" = $1 AND version_no = 1`,
			returnRef) == filing.ReturnStatePosted {
			return
		}
		if attempt == 5 {
			break
		}
		a.clock.Set(a.clock.Now().UTC().Add(2 * time.Minute))
	}
	t.Fatalf("return %s did not reach posted", returnRef)
}

func j9Start(t *testing.T) (*app, string) {
	t.Helper()
	dir := t.TempDir()
	writePracticeRecord(t, dir, j9PracticeKind, j9PracticeNumber, true)
	a := startAppWithDelivery(t, newTestDatabase(t, "filingj09agent").url, nil,
		deliveryStepped, map[string]string{
			"CIVICLEVY_PRACTICE_DIR": dir, "CIVICLEVY_EID_DIR": dir, accountingFixtureDir: "",
		})
	return a, dir
}

func j9RegisterClients(t *testing.T, a *app, dir string) []approvedTaxpayer {
	t.Helper()
	clients := make([]approvedTaxpayer, 0, 7)
	for index := 1; index <= 7; index++ {
		if index == 6 {
			a.clock.Set(time.Date(2026, 12, 15, 13, 5, 0, 0, time.UTC))
		}
		handle := fmt.Sprintf("j9-client-%d", index)
		claims := j9EIDClaims(index)
		writeEIDAssertion(t, dir, handle, claims)
		profile := eidIndividualProfile(claims, map[string]any{
			"contact": map[string]any{
				"email": fmt.Sprintf("client%02d@example.test", index),
			},
			"bank_reference": fmt.Sprintf("BANKU%07d", index),
			"addresses": []any{map[string]any{
				"use": "physical", "first_line": "3 North Road", "locality": "Town",
				"region": "NORTH", "postal_code": "12345", "country": "HOME",
			}},
		})
		fx := filingRegisterEIDTaxpayer(t, a, testTokenApplicant1, handle, profile)
		fx.VAT = activateVAT(t, a, fx, "", "")
		clients = append(clients, fx)
	}
	return clients
}

func j9RegisterRepresentative(t *testing.T, a *app, dir string) approvedTaxpayer {
	t.Helper()
	claims := eidClaims("800000200", "Zoe", "Solo", "1990-01-01")
	claims["principal"] = j9AgentPrincipal
	handle := "j9-representative"
	writeEIDAssertion(t, dir, handle, claims)
	profile := eidIndividualProfile(claims, map[string]any{
		"contact":        map[string]any{"email": "agent@example.test"},
		"bank_reference": "BANKU0000999",
		"addresses": []any{map[string]any{
			"use": "physical", "first_line": "1 Subsidiary Road", "locality": "Town",
			"region": "NORTH", "postal_code": "12345", "country": "HOME",
		}},
	})
	return registerApprovedEIDIndividual(t, a, j9AgentToken, handle, profile)
}

func j9RegisterPractitioner(t *testing.T, a *app, representative approvedTaxpayer) string {
	t.Helper()
	path := "/api/v1/taxpayers/" + representative.TIN + "/representative-agents"
	resp := journeyCall(t, a, "register tax practitioner", http.MethodPost, path,
		j9AgentToken, journeyBody(t, "register tax practitioner", map[string]any{
			"kind": j9PracticeKind, "practice_number": j9PracticeNumber,
		}))
	agent := journeyDecodeResponse[mandatesAgent](t, "register tax practitioner",
		resp, http.StatusOK)
	if agent.Reference == "" || agent.Kind != j9PracticeKind ||
		agent.PracticeNumber != j9PracticeNumber || agent.State != "verified" {
		t.Fatalf("registered practitioner = %+v", agent)
	}
	return agent.Reference
}

func j9MandatePath(client approvedTaxpayer, reference string) string {
	return "/api/v1/taxpayers/" + client.TIN + "/mandates/" + reference
}

func j9OfferAndAccept(t *testing.T, a *app, client approvedTaxpayer, agentRef string,
	actions []string, validFrom, validUntil string,
) mandatesMandate {
	t.Helper()
	offerPath := "/api/v1/taxpayers/" + client.TIN + "/mandates"
	offered := journeyDecodeResponse[mandatesMandate](t, "offer mandate",
		journeyCall(t, a, "offer mandate", http.MethodPost, offerPath, testTokenApplicant1,
			journeyBody(t, "offer mandate", map[string]any{
				"representative": agentRef, "actions": actions,
				"tax_types": []string{"vat"}, "valid_from": validFrom, "valid_until": validUntil,
			})), http.StatusOK)
	if offered.Reference == "" || offered.State != "offered" ||
		len(offered.Actions) != len(actions) {
		t.Fatalf("offered mandate = %+v", offered)
	}
	accepted := journeyDecodeResponse[mandatesMandate](t, "accept mandate",
		journeyCall(t, a, "accept mandate", http.MethodPost,
			j9MandatePath(client, offered.Reference)+"/accept", j9AgentToken, "{}"),
		http.StatusOK)
	if accepted.Reference != offered.Reference || accepted.State != "accepted" {
		t.Fatalf("accepted mandate = %+v", accepted)
	}
	return accepted
}

func j9SeedMandates(t *testing.T, a *app, clients []approvedTaxpayer, agentRef string) []mandatesMandate {
	t.Helper()
	now := a.clock.Now().UTC()
	validFrom := now.Format(time.DateOnly)
	validUntil := now.AddDate(0, 0, 60).Format(time.DateOnly)
	fileActions := []string{"file_vat_return"}
	mandates := make([]mandatesMandate, len(clients))
	for index := range clients {
		actions := fileActions
		if index == 3 {
			actions = []string{"read_obligations"}
		}
		mandates[index] = j9OfferAndAccept(t, a, clients[index], agentRef, actions,
			validFrom, validUntil)
	}
	revoked := journeyDecodeResponse[mandatesMandate](t, "revoke T5 mandate",
		journeyCall(t, a, "revoke T5 mandate", http.MethodPost,
			j9MandatePath(clients[4], mandates[4].Reference)+"/revoke",
			testTokenApplicant1, journeyBody(t, "revoke T5 mandate", map[string]any{
				"revision": mandates[4].Revision, "reason": "client revoked",
			})), http.StatusOK)
	if revoked.State != "revoked" {
		t.Fatalf("revoked T5 mandate = %+v", revoked)
	}
	return mandates
}

func j9Obligations(t *testing.T, a *app, clients []approvedTaxpayer) []filing.ObligationView {
	t.Helper()
	obligations := make([]filing.ObligationView, len(clients))
	for index := range clients {
		obligation := filingOpenObligation(t, a, testTokenApplicant1, clients[index].VAT.Reference)
		if obligation.PeriodStart != j9PeriodStart ||
			obligation.ReturnType != "vat_monthly" || obligation.State != "open" {
			t.Fatalf("client %d open obligation = %+v", index+1, obligation)
		}
		obligations[index] = obligation
	}
	return obligations
}

func j9FileT1Single(t *testing.T, a *app, client approvedTaxpayer, obligation filing.ObligationView,
	mandate mandatesMandate,
) filing.ReturnVersionView {
	t.Helper()
	opened := filingSaveCleanDraft(t, a, j9AgentToken, obligation.Reference)
	submitted := a.filingSubmitCall(t, "agent submits T1 return", http.MethodPost,
		"/api/v1/returns/"+opened.Reference+"/submission", j9AgentToken,
		`{"acknowledged_warnings":[]}`, "j9-single-t1")
	version := journeyDecodeResponse[filing.ReturnVersionView](t, "agent submits T1 return",
		submitted, http.StatusCreated)
	onBehalfOf := mandatesTaxpayerByTIN(t, a, client.TIN)
	if version.Version != 1 || version.State != filing.ReturnStateSubmitted ||
		version.SubmittedBy != j9AgentPrincipal || version.OnBehalfOf != onBehalfOf ||
		version.Receipt == nil || version.Receipt.Reference != "receipt-000001" {
		t.Fatalf("agent submitted T1 version = %+v, on behalf %s", version, onBehalfOf)
	}
	if got := readJSONCount(t, a.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'mandate_accepted'`,
		mandate.Reference); got != 1 {
		t.Fatalf("T1 mandate history rows = %d, want 1", got)
	}
	j9WaitPosted(t, a, opened.Reference)
	posted := journeyDecodeResponse[filing.ReturnVersionView](t, "read posted T1 version",
		a.filingSubmitCall(t, "read posted T1 version", http.MethodGet,
			"/api/v1/returns/"+opened.Reference+"/versions/1", testTokenApplicant1, "", ""),
		http.StatusOK)
	if posted.State != filing.ReturnStatePosted || posted.SubmittedBy != j9AgentPrincipal ||
		posted.OnBehalfOf != onBehalfOf {
		t.Fatalf("posted T1 version = %+v", posted)
	}
	if got := readJSONCount(t, a.accountingStore,
		`SELECT count(*) FROM accounting.journal WHERE kind = 'post'`); got != 1 {
		t.Fatalf("T1 postings = %d, want 1", got)
	}
	return version
}

func j9AssertSingleRefusedWithoutMandate(t *testing.T, a *app,
	obligations []filing.ObligationView,
) {
	t.Helper()
	before := filingSnapshot(t, a)
	for index := 3; index <= 4; index++ {
		resp := a.filingSubmitCall(t, "agent opens T4/T5 return", http.MethodPost,
			"/api/v1/obligations/"+obligations[index].Reference+"/returns",
			j9AgentToken, "", "")
		j9AssertProblemIssue(t, "agent opens T4/T5 return", resp,
			http.StatusForbidden, "/mandate", "mandate_scope_missing")
		if after := filingSnapshot(t, a); after != before {
			t.Fatalf("client %d refusal changed state: before=%+v after=%+v",
				index+1, before, after)
		}
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.return_version`); got != 1 {
		t.Fatalf("return versions after mandate refusals = %d, want 1", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.submission_batch`); got != 0 {
		t.Fatalf("submission batches after mandate refusals = %d, want 0", got)
	}
}

func j9MainBatchInput(t *testing.T, clients []approvedTaxpayer) []filing.SubmissionBatchItemInput {
	t.Helper()
	return []filing.SubmissionBatchItemInput{
		j9BatchItem(t, clients[1].TIN, j9FullFields),
		j9BatchItem(t, clients[2].TIN, j9FullFields),
		j9BatchItem(t, clients[3].TIN, j9FullFields),
		j9BatchItem(t, clients[4].TIN, j9FullFields),
		j9BatchItem(t, clients[0].TIN, j9FullFields),
	}
}

func j9SubmitBatch(t *testing.T, a *app, items []filing.SubmissionBatchItemInput,
	key string, want int,
) (httpResult, filing.SubmissionBatchView) {
	t.Helper()
	body := journeyBody(t, "submit batch", filing.SubmissionBatchInput{Items: items})
	resp, err := a.do(t.Context(), http.MethodPost, j9BatchesPath, j9AgentToken, body, key)
	if err != nil {
		t.Fatalf("submit batch: %v", err)
	}
	journeyStatus(t, "submit batch", resp, want)
	var view filing.SubmissionBatchView
	if want == http.StatusAccepted {
		journeyDecode(t, "submit batch", resp, &view)
	}
	return resp, view
}

func j9AssertBatchAccepted(t *testing.T, resp httpResult, view filing.SubmissionBatchView,
	wantItems int,
) {
	t.Helper()
	wantLink := j9BatchesPath + "/" + view.Reference
	if view.Reference == "" || view.State != filing.SubmissionBatchStatePending ||
		view.TotalCount != wantItems || view.AcceptedCount != 0 ||
		view.RefusedCount != 0 || view.Revision != 1 ||
		view.StatusLink != wantLink || resp.Header.Get("Location") != wantLink {
		t.Fatalf("accepted batch = %+v Location=%q", view, resp.Header.Get("Location"))
	}
}

func j9AssertPendingBatchAndScoping(t *testing.T, a *app, view filing.SubmissionBatchView,
	itemCount int,
) {
	t.Helper()
	before := filingSnapshot(t, a)
	complete := a.filingSubmitCall(t, "require complete pending batch", http.MethodGet,
		j9BatchesPath+"/"+view.Reference+"/items?complete=true", j9AgentToken, "", "")
	j9AssertProblemIssue(t, "require complete pending batch", complete,
		http.StatusConflict, "/items", "batch_not_complete")
	other := a.filingSubmitCall(t, "another applicant reads batch items", http.MethodGet,
		j9BatchesPath+"/"+view.Reference+"/items", testTokenApplicant1, "", "")
	journeyProblem(t, "another applicant reads batch items", other, http.StatusNotFound)
	if after := filingSnapshot(t, a); after != before {
		t.Fatalf("pending item reads changed state: before=%+v after=%+v", before, after)
	}
	items := journeyDecodeResponse[[]filing.SubmissionBatchItemView](t, "list pending batch items",
		a.filingSubmitCall(t, "list pending batch items", http.MethodGet,
			j9BatchesPath+"/"+view.Reference+"/items", j9AgentToken, "", ""),
		http.StatusOK)
	if len(items) != itemCount {
		t.Fatalf("pending batch items = %d, want %d", len(items), itemCount)
	}
	for index, item := range items {
		if item.Position != index || item.Outcome != filing.SubmissionBatchItemPending ||
			item.Reason != "" || len(item.Issues) != 0 || item.ResultingReturn != "" ||
			item.ResultingReceipt != "" {
			t.Fatalf("pending item %d = %+v", index, item)
		}
	}
}

func j9WaitBatchCompleted(t *testing.T, a *app, clk *filingClock,
	reference string,
) filing.SubmissionBatchView {
	t.Helper()
	var view filing.SubmissionBatchView
	for attempt := range 3 {
		resp := a.filingSubmitCall(t, "read batch", http.MethodGet,
			j9BatchesPath+"/"+reference, j9AgentToken, "", "")
		view = journeyDecodeResponse[filing.SubmissionBatchView](t, "read batch",
			resp, http.StatusOK)
		if view.State == filing.SubmissionBatchStateCompleted {
			return view
		}
		if attempt == 2 {
			break
		}
		clk.runDailyWork()
	}
	t.Fatalf("batch %s never completed: %+v", reference, view)
	return view
}

func j9AssertMainBatchOutcomes(t *testing.T, a *app, clients []approvedTaxpayer,
	reference string,
) (string, string) {
	t.Helper()
	items := journeyDecodeResponse[[]filing.SubmissionBatchItemView](t, "list batch items",
		a.filingSubmitCall(t, "list batch items", http.MethodGet,
			j9BatchesPath+"/"+reference+"/items", j9AgentToken, "", ""),
		http.StatusOK)
	if len(items) != 5 {
		t.Fatalf("batch items = %d, want 5", len(items))
	}
	ordered := []int{1, 2, 3, 4, 0}
	for index, item := range items {
		if item.Position != index || item.TIN != clients[ordered[index]].TIN ||
			item.ReturnType != "vat_monthly" || item.PeriodStart != j9PeriodStart {
			t.Fatalf("batch item %d = %+v", index, item)
		}
	}
	for index, wantReceipt := range []string{"receipt-000002", "receipt-000003"} {
		item := items[index]
		if item.Outcome != filing.SubmissionBatchItemAccepted || item.Reason != "" ||
			item.ResultingReturn == "" || item.ResultingVersion != 1 ||
			item.ResultingReceipt != wantReceipt {
			t.Fatalf("accepted batch item %d = %+v", index, item)
		}
	}
	for index := 2; index <= 3; index++ {
		item := items[index]
		if item.Outcome != filing.SubmissionBatchItemRefused ||
			item.Reason != "mandate_scope_missing" ||
			item.ResultingReturn != "" || item.ResultingReceipt != "" ||
			len(item.Issues) != 1 || item.Issues[0].Pointer != "/mandate" ||
			item.Issues[0].Reason != "mandate_scope_missing" ||
			item.Issues[0].Detail == "" {
			t.Fatalf("refused mandate item %d = %+v", index, item)
		}
	}
	duplicate := items[4]
	if duplicate.Outcome != filing.SubmissionBatchItemRefused ||
		duplicate.Reason != "return_already_filed" ||
		duplicate.ResultingReturn != "" || duplicate.ResultingReceipt != "" ||
		len(duplicate.Issues) != 1 || duplicate.Issues[0].Pointer != "/return" ||
		duplicate.Issues[0].Reason != "return_already_filed" ||
		duplicate.Issues[0].Detail == "" {
		t.Fatalf("duplicate T1 batch item = %+v", duplicate)
	}
	other := a.filingSubmitCall(t, "another applicant reads completed batch items", http.MethodGet,
		j9BatchesPath+"/"+reference+"/items", testTokenApplicant1, "", "")
	journeyProblem(t, "another applicant reads completed batch items", other, http.StatusNotFound)
	return items[0].ResultingReturn, items[1].ResultingReturn
}

func j9AssertBatchRows(t *testing.T, a *app, clients []approvedTaxpayer, reference string) {
	t.Helper()
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.submission_batch`); got != 1 {
		t.Fatalf("submission batches = %d, want 1", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.submission_batch_item WHERE batch = $1`,
		reference); got != 5 {
		t.Fatalf("submission batch items = %d, want 5", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.return_version`); got != 3 {
		t.Fatalf("return versions = %d, want 3", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.filing_receipt`); got != 3 {
		t.Fatalf("filing receipts = %d, want 3", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.obligation WHERE state = 'filed'`); got != 3 {
		t.Fatalf("filed obligations = %d, want 3", got)
	}
	for _, client := range clients[3:5] {
		if got := readJSONCount(t, a.filingStore,
			`SELECT count(*) FROM filing.obligation o
			 JOIN filing.registration_view rv
			   ON rv.registration_reference = o.registration_reference
			 WHERE rv.tin = $1 AND o.state = 'open'`, client.TIN); got != 1 {
			t.Fatalf("refused client %s open obligations = %d, want 1", client.TIN, got)
		}
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionReturnSubmitted)); got != 3 {
		t.Fatalf("return_submitted events = %d, want 3", got)
	}
}

func j9ReplayMainBatch(t *testing.T, a *app, first httpResult, view filing.SubmissionBatchView,
	items []filing.SubmissionBatchItemInput,
) {
	t.Helper()
	before := filingSnapshot(t, a)
	replay, replayed := j9SubmitBatch(t, a, items, "j9-batch", http.StatusAccepted)
	if replayed.Reference != view.Reference || snapshotBody(replay) != snapshotBody(first) ||
		replay.Header.Get("Location") != first.Header.Get("Location") {
		t.Fatalf("batch replay differs: first=%s replay=%s", first.Body, replay.Body)
	}
	if after := filingSnapshot(t, a); after != before {
		t.Fatalf("batch replay changed state: before=%+v after=%+v", before, after)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.submission_batch`); got != 1 {
		t.Fatalf("submission batches after replay = %d, want 1", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.return_version`); got != 3 {
		t.Fatalf("return versions after replay = %d, want 3", got)
	}
}

func j9AssertBatchPostings(t *testing.T, a *app, clients []approvedTaxpayer,
	t2ReturnRef, t3ReturnRef string, postingsBefore int64,
) {
	t.Helper()
	j9WaitPosted(t, a, t2ReturnRef)
	j9WaitPosted(t, a, t3ReturnRef)
	for index, ref := range []string{t2ReturnRef, t3ReturnRef} {
		version := journeyDecodeResponse[filing.ReturnVersionView](t, "read posted batch return",
			a.filingSubmitCall(t, "read posted batch return", http.MethodGet,
				"/api/v1/returns/"+ref+"/versions/1", testTokenApplicant1, "", ""),
			http.StatusOK)
		wantOnBehalf := mandatesTaxpayerByTIN(t, a, clients[index+1].TIN)
		if version.State != filing.ReturnStatePosted ||
			version.SubmittedBy != j9AgentPrincipal || version.OnBehalfOf != wantOnBehalf {
			t.Fatalf("posted batch return %d = %+v, want posted on behalf %s",
				index+2, version, wantOnBehalf)
		}
	}
	postingsAfter := readJSONCount(t, a.accountingStore,
		`SELECT count(*) FROM accounting.journal WHERE kind = 'post'`)
	if postingsAfter-postingsBefore != 2 {
		t.Fatalf("new postings = %d, want exactly 2", postingsAfter-postingsBefore)
	}
	if got := readJSONCount(t, a.accountingStore,
		`SELECT count(*) FROM accounting.journal WHERE kind = 'reverse'`); got != 0 {
		t.Fatalf("reverse postings = %d, want 0", got)
	}
	if got := readJSONCount(t, a.accountingStore,
		`SELECT count(*) FROM accounting.journal
		 WHERE kind = 'post' AND return_reference IN ($1, $2)`,
		t2ReturnRef, t3ReturnRef); got != 2 {
		t.Fatalf("batch postings in journal = %d, want 2", got)
	}
}

func j9AssertOversizedBatchRefused(t *testing.T, a *app, clients []approvedTaxpayer) {
	t.Helper()
	before := filingSnapshot(t, a)
	items := make([]filing.SubmissionBatchItemInput, 0, 51)
	for range 51 {
		items = append(items, j9BatchItem(t, clients[3].TIN, j9FullFields))
	}
	resp, _ := j9SubmitBatch(t, a, items, "j9-too-large", http.StatusUnprocessableEntity)
	journeyAssertIssue(t, "oversized batch", resp, "/items", "batch_too_large", "")
	if after := filingSnapshot(t, a); after != before {
		t.Fatalf("oversized batch changed state: before=%+v after=%+v", before, after)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.submission_batch`); got != 1 {
		t.Fatalf("submission batches after oversized batch = %d, want 1", got)
	}
}

func j9AssertMalformedBatchOutcomes(t *testing.T, a *app, clk *filingClock,
	clients []approvedTaxpayer,
) {
	t.Helper()
	items := []filing.SubmissionBatchItemInput{
		j9BatchItem(t, clients[5].TIN, j9FullFields),
		j9BatchItem(t, clients[6].TIN, j9MissingNetFields),
	}
	_, view := j9SubmitBatch(t, a, items, "j9-malformed", http.StatusAccepted)
	clk.runDailyWork()
	finished := j9WaitBatchCompleted(t, a, clk, view.Reference)
	if finished.State != filing.SubmissionBatchStateCompleted ||
		finished.TotalCount != 2 || finished.AcceptedCount != 1 ||
		finished.RefusedCount != 1 {
		t.Fatalf("malformed batch = %+v", finished)
	}
	outcomes := journeyDecodeResponse[[]filing.SubmissionBatchItemView](t, "list malformed items",
		a.filingSubmitCall(t, "list malformed items", http.MethodGet,
			j9BatchesPath+"/"+view.Reference+"/items", j9AgentToken, "", ""),
		http.StatusOK)
	if len(outcomes) != 2 {
		t.Fatalf("malformed outcomes = %d, want 2", len(outcomes))
	}
	accepted := outcomes[0]
	if accepted.Position != 0 || accepted.TIN != clients[5].TIN ||
		accepted.Outcome != filing.SubmissionBatchItemAccepted ||
		accepted.ResultingReturn == "" || accepted.ResultingVersion != 1 ||
		accepted.ResultingReceipt != "receipt-000004" {
		t.Fatalf("accepted malformed-pair item = %+v", accepted)
	}
	refused := outcomes[1]
	if refused.Position != 1 || refused.TIN != clients[6].TIN ||
		refused.Outcome != filing.SubmissionBatchItemRefused ||
		refused.Reason != "required" || refused.ResultingReturn != "" ||
		len(refused.Issues) != 1 ||
		refused.Issues[0].Pointer != "/items/1/fields/box_05_net_tax_due" ||
		refused.Issues[0].Reason != "required" || refused.Issues[0].Detail == "" {
		t.Fatalf("malformed refused item = %+v", refused)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.return_version`); got != 4 {
		t.Fatalf("return versions after malformed batch = %d, want 4", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.submission_batch`); got != 2 {
		t.Fatalf("submission batches after malformed batch = %d, want 2", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.submission_batch_item`); got != 7 {
		t.Fatalf("submission batch items after malformed batch = %d, want 7", got)
	}
}

// TestFilingJ09AgentBulkFilingThroughHTTP proves F4e and J9 on the production
// build: a mandated agent files one client return and is refused for two
// clients without a filing scope; a five-item bulk batch accepts two, refuses
// three with mandate_scope_missing or return_already_filed in order, lists the
// same pointer-shaped validation issues as a single submission, scopes the
// item read to the submitter, replays idempotently, refuses an oversized batch,
// lets a malformed item fail only itself, and posts exactly the two accepted
// batch returns.
func TestFilingJ09AgentBulkFilingThroughHTTP(t *testing.T) {
	t.Parallel()
	a, dir := j9Start(t)
	clients := j9RegisterClients(t, a, dir)
	representative := j9RegisterRepresentative(t, a, dir)
	agentRef := j9RegisterPractitioner(t, a, representative)
	mandates := j9SeedMandates(t, a, clients, agentRef)
	a.clock.Set(time.Date(2026, 12, 15, 13, 6, 0, 0, time.UTC))
	j9DrainInbound(t, a, 23, 7)

	clk := newFilingClock(t, a)
	clk.atLocal("2027-01-05", "09:00:00")
	clk.runDailyWork()
	obligations := j9Obligations(t, a, clients)

	j9FileT1Single(t, a, clients[0], obligations[0], mandates[0])
	j9AssertSingleRefusedWithoutMandate(t, a, obligations)

	mainItems := j9MainBatchInput(t, clients)
	body := journeyBody(t, "submit batch", filing.SubmissionBatchInput{Items: mainItems})
	beforeMissing := filingSnapshot(t, a)
	missing, err := a.do(t.Context(), http.MethodPost, j9BatchesPath, j9AgentToken, body, "")
	if err != nil {
		t.Fatalf("submit batch without key: %v", err)
	}
	j9AssertProblemIssue(t, "submit batch without key", missing,
		http.StatusBadRequest, "/idempotency_key", "idempotency_key_required")
	if after := filingSnapshot(t, a); after != beforeMissing {
		t.Fatalf("missing batch key changed state: before=%+v after=%+v", beforeMissing, after)
	}
	first, view := j9SubmitBatch(t, a, mainItems, "j9-batch", http.StatusAccepted)
	j9AssertBatchAccepted(t, first, view, 5)
	j9AssertPendingBatchAndScoping(t, a, view, 5)

	clk.runDailyWork()
	finished := j9WaitBatchCompleted(t, a, clk, view.Reference)
	if finished.State != filing.SubmissionBatchStateCompleted ||
		finished.TotalCount != 5 || finished.AcceptedCount != 2 ||
		finished.RefusedCount != 3 {
		t.Fatalf("finished main batch = %+v", finished)
	}
	beforeItems := filingSnapshot(t, a)
	t2Return, t3Return := j9AssertMainBatchOutcomes(t, a, clients, view.Reference)
	if after := filingSnapshot(t, a); after != beforeItems {
		t.Fatalf("listing completed batch items changed state: before=%+v after=%+v",
			beforeItems, after)
	}
	j9AssertBatchRows(t, a, clients, view.Reference)
	j9ReplayMainBatch(t, a, first, view, mainItems)

	postingsBefore := readJSONCount(t, a.accountingStore,
		`SELECT count(*) FROM accounting.journal WHERE kind = 'post'`)
	j9AssertBatchPostings(t, a, clients, t2Return, t3Return, postingsBefore)
	j9AssertOversizedBatchRefused(t, a, clients)
	j9AssertMalformedBatchOutcomes(t, a, clk, clients)
}
