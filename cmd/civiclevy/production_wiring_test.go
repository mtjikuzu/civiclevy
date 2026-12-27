package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

// wiringWait bounds each wait for background work. The dispatcher polls every
// wiringPoll, so a wired hook acts well inside it; an unwired one never does.
const (
	wiringWait = 15 * time.Second
	wiringPoll = "50ms"
)

// bootedService is the binary's composition, started through runWithListener
// on a migrated PostgreSQL database, plus a store for durable assertions.
type bootedService struct {
	base      string
	db        *store.Store
	companies string
	client    *http.Client
}

// lockedBuffer collects the service log so a failing test can show it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// shortRetryPack loads the reference country pack with the external check
// retry delays shortened to two seconds and one second, so a retry falls due
// while the test waits. The binary runs on the wall clock and the pack is the
// production setting that paces retries.
func shortRetryPack(t *testing.T) packLoader {
	t.Helper()
	data, err := os.ReadFile("../../internal/countrypack/packs/republic-of-example.json")
	if err != nil {
		t.Fatalf("read reference pack: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("decode reference pack: %v", err)
	}
	checks, ok := m["checks"].(map[string]any)
	if !ok {
		t.Fatal("reference pack has no checks section")
	}
	checks["retryDelaySeconds"] = []int{2, 1}
	if data, err = json.Marshal(m); err != nil {
		t.Fatalf("encode pack: %v", err)
	}
	return func(c clock.Clock) (*countrypack.Pack, error) { return countrypack.Load(data, c) }
}

// bootService starts the service exactly as main does, with synthetic
// principals, a short dispatcher poll, a local company registry directory
// and short external check retry delays.
func bootService(t *testing.T) *bootedService {
	t.Helper()
	loader := shortRetryPack(t)
	dbURL := storetest.MigratedURL(t)
	companies := t.TempDir()
	env := map[string]string{
		"DATABASE_URL":                     dbURL,
		"CIVICLEVY_SYNTHETIC_PRINCIPALS":   "enabled",
		"CIVICLEVY_DELIVERY_POLL_INTERVAL": wiringPoll,
		"CIVICLEVY_COMPANY_DIR":            companies,
	}
	l := listenLocal(t)
	logs := &lockedBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		errc <- runWithListener(ctx, func(key string) string { return env[key] }, logs, l, loader)
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-errc; err != nil {
			t.Errorf("runWithListener = %v, want nil after cancellation", err)
		}
		if t.Failed() {
			t.Logf("service log:\n%s", logs.String())
		}
	})
	base := "http://" + l.Addr().String()
	waitForStatus(t, base+"/readyz", http.StatusOK)
	db, err := store.New(t.Context(), dbURL)
	if err != nil {
		t.Fatalf("open assertion store: %v", err)
	}
	t.Cleanup(db.Close)
	return &bootedService{base: base, db: db, companies: companies, client: &http.Client{Timeout: 5 * time.Second}}
}

// call sends one JSON request as the synthetic principal named by token and
// fails the test unless the response has the wanted status.
func (s *bootedService) call(t *testing.T, method, path, token string, body any, want int) map[string]any {
	t.Helper()
	var reader io.Reader = http.NoBody
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode %s %s body: %v", method, path, err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, s.base+path, reader)
	if err != nil {
		t.Fatalf("build %s %s: %v", method, path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set(auth.SyntheticPrincipalHeader, token)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	data, err := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatalf("read %s %s: %v", method, path, err)
	}
	if resp.StatusCode != want {
		t.Fatalf("%s %s as %s = %d, want %d; body=%s", method, path, token, resp.StatusCode, want, data)
	}
	out := map[string]any{}
	if len(bytes.TrimSpace(data)) > 0 && data[0] == '{' {
		if err := json.Unmarshal(data, &out); err != nil {
			t.Fatalf("decode %s %s: %v; body=%s", method, path, err, data)
		}
	}
	return out
}

// holds reports whether query, which returns one boolean, is true now.
func (s *bootedService) holds(t *testing.T, query string, args ...any) bool {
	t.Helper()
	var ok bool
	if err := s.db.QueryRow(t.Context(), query, args...).Scan(&ok); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return ok
}

// waitUntil polls the database until query is true, failing with what when
// background work does not produce the outcome within wiringWait.
func (s *bootedService) waitUntil(t *testing.T, what, query string, args ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), wiringWait)
	defer cancel()
	for !s.holds(t, query, args...) {
		select {
		case <-ctx.Done():
			t.Fatalf("%s: not observed within %s", what, wiringWait)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (s *bootedService) writeCompany(t *testing.T, number, name string) {
	t.Helper()
	record := fmt.Sprintf(`{"company_number":%q,"verified":true,"legal_name":%q,`+
		`"incorporation_date":"2020-01-01","status":"active","directors":["Ada Example"]}`, number, name)
	if err := os.WriteFile(filepath.Join(s.companies, number+".json"), []byte(record), 0o600); err != nil {
		t.Fatalf("write company record: %v", err)
	}
}

func wiringOrganisation(name, number, email string) map[string]any {
	return map[string]any{
		"registered_name": name,
		"legal_form":      "company",
		"ownership": []map[string]any{
			{"role": "senior_managing_official", "full_name": "Example Manager", "identifier": "M01"},
			{"role": "public_officer", "full_name": "Example Officer", "identifier": "P01"},
		},
		"incorporation_country": "HOME",
		"company_number":        number,
		"incorporation_date":    "2020-01-01",
		"residence_status":      "resident",
		"residence_country":     "HOME",
		"evidence":              map[string]any{"reference": "COMPANY12345"},
		"addresses": []any{map[string]any{
			"use": "physical", "first_line": "1 Main St", "locality": "Town",
			"region": "NORTH", "postal_code": "12345", "country": "HOME",
		}},
		"contact":            map[string]any{"email": email, "phone": "+12345678"},
		"economic_activity":  true,
		"primary_sector":     "4690",
		"annual_turnover":    "500000.00",
		"employee_count":     0,
		"import_intent":      true,
		"export_intent":      false,
		"expected_refund":    "0.00",
		"bank_reference":     "BANK00000003",
		"financial_year_end": "02-28",
	}
}

// wiringJourney carries the records one step creates for the next.
type wiringJourney struct {
	application, tin, taxpayer, customs string
}

func text(t *testing.T, body map[string]any, key string) string {
	t.Helper()
	v, ok := body[key].(string)
	if !ok || v == "" {
		t.Fatalf("response field %q missing in %v", key, body)
	}
	return v
}

// TestProductionWiringRunsSchedulerAndDispatcherHooks proves the composition
// in main, not the services behind it: each row is background work that only
// happens because runWithListener starts the daily scheduler or registers the
// hook on the event dispatcher. Steps share one running service and run in
// order, each building on the records the previous one made. To prove a new
// hook, add a row that drives its trigger through HTTP and waits for the
// durable outcome only that hook produces.
// TestBootedServiceServesTheFilingRoutes proves the binary mounts Filing's HTTP
// surface and not only the registry's. Each path answers 403 to an applicant,
// which only a mounted route can do; an unmounted one answers 404.
func TestBootedServiceServesTheFilingRoutes(t *testing.T) {
	t.Parallel()
	s := bootService(t)
	for _, path := range []string{
		"/api/v1/filing-work",
		"/api/v1/reports/filing-performance",
	} {
		s.call(t, http.MethodGet, path, "applicant-1", nil, http.StatusForbidden)
	}
}

func TestProductionWiringRunsSchedulerAndDispatcherHooks(t *testing.T) {
	t.Parallel()
	s := bootService(t)
	j := &wiringJourney{}
	steps := []struct {
		name string
		run  func(t *testing.T, s *bootedService, j *wiringJourney)
	}{
		{"startup catch-up runs the registration daily run", func(t *testing.T, s *bootedService, _ *wiringJourney) {
			t.Helper()
			s.waitUntil(t, "daily run state recorded",
				`SELECT last_run_day IS NOT NULL AND last_run_at IS NOT NULL FROM daily_run_state WHERE id = 1`)
		}},
		{"startup catch-up runs the task notice escalation job", func(t *testing.T, s *bootedService, _ *wiringJourney) {
			t.Helper()
			s.waitUntil(t, "completed escalation window",
				`SELECT count(*) = 1 FROM job_run WHERE job = 'task_notice_escalation' AND completed_at IS NOT NULL`)
		}},
		{"startup catch-up finishes suspense ageing", wiringSuspenseAgeing},
		{"DispatchNotices sends the approved registration's owner notice", wiringOwnerNotice},
		{"DispatchDeregistrationFiling delivers the closure's Filing instruction", wiringFilingInstruction},
		{"DispatchCustomsHolds delivers the restriction's customs hold", wiringCustomsHold},
		{"RetryCompanyEntry retries an offline company lookup", wiringCompanyRetry},
		// The review retry step approves its draft, freeing applicant-1 for the
		// verification retry step's draft.
		{"DispatchDueRiskDeliveries retries a due review alert", wiringRiskRetry},
		{"DispatchDueChecks retries a due verification attempt", wiringVerificationRetry},
	}
	for _, step := range steps {
		if !t.Run(step.name, func(t *testing.T) { step.run(t, s, j) }) {
			t.FailNow()
		}
	}
}

// Read through the officer API so the assertion store keeps its registry role.
func wiringSuspenseAgeing(t *testing.T, s *bootedService, _ *wiringJourney) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), wiringWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+"/api/v1/accounting-jobs?kind=suspense_ageing", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(auth.SyntheticPrincipalHeader, "accounting-a")
	for {
		resp, err := s.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var runs []struct {
			State string `json:"state"`
		}
		err = json.NewDecoder(resp.Body).Decode(&runs)
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("suspense jobs = %d, %v", resp.StatusCode, err)
		}
		if len(runs) == 1 && runs[0].State == "finished" {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("startup suspense runs = %+v", runs)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// wiringOwnerNotice approves a registration through the maker/checker routes.
// The dispatcher hands the completion event to the owner notice receiver,
// only the DispatchNotices hook moves the queued email from pending to sent,
// and the provider's delivered callback then completes it.
func wiringOwnerNotice(t *testing.T, s *bootedService, j *wiringJourney) {
	t.Helper()
	// The local verification providers recognise the reference organisation.
	s.writeCompany(t, "00001234", "Example Holdings Ltd")
	draft := s.call(t, http.MethodPost, "/api/v1/parties/drafts", "applicant-1", map[string]any{
		"kind": "organisation", "purpose": "full",
		"profile": wiringOrganisation("Example Holdings Ltd", "00001234", "office@example.test"),
	}, http.StatusCreated)
	j.application = text(t, draft, "reference")
	s.call(t, http.MethodPost, "/api/v1/registrations/"+j.application+"/submit", "applicant-1",
		map[string]any{"revision": 1}, http.StatusOK)
	s.call(t, http.MethodPost, "/api/v1/registrations/"+j.application+"/approve", "maker-a",
		map[string]any{"revision": 1}, http.StatusForbidden)
	approved := s.call(t, http.MethodPost, "/api/v1/registrations/"+j.application+"/approve", "checker-a",
		map[string]any{"revision": 1}, http.StatusOK)
	taxpayer, ok := approved["taxpayer"].(map[string]any)
	if !ok || approved["state"] != "completed" {
		t.Fatalf("approved application = %v", approved)
	}
	j.tin = text(t, taxpayer, "tin")
	j.taxpayer = text(t, taxpayer, "reference")

	const notice = `SELECT n.id FROM owner_notice n JOIN domain_events_outbox e USING (event_id)
 WHERE e.subject = $1 AND n.family = 'registration_completed' AND n.channel = 'email'`
	s.waitUntil(t, "owner notice sent by the dispatch hook",
		`SELECT EXISTS (SELECT 1 FROM owner_notice WHERE state = 'sent' AND attempts = 1 AND id = (`+notice+`))`, j.application)
	var id int64
	if err := s.db.QueryRow(t.Context(), notice, j.application).Scan(&id); err != nil {
		t.Fatalf("owner notice id: %v", err)
	}
	callback := fmt.Sprintf("/api/v1/owner-notices/%d/callback", id)
	delivered := map[string]any{"attempt": 1, "state": "delivered"}
	s.call(t, http.MethodPost, callback, "supervisor-a", delivered, http.StatusForbidden)
	s.call(t, http.MethodPost, callback, "service", delivered, http.StatusOK)
	if !s.holds(t, `SELECT n.state = 'delivered' AND (SELECT count(*) FROM owner_notice_history h
 WHERE h.notice_id = n.id AND h.state = 'delivered') = 1 FROM owner_notice n WHERE n.id = $1`, id) {
		t.Fatal("owner notice not stored as delivered with one delivered history entry")
	}
}

// wiringFilingInstruction activates Income Tax, which files on a recurring
// cadence, and Customs and Excise for the next step. A maker then proposes
// closing Income Tax: the proposal commits one final-period Filing
// instruction and only the DispatchDeregistrationFiling hook marks it
// delivered to Filing.
func wiringFilingInstruction(t *testing.T, s *bootedService, j *wiringJourney) {
	t.Helper()
	// The binary runs on the wall clock, so today is the service's today.
	today := clock.RealClock{}.Now().UTC().Format(time.DateOnly)
	batch := s.call(t, http.MethodPost, "/api/v1/taxpayers/"+j.tin+"/tax-types", "applicant-1", map[string]any{
		"selections": []any{
			map[string]any{"type": "income_tax", "requested_start": today},
			map[string]any{"type": "customs_excise", "requested_start": today},
		},
	}, http.StatusOK)
	regs, ok := batch["registrations"].([]any)
	if !ok || len(regs) != 2 {
		t.Fatalf("tax type batch = %v", batch)
	}
	byType := map[string]string{}
	for _, item := range regs {
		reg, _ := item.(map[string]any)
		ref := text(t, reg, "reference")
		active := s.call(t, http.MethodPost, "/api/v1/taxpayers/"+j.tin+"/tax-types/"+ref+"/approve", "checker-a",
			map[string]any{"revision": 1}, http.StatusOK)
		if active["state"] != "active" {
			t.Fatalf("approved tax type = %v", active)
		}
		byType[text(t, active, "type")] = ref
	}
	j.customs = byType["customs_excise"]
	typePath := "/api/v1/taxpayers/" + j.tin + "/tax-types/" + byType["income_tax"]
	proposal := map[string]any{
		"revision": 1, "proposed_state": "closed", "reason": "type cessation",
		"supporting_reference": "CEASE-WIRING", "event_date": today,
		"verification": map[string]any{
			"source": "documentary_evidence", "evidence_items": []string{"closure_evidence"},
			"evidence_references": []string{"CEASE-WIRING"}, "event_date": today,
		},
	}
	s.call(t, http.MethodPost, typePath+"/status-requests", "applicant-1", proposal, http.StatusForbidden)
	proposed := s.call(t, http.MethodPost, typePath+"/status-requests", "maker-a", proposal, http.StatusOK)
	if proposed["decision_state"] != "pending" {
		t.Fatalf("closure proposal = %v", proposed)
	}
	waitForFilingInstructionDelivery(t, s, j.taxpayer)
}

func waitForFilingInstructionDelivery(t *testing.T, s *bootedService, taxpayer string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), wiringWait)
	defer cancel()
	for {
		var count int64
		var complete bool
		err := s.db.QueryRow(ctx,
			`SELECT count(*), COALESCE(bool_and(delivered_at IS NOT NULL), false)
			 FROM deregistration_filing_instruction
			 WHERE taxpayer = $1 AND instruction = 'truncate'`, taxpayer).Scan(&count, &complete)
		if err != nil {
			t.Fatalf("read Filing instruction delivery: %v", err)
		}
		if count == 1 && complete {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("Filing instruction delivered by the dispatch hook: count=%d complete=%v", count, complete)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// wiringCustomsHold simulates a Customs outage, restricts the taxpayer by an
// approved suspension and checks the hold is queued, not delivered. When
// Customs recovers, only the DispatchCustomsHolds hook delivers it.
func wiringCustomsHold(t *testing.T, s *bootedService, j *wiringJourney) {
	t.Helper()
	if _, err := s.db.Exec(t.Context(), `UPDATE customs_hold_receiver SET available = false`); err != nil {
		t.Fatalf("simulate Customs outage: %v", err)
	}
	statusPath := "/api/v1/taxpayers/" + j.tin + "/status-requests"
	request := s.call(t, http.MethodPost, statusPath, "maker-a", map[string]any{
		"revision": 1, "proposed_state": "suspended", "reason": "wiring compliance suspension",
	}, http.StatusOK)
	decision := map[string]any{"revision": 1, "reason": "suspension verified"}
	approve := statusPath + "/" + text(t, request, "reference") + "/approve"
	s.call(t, http.MethodPost, approve, "maker-a", decision, http.StatusForbidden)
	view := s.call(t, http.MethodPost, approve, "checker-a", decision, http.StatusOK)
	if view["status"] != "suspended" {
		t.Fatalf("approved suspension = %v", view)
	}
	const hold = `SELECT %s FROM customs_hold WHERE taxpayer = $1 AND action = 'taxpayer_suspended'`
	if !s.holds(t, fmt.Sprintf(hold, "count(*) = 1 AND bool_and(delivered_at IS NULL)"), j.taxpayer) {
		t.Fatal("suspension did not queue exactly one undelivered customs hold during the outage")
	}
	if _, err := s.db.Exec(t.Context(), `UPDATE customs_hold_receiver SET available = true`); err != nil {
		t.Fatalf("end Customs outage: %v", err)
	}
	s.waitUntil(t, "customs hold delivered by the dispatch hook",
		fmt.Sprintf(hold, "count(*) = 1 AND bool_and(delivered_at IS NOT NULL)"), j.taxpayer)
	if !s.holds(t, `SELECT count(*) = 1 FROM customs_hold_receipt r JOIN customs_hold h USING (position)
 WHERE h.taxpayer = $1 AND r.trader_id = $2 AND r.instruction = 'hold_new_declarations'`, j.taxpayer, j.tin) {
		t.Fatal("Customs did not receive exactly one hold instruction for the trader")
	}
}

// wiringCompanyRetry enters a company the local registry cannot answer for, so
// the lookup is recorded as pending with a retry due. The registry then gains
// the record; when the retry falls due, only the RetryCompanyEntry hook
// retries it, on the same draft revision and correlation.
func wiringCompanyRetry(t *testing.T, s *bootedService, _ *wiringJourney) {
	t.Helper()
	draft := s.call(t, http.MethodPost, "/api/v1/parties/drafts", "applicant-2", map[string]any{
		"kind": "organisation", "purpose": "full",
		"profile": wiringOrganisation("Retry Traders Ltd", "00005678", "retry@example.test"),
	}, http.StatusCreated)
	ref := text(t, draft, "reference")
	const attempt = `SELECT %s FROM company_entry_attempt WHERE application = $1 AND revision = 1 AND attempt = %d`
	if !s.holds(t, fmt.Sprintf(attempt, "count(*) = 1 AND bool_and(outcome = 'pending' AND retry_at IS NOT NULL)", 1), ref) {
		t.Fatal("offline company lookup did not record one pending attempt with a retry due")
	}
	// The registry answers before the two-second retry falls due.
	s.writeCompany(t, "00005678", "Retry Traders Ltd")
	s.waitUntil(t, "company lookup retried by the hook",
		fmt.Sprintf(attempt, "count(*) = 1 AND bool_and(outcome = 'verified')", 2), ref)
	if !s.holds(t, `SELECT count(DISTINCT correlation) = 1 AND count(*) = 2 FROM company_entry_attempt WHERE application = $1`, ref) {
		t.Fatal("retry did not reuse the original correlation")
	}
	read := s.call(t, http.MethodGet, "/api/v1/parties/drafts/"+ref, "applicant-2", nil, http.StatusOK)
	check, _ := read["company_check"].(map[string]any)
	if check["outcome"] != "verified" || !strings.Contains(fmt.Sprint(check["facts"]), "Retry Traders Ltd") {
		t.Fatalf("draft company check after retry = %v", read["company_check"])
	}
}

// wiringVerificationRetry submits an organisation and simulates a provider
// outage that left its company check retryable with the retry instant already
// passed. Only the DispatchDueChecks hook retries it, writing the next attempt
// under the retry_dispatcher principal.
func wiringVerificationRetry(t *testing.T, s *bootedService, _ *wiringJourney) {
	t.Helper()
	draft := s.call(t, http.MethodPost, "/api/v1/parties/drafts", "applicant-1", map[string]any{
		"kind": "organisation", "purpose": "full",
		"profile": wiringOrganisation("Example Holdings Ltd", "00001234", "verification-retry@example.test"),
	}, http.StatusCreated)
	ref := text(t, draft, "reference")
	submitted := s.call(t, http.MethodPost, "/api/v1/registrations/"+ref+"/submit", "applicant-1",
		map[string]any{"revision": 1}, http.StatusOK)
	if state := fmt.Sprint(submitted["state"]); state != "held" && state != "submitted" {
		t.Fatalf("submitted application state = %q, want held or submitted", state)
	}
	err := s.db.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE verification_check
			SET outcome = 'unavailable', reason = 'unavailable', deadline = NULL,
			    next_retry = now() - interval '1 second', resolved_at = now(),
			    evidence_token = '', exhausted = false, updated_at = now()
			WHERE application = $1 AND revision = 1 AND provider = 'company'
			  AND cycle = 1 AND attempt = 1 AND outcome = 'passed'`, ref)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("updated %d passed company attempts, want 1", tag.RowsAffected())
		}
		return nil
	})
	if err != nil {
		t.Fatalf("simulate due verification retry: %v", err)
	}
	const attempt = `SELECT %s FROM verification_check
	 WHERE application = $1 AND provider = 'company' AND cycle = 1 AND attempt = %d`
	s.waitUntil(t, "verification attempt retried by the dispatch hook",
		fmt.Sprintf(attempt, "count(*) = 1 AND bool_and(outcome = 'passed' AND next_retry IS NULL)", 2), ref)
	if !s.holds(t, `SELECT count(*) = 1 FROM history_record
	 WHERE target = $1 AND action = 'registration_verification' AND purpose = 'company'
	   AND actor = 'retry_dispatcher' AND outcome = 'passed'`, ref) {
		t.Fatal("retried verification attempt was not recorded under retry_dispatcher")
	}
}

// wiringRiskRetry approves an individual whose expected refund triggers a
// joint review, then simulates a lost first delivery attempt with the retry
// instant already passed. Only the DispatchDueRiskDeliveries hook retries it,
// writing the second attempt and its audit entry under retry_dispatcher.
func wiringRiskRetry(t *testing.T, s *bootedService, _ *wiringJourney) {
	t.Helper()
	profile := map[string]any{
		"given_names":       "Ada",
		"family_name":       "Lovelace",
		"birth_date":        "1990-01-01",
		"residence_status":  "resident",
		"residence_country": "HOME",
		"identity": map[string]any{
			"document_kind": "card", "issuing_country": "HOME", "document_number": "000000001",
		},
		"evidence": map[string]any{"reference": "PROOF12345"},
		"addresses": []any{map[string]any{
			"use": "physical", "first_line": "2 Corrected St", "locality": "Town",
			"region": "NORTH", "postal_code": "12345", "country": "HOME",
		}},
		"contact":           map[string]any{"email": "risk-retry@example.test", "phone": "+12345679"},
		"economic_activity": true,
		"primary_sector":    "6201",
		"annual_turnover":   "100000.00",
		"employee_count":    3,
		"import_intent":     true,
		"export_intent":     false,
		"expected_refund":   "50000.00",
		"bank_reference":    "BANKREF12345",
	}
	draft := s.call(t, http.MethodPost, "/api/v1/parties/drafts", "applicant-1", map[string]any{
		"kind": "individual", "purpose": "full", "profile": profile,
	}, http.StatusCreated)
	ref := text(t, draft, "reference")
	submitted := s.call(t, http.MethodPost, "/api/v1/registrations/"+ref+"/submit", "applicant-1",
		map[string]any{"revision": 1}, http.StatusOK)
	if submitted["state"] != "submitted" {
		t.Fatalf("risk profile submission = %v, want state submitted", submitted)
	}
	approved := s.call(t, http.MethodPost, "/api/v1/registrations/"+ref+"/approve", "checker-a",
		map[string]any{"revision": 1}, http.StatusOK)
	if approved["state"] != "completed" {
		t.Fatalf("risk profile approval = %v, want completed", approved)
	}
	var event string
	if err := s.db.QueryRow(t.Context(),
		`SELECT event_reference FROM review_delivery WHERE application = $1`, ref).Scan(&event); err != nil {
		t.Fatalf("load review delivery: %v", err)
	}
	if !s.holds(t, `SELECT d.state = 'acknowledged' AND d.attempts = 1 AND d.receipt_reference <> ''
	 AND (SELECT count(*) FROM review_delivery_attempt a
	      WHERE a.event_reference = d.event_reference AND a.attempt_number = 1
	        AND a.outcome = 'acknowledged') = 1
	 FROM review_delivery d WHERE d.event_reference = $1`, event) {
		t.Fatal("approval did not acknowledge the initial review delivery attempt")
	}
	initialAudit := initialRiskAudit(t, s, event)
	rewindReviewDelivery(t, s, event)
	s.waitUntil(t, "review delivery retried by the dispatch hook",
		`SELECT count(*) = 1 AND bool_and(outcome = 'acknowledged' AND receipt_reference <> '')
		 FROM review_delivery_attempt WHERE event_reference = $1 AND attempt_number = 2`, event)
	if !s.holds(t, `SELECT d.state = 'acknowledged' AND d.attempts = 2 AND d.next_retry IS NULL
	 AND d.acknowledged_at IS NOT NULL AND d.receipt_reference <> ''
	 AND (SELECT count(*) FROM review_delivery_receipt r
	      WHERE r.event_reference = d.event_reference AND r.receipt_reference = d.receipt_reference) = 1
	 AND (SELECT count(*) FROM joint_risk_receiver_event e
	      WHERE e.event_reference = d.event_reference) = 1
	 FROM review_delivery d WHERE d.event_reference = $1`, event) {
		t.Fatal("retried review delivery did not acknowledge once with one receipt and receiver event")
	}
	if !s.holds(t, `SELECT count(*) = 1 AND bool_and(actor = 'retry_dispatcher')
	 FROM mutation_audit
	 WHERE id > $2 AND target = $1 AND action = 'risk_delivery_attempted'`, event, initialAudit) {
		t.Fatal("retried review delivery attempt was not audited under retry_dispatcher")
	}
	if !s.holds(t, `SELECT count(*) = 2 FROM mutation_audit
	 WHERE target = $1 AND action = 'risk_delivery_attempted'`, event) {
		t.Fatal("review delivery attempts were not audited exactly once each")
	}
}

// initialRiskAudit records the audit row of the approval's delivery attempt.
// The initial attempt runs after the approval transaction commits, so the
// retry loop can deliver it under retry_dispatcher before the approval's own
// attempt; the retry assertion below must count only rows written after this.
func initialRiskAudit(t *testing.T, s *bootedService, event string) int64 {
	t.Helper()
	var id int64
	if err := s.db.QueryRow(t.Context(),
		`SELECT COALESCE(max(id), 0) FROM mutation_audit
		 WHERE target = $1 AND action = 'risk_delivery_attempted'`, event).Scan(&id); err != nil {
		t.Fatalf("load initial review delivery audit: %v", err)
	}
	if id == 0 {
		t.Fatal("approval did not audit the initial review delivery attempt")
	}
	return id
}

// rewindReviewDelivery turns the acknowledged first attempt into an
// unavailable attempt with its retry already due.
func rewindReviewDelivery(t *testing.T, s *bootedService, event string) {
	t.Helper()
	err := s.db.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		for _, statement := range []string{
			`DELETE FROM review_delivery_receipt WHERE event_reference = $1`,
			`DELETE FROM joint_risk_receiver_event WHERE event_reference = $1`,
			`UPDATE review_delivery_attempt
			 SET outcome = 'failed', reason = 'unavailable', receipt_reference = '',
			     next_retry = now() - interval '1 second'
			 WHERE event_reference = $1 AND attempt_number = 1 AND outcome = 'acknowledged'`,
			`UPDATE review_delivery
			 SET state = 'pending', next_retry = now() - interval '1 second',
			     acknowledged_at = NULL, receipt_reference = '',
			     withholding_reason = '', withheld_at = NULL, updated_at = now()
			 WHERE event_reference = $1 AND state = 'acknowledged'`,
		} {
			tag, err := tx.Exec(ctx, statement, event)
			if err != nil {
				return err
			}
			if strings.HasPrefix(statement, "UPDATE") && tag.RowsAffected() != 1 {
				return fmt.Errorf("updated %d rows for %q, want 1", tag.RowsAffected(), statement)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("simulate due review retry: %v", err)
	}
}

// TestRunRefusesInvalidWiringConfiguration proves startup with a database
// stops, rather than serving, when the services cannot be wired.
func TestRunRefusesInvalidWiringConfiguration(t *testing.T) {
	t.Parallel()
	dbURL := migratedDatabaseURL(t, "")
	env := map[string]string{"DATABASE_URL": dbURL, "CIVICLEVY_FIELD_KEYS": "not json"}
	err := runWithListener(t.Context(), func(key string) string { return env[key] }, io.Discard, listenLocal(t))
	if err == nil || !strings.Contains(err.Error(), "invalid field key configuration") {
		t.Fatalf("runWithListener with invalid field keys = %v, want the configuration error", err)
	}
}
