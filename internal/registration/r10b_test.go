package registration

import (
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	passIssueKey      = "issue-march"
	passUseKey        = "record-use"
	passUsePath       = "/pass/use"
	revokePath        = "/pass/revocation"
	approveRevokePath = revokePath + "/approve"
)

func marchPass(t *testing.T, s *testServer, c *mutableClock) Application {
	t.Helper()
	c.Set(time.Date(2026, time.March, 1, 18, 0, 0, 0, time.UTC))
	ref := submitLightEntry(t, s)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), approveBody(t, 1), passIssueKey)
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.Pass == nil || app.Pass.Starts != "2026-03-01" || app.Pass.Ends != "2026-03-31" || app.Pass.State != passLive {
		t.Fatalf("issue: %+v", app.Pass)
	}
	return app
}

func readMarchPass(t *testing.T, s *testServer, token, path, state string) Application {
	t.Helper()
	rec := s.request(t, token, http.MethodGet, path, "", "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.Pass == nil || app.Pass.State != state {
		t.Fatalf("pass: %+v, want %s", app.Pass, state)
	}
	return app
}

func TestR10bReadExpiryBeforeJobAndDailyOnce(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	c := useMutableClock(t, s)
	app := marchPass(t, s, c)
	path := "/api/v1/registrations/" + app.Reference
	end := time.Date(2026, time.March, 31, 0, 0, 0, 0, time.UTC)
	c.Set(end.Add(-time.Nanosecond))
	readMarchPass(t, s, tokenOwner, path, passLive)
	c.Set(end.In(time.FixedZone("west", -3600)))
	readMarchPass(t, s, tokenOwner, path, passExpired)
	replay := s.request(t, tokenCheckerA, http.MethodPost, approvePath(app.Reference), approveBody(t, 1), passIssueKey)
	assertStatus(t, replay, http.StatusOK)
	if decodeApp(t, replay).Pass.State != passExpired {
		t.Fatal("cached live response at expiry")
	}
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, path+passUsePath, actionBody(t, 1, "prior evidence"), ""), http.StatusConflict)
	if scalarInt(t, s.store, `SELECT count(*) FROM trading_pass WHERE state='live' AND revision=1`) != 1 {
		t.Fatal("reads changed stored state")
	}
	result := r9bRunDailyHTTP(t, s)
	if result.ExpiredPassCount != 1 || len(result.Order) != 1 || result.Order[0].Target != app.Pass.Identifier {
		t.Fatalf("expiry: %+v", result)
	}
	if r9bRunDailyHTTP(t, s).ExpiredPassCount != 0 {
		t.Fatal("duplicate expiry")
	}
	got := readMarchPass(t, s, tokenAuditorA, path, passExpired)
	if got.Pass.Revision != 2 || len(got.PassHistory) != 2 || got.PassHistory[1].Action != actionPassExpired {
		t.Fatalf("expiry history: %+v", got.PassHistory)
	}
}

func TestR10bRevocationSurvivesReplayReRequestAndDailyCatchUp(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	c := useMutableClock(t, s)
	app := marchPass(t, s, c)
	path := "/api/v1/registrations/" + app.Reference
	use := actionBody(t, 1, "presentation-42")
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, path+passUsePath, use, passUseKey), http.StatusOK)
	assertStatus(t, s.request(t, tokenMakerCheckerA, http.MethodPost, path+revokePath, actionBody(t, 1, "lost document"), ""), http.StatusOK)
	decision := actionBody(t, 1, "verified loss")
	assertStatus(t, s.request(t, tokenMakerCheckerA, http.MethodPost, path+approveRevokePath, decision, ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path+approveRevokePath, decision, "decision"), http.StatusOK)
	before := readMarchPass(t, s, tokenAuditorA, path, passRevoked)
	if len(before.PassHistory) != 4 || before.PassHistory[1].Reason != "presentation-42" || before.PassHistory[1].Actor != "principal-owner" || before.PassHistory[1].Action != actionPassUsed || before.PassHistory[3].Action != actionPassRevoked {
		t.Fatalf("history: %+v", before.PassHistory)
	}
	for _, tc := range []struct{ actor, route, body, key string }{
		{tokenCheckerA, approvePath(app.Reference), approveBody(t, 1), passIssueKey},
		{tokenOwner, path + passUsePath, use, passUseKey},
		{tokenCheckerA, path + approveRevokePath, decision, "decision"},
	} {
		rec := s.request(t, tc.actor, http.MethodPost, tc.route, tc.body, tc.key)
		assertStatus(t, rec, http.StatusOK)
		if p := decodeApp(t, rec).Pass; p == nil || *p != *before.Pass {
			t.Fatalf("stale replay: %+v", p)
		}
	}
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, path+passUsePath, actionBody(t, 2, "new use"), ""), http.StatusConflict)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, lightPath, mustJSON(t, lightEntry()), "new-request"), http.StatusConflict)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(app.Reference), approveBody(t, 1), "retry"), http.StatusConflict)
	c.Set(fixedInstant)
	for range 2 {
		if r9bRunDailyHTTP(t, s).ExpiredPassCount != 0 {
			t.Fatal("expired revoked pass")
		}
	}
	after := readMarchPass(t, s, tokenAuditorA, path, passRevoked)
	if !reflect.DeepEqual(before.PassHistory, after.PassHistory) || *after.Pass != *before.Pass {
		t.Fatal("changed history or pass")
	}
	if scalarInt(t, s.store, `SELECT count(*) FROM pass_revocation r JOIN pass_revocation_request q USING(identifier,maker,target_revision) WHERE identifier=$1 AND maker='principal-maker-checker-a' AND checker='principal-checker-a' AND q.reason='lost document' AND r.reason='verified loss'`, app.Pass.Identifier) != 1 || scalarInt(t, s.store, `SELECT next_serial FROM pass_sequence`) != 2 {
		t.Fatal("lost decision or allocated a replacement")
	}
	if _, err := s.store.Exec(t.Context(), `DELETE FROM pass_revocation`); err == nil {
		t.Fatal("mutable revocation")
	}
}

func TestR10bRevocationDatabaseChecks(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	c := useMutableClock(t, s)
	app := marchPass(t, s, c)
	const proposal = `INSERT INTO pass_revocation_request (identifier,target_revision,maker,reason,requested_at)
		VALUES ($1,1,$2,$3,$4)`
	const decision = `INSERT INTO pass_revocation (identifier,target_revision,maker,checker,reason,revoked_at)
		VALUES ($1,1,'maker',$2,$3,$4)`
	assertRejected := func(query, actor, reason string) {
		t.Helper()
		_, err := s.store.Exec(t.Context(), query, app.Pass.Identifier, actor, reason, c.Now())
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Fatalf("expected check violation for actor %q and reason %q, got %v", actor, reason, err)
		}
	}
	assertRejected(proposal, "", "lost")
	assertRejected(proposal, "maker", "   ")
	if _, err := s.store.Exec(t.Context(), proposal, app.Pass.Identifier, "maker", "lost", c.Now()); err != nil {
		t.Fatal(err)
	}
	assertRejected(decision, "", "verified")
	assertRejected(decision, "maker", "verified")
	assertRejected(decision, "checker", "   ")
}

func TestR10bLiveOnlyAndIndependentDecision(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	c := useMutableClock(t, s)
	app := marchPass(t, s, c)
	path := "/api/v1/registrations/" + app.Reference
	body := actionBody(t, 1, "evidence")
	for _, tc := range []struct {
		actor, route, body string
		status             int
	}{
		{tokenOwner, revokePath, body, http.StatusForbidden},
		{tokenMakerB, revokePath, body, http.StatusNotFound},
		{tokenOther, passUsePath, body, http.StatusNotFound},
		{tokenCheckerA, approveRevokePath, body, http.StatusConflict},
		{tokenMakerA, revokePath, actionBody(t, 1, " "), http.StatusUnprocessableEntity},
		{tokenMakerA, revokePath, actionBody(t, 2, "stale"), http.StatusConflict},
		{tokenMakerA, revokePath, body, http.StatusOK},
		{tokenMakerA, revokePath, body, http.StatusConflict},
		{tokenCheckerB, approveRevokePath, body, http.StatusNotFound},
	} {
		assertStatus(t, s.request(t, tc.actor, http.MethodPost, path+tc.route, tc.body, ""), tc.status)
	}
	if r9bRunDailyHTTP(t, s).ExpiredPassCount != 0 {
		t.Fatal("expired before end")
	}
	if readMarchPass(t, s, tokenOwner, path, passLive).PassHistory != nil {
		t.Fatal("disclosed staff history")
	}
	c.Set(fixedInstant)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path+approveRevokePath, body, ""), http.StatusConflict)
	if r9bRunDailyHTTP(t, s).ExpiredPassCount != 1 || scalarInt(t, s.store, `SELECT count(*) FROM pass_revocation`) != 0 {
		t.Fatal("late approval beat expiry")
	}
}

func TestR10bDecisionHistoryFailureRollsBack(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	c := useMutableClock(t, s)
	app := marchPass(t, s, c)
	path := "/api/v1/registrations/" + app.Reference
	body := actionBody(t, 1, "document lost")
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, path+revokePath, body, ""), http.StatusOK)
	installTriggerFailure(t, s.store, "fail_revocation_history", actionPassRevoked)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path+approveRevokePath, body, ""), http.StatusInternalServerError)
	if readMarchPass(t, s, tokenOwner, path, passLive).Pass.Revision != 1 || scalarInt(t, s.store, `SELECT count(*) FROM pass_revocation`) != 0 {
		t.Fatal("partial decision")
	}
	installTriggerFailure(t, s.store, "fail_expiry_history", actionPassExpired)
	c.Set(fixedInstant)
	assertStatus(t, s.request(t, tokenService, http.MethodPost, "/api/v1/due-work", `{}`, ""), http.StatusInternalServerError)
	if scalarInt(t, s.store, `SELECT count(*) FROM trading_pass WHERE state='live' AND revision=1`) != 1 {
		t.Fatal("partial expiry")
	}
}

func TestR10bConcurrentApprovalsCommitOnce(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := marchPass(t, s, useMutableClock(t, s))
	path := "/api/v1/registrations/" + app.Reference
	body := actionBody(t, 1, "document lost")
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, path+revokePath, body, ""), http.StatusOK)
	codes := make(chan int, 2)
	for _, token := range []string{tokenCheckerA, tokenMakerCheckerA} {
		go func() { codes <- s.request(t, token, http.MethodPost, path+approveRevokePath, body, "").Code }()
	}
	counts := map[int]int{}
	for range 2 {
		counts[<-codes]++
	}
	if counts[http.StatusOK] != 1 || counts[http.StatusConflict] != 1 || scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE action='pass_revoked'`) != 1 {
		t.Fatalf("concurrent decisions: %v", counts)
	}
}

func TestR10bTerminalPassNeverLive(t *testing.T) {
	t.Parallel()
	for _, state := range []string{passRevoked, "converted", passExpired} {
		p := TradingPass{State: state, Starts: "2026-12-01", Ends: "2026-12-31"}
		if p.liveAt(fixedInstant) || p.stateAt(fixedInstant.AddDate(1, 0, 0)) != state {
			t.Fatalf("terminal state %q lost", state)
		}
	}
}
