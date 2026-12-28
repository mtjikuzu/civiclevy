package taxpayer

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

// TestAllocateWorkedSerialsAndSkipForbidden proves allocation follows the
// worked serials, skips the forbidden remainder and writes rows and history.
func TestAllocateWorkedSerialsAndSkipForbidden(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	svc, st, rule := newTestService(t)

	wantTINs := []string{"000000012", "000000024", "000000036", "000000048", "000000061"}
	for index, wantTIN := range wantTINs {
		party := fmt.Sprintf("party-%d", index+1)
		cmd := testCommand(party, fmt.Sprintf("req-%d", index+1))
		rec, err := svc.Reserve(t.Context(), cmd)
		if err != nil {
			t.Fatalf("Reserve(%s) error = %v", party, err)
		}
		if string(rec.TIN) != wantTIN {
			t.Fatalf("Reserve(%s) TIN = %q, want %q", party, rec.TIN, wantTIN)
		}
		if rec.Party != party || rec.Status != StatusActive || rec.RegisteredOn != "2026-12-15" {
			t.Fatalf("Reserve(%s) record = %+v", party, rec)
		}
		if !rec.CreatedAt.Equal(fixedInstant) || rec.Reference == "" {
			t.Fatalf("Reserve(%s) reference/created_at = %q/%v", party, rec.Reference, rec.CreatedAt)
		}
		if _, err := domain.NewTIN(string(rec.TIN), rule); err != nil {
			t.Fatalf("TIN %q fails configured rule: %v", rec.TIN, err)
		}
		assertRecordMatches(t, rec, readFreshTaxpayer(t, st, party))
		assertSingleHistory(t, st, rec.Reference, cmd)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM taxpayer`); got != 5 {
		t.Fatalf("taxpayer rows = %d, want 5", got)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM history_record WHERE action = $1`, HistoryActionTINAssigned); got != 5 {
		t.Fatalf("history rows = %d, want 5", got)
	}
	if got := scalarInt(t, st, `SELECT next_serial FROM tin_sequence WHERE id = 1`); got != 7 {
		t.Fatalf("sequence next_serial = %d, want 7 after skipping serial 5", got)
	}
}

// TestAllocateStartsAtConfiguredMinimumSerial proves the allocator honours a
// range that does not start at one.
func TestAllocateStartsAtConfiguredMinimumSerial(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	svc, st, _ := newRangeService(t, 6, 20)

	rec, err := svc.Reserve(t.Context(), testCommand("party-min", "req-min"))
	if err != nil {
		t.Fatalf("Reserve error = %v", err)
	}
	if string(rec.TIN) != "000000061" {
		t.Fatalf("first TIN = %q, want serial 6 value", rec.TIN)
	}
	assertRecordMatches(t, rec, readFreshTaxpayer(t, st, "party-min"))
	assertSingleHistory(t, st, rec.Reference, testCommand("party-min", "req-min"))
	if got := scalarInt(t, st, `SELECT next_serial FROM tin_sequence WHERE id = 1`); got != 7 {
		t.Fatalf("sequence after min allocation = %d, want 7", got)
	}
}

// TestAllocateSkipsUsedValuesAndPreservesPriorAssignments proves a pre-existing
// assignment is skipped and never modified by later allocations.
func TestAllocateSkipsUsedValuesAndPreservesPriorAssignments(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	svc, st, _ := newTestService(t)

	pre := Record{
		Reference:    "taxpayer-preexisting",
		Party:        "party-pre",
		TIN:          domain.TIN("000000012"),
		RegisteredOn: "2026-01-02",
		Status:       StatusActive,
		CreatedAt:    fixedInstant,
	}
	if err := insertTaxpayer(t.Context(), st, pre); err != nil {
		t.Fatalf("insert preexisting taxpayer: %v", err)
	}
	assertRecordMatches(t, pre, readFreshTaxpayer(t, st, pre.Party))

	recA, err := svc.Reserve(t.Context(), testCommand("party-a", "req-a"))
	if err != nil {
		t.Fatalf("Reserve(party-a) error = %v", err)
	}
	if string(recA.TIN) != "000000024" {
		t.Fatalf("party-a TIN = %q, want serial 2 after skipping used serial 1", recA.TIN)
	}
	recB, err := svc.Reserve(t.Context(), testCommand("party-b", "req-b"))
	if err != nil {
		t.Fatalf("Reserve(party-b) error = %v", err)
	}
	if string(recB.TIN) != "000000036" {
		t.Fatalf("party-b TIN = %q, want serial 3", recB.TIN)
	}

	assertRecordMatches(t, pre, readFreshTaxpayer(t, st, pre.Party))
	assertRecordMatches(t, recA, readFreshTaxpayer(t, st, recA.Party))
	assertRecordMatches(t, recB, readFreshTaxpayer(t, st, recB.Party))
	if got := scalarInt(t, st, `SELECT next_serial FROM tin_sequence WHERE id = 1`); got != 4 {
		t.Fatalf("sequence next_serial = %d, want 4", got)
	}
}

// TestDatabaseConstraintsEnforceOneTINPerSubject proves the schema rejects a
// second TIN for one subject and a reused TIN for another subject.
func TestDatabaseConstraintsEnforceOneTINPerSubject(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	st := storetest.New(t)
	first := Record{
		Reference:    "taxpayer-one",
		Party:        "party-one",
		TIN:          domain.TIN("000000012"),
		RegisteredOn: "2026-12-15",
		Status:       StatusActive,
		CreatedAt:    fixedInstant,
	}
	if err := insertTaxpayer(t.Context(), st, first); err != nil {
		t.Fatalf("insert first taxpayer: %v", err)
	}

	sameParty := first
	sameParty.Reference = "taxpayer-two"
	sameParty.TIN = domain.TIN("000000024")
	assertUniqueViolation(t, insertTaxpayer(t.Context(), st, sameParty))

	sameTIN := first
	sameTIN.Reference = "taxpayer-three"
	sameTIN.Party = "party-three"
	assertUniqueViolation(t, insertTaxpayer(t.Context(), st, sameTIN))

	if got := scalarInt(t, st, `SELECT count(*) FROM taxpayer`); got != 1 {
		t.Fatalf("taxpayer rows after constraint failures = %d, want 1", got)
	}
	assertRecordMatches(t, first, readFreshTaxpayer(t, st, first.Party))
}

func assertUniqueViolation(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("insert error = nil, want unique violation")
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		t.Fatalf("insert error %v is not a PostgreSQL error", err)
	}
	if pgErr.Code != "23505" {
		t.Fatalf("PostgreSQL error code = %q, want 23505", pgErr.Code)
	}
}

// TestRetrySameSubjectReturnsPriorValue proves a retry does not allocate again
// or add history.
func TestRetrySameSubjectReturnsPriorValue(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	svc, st, _ := newTestService(t)

	firstCmd := testCommand("party-retry", "req-1")
	first, err := svc.Reserve(t.Context(), firstCmd)
	if err != nil {
		t.Fatalf("first Reserve error = %v", err)
	}
	second, err := svc.Reserve(t.Context(), testCommand("party-retry", "req-2"))
	if err != nil {
		t.Fatalf("retry Reserve error = %v", err)
	}
	if second.TIN != first.TIN || second.Reference != first.Reference {
		t.Fatalf("retry = %+v, want prior %+v", second, first)
	}
	if second.RegisteredOn != first.RegisteredOn || !second.CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("retry changed dates = %+v, want %+v", second, first)
	}

	assertRecordMatches(t, first, readFreshTaxpayer(t, st, "party-retry"))
	assertSingleHistory(t, st, first.Reference, firstCmd)
	if got := scalarInt(t, st, `SELECT count(*) FROM taxpayer WHERE party = $1`, "party-retry"); got != 1 {
		t.Fatalf("taxpayer rows for retried party = %d, want 1", got)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM history_record`); got != 1 {
		t.Fatalf("history rows after retry = %d, want 1", got)
	}
	if got := scalarInt(t, st, `SELECT next_serial FROM tin_sequence WHERE id = 1`); got != 2 {
		t.Fatalf("sequence after retry = %d, want 2", got)
	}

	other, err := svc.Reserve(t.Context(), testCommand("party-other", "req-3"))
	if err != nil {
		t.Fatalf("Reserve(other) error = %v", err)
	}
	if string(other.TIN) != "000000024" {
		t.Fatalf("other TIN = %q, want next serial value", other.TIN)
	}
	assertRecordMatches(t, other, readFreshTaxpayer(t, st, "party-other"))
}

// TestExhaustedRangeFailsCleanlyNoPartialRegistration proves exhaustion returns
// ErrExhausted and leaves only the refusal audit, with no taxpayer or history.
func TestExhaustedRangeFailsCleanlyNoPartialRegistration(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	svc, st, _ := newLimitedService(t, 5)
	wantTINs := []string{"000000012", "000000024", "000000036", "000000048"}
	assertExhaustedRangeReservations(t, svc, st, wantTINs)

	exhaustedCmd := testCommand("party-exhausted", "req-exhausted")
	_, err := svc.Reserve(t.Context(), exhaustedCmd)
	assertErrorIs(t, err, ErrExhausted)
	assertExhaustionLeavesNoPartialRows(t, st, exhaustedCmd, 4)
	assertExhaustionRetryKeepsExisting(t, svc, st, wantTINs[0])
	assertReserveTxExhaustionRollsBack(t, svc, st)
}

func assertExhaustedRangeReservations(t *testing.T, svc *Service, st *store.Store, wantTINs []string) {
	t.Helper()
	for index, wantTIN := range wantTINs {
		party := fmt.Sprintf("party-%d", index+1)
		rec, err := svc.Reserve(t.Context(), testCommand(party, fmt.Sprintf("req-%d", index+1)))
		if err != nil {
			t.Fatalf("Reserve(%s) error = %v", party, err)
		}
		if string(rec.TIN) != wantTIN {
			t.Fatalf("Reserve(%s) TIN = %q, want %q", party, rec.TIN, wantTIN)
		}
		assertRecordMatches(t, rec, readFreshTaxpayer(t, st, party))
	}
	if got := scalarInt(t, st, `SELECT next_serial FROM tin_sequence WHERE id = 1`); got != 5 {
		t.Fatalf("sequence before exhaustion = %d, want 5", got)
	}
}

func assertExhaustionLeavesNoPartialRows(t *testing.T, st *store.Store, exhaustedCmd Command, wantRows int64) {
	t.Helper()
	if got := scalarInt(t, st, `SELECT count(*) FROM taxpayer`); got != wantRows {
		t.Fatalf("taxpayer rows after exhaustion = %d, want %d", got, wantRows)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM taxpayer WHERE party = $1`, exhaustedCmd.Party); got != 0 {
		t.Fatalf("exhausted party rows = %d, want 0", got)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM history_record WHERE action = $1`, HistoryActionTINAssigned); got != wantRows {
		t.Fatalf("history rows after exhaustion = %d, want %d", got, wantRows)
	}
	if got := scalarInt(t, st, `SELECT next_serial FROM tin_sequence WHERE id = 1`); got != 5 {
		t.Fatalf("sequence after exhaustion = %d, want 5", got)
	}
	if got := scalarInt(t, st,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND actor = $1 AND office = $2 AND request_id = $3 AND target = $4 AND reason = $5`,
		exhaustedCmd.Actor, exhaustedCmd.Office, exhaustedCmd.RequestID, refusalTarget, refusalReasonRangeExhausted,
	); got != 1 {
		t.Fatalf("exhaustion refusal audit rows = %d, want 1", got)
	}
}

func assertExhaustionRetryKeepsExisting(t *testing.T, svc *Service, st *store.Store, wantTIN string) {
	t.Helper()
	retry, err := svc.Reserve(t.Context(), testCommand("party-1", "req-retry-existing"))
	if err != nil {
		t.Fatalf("retry existing taxpayer after exhaustion error = %v", err)
	}
	if string(retry.TIN) != wantTIN {
		t.Fatalf("retry existing TIN = %q, want %q", retry.TIN, wantTIN)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM taxpayer`); got != 4 {
		t.Fatalf("taxpayer rows after existing retry = %d, want 4", got)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM history_record WHERE action = $1`, HistoryActionTINAssigned); got != 4 {
		t.Fatalf("history rows after existing retry = %d, want 4", got)
	}
}

func assertReserveTxExhaustionRollsBack(t *testing.T, svc *Service, st *store.Store) {
	t.Helper()
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, txErr := svc.ReserveTx(ctx, tx, testCommand("party-tx-exhausted", "req-tx-exhausted"))
		return txErr
	})
	assertErrorIs(t, err, ErrExhausted)
	if got := scalarInt(t, st, `SELECT count(*) FROM taxpayer`); got != 4 {
		t.Fatalf("taxpayer rows after ReserveTx exhaustion = %d, want 4", got)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM history_record WHERE action = $1`, HistoryActionTINAssigned); got != 4 {
		t.Fatalf("history rows after ReserveTx exhaustion = %d, want 4", got)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM audit_record WHERE action = 'refusal'`); got != 1 {
		t.Fatalf("refusal audit rows after rolled back ReserveTx exhaustion = %d, want 1", got)
	}
}

// TestParallelDistinctCompletionsProduceUniqueValidTINs runs real concurrent
// transactions and proves every committed TIN is unique and validates.
func TestParallelDistinctCompletionsProduceUniqueValidTINs(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	svc, st, rule := newTestService(t)

	const workers = 12
	start := make(chan struct{})
	results := make(chan parallelResult, workers)
	var wg sync.WaitGroup
	for index := 0; index < workers; index++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			party := fmt.Sprintf("parallel-party-%02d", index)
			rec, err := svc.Reserve(t.Context(), testCommand(party, fmt.Sprintf("parallel-req-%02d", index)))
			results <- parallelResult{party: party, rec: rec, err: err}
		}(index)
	}
	close(start)
	wg.Wait()
	close(results)

	seenTIN := collectParallelTINs(t, results, rule, workers)
	partyTIN := parallelPartyTIN(seenTIN)
	assertPersistedParallelTaxpayers(t, st, rule, partyTIN, workers)
	assertParallelCounts(t, st, workers)
}

type parallelResult struct {
	party string
	rec   Record
	err   error
}

func collectParallelTINs(t *testing.T, results <-chan parallelResult, rule countrypack.TINRule, workers int) map[string]string {
	t.Helper()
	seenTIN := map[string]string{}
	for res := range results {
		if res.err != nil {
			t.Fatalf("parallel Reserve(%s) error = %v", res.party, res.err)
		}
		if res.rec.Party != res.party {
			t.Fatalf("parallel record party = %q, want %q", res.rec.Party, res.party)
		}
		tin := string(res.rec.TIN)
		if !rule.ValidTIN(tin) {
			t.Fatalf("parallel TIN %q fails configured rule", tin)
		}
		if _, err := domain.NewTIN(tin, rule); err != nil {
			t.Fatalf("parallel TIN %q: %v", tin, err)
		}
		if owner, exists := seenTIN[tin]; exists {
			t.Fatalf("duplicate TIN %q assigned to %q and %q", tin, owner, res.party)
		}
		seenTIN[tin] = res.party
	}
	if len(seenTIN) != workers {
		t.Fatalf("committed TINs = %d, want %d", len(seenTIN), workers)
	}
	return seenTIN
}

func parallelPartyTIN(seenTIN map[string]string) map[string]string {
	partyTIN := map[string]string{}
	for tin, party := range seenTIN {
		partyTIN[party] = tin
	}
	return partyTIN
}

func assertPersistedParallelTaxpayers(t *testing.T, st *store.Store, rule countrypack.TINRule, partyTIN map[string]string, workers int) {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT party, tin, to_char(registered_on, 'YYYY-MM-DD'), status, created_at
		 FROM taxpayer ORDER BY party`,
	)
	if err != nil {
		t.Fatalf("fresh read taxpayers: %v", err)
	}
	defer rows.Close()
	readParties := map[string]bool{}
	for rows.Next() {
		var party, tin, registeredOn, status string
		var createdAt = fixedInstant
		if err := rows.Scan(&party, &tin, &registeredOn, &status, &createdAt); err != nil {
			t.Fatalf("scan fresh taxpayer: %v", err)
		}
		if partyTIN[party] != tin {
			t.Fatalf("fresh TIN for %q = %q, want %q", party, tin, partyTIN[party])
		}
		if !rule.ValidTIN(tin) {
			t.Fatalf("fresh TIN %q fails rule", tin)
		}
		if registeredOn != "2026-12-15" || status != StatusActive || !createdAt.Equal(fixedInstant) {
			t.Fatalf("fresh taxpayer %q fields = %q/%q/%v", party, registeredOn, status, createdAt)
		}
		readParties[party] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate fresh taxpayers: %v", err)
	}
	if len(readParties) != workers {
		t.Fatalf("fresh taxpayer rows = %d, want %d", len(readParties), workers)
	}
}

func assertParallelCounts(t *testing.T, st *store.Store, workers int) {
	t.Helper()
	want := int64(workers)
	if got := scalarInt(t, st, `SELECT count(DISTINCT tin) FROM taxpayer`); got != want {
		t.Fatalf("distinct TIN rows = %d, want %d", got, workers)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM history_record WHERE action = $1`, HistoryActionTINAssigned); got != want {
		t.Fatalf("history rows = %d, want %d", got, workers)
	}
	if got := scalarInt(t, st, `SELECT count(DISTINCT target) FROM history_record WHERE action = $1`, HistoryActionTINAssigned); got != want {
		t.Fatalf("distinct history targets = %d, want %d", got, workers)
	}
	if got := scalarInt(t, st, `SELECT next_serial FROM tin_sequence WHERE id = 1`); got != 14 {
		t.Fatalf("sequence after 12 allocations = %d, want 14 after skipping serial 5", got)
	}
}

// TestReserveTxIntegratesInCallerCompletionTransaction proves the allocator
// participates in a caller-owned transaction and rolls back with it.
func TestReserveTxIntegratesInCallerCompletionTransaction(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	svc, st, _ := newTestService(t)

	cmd := testCommand("party-tx", "req-tx")
	var rec Record
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var txErr error
		rec, txErr = svc.ReserveTx(ctx, tx, cmd)
		return txErr
	})
	if err != nil {
		t.Fatalf("ReserveTx commit error = %v", err)
	}
	if string(rec.TIN) != "000000012" {
		t.Fatalf("ReserveTx TIN = %q, want 000000012", rec.TIN)
	}
	assertRecordMatches(t, rec, readFreshTaxpayer(t, st, cmd.Party))
	assertSingleHistory(t, st, rec.Reference, cmd)
	if got := scalarInt(t, st, `SELECT next_serial FROM tin_sequence WHERE id = 1`); got != 2 {
		t.Fatalf("sequence after commit = %d, want 2", got)
	}

	var retry Record
	err = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var txErr error
		retry, txErr = svc.ReserveTx(ctx, tx, testCommand("party-tx", "req-tx-retry"))
		return txErr
	})
	if err != nil {
		t.Fatalf("ReserveTx retry error = %v", err)
	}
	if retry.TIN != rec.TIN || retry.Reference != rec.Reference {
		t.Fatalf("ReserveTx retry = %+v, want %+v", retry, rec)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM history_record`); got != 1 {
		t.Fatalf("history rows after ReserveTx retry = %d, want 1", got)
	}

	err = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, txErr := svc.ReserveTx(ctx, tx, testCommand("party-rolled-back", "req-rb")); txErr != nil {
			return txErr
		}
		return errors.New("injected completion failure")
	})
	if err == nil {
		t.Fatal("rolled back completion transaction = nil, want injected error")
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM taxpayer WHERE party = $1`, "party-rolled-back"); got != 0 {
		t.Fatalf("rolled back taxpayer rows = %d, want 0", got)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM taxpayer`); got != 1 {
		t.Fatalf("taxpayer rows after rollback = %d, want 1", got)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM history_record`); got != 1 {
		t.Fatalf("history rows after rollback = %d, want 1", got)
	}
	if got := scalarInt(t, st, `SELECT next_serial FROM tin_sequence WHERE id = 1`); got != 2 {
		t.Fatalf("sequence after rollback = %d, want 2", got)
	}
}

// TestFailedHistoryWriteRollsBackReservation proves the taxpayer row, sequence
// and history commit or roll back together.
func TestFailedHistoryWriteRollsBackReservation(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	svc, st, _ := newTestService(t)

	if _, err := st.Exec(t.Context(),
		`CREATE FUNCTION fail_history_insert() RETURNS trigger LANGUAGE plpgsql AS $$
		 BEGIN RAISE EXCEPTION 'forced history failure'; END; $$`); err != nil {
		t.Fatalf("create failure function: %v", err)
	}
	if _, err := st.Exec(t.Context(),
		`CREATE TRIGGER fail_history_insert BEFORE INSERT ON history_record
		 FOR EACH ROW EXECUTE FUNCTION fail_history_insert()`); err != nil {
		t.Fatalf("create failure trigger: %v", err)
	}

	_, err := svc.Reserve(t.Context(), testCommand("party-fail", "req-fail"))
	if err == nil {
		t.Fatal("Reserve with failing history = nil, want error")
	}
	assertFreshNoRows(t, st)
}

// TestFailedTaxpayerInsertRollsBackReservation proves a taxpayer insert error
// aborts allocation without advancing the sequence or writing history.
func TestFailedTaxpayerInsertRollsBackReservation(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	svc, st, _ := newTestService(t)

	if _, err := st.Exec(t.Context(),
		`CREATE FUNCTION fail_taxpayer_insert() RETURNS trigger LANGUAGE plpgsql AS $$
		 BEGIN RAISE EXCEPTION 'forced taxpayer failure'; END; $$`); err != nil {
		t.Fatalf("create failure function: %v", err)
	}
	if _, err := st.Exec(t.Context(),
		`CREATE TRIGGER fail_taxpayer_insert BEFORE INSERT ON taxpayer
		 FOR EACH ROW EXECUTE FUNCTION fail_taxpayer_insert()`); err != nil {
		t.Fatalf("create failure trigger: %v", err)
	}

	if _, err := svc.Reserve(t.Context(), testCommand("party-insert-fail", "req-if")); err == nil {
		t.Fatal("Reserve with failing taxpayer insert = nil, want error")
	}
	assertFreshNoRows(t, st)
}

// TestFailedSequenceUpdateRollsBackReservation proves a sequence update error
// rolls back the taxpayer row and history.
func TestFailedSequenceUpdateRollsBackReservation(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	svc, st, _ := newTestService(t)

	if _, err := st.Exec(t.Context(),
		`CREATE FUNCTION fail_sequence_update() RETURNS trigger LANGUAGE plpgsql AS $$
		 BEGIN RAISE EXCEPTION 'forced sequence failure'; END; $$`); err != nil {
		t.Fatalf("create failure function: %v", err)
	}
	if _, err := st.Exec(t.Context(),
		`CREATE TRIGGER fail_sequence_update BEFORE UPDATE ON tin_sequence
		 FOR EACH ROW EXECUTE FUNCTION fail_sequence_update()`); err != nil {
		t.Fatalf("create failure trigger: %v", err)
	}

	if _, err := svc.Reserve(t.Context(), testCommand("party-seq-fail", "req-sf")); err == nil {
		t.Fatal("Reserve with failing sequence update = nil, want error")
	}
	assertFreshNoRows(t, st)
}

// TestValidationRejectsBlankParty covers rejected allocation commands without
// creating rows or history.
func TestValidationRejectsBlankParty(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	svc, st, _ := newTestService(t)

	_, err := svc.Reserve(t.Context(), Command{Party: "  ", Actor: "p", Office: "A", RequestID: "r"})
	assertErrorIs(t, err, domain.ErrInvalid)
	err = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, txErr := svc.ReserveTx(ctx, tx, Command{Party: "", Actor: "p", Office: "A", RequestID: "r"})
		return txErr
	})
	assertErrorIs(t, err, domain.ErrInvalid)
	assertFreshNoRows(t, st)
}

// TestInvalidRuleIssueRollsBack proves a configured rule error aborts allocation
// without leaving rows or advancing the sequence.
func TestInvalidRuleIssueRollsBack(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	c := clock.NewFixedClock(fixedInstant)
	loaded, err := testpack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	badPack := *loaded
	badPack.TIN.Algorithm = "unknown"
	st := storetest.New(t)
	svc := NewService(st, &badPack, nil, c)
	_, err = svc.Reserve(t.Context(), testCommand("party-bad-rule", "req-bad"))
	if err == nil {
		t.Fatal("Reserve with unknown algorithm = nil, want error")
	}
	assertFreshNoRows(t, st)
}

// TestStoreHelpersAndErrorPaths covers store error branches on closed or
// malformed data without mocking the database.
func TestStoreHelpersAndErrorPaths(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	st := storetest.New(t)

	if err := insertTaxpayer(t.Context(), st, Record{
		Reference: "taxpayer-bad-day", Party: "party-bad-day", TIN: domain.TIN("000000012"),
		RegisteredOn: "not-a-date", Status: StatusActive, CreatedAt: fixedInstant,
	}); err == nil {
		t.Fatal("insertTaxpayer with invalid day = nil, want error")
	}
	valid := Record{
		Reference: "taxpayer-helper", Party: "party-helper", TIN: domain.TIN("000000012"),
		RegisteredOn: "2026-12-15", Status: StatusActive, CreatedAt: fixedInstant,
	}
	if err := insertTaxpayer(t.Context(), st, valid); err != nil {
		t.Fatalf("insertTaxpayer valid: %v", err)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM taxpayer WHERE party = $1 AND tin = $2`, valid.Party, string(valid.TIN)); got != 1 {
		t.Fatalf("fresh read helper taxpayer rows = %d, want 1", got)
	}
	if err := insertTaxpayer(t.Context(), st, valid); err == nil {
		t.Fatal("duplicate insertTaxpayer = nil, want error")
	}
	if _, err := st.Exec(t.Context(), `DELETE FROM tin_sequence`); err != nil {
		t.Fatalf("delete sequence: %v", err)
	}
	if err := advanceSequence(t.Context(), st, 2); err == nil {
		t.Fatal("advanceSequence without row = nil, want error")
	}

	st.Close()
	if _, _, err := loadTaxpayerByParty(t.Context(), st, "party-helper"); err == nil {
		t.Fatal("loadTaxpayerByParty closed = nil error, want error")
	}
	if _, err := lockNextSerial(t.Context(), st); err == nil {
		t.Fatal("lockNextSerial closed = nil error, want error")
	}
	if _, err := store.TINStatus(t.Context(), st, "000000012"); err == nil {
		t.Fatal("store.TINStatus closed = nil error, want error")
	}
	if err := insertTaxpayer(t.Context(), st, valid); err == nil {
		t.Fatal("insertTaxpayer closed = nil error, want error")
	}
	if err := advanceSequence(t.Context(), st, 2); err == nil {
		t.Fatal("advanceSequence closed = nil error, want error")
	}
	if _, err := NewService(st, &countrypack.Pack{TIN: loadedTIN()}, nil, clock.NewFixedClock(fixedInstant)).Reserve(t.Context(), testCommand("party-closed", "req")); err == nil {
		t.Fatal("Reserve on closed store = nil, want error")
	}
}

func loadedTIN() countrypack.TIN {
	return countrypack.TIN{
		SerialDigits: 8, MinSerial: 1, MaxSerial: 99999999,
		Algorithm: countrypack.AlgorithmMod11, Weights: []int{9, 8, 7, 6, 5, 4, 3, 2},
	}
}

func TestE13gReservationRefusesDeceasedTINWithoutBlockingNextCommand(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	holder, err := svc.Reserve(t.Context(), testCommand("original", "initial"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Exec(t.Context(), `UPDATE taxpayer SET status='deceased'; UPDATE tin_sequence SET next_serial=1`); err != nil {
		t.Fatal(err)
	}
	_, err = svc.Reserve(t.Context(), testCommand("new-party", "collision"))
	assertErrorIs(t, err, domain.ErrTINReuseForbidden)
	if got := scalarInt(t, st, "SELECT count(*) FROM taxpayer"); got != 1 {
		t.Fatalf("assignments after refusal = %d", got)
	}
	next, err := svc.Reserve(t.Context(), testCommand("new-party", "retry"))
	if err != nil || next.TIN == holder.TIN {
		t.Fatalf("retry failed to allocate a fresh TIN: %v", err)
	}
}
