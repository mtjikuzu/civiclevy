package e2e

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

const (
	crashChildEnv     = "CIVICLEVY_TEST_CRASH_CHILD"
	crashDatabaseEnv  = "CIVICLEVY_TEST_CRASH_DATABASE"
	crashInstantEnv   = "CIVICLEVY_TEST_CRASH_INSTANT"
	crashChannelEnv   = "CIVICLEVY_TEST_CRASH_CHANNEL"
	crashBatchEnv     = "CIVICLEVY_TEST_CRASH_BATCH"
	crashAdvisoryLock = 7310201
	crashOpenDay      = "2027-01-01"
)

// killedProcess is a real service process stopped with SIGKILL while its
// database session was stalled inside one statement.
type killedProcess struct {
	admin *pgx.Conn
}

// crashScenario describes one kill: the test whose child branch runs, the
// statement the trigger stalls, and when the child's clock starts.
type crashScenario struct {
	db      *testDatabase
	test    string
	table   string // table whose updates stall
	trigger string // WHEN condition of the stalling trigger
	ready   string // optional query that must return true before the kill
	instant time.Time
	env     []string // extra child environment
}

// killServiceProcess starts a child process that runs the named test's child
// branch against the shared database, stalls it inside a statement that the
// trigger blocks on an advisory lock only this parent holds, waits until the
// child is blocked there, kills it with SIGKILL and lets the database drop the
// dead client's session. The stalled statement's transaction rolls back, so the
// child's work stops exactly at the trigger, while everything it committed
// before stays committed.
func killServiceProcess(t *testing.T, owner *app, k crashScenario) killedProcess {
	t.Helper()
	db, test, table, trigger, ready, instant := k.db, k.test, k.table, k.trigger, k.ready, k.instant
	execAsOwner(t, owner, `CREATE FUNCTION stall_crash() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN PERFORM pg_advisory_xact_lock(`+"7310201"+`); RETURN NEW; END; $$;
		CREATE TRIGGER stall_crash BEFORE UPDATE ON `+table+`
		FOR EACH ROW WHEN (`+trigger+`) EXECUTE FUNCTION stall_crash()`)
	admin, err := pgx.Connect(t.Context(), db.url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	if _, err := admin.Exec(t.Context(), `SELECT pg_advisory_lock($1)`, crashAdvisoryLock); err != nil {
		t.Fatalf("hold the stall lock: %v", err)
	}

	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(context.Background(), binary, "-test.run=^"+test+"$")
	child.Env = append(os.Environ(), crashChildEnv+"="+test, crashDatabaseEnv+"="+db.url,
		crashInstantEnv+"="+instant.Format(time.RFC3339Nano))
	child.Env = append(child.Env, k.env...)
	var output bytes.Buffer
	child.Stdout, child.Stderr = &output, &output
	if err := child.Start(); err != nil {
		t.Fatalf("start service process: %v", err)
	}
	killed := false
	t.Cleanup(func() {
		if !killed {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	})

	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("service process output:\n%s", output.String())
		}
	})
	waitFor(t, "the service process to stall inside the statement", 30*time.Second, func() (bool, error) {
		var stalled int
		if err := admin.QueryRow(t.Context(),
			`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
			AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`).Scan(&stalled); err != nil || stalled == 0 {
			return false, err
		}
		if ready == "" {
			return true, nil
		}
		var ok bool
		err := admin.QueryRow(t.Context(), ready).Scan(&ok)
		return ok, err
	})
	if err := child.Process.Kill(); err != nil { // SIGKILL: no deferred work runs.
		t.Fatalf("kill service process: %v", err)
	}
	killed = true
	_ = child.Wait()
	if _, err := admin.Exec(t.Context(), `SELECT pg_terminate_backend(pid) FROM pg_locks
		WHERE locktype = 'advisory' AND NOT granted
			AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`); err != nil {
		t.Fatalf("drop the dead client's session: %v", err)
	}
	waitFor(t, "the stalled transaction to roll back", 10*time.Second, func() (bool, error) {
		var waiting int
		err := admin.QueryRow(t.Context(), `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
			AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`).Scan(&waiting)
		return waiting == 0, err
	})
	if _, err := admin.Exec(t.Context(), `SELECT pg_advisory_unlock($1)`, crashAdvisoryLock); err != nil {
		t.Fatalf("release the stall lock: %v", err)
	}
	execAsOwner(t, owner, `DROP TRIGGER stall_crash ON `+table+`; DROP FUNCTION stall_crash()`)
	return killedProcess{admin: admin}
}

// crashChild starts the production wiring on the shared database at the
// instant the parent chose, for the child branch of a kill scenario.
func crashChild(t *testing.T, environment map[string]string) *app {
	t.Helper()
	instant, err := time.Parse(time.RFC3339Nano, os.Getenv(crashInstantEnv))
	if err != nil {
		t.Fatalf("read the crash instant: %v", err)
	}
	return startAppWithClock(t, os.Getenv(crashDatabaseEnv), nil, deliveryStepped, environment, newMutableClock(instant))
}

// TestStartupResumesDailyStageAfterProcessKillInsideLease kills a real service
// process while it holds the Filing open stage's lease, restarts the service
// before that lease expires and requires the startup catch-up to wait for the
// lease, take the window over and finish it, so the obligation the read model
// already shows as open is open in storage and can be filed.
func TestStartupResumesDailyStageAfterProcessKillInsideLease(t *testing.T) {
	const name = "TestStartupResumesDailyStageAfterProcessKillInsideLease"
	if os.Getenv(crashChildEnv) == name {
		a := crashChild(t, nil)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		_, _ = a.do(ctx, http.MethodPost, "/api/v1/due-work", testTokenService, "{}", "")
		return
	}
	t.Parallel()
	db := newTestDatabase(t, "crashlease")
	a := startAppWithSteppedDelivery(t, db.url)
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)
	instant := newFilingClock(t, a).atLocal(crashOpenDay, "03:30:00")
	a.stopForRestart(t)

	// The open stage stalls inside its transaction, after the child has
	// claimed the lease.
	killed := killServiceProcess(t, a, crashScenario{
		db: db, test: name, table: "filing.obligation", instant: instant,
		trigger: "OLD.state = 'scheduled' AND NEW.state = 'open'",
		ready:   `SELECT count(*) = 1 FROM core.job_run WHERE job = 'filing_open' AND completed_at IS NULL`,
	})
	storedState := func() string {
		var state string
		if err := killed.admin.QueryRow(t.Context(), `SELECT state FROM filing.obligation
			WHERE registration_reference = $1 ORDER BY period_start LIMIT 1`, vat.Reference).Scan(&state); err != nil {
			t.Fatalf("read the first obligation: %v", err)
		}
		return state
	}
	if got := storedState(); got != "scheduled" {
		t.Fatalf("stored state after the kill = %q, want the interrupted stage to leave it scheduled", got)
	}

	// Restart inside the lease: the clock has moved only seconds.
	clock := newMutableClock(instant.Add(5 * time.Second))
	restarted := startAppWithClock(t, db.url, nil, deliveryStepped, nil, clock)
	done := make(chan error, 1)
	go func() {
		_, err := restarted.services.Registration.RunScheduledDaily(context.Background(), "startup-catch-up")
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("startup catch-up returned %v before the killed process's lease expired, want it to wait", err)
	case <-time.After(1500 * time.Millisecond):
	}
	if got := storedState(); got != "scheduled" {
		t.Fatalf("stored state while the catch-up waits = %q, want scheduled", got)
	}
	clock.Set(instant.Add(90 * time.Second))
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("startup catch-up: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("startup catch-up did not finish after the lease expired")
	}
	if got := storedState(); got != "open" {
		t.Fatalf("stored state after the catch-up = %q, want open", got)
	}
	// The takeover keeps the first claimant's cutoff and finishes the window.
	var token int
	var cutoff time.Time
	if err := killed.admin.QueryRow(t.Context(), `SELECT token, cutoff FROM core.job_run
		WHERE job = 'filing_open' AND completed_at IS NOT NULL`).Scan(&token, &cutoff); err != nil {
		t.Fatalf("read the completed open window: %v", err)
	}
	if token != 2 || !cutoff.Equal(instant) {
		t.Fatalf("completed window token = %d cutoff = %v, want the second generation with cutoff %v", token, cutoff, instant)
	}
	// What the read model shows and what the write side accepts now agree.
	resp := journeyCall(t, restarted, "read obligations", http.MethodGet,
		"/api/v1/registrations/"+vat.Reference+"/obligations", testTokenApplicant1, "")
	journeyStatus(t, "read obligations", resp, http.StatusOK)
	if !strings.Contains(string(resp.Body), `"state":"open"`) {
		t.Fatalf("obligations after the catch-up = %s, want an open obligation", resp.Body)
	}
	restarted.finishDelivery(t)
}

// TestHandoffRedeliveryAfterProcessKillIsAnsweredOnce kills a real service
// process after Accounting has committed its posting and its reply and before
// the dispatcher records the delivery as acknowledged. The restarted service
// redelivers the same request, and Accounting must answer it with the same
// reply rather than a second one.
func TestHandoffRedeliveryAfterProcessKillIsAnsweredOnce(t *testing.T) {
	const name = "TestHandoffRedeliveryAfterProcessKillIsAnsweredOnce"
	if os.Getenv(crashChildEnv) == name {
		a := crashChild(t, nil)
		for range 10 {
			if _, err := a.services.DispatchPass(context.Background()); err != nil {
				return
			}
		}
		return
	}
	t.Parallel()
	db := newTestDatabase(t, "crashhandoff")
	a := startAppWithSteppedDelivery(t, db.url)
	returnRef := a1xStartReturn(t, a, a1xV1Fields)
	a1xSubmitVersion(t, a, returnRef, "crash-handoff")
	handoffRef := a1xHandoffRef(t, a, returnRef, filing.HandoffCauseFirstPosting, 1)
	request := a1xLatestHandoffEvent(t, a, handoffRef)
	instant := a.clock.Now()
	a.stopForRestart(t)

	killServiceProcess(t, a, crashScenario{
		db: db, test: name, table: "filing.event_delivery", instant: instant,
		trigger: "NEW.state = 'acknowledged' AND NEW.destination = 'accounting' AND NEW.event_id = '" + request.ID + "'",
	})

	// Accounting committed the posting and the reply before the kill.
	admin, err := pgx.Connect(t.Context(), db.url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := admin.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
			t.Fatalf("query %q: %v", query, err)
		}
		return n
	}
	replies := `SELECT count(*) FROM accounting.outbox WHERE event_type IN ($1, $2) AND subject = $3`
	args := []any{filing.EventTypeLiabilityHandoffAcknowledged, filing.EventTypeLiabilityHandoffRefused, handoffRef}
	if got := count(replies, args...); got != 1 {
		t.Fatalf("replies after the kill = %d, want the one Accounting committed", got)
	}
	if got := count(`SELECT count(*) FROM filing.event_delivery WHERE event_id = $1 AND destination = 'accounting' AND state = 'acknowledged'`, request.ID); got != 0 {
		t.Fatalf("acknowledged deliveries after the kill = %d, want the acknowledgement lost", got)
	}

	// Restart after the delivery lease has lapsed and let the dispatcher
	// deliver the request again.
	restarted := startAppWithClock(t, db.url, nil, deliveryStepped, nil, newMutableClock(instant.Add(10*time.Minute)))
	restarted.finishDelivery(t)
	if got := count(replies, args...); got != 1 {
		t.Fatalf("replies after the redelivery = %d, want one", got)
	}
	var replyID string
	if err := admin.QueryRow(t.Context(), `SELECT event_id FROM accounting.outbox
		WHERE event_type IN ($1, $2) AND subject = $3`, args...).Scan(&replyID); err != nil {
		t.Fatalf("read the reply: %v", err)
	}
	if want := "handoff-reply:request:" + request.ID; replyID != want {
		t.Fatalf("reply id = %q, want %q so a redelivery repeats it", replyID, want)
	}
	if got := count(`SELECT count(*) FROM accounting.ledger_entry WHERE source = $1 AND kind = 'assessment'`, filing.Source); got != 1 {
		t.Fatalf("assessment entries after the redelivery = %d, want 1", got)
	}
	if got := count(`SELECT count(*) FROM filing.event_delivery WHERE event_id = $1 AND destination = 'accounting' AND state = 'acknowledged'`, request.ID); got != 1 {
		t.Fatalf("acknowledged deliveries after the redelivery = %d, want 1", got)
	}
	if view := a1xReadHandoff(t, restarted, handoffRef); view.State != filing.HandoffStateAcknowledged {
		t.Fatalf("handoff after the redelivery = %+v, want acknowledged", view)
	}
	finishMoneyJourney(t, restarted)
}

// TestPayoutChannelRecoversAfterProcessKill kills a real service process after
// it has written the payout file into the bank channel and before it has
// recorded the handoff as confirmed. A process killed earlier leaves a
// half-written temporary file beside the real one. The restarted service must
// clear that file, confirm the handoff with the identical frozen bytes and leave
// the bank's later settlement to pay each claim once.
func TestPayoutChannelRecoversAfterProcessKill(t *testing.T) {
	const name = "TestPayoutChannelRecoversAfterProcessKill"
	if os.Getenv(crashChildEnv) == name {
		a := crashChild(t, map[string]string{wiring.PayoutChannelDirEnv: os.Getenv(crashChannelEnv)})
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		_, _ = a.do(ctx, http.MethodPost, paymentsmodule.PayoutBatchesPath+"/"+os.Getenv(crashBatchEnv)+"/signature",
			cast.TreasuryOfficer2.Token, "", "")
		return
	}
	t.Parallel()
	j := newJP29Journey(t)
	reimbursement := j.prepareOperatorReimbursement()
	dir := j.a.environment[wiring.PayoutChannelDirEnv]
	instant := j.a.clock.Now()
	p := operatorPayout{j, reimbursement.Reference, reimbursement.PayoutBatchReference, dir}
	j.a.stopForRestart(t)

	killServiceProcess(t, j.a, crashScenario{
		db: &testDatabase{url: j.a.dbURL}, test: name, table: "payments.payout_handoff", instant: instant,
		trigger: "NEW.state = 'confirmed'",
		env:     []string{crashChannelEnv + "=" + dir, crashBatchEnv + "=" + p.batch},
	})
	// The bank's file is complete, and the database still has the handoff open.
	frozen := readFrozenPayout(t, j.a.dbURL, p.batch)
	if got := jp12ChannelFile(t, dir, p.batch); len(frozen) == 0 || !bytes.Equal(got, frozen) {
		t.Fatalf("channel file after the kill differs from the frozen payout")
	}
	// A kill between the temporary file and its rename leaves this behind.
	stale := filepath.Join(dir, ".payout-handoff-"+strings.Repeat("A", 26))
	if err := os.WriteFile(stale, frozen[:len(frozen)/2], 0o640); err != nil {
		t.Fatal(err)
	}

	restarted := startAppWithClock(t, j.a.dbURL, nil, deliveryStepped,
		map[string]string{wiring.PayoutChannelDirEnv: dir}, newMutableClock(instant.Add(2*time.Hour)))
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the temporary file a killed process left survived the restart: %v", err)
	}
	p.a = restarted
	p.checkHandoff("pending:0", true)
	p.retry()
	p.checkHandoff("confirmed:1", true)
	for _, entry := range jp12ChannelNames(t, dir, p.batch) {
		if strings.HasPrefix(entry, ".payout-handoff-") {
			t.Fatalf("channel directory still holds %s", entry)
		}
	}
	p.checkEffects(true)
	p.settle()
}

func readFrozenPayout(t *testing.T, url, batch string) []byte {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var frozen []byte
	if err := conn.QueryRow(t.Context(), `SELECT file_bytes FROM payments.payout_batch WHERE reference = $1`, batch).Scan(&frozen); err != nil {
		t.Fatalf("read the frozen payout: %v", err)
	}
	return frozen
}

// waitFor polls until check reports true or the time passes.
func waitFor(t *testing.T, what string, limit time.Duration, check func() (bool, error)) {
	t.Helper()
	timeout := time.After(limit)
	for {
		ok, err := check()
		if err != nil {
			t.Fatalf("wait for %s: %v", what, err)
		}
		if ok {
			return
		}
		select {
		case <-timeout:
			t.Fatalf("timed out waiting for %s", what)
		case <-time.After(50 * time.Millisecond):
		}
	}
}
