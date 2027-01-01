package accounting

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
)

const (
	disableLedgerTriggers = `SET LOCAL session_replication_role = replica;`
	firstPosting          = "first"
	secondPosting         = "second"
)

const changeSecondLine = disableLedgerTriggers + `
	UPDATE accounting.ledger_line SET amount_minor=amount_minor+1
	WHERE account_id IS NOT NULL AND entry_id IN
	(SELECT id FROM accounting.ledger_entry WHERE business_reference IN ('second','third'))`

func TestOfficerVerifiesChainAndFindsFirstAlteredLink(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	f.registerOffice(t, "reg-1", "vat", "tp-1", "A")
	h := NewAccountHandler(f.store, f.pack, f.clock, nil, projectedOffice)
	path := "/api/v1/account-chains/" + f.account.Reference + "/verification"
	actor := accountOfficer()
	getLedgerResource(t, NewAccountHandler(nil, f.pack, f.clock, nil, projectedOffice), actor, path, http.StatusServiceUnavailable, nil)
	getLedgerResource(t, h, auth.Principal{ID: accountOwner, Roles: []auth.Role{auth.RoleApplicant}}, path, http.StatusForbidden, nil)
	getLedgerResource(t, h, actor, "/api/v1/account-chains/unknown/verification", http.StatusNotFound, nil)
	other := actor
	other.Office = "B"
	getLedgerResource(t, h, other, path, http.StatusNotFound, nil)
	var got struct {
		Intact  bool   `json:"intact"`
		Checked int    `json:"links_checked"`
		Broken  int    `json:"first_broken_link"`
		Journal string `json:"journal_reference"`
	}
	getLedgerResource(t, h, actor, path, http.StatusOK, &got)
	if !got.Intact || got.Checked != 0 {
		t.Fatalf("empty account = %+v", got)
	}
	checkReadAudit(t, f.store, path, audit.ActionProtectedRead, f.account.Reference, audit.OutcomeSuccess)
	f.mustPost(t, f.entry(firstPosting))
	second, err := f.post(t.Context(), f.entry(secondPosting), f.payment())
	if err != nil {
		t.Fatal(err)
	}
	f.mustPost(t, f.entry("third"))
	getLedgerResource(t, h, actor, path, http.StatusOK, &got)
	if !got.Intact || got.Checked != 3 || got.Broken != 0 {
		t.Fatalf("untouched chain = %+v", got)
	}
	f.balanceFixtureSQL(t, "UPDATE accounting.taxpayer_account SET revision=1")
	var extra chainResult
	getLedgerResource(t, h, actor, path, http.StatusOK, &extra)
	if extra.Intact || extra.Broken != 2 || extra.Journal != second.Reference {
		t.Fatalf("link beyond account head = %+v", extra)
	}
	f.balanceFixtureSQL(t, "UPDATE accounting.taxpayer_account SET revision=3")
	f.balanceFixtureSQL(t, changeSecondLine)
	getLedgerResource(t, h, actor, path, http.StatusOK, &got)
	if got.Intact || got.Checked != 2 || got.Broken != 2 || got.Journal != second.Reference {
		t.Fatalf("altered chain = %+v, want second journal %s", got, second.Reference)
	}
	checkMissing := func() {
		t.Helper()
		var missing chainResult
		getLedgerResource(t, h, actor, path, http.StatusOK, &missing)
		if missing.Intact || missing.Checked != 1 || missing.Broken != 2 || missing.Journal != "" {
			t.Fatalf("missing link = %+v", missing)
		}
	}
	f.balanceFixtureSQL(t, disableLedgerTriggers+"DELETE FROM accounting.account_chain WHERE revision=2")
	checkMissing()
	f.balanceFixtureSQL(t, disableLedgerTriggers+"DELETE FROM accounting.account_chain WHERE revision=3")
	checkMissing()
	f.balanceFixtureSQL(t, "REVOKE SELECT ON accounting.account_chain FROM civiclevy_accounting_runtime")
	getLedgerResource(t, h, actor, path, http.StatusInternalServerError, nil)
	job := ChainVerification{Store: f.store, Pack: f.pack, Clock: f.clock}
	err = job.RunDaily(t.Context(), "test")
	requireChainError(t, err, "42501")
}

func verifyDay(t *testing.T, f postingFixture, days, processed int) ReconciliationRun {
	t.Helper()
	c := clock.NewFixedClock(f.clock.Now().AddDate(0, 0, days))
	job := ChainVerification{Store: f.store, Pack: f.pack, Clock: c}
	if err := job.RunDaily(t.Context(), "test"); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := f.store.QueryRow(t.Context(), "SELECT max(id) FROM accounting.job_run WHERE kind=$1", job.Name()).Scan(&id); err != nil {
		t.Fatal(err)
	}
	var got ReconciliationRun
	getLedgerResource(t, NewReconciliationHandler(f.store, f.pack, c), accountOfficer(),
		"/api/v1/reconciliation-runs/"+strconv.FormatInt(id, 10), http.StatusOK, &got)
	if got.State != finished || got.Processed != int64(processed) || got.Failed != 0 {
		t.Fatalf("day %d: %+v, want %d processed", days, got, processed)
	}
	return got
}

func TestChainVerificationDailyAndMonthly(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	f.openSecondAccount(t)
	f.mustPost(t, f.entry(firstPosting))
	first := verifyDay(t, f, 0, 2)
	if len(first.Differences) != 0 || verifyDay(t, f, 0, 2).ID != first.ID {
		t.Fatalf("first run = %+v", first)
	}
	verifyDay(t, f, 1, 0)
	// Recording time predates the last completed run. The new revision must still be checked.
	f.mustPost(t, f.entry(secondPosting))
	f.balanceFixtureSQL(t, changeSecondLine)
	daily := verifyDay(t, f, 2, 1)
	requireChainDifference(t, daily, f.account.Reference+"/2")
	verifyDay(t, f, 3, 0)
	monthly := verifyDay(t, f, 32, 2)
	requireChainDifference(t, monthly, f.account.Reference+"/2")
}

func requireChainDifference(t *testing.T, run ReconciliationRun, subject string) {
	t.Helper()
	if len(run.Differences) != 1 {
		t.Fatalf("differences = %+v", run.Differences)
	}
	d := run.Differences[0]
	if d.Stream != "account_chain" || d.Subject != subject || d.Expected != "intact" || d.Found != "broken" || d.State != differenceOpen {
		t.Fatalf("chain difference = %+v", d)
	}
}

func TestVerificationRecomputesClosedMonthsAndGeneralChain(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	f.mustPost(t, f.entry(firstPosting))
	nilEntry := f.entry("nil")
	zero, err := f.pack.Money("0.00")
	if err != nil {
		t.Fatal(err)
	}
	nilEntry.Parts[0].Amount = zero
	f.mustPost(t, nilEntry)
	f.balanceFixtureSQL(t, "INSERT INTO accounting.accounting_period(period,fiscal_year) VALUES ('2026-01',2026)")
	err = f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		prev := make([]byte, sha256.Size)
		for _, month := range []string{"2026-01", "2026-02"} {
			var err error
			prev, err = sealPeriod(ctx, tx, month, prev)
			if err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, "UPDATE accounting_period SET state='closed' WHERE period IN ('2026-01','2026-02')")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if r := verifyDay(t, f, 0, 4); len(r.Differences) != 0 {
		t.Fatalf("unexpected differences = %+v", r.Differences)
	}
	f.balanceFixtureSQL(t, disableLedgerTriggers+`
		UPDATE accounting.ledger_journal SET actor='changed';
		UPDATE accounting.account_chain SET sha256=previous_sha256 WHERE account_id=0`)
	r := verifyDay(t, f, 1, 2)
	if len(r.Differences) != 1 || r.Differences[0].Stream != "period_seal" || r.Differences[0].Subject != "2026-02" {
		t.Fatalf("seal differences = %+v", r.Differences)
	}
	f.balanceFixtureSQL(t, disableLedgerTriggers+`
		UPDATE accounting.period_seal SET previous_sha256=content_sha256 WHERE period='2026-02'`)
	r = verifyDay(t, f, 32, 4)
	if len(r.Differences) != 2 || r.Differences[1].Subject != "general/1" {
		t.Fatalf("monthly differences = %+v", r.Differences)
	}
	f.balanceFixtureSQL(t, disableLedgerTriggers+"DELETE FROM accounting.period_seal WHERE period='2026-01'")
	if missing := verifyDay(t, f, 33, 2); len(missing.Differences) != 2 {
		t.Fatalf("missing first seal and broken predecessor = %+v", missing.Differences)
	}
}

func TestChainVerificationResumesFrozenRevisions(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	f.openSecondAccount(t)
	f.mustPost(t, f.entry(firstPosting))
	ctx := t.Context()
	w := jobWorker(t, f.store, f.clock.Now())
	job := ChainVerification{Store: f.store, Pack: f.pack, Clock: f.clock}
	run, err := job.verificationRun(ctx, w.db, "2026-02-01")
	if err != nil {
		t.Fatal(err)
	}
	// The newer, broken revision belongs to the next run, even on resume.
	f.mustPost(t, f.entry(secondPosting))
	f.balanceFixtureSQL(t, changeSecondLine)
	err = w.Run(ctx, job.Name(), run.ID, func(ctx context.Context, tx pgx.Tx, r JobRun) (string, error) {
		if r.Processed == 1 {
			return "", ErrStopJob
		}
		return verifyNext(ctx, tx, r)
	})
	if !errors.Is(err, ErrStopJob) {
		t.Fatalf("stop after first account = %v", err)
	}
	next := verifyDay(t, f, 1, 1)
	requireChainDifference(t, next, f.account.Reference+"/2")
	resumed, err := loadJob(ctx, f.store, run.ID)
	if err != nil || resumed.State != finished || resumed.Processed != 2 || differenceCount(t, f.store, run.ID) != 0 {
		t.Fatalf("resumed run = %+v, %v", resumed, err)
	}
}

func TestChainVerificationFailsClosedAndRetriesUnreadableEvidence(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	f.registerOffice(t, "reg-1", "vat", "tp-1", "A")
	f.mustPost(t, f.entry(firstPosting))
	h := NewAccountHandler(f.store, f.pack, f.clock, nil, projectedOffice)
	path := "/api/v1/account-chains/" + f.account.Reference + "/verification"
	for _, privilege := range []string{
		"SELECT ON accounting.taxpayer_account",
		"SELECT ON accounting.registration_view",
		"INSERT ON core.history_record",
	} {
		f.balanceFixtureSQL(t, "REVOKE "+privilege+" FROM civiclevy_accounting_runtime")
		getLedgerResource(t, h, accountOfficer(), path, http.StatusInternalServerError, nil)
		f.balanceFixtureSQL(t, "GRANT "+privilege+" TO civiclevy_accounting_runtime")
	}

	// A worker error must stop the run without reporting a broken chain.
	// Once evidence is readable, the same run must finish from its checkpoint.
	job := ChainVerification{Store: f.store, Pack: f.pack, Clock: f.clock}
	for _, privilege := range []string{
		"SELECT ON accounting.job_run",
		"INSERT ON accounting.job_run",
		"SELECT ON accounting.ledger_line",
		"SELECT ON accounting.verification_target",
	} {
		f.balanceFixtureSQL(t, "REVOKE "+privilege+" FROM civiclevy_accounting_runtime")
		requireChainError(t, job.RunDaily(t.Context(), "test"), "42501")
		f.balanceFixtureSQL(t, "GRANT "+privilege+" TO civiclevy_accounting_runtime")
	}
	ctx := t.Context()
	if err := job.RunDaily(ctx, "retry"); err != nil {
		t.Fatal(err)
	}
	run, err := scanJob(f.store.QueryRow(ctx, "SELECT "+jobColumns+" FROM accounting.job_run WHERE kind=$1", job.Name()))
	if err != nil || run.State != finished || run.Processed != 1 || run.Failed != 2 || differenceCount(t, f.store, run.ID) != 0 {
		t.Fatalf("retried run = %+v, %v", run, err)
	}
}
