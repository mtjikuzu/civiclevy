package registration

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func r9bRunDailyHTTP(t *testing.T, s *testServer) DueWorkResult {
	t.Helper()
	rec := s.request(t, tokenService, http.MethodPost, "/api/v1/due-work", `{}`, "")
	assertStatus(t, rec, http.StatusOK)
	return decodeDueWork(t, rec)
}

func r9bLatestActivity(t *testing.T, s *testServer, taxpayer string) string {
	t.Helper()
	return scalarString(t, s.store,
		`SELECT to_char(activity_date, 'YYYY-MM-DD') FROM taxpayer_activity
		 WHERE taxpayer = $1 ORDER BY activity_date DESC, id DESC LIMIT 1`, taxpayer)
}

func r9bActivityCount(t *testing.T, s *testServer, taxpayer string) int64 {
	t.Helper()
	return scalarInt(t, s.store, `SELECT count(*) FROM taxpayer_activity WHERE taxpayer = $1`, taxpayer)
}

func r9bDormantEventCount(t *testing.T, s *testServer, target string) int64 {
	t.Helper()
	return scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`, target, ActionTaxpayerDormant)
}

func TestR9bDormancyBoundary364And365AndOneEvent(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	base := fixedInstant
	day := func(offset int) time.Time { return base.AddDate(0, 0, offset) }

	older := approveBusiness(t, s, "000000201", "Nora", "North", "500000.00", []any{})
	clk.Set(day(1))
	newer := approveBusiness(t, s, "000000202", "Owen", "Oak", "500000.00", []any{})
	clk.Set(day(365))

	result := r9bRunDailyHTTP(t, s)
	if result.DormantCount != 1 || len(result.Dormant) != 1 {
		t.Fatalf("dormancy at boundary result = %+v, want one dormant", result)
	}
	transition := result.Dormant[0]
	if transition.Taxpayer != older.TaxpayerRef || transition.InactiveDays != 365 ||
		transition.ActivityDate != day(0).Format("2006-01-02") ||
		transition.EffectiveDate != day(365).Format("2006-01-02") {
		t.Fatalf("365-day transition = %+v", transition)
	}
	if got := scalarString(t, s.store, `SELECT status FROM taxpayer WHERE reference = $1`, older.TaxpayerRef); got != TaxpayerStatusDormant {
		t.Fatalf("365-day status = %q, want dormant", got)
	}
	if got := scalarString(t, s.store, `SELECT status FROM taxpayer WHERE reference = $1`, newer.TaxpayerRef); got != TaxpayerStatusActive {
		t.Fatalf("364-day status = %q, want active", got)
	}
	if got := r9bDormantEventCount(t, s, older.TaxpayerRef); got != 1 {
		t.Fatalf("365-day dormancy history rows = %d, want 1", got)
	}
	if got := r9bDormantEventCount(t, s, newer.TaxpayerRef); got != 0 {
		t.Fatalf("364-day dormancy history rows = %d, want 0", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM taxpayer_status_decision WHERE target = $1 AND action = $2`,
		older.TaxpayerRef, DecisionDormant); got != 1 {
		t.Fatalf("365-day dormancy decision rows = %d, want 1", got)
	}
	if got := scalarString(t, s.store, `SELECT to_char(activity_date, 'YYYY-MM-DD') FROM taxpayer_activity WHERE taxpayer = $1`, older.TaxpayerRef); got != day(0).Format("2006-01-02") {
		t.Fatalf("365-day activity date = %q", got)
	}

	repeat := r9bRunDailyHTTP(t, s)
	if repeat.DormantCount != 0 || repeat.ActivatedCount != 0 {
		t.Fatalf("repeated dormancy run = %+v, want no work", repeat)
	}
	if got := r9bDormantEventCount(t, s, older.TaxpayerRef); got != 1 {
		t.Fatalf("dormancy history rows after repeat = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT revision FROM taxpayer WHERE reference = $1`, older.TaxpayerRef); got != 2 {
		t.Fatalf("dormant taxpayer revision = %d, want 2", got)
	}
}

func TestR9bReadOnlyOperationsNeverResetActivityAge(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	base := fixedInstant
	day := func(offset int) time.Time { return base.AddDate(0, 0, offset) }

	app := approveBusiness(t, s, "000000203", "Pia", "Pine", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	clk.Set(day(365))

	for _, read := range []struct {
		token  string
		method string
		path   string
	}{
		{tokenOwner, http.MethodGet, "/api/v1/profile"},
		{tokenOwner, http.MethodGet, "/api/v1/taxpayers/" + tin + "/status"},
		{tokenOwner, http.MethodGet, "/api/v1/taxpayers/" + tin + "/permissions"},
		{tokenOwner, http.MethodGet, "/api/v1/taxpayers/" + tin + "/membership?date=" + day(365).Format("2006-01-02")},
		{tokenCheckerA, http.MethodGet, "/api/v1/taxpayers/" + tin},
	} {
		assertStatus(t, s.request(t, read.token, read.method, read.path, "", ""), http.StatusOK)
	}

	statusRec := s.request(t, tokenOwner, http.MethodGet, "/api/v1/taxpayers/"+tin+"/status", "", "")
	assertStatus(t, statusRec, http.StatusOK)
	statusView := decodeTaxpayerStatusView(t, statusRec)
	if statusView.LastActivityDate != day(0).Format("2006-01-02") ||
		statusView.InactiveDays != 365 || statusView.Status != TaxpayerStatusActive {
		t.Fatalf("status view after reads = %+v", statusView)
	}
	if got := r9bActivityCount(t, s, app.TaxpayerRef); got != 1 {
		t.Fatalf("activity rows after reads = %d, want 1", got)
	}
	if got := r9bLatestActivity(t, s, app.TaxpayerRef); got != day(0).Format("2006-01-02") {
		t.Fatalf("activity date after reads = %q", got)
	}
	if got := r9bDormantEventCount(t, s, app.TaxpayerRef); got != 0 {
		t.Fatalf("dormancy events after reads = %d, want 0", got)
	}

	result := r9bRunDailyHTTP(t, s)
	if result.DormantCount != 1 {
		t.Fatalf("run after reads = %+v, want one dormant", result)
	}
	if got := r9bActivityCount(t, s, app.TaxpayerRef); got != 1 {
		t.Fatalf("activity rows after dormancy = %d, want 1", got)
	}
	if got := r9bLatestActivity(t, s, app.TaxpayerRef); got != day(0).Format("2006-01-02") {
		t.Fatalf("activity date after dormancy = %q", got)
	}
}

func TestR9bDueActivationBeforeDormancyCountsAsFreshActivity(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	base := fixedInstant
	day := func(offset int) time.Time { return base.AddDate(0, 0, offset) }

	app := approveBusiness(t, s, "000000204", "Quinn", "Quest", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	clk.Set(day(280))
	batch := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "vat", "requested_start": day(365).Format("2006-01-02")})
	ref := batch.Registrations[0].Reference
	approve := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, ref, "approve"),
		reviewApproveBody(t, 1), "")
	assertStatus(t, approve, http.StatusOK)
	if reg := decodeTypeRegistration(t, approve); reg.State != TypeRegistrationStateApproved {
		t.Fatalf("future approved VAT = %+v", reg)
	}
	if got := r9bActivityCount(t, s, app.TaxpayerRef); got != 1 {
		t.Fatalf("activity rows after future approval = %d, want 1", got)
	}

	clk.Set(day(365))
	result := r9bRunDailyHTTP(t, s)
	if result.ActivatedCount != 1 || result.DormantCount != 0 {
		t.Fatalf("activation-resets-activity run = %+v", result)
	}
	if got := scalarString(t, s.store, `SELECT status FROM taxpayer WHERE reference = $1`, app.TaxpayerRef); got != TaxpayerStatusActive {
		t.Fatalf("status after activation = %q, want active", got)
	}
	if got := r9bLatestActivity(t, s, app.TaxpayerRef); got != day(365).Format("2006-01-02") {
		t.Fatalf("latest activity after due activation = %q", got)
	}
	if got := r9bDormantEventCount(t, s, app.TaxpayerRef); got != 0 {
		t.Fatalf("dormancy events after due activation = %d, want 0", got)
	}
}

func TestR9bStaleCandidateSkipsWhenQualifyingActivityCommitsBeforeJob(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	base := fixedInstant
	day := func(offset int) time.Time { return base.AddDate(0, 0, offset) }

	app := approveBusiness(t, s, "000000205", "Rita", "River", "500000.00", []any{})
	clk.Set(day(365))

	locked := make(chan struct{})
	release := make(chan struct{})
	txErr := make(chan error, 1)
	go func() {
		txErr <- s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			var reference string
			if err := tx.QueryRow(ctx,
				`SELECT reference FROM taxpayer WHERE reference = $1 FOR UPDATE`, app.TaxpayerRef,
			).Scan(&reference); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx,
				`INSERT INTO taxpayer_activity
				 (taxpayer, kind, activity_date, source, actor, office, recorded_at, correlation_reference)
				 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
				app.TaxpayerRef, ActivityProfileChange, day(365),
				"concurrent-activity", "principal-owner", "A", day(365), "req-concurrent-activity",
			); err != nil {
				return err
			}
			close(locked)
			<-release
			return nil
		})
	}()
	<-locked

	results := make(chan DueWorkResult, 1)
	errs := make(chan error, 1)
	go func() {
		result, err := s.svc.RunDailyWork(t.Context(), ScheduledServicePrincipal(), "req-stale-activity")
		results <- result
		errs <- err
	}()
	time.Sleep(50 * time.Millisecond)
	close(release)
	if err := <-txErr; err != nil {
		t.Fatalf("concurrent activity transaction: %v", err)
	}
	result := <-results
	if err := <-errs; err != nil {
		t.Fatalf("daily run with stale candidate: %v", err)
	}
	if result.DormantCount != 0 || result.SkippedActivity < 1 {
		t.Fatalf("daily run stale result = %+v, want activity skip", result)
	}
	if got := scalarString(t, s.store, `SELECT status FROM taxpayer WHERE reference = $1`, app.TaxpayerRef); got != TaxpayerStatusActive {
		t.Fatalf("status after stale skip = %q, want active", got)
	}
	if got := r9bDormantEventCount(t, s, app.TaxpayerRef); got != 0 {
		t.Fatalf("dormancy events after stale skip = %d, want 0", got)
	}
	if got := r9bLatestActivity(t, s, app.TaxpayerRef); got != day(365).Format("2006-01-02") {
		t.Fatalf("latest activity after stale skip = %q", got)
	}
}

func TestR9bPendingStatusRequestSkipsStaleDormancyCandidate(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	base := fixedInstant
	day := func(offset int) time.Time { return base.AddDate(0, 0, offset) }

	app := approveBusiness(t, s, "000000206", "Sam", "Stone", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	clk.Set(day(365))

	propose := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 1, TaxpayerStatusSuspended, "pending status review", nil), "")
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)

	result := r9bRunDailyHTTP(t, s)
	if result.DormantCount != 0 || result.SkippedPending < 1 {
		t.Fatalf("daily run with pending status request = %+v, want pending skip", result)
	}
	if got := scalarString(t, s.store, `SELECT status FROM taxpayer WHERE reference = $1`, app.TaxpayerRef); got != TaxpayerStatusActive {
		t.Fatalf("status with pending request = %q, want active", got)
	}
	if got := r9bDormantEventCount(t, s, app.TaxpayerRef); got != 0 {
		t.Fatalf("dormancy events with pending request = %d, want 0", got)
	}

	reject := s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, statusReq.Reference, "reject"),
		actionBody(t, 1, "request declined"), "")
	assertStatus(t, reject, http.StatusOK)

	after := r9bRunDailyHTTP(t, s)
	if after.DormantCount != 1 {
		t.Fatalf("daily run after pending request rejected = %+v, want dormant", after)
	}
}

func TestR9bRestartCatchUpAppliesMissedDueActivationOnce(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	base := fixedInstant
	day := func(offset int) time.Time { return base.AddDate(0, 0, offset) }

	app := approveBusiness(t, s, "000000207", "Tess", "Trail", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	future := day(10).Format("2006-01-02")
	batch := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "vat", "requested_start": future})
	ref := batch.Registrations[0].Reference
	approve := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, ref, "approve"),
		reviewApproveBody(t, 1), "")
	assertStatus(t, approve, http.StatusOK)
	if reg := decodeTypeRegistration(t, approve); reg.State != TypeRegistrationStateApproved ||
		reg.EffectiveStart != future {
		t.Fatalf("approved future VAT = %+v", reg)
	}

	// Downtime skips the scheduled day; a restarted process catches up.
	clk.Set(day(15))
	restarted := NewService(s.store, s.pack, s.dupSvc, testAllocator{svc: s.tinSvc}, s.writer, clk)
	catchUp, err := restarted.RunScheduledDaily(t.Context(), "req-startup-catch-up")
	if err != nil {
		t.Fatalf("startup catch-up error = %v", err)
	}
	if catchUp.ActivatedCount != 1 || !catchUp.CatchUp || catchUp.DormantCount != 0 {
		t.Fatalf("startup catch-up result = %+v", catchUp)
	}
	if len(catchUp.Activated) != 1 || catchUp.Activated[0].Reference != ref {
		t.Fatalf("startup catch-up activated = %+v", catchUp.Activated)
	}
	if got := scalarString(t, s.store,
		`SELECT state || ':' || to_char(effective_start, 'YYYY-MM-DD') FROM type_registration WHERE reference = $1`,
		ref); got != "active:"+day(15).Format("2006-01-02") {
		t.Fatalf("caught-up activation state/date = %q", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`, ref, ActionTypeRegistrationActivated); got != 1 {
		t.Fatalf("caught-up activation history rows = %d, want 1", got)
	}

	repeat, err := restarted.RunScheduledDaily(t.Context(), "req-startup-catch-up-repeat")
	if err != nil {
		t.Fatalf("repeat catch-up error = %v", err)
	}
	if repeat.ActivatedCount != 0 || repeat.DormantCount != 0 || repeat.CatchUp {
		t.Fatalf("repeat catch-up result = %+v", repeat)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`, ref, ActionTypeRegistrationActivated); got != 1 {
		t.Fatalf("repeat activation history rows = %d, want 1", got)
	}
	alias, err := restarted.DailyWork(t.Context(), ScheduledServicePrincipal(), "req-daily-alias")
	if err != nil || alias.ActivatedCount != 0 || alias.DormantCount != 0 {
		t.Fatalf("DailyWork alias = %+v/%v", alias, err)
	}
}

type r9bOutcome struct {
	result DueWorkResult
	err    error
}

// r9bHoldTaxpayerRows locks every taxpayer row, signals ready, and holds the
// lock until release is closed.
func r9bHoldTaxpayerRows(ctx context.Context, tx pgx.Tx, ready, release chan struct{}) error {
	rows, err := tx.Query(ctx, `SELECT reference FROM taxpayer FOR UPDATE`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var reference string
		if err := rows.Scan(&reference); err != nil {
			rows.Close()
			return err
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	close(ready)
	<-release
	return nil
}

func r9bStartConcurrentDailyRuns(t *testing.T, s *testServer) <-chan r9bOutcome {
	t.Helper()
	start := make(chan struct{})
	outcomes := make(chan r9bOutcome, 2)
	for i := 0; i < 2; i++ {
		go func(index int) {
			<-start
			result, err := s.svc.RunDailyWork(t.Context(), ScheduledServicePrincipal(), fmt.Sprintf("req-concurrent-%d", index))
			outcomes <- r9bOutcome{result: result, err: err}
		}(i)
	}
	close(start)
	return outcomes
}

func r9bAssertConcurrentDormancy(t *testing.T, s *testServer, taxpayers []Application) {
	t.Helper()
	for _, app := range taxpayers {
		r9bAssertTaxpayerStatus(t, s, app.TaxpayerRef, TaxpayerStatusDormant, "taxpayer status after concurrent runs")
		if got := r9bDormantEventCount(t, s, app.TaxpayerRef); got != 1 {
			t.Fatalf("dormancy events after concurrent runs = %d, want 1", got)
		}
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE action = $1`, ActionTaxpayerDormant); got != 5 {
		t.Fatalf("total dormancy events = %d, want 5", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer_status_decision WHERE action = $1`, DecisionDormant); got != 5 {
		t.Fatalf("total dormancy decisions = %d, want 5", got)
	}
}

func r9bAssertTaxpayerStatus(t *testing.T, s *testServer, ref, want, label string) {
	t.Helper()
	if got := scalarString(t, s.store, `SELECT status FROM taxpayer WHERE reference = $1`, ref); got != want {
		t.Fatalf("%s = %q, want %s", label, got, want)
	}
}

func TestR9bConcurrentDailyRunsGuardAllowsOneMutatingRun(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	base := fixedInstant
	day := func(offset int) time.Time { return base.AddDate(0, 0, offset) }

	taxpayers := make([]Application, 0, 5)
	families := []string{"Alpha", "Bravo", "Charlie", "Delta", "Echo"}
	for i := 0; i < len(families); i++ {
		number := fmt.Sprintf("0000002%02d", 10+i)
		taxpayers = append(taxpayers, approveBusiness(t, s, number, "User", families[i], "500000.00", []any{}))
	}
	clk.Set(day(365))

	ready := make(chan struct{})
	release := make(chan struct{})
	lockErr := make(chan error, 1)
	go func() {
		lockErr <- s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			return r9bHoldTaxpayerRows(ctx, tx, ready, release)
		})
	}()
	<-ready

	outcomes := r9bStartConcurrentDailyRuns(t, s)
	first := <-outcomes
	if first.err != nil {
		t.Fatalf("concurrent daily run error = %v", first.err)
	}
	if !first.result.AlreadyRunning {
		t.Fatalf("first returned outcome = %+v, want skipped already running", first.result)
	}
	close(release)
	if err := <-lockErr; err != nil {
		t.Fatalf("holding taxpayer rows: %v", err)
	}
	second := <-outcomes
	if second.err != nil {
		t.Fatalf("mutating daily run error = %v", second.err)
	}
	if second.result.AlreadyRunning || second.result.DormantCount != 5 {
		t.Fatalf("mutating daily run = %+v", second.result)
	}
	r9bAssertConcurrentDormancy(t, s, taxpayers)
}

func r9bApproveFutureTypes(t *testing.T, s *testServer, items []struct{ tin, ref string }) {
	t.Helper()
	for _, item := range items {
		approve := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(item.tin, item.ref, "approve"),
			reviewApproveBody(t, 1), "")
		assertStatus(t, approve, http.StatusOK)
		if got := decodeTypeRegistration(t, approve); got.State != TypeRegistrationStateApproved {
			t.Fatalf("future type approval = %+v", got)
		}
	}
}

func r9bAssertPackOrderSteps(t *testing.T, result DueWorkResult) {
	t.Helper()
	if len(result.Order) != 4 {
		t.Fatalf("pack order steps = %+v, want 4", result.Order)
	}
	for i, step := range result.Order {
		if i < 2 {
			if step.Stage != stageActivateDue || step.Kind != ActivityTypeActivation {
				t.Fatalf("pack order step %d = %+v, want due activation", i, step)
			}
			continue
		}
		if step.Stage != stageCheckDormancy || step.Kind != DecisionDormant {
			t.Fatalf("pack order step %d = %+v, want dormancy", i, step)
		}
	}
}

func TestR9bDailyRunAppliesDueActivationsBeforeDormancyInPackOrder(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	base := fixedInstant
	day := func(offset int) time.Time { return base.AddDate(0, 0, offset) }

	dormantOne := approveBusiness(t, s, "000000221", "Uma", "Unit", "500000.00", []any{})
	dormantTwo := approveBusiness(t, s, "000000222", "Vic", "Value", "500000.00", []any{})
	activated := approveBusiness(t, s, "000000223", "Wes", "Work", "500000.00", []any{})

	clk.Set(day(300))
	other := approveBusiness(t, s, "000000224", "Xia", "Extra", "500000.00", []any{})
	startDay := day(365).Format("2006-01-02")
	batchB := createLaterTypeBatch(t, s, tokenOwner, activated.Taxpayer.TIN,
		map[string]any{"type": "vat", "requested_start": startDay})
	batchC := createLaterTypeBatch(t, s, tokenOwner, other.Taxpayer.TIN,
		map[string]any{"type": "income_tax", "requested_start": startDay})
	r9bApproveFutureTypes(t, s, []struct{ tin, ref string }{
		{activated.Taxpayer.TIN, batchB.Registrations[0].Reference},
		{other.Taxpayer.TIN, batchC.Registrations[0].Reference},
	})

	clk.Set(day(365))
	result := r9bRunDailyHTTP(t, s)
	if result.ActivatedCount != 2 || result.DormantCount != 2 {
		t.Fatalf("pack order run = %+v, want 2 activated and 2 dormant", result)
	}
	r9bAssertPackOrderSteps(t, result)
	maxActivation := scalarInt(t, s.store,
		`SELECT COALESCE(MAX(id), 0) FROM history_record WHERE action = $1`, ActionTypeRegistrationActivated)
	minDormant := scalarInt(t, s.store,
		`SELECT COALESCE(MIN(id), 0) FROM history_record WHERE action = $1`, ActionTaxpayerDormant)
	if maxActivation == 0 || minDormant == 0 || maxActivation >= minDormant {
		t.Fatalf("history order activation max=%d dormant min=%d, want activations first", maxActivation, minDormant)
	}
	for _, app := range []Application{dormantOne, dormantTwo} {
		r9bAssertTaxpayerStatus(t, s, app.TaxpayerRef, TaxpayerStatusDormant, "dormancy candidate status")
	}
	r9bAssertTaxpayerStatus(t, s, activated.TaxpayerRef, TaxpayerStatusActive, "activation taxpayer status")
	r9bAssertTaxpayerStatus(t, s, other.TaxpayerRef, TaxpayerStatusActive, "other activation taxpayer status")
}

func TestR9bActivityRecordingRejectsMissingTaxpayerAndBadDay(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	missingErr := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return s.svc.recordTaxpayerActivity(ctx, tx, taxpayerActivityInput{
			taxpayerRef: "missing-taxpayer", kind: ActivityRegistration,
			day: fixedInstant.Format("2006-01-02"), source: "source", actor: "actor", office: "A",
			now: fixedInstant, requestID: "req-activity-missing",
		})
	})
	if missingErr == nil {
		t.Fatal("missing taxpayer activity = nil error")
	}
	app := approveBusiness(t, s, "000000251", "Zara", "Zoom", "500000.00", []any{})
	badDayErr := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return s.svc.recordTaxpayerActivity(ctx, tx, taxpayerActivityInput{
			taxpayerRef: app.TaxpayerRef, kind: ActivityRegistration, day: "bad-day",
			source: "source", actor: "actor", office: "A", now: fixedInstant, requestID: "req-activity-bad-day",
		})
	})
	if badDayErr == nil {
		t.Fatal("bad activity day = nil error")
	}
	var updated bool
	if err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var updateErr error
		updated, updateErr = transitionTaxpayerDormantRow(ctx, tx, app.TaxpayerRef, 99)
		return updateErr
	}); err != nil || updated {
		t.Fatalf("stale revision dormant row = %v/%v, want false/nil", updated, err)
	}
	if err := s.svc.recordAmendmentActivity(t.Context(), nil, amendmentActivityInput{priorProfile: app.Profile, app: app, taxpayer: TaxpayerSummary{}, actor: "actor", now: fixedInstant, requestID: "req-no-amendment-activity"}); err != nil {
		t.Fatalf("unchanged amendment activity = %v, want nil", err)
	}
	day := fixedInstant.AddDate(0, 0, 365).Format("2006-01-02")
	if err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		decision, transitionErr := s.svc.transitionDormancy(ctx, tx, dormancyCheckInput{
			actor: ScheduledServicePrincipal(), requestID: "req-stale-dormancy",
			candidate:    dormancyCandidate{Taxpayer: app.TaxpayerRef, TIN: app.Taxpayer.TIN, Office: "A"},
			activityDate: fixedInstant.Format("2006-01-02"), inactiveDays: 365, day: day, revision: 99, now: fixedInstant,
		})
		if transitionErr != nil {
			return transitionErr
		}
		if decision.outcome != dormancyStale {
			t.Fatalf("stale dormancy transition outcome = %v, want stale", decision.outcome)
		}
		return nil
	}); err != nil {
		t.Fatalf("stale dormancy transition error = %v", err)
	}
	if !isUniqueViolation(&pgconn.PgError{Code: "23505"}) ||
		isUniqueViolation(&pgconn.PgError{Code: "23503"}) || isUniqueViolation(nil) {
		t.Fatal("isUniqueViolation classification failed")
	}
}

func TestR9bQualifyingActivityTrackedAtMutationsOnly(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	e2mForceReview(s)
	clk := useMutableClock(t, s)
	base := fixedInstant
	day := func(offset int) time.Time { return base.AddDate(0, 0, offset) }

	app := approveBusiness(t, s, "000000231", "Ada", "Alpha", "500000.00", []any{})
	tin := app.Taxpayer.TIN

	clk.Set(day(10))
	profile := individualWith("000000231", "Ada", "Alpha")
	profile["annual_turnover"] = "500000.00"
	amendment := createAmendment(t, s, withAddress(profile, "2 New Road"))
	assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusOK)
	completeAmendmentRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment.Reference),
		reviewApproveBody(t, 1), "")
	assertStatus(t, completeAmendmentRec, http.StatusOK)

	clk.Set(day(20))
	active := activateTypes(t, s, tin, day(20).Format("2006-01-02"), "vat")
	vatRef := active["vat"].Reference

	clk.Set(day(21))
	suspended := proposeAndApproveStatus(t, s, tin, vatRef,
		TypeStatusProposalSuspended, "temporary suspension", nil)
	if suspended.State != TypeRegistrationStateSuspended {
		t.Fatalf("suspended VAT = %+v", suspended)
	}
	reactivated := proposeAndApproveStatus(t, s, tin, vatRef,
		TypeStatusProposalReactivate, "cured", map[string]any{
			"supporting_reference": "CURE-R9B", "event_date": day(21).Format("2006-01-02"),
		})
	if reactivated.State != TypeRegistrationStateActive {
		t.Fatalf("reactivated VAT = %+v", reactivated)
	}

	clk.Set(day(22))
	suspendParent(t, s, tin, "parent review")
	beforeParentReactivation := r9bActivityCount(t, s, app.TaxpayerRef)
	propose := s.request(t, tokenMakerCheckerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 1, TaxpayerStatusActive, "review resolved",
			map[string]any{"supporting_reference": "CURE-PARENT", "event_date": day(22).Format("2006-01-02")}), "")
	assertStatus(t, propose, http.StatusOK)
	parentReq := decodeTaxpayerStatusRequest(t, propose)
	approve := s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, parentReq.Reference, "approve"),
		actionBody(t, 1, "verified cure"), "")
	assertStatus(t, approve, http.StatusOK)
	if after := r9bActivityCount(t, s, app.TaxpayerRef); after != beforeParentReactivation+1 {
		t.Fatalf("parent reactivation activity rows = %d, want %d", after, beforeParentReactivation+1)
	}

	rows, err := s.store.Query(t.Context(),
		`SELECT kind || ':' || to_char(activity_date, 'YYYY-MM-DD')
		 FROM taxpayer_activity WHERE taxpayer = $1 ORDER BY id`, app.TaxpayerRef)
	if err != nil {
		t.Fatalf("query activity: %v", err)
	}
	defer rows.Close()
	want := []string{
		ActivityRegistration + ":" + day(0).Format("2006-01-02"),
		ActivityProfileChange + ":" + day(10).Format("2006-01-02"),
		ActivityTypeActivation + ":" + day(20).Format("2006-01-02"),
		ActivityTypeReactivation + ":" + day(21).Format("2006-01-02"),
		ActivityTaxpayerReactivation + ":" + day(22).Format("2006-01-02"),
	}
	got := make([]string, 0)
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatalf("scan activity: %v", err)
		}
		got = append(got, value)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate activity: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("activity rows = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("activity row %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestR9bMissingActivityHistoryIsExplicitReviewException(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	base := fixedInstant
	day := func(offset int) time.Time { return base.AddDate(0, 0, offset) }

	app := approveBusiness(t, s, "000000241", "Yara", "Yield", "500000.00", []any{})
	if _, err := s.store.Exec(t.Context(),
		`ALTER TABLE taxpayer_activity DISABLE TRIGGER taxpayer_activity_no_mutation`); err != nil {
		t.Fatalf("disable activity trigger: %v", err)
	}
	if _, err := s.store.Exec(t.Context(),
		`DELETE FROM taxpayer_activity WHERE taxpayer = $1`, app.TaxpayerRef); err != nil {
		t.Fatalf("delete activity: %v", err)
	}
	if _, err := s.store.Exec(t.Context(),
		`ALTER TABLE taxpayer_activity ENABLE TRIGGER taxpayer_activity_no_mutation`); err != nil {
		t.Fatalf("enable activity trigger: %v", err)
	}

	clk.Set(day(365))
	result := r9bRunDailyHTTP(t, s)
	if result.DormantCount != 0 || result.ExceptionCount != 1 || len(result.Exceptions) != 1 {
		t.Fatalf("missing history run = %+v, want one exception", result)
	}
	if result.Exceptions[0].Reason != missingActivityReason || result.Exceptions[0].Day != day(365).Format("2006-01-02") {
		t.Fatalf("missing history exception = %+v", result.Exceptions[0])
	}
	if got := scalarString(t, s.store, `SELECT status FROM taxpayer WHERE reference = $1`, app.TaxpayerRef); got != TaxpayerStatusActive {
		t.Fatalf("status with missing history = %q, want active", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM taxpayer_dormancy_exception WHERE taxpayer = $1 AND day = $2::date`,
		app.TaxpayerRef, day(365).Format("2006-01-02")); got != 1 {
		t.Fatalf("dormancy exception rows = %d, want 1", got)
	}
	repeat := r9bRunDailyHTTP(t, s)
	if repeat.DormantCount != 0 || repeat.ExceptionCount != 0 {
		t.Fatalf("repeat missing history run = %+v", repeat)
	}
}

func TestR9bDailyRunRollsBackOnDormancyHistoryFailure(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	base := fixedInstant
	day := func(offset int) time.Time { return base.AddDate(0, 0, offset) }

	app := approveBusiness(t, s, "000000252", "Zed", "Zero", "500000.00", []any{})
	installTriggerFailure(t, s.store, "fail_dormant_history", ActionTaxpayerDormant)
	clk.Set(day(365))
	rec := s.request(t, tokenService, http.MethodPost, "/api/v1/due-work", `{}`, "")
	assertStatus(t, rec, http.StatusInternalServerError)
	if got := scalarString(t, s.store, `SELECT status FROM taxpayer WHERE reference = $1`, app.TaxpayerRef); got != TaxpayerStatusActive {
		t.Fatalf("status after failed dormancy history = %q, want active", got)
	}
	if got := r9bDormantEventCount(t, s, app.TaxpayerRef); got != 0 {
		t.Fatalf("dormancy history rows after rollback = %d, want 0", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM taxpayer_status_decision WHERE target = $1 AND action = $2`,
		app.TaxpayerRef, DecisionDormant); got != 0 {
		t.Fatalf("dormancy decisions after rollback = %d, want 0", got)
	}
}

func TestR9bDailyRunDomainBoundaryAndScheduleHelpers(t *testing.T) {
	s := newTestServer(t)
	if got := s.svc.dormancyDays(); got != s.pack.Scheduling.DormancyDays {
		t.Fatalf("pack dormancy days = %d, want %d", got, s.pack.Scheduling.DormancyDays)
	}
	if got := (&Service{}).dormancyDays(); got != fallbackDormancyDays {
		t.Fatalf("fallback dormancy days = %d, want %d", got, fallbackDormancyDays)
	}
	if err := updateDailyRunState(t.Context(), nil, "bad-day", fixedInstant, 0, 0); err == nil {
		t.Fatal("updateDailyRunState invalid day = nil error")
	}
	t.Parallel()
	for _, tc := range []struct {
		latest string
		day    string
		want   int
	}{
		{"2026-12-15", "2027-12-14", 364},
		{"2026-12-15", "2027-12-15", 365},
		{"2027-12-15", "2026-12-15", -365},
	} {
		got, err := elapsedCalendarDays(tc.latest, tc.day)
		if err != nil || got != tc.want {
			t.Fatalf("elapsedCalendarDays(%q, %q) = %d/%v, want %d", tc.latest, tc.day, got, err, tc.want)
		}
	}
	if _, err := elapsedCalendarDays("bad", "2027-12-15"); err == nil {
		t.Fatal("elapsedCalendarDays bad date = nil error")
	}
	if _, err := elapsedCalendarDays("2026-12-15", "bad"); err == nil {
		t.Fatal("elapsedCalendarDays bad target = nil error")
	}
	if event, ok := TaxpayerStatusTransition(TaxpayerStatusActive, TaxpayerStatusDormant); !ok ||
		event.Action != ActionTaxpayerDormant || event.NextState != TaxpayerStatusDormant {
		t.Fatalf("active to dormant transition = %+v/%v", event, ok)
	}

	now := time.Date(2026, 12, 15, 0, 30, 0, 0, time.UTC)
	next, err := NextDailyRun(now, "01:00")
	if err != nil || !next.Equal(time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC)) {
		t.Fatalf("next daily run before time = %v/%v", next, err)
	}
	next, err = NextDailyRun(time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC), "01:00")
	if err != nil || !next.Equal(time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)) {
		t.Fatalf("next daily run at time = %v/%v", next, err)
	}
	if _, err := NextDailyRun(now, "25:00"); err == nil {
		t.Fatal("NextDailyRun invalid time = nil error")
	}
}
