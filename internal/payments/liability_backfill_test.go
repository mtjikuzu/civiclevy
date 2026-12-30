package payments

import (
	"context"
	"encoding/base64"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	backfillTestAt          = "2026-02-16T12:00:00Z"
	backfillTestPageSize    = 2
	backfillTestRefOne      = "LIAB-BF-1"
	backfillTestRefTwo      = "LIAB-BF-2"
	backfillTestRefThree    = "LIAB-BF-3"
	backfillTestAmountOne   = "1200.00"
	backfillTestAmountTwo   = "250.00"
	backfillTestAmountThree = "75.50"
	backfillTestLaterAmount = "900.00"
	backfillTestOrderState  = "issued"
)

type backfillLedgerStub struct {
	LedgerFacts
	liabilities []OpenLiability
	err         error
	cursors     []string
}

func (s *backfillLedgerStub) OpenLiabilities(_ context.Context, cursor string,
	limit int,
) (OpenLiabilityPage, error) {
	s.cursors = append(s.cursors, cursor)
	if s.err != nil {
		return OpenLiabilityPage{}, s.err
	}
	after, err := decodeBackfillCursor(cursor)
	if err != nil {
		return OpenLiabilityPage{}, err
	}
	matching := make([]OpenLiability, 0, len(s.liabilities))
	for _, item := range s.liabilities {
		if item.LiabilityReference > after {
			matching = append(matching, item)
		}
	}
	more := len(matching) > limit
	if more {
		matching = matching[:limit]
	}
	page := OpenLiabilityPage{Liabilities: matching}
	if more && len(matching) > 0 {
		page.NextCursor = encodeBackfillCursor(matching[len(matching)-1].LiabilityReference)
	}
	return page, nil
}

func decodeBackfillCursor(cursor string) (string, error) {
	if cursor == "" {
		return "", nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return "", err
	}
	return string(decoded), nil
}

func newBackfillJobFixture(t *testing.T) (*Store, *countrypack.Pack, clock.FixedClock) {
	t.Helper()
	st, _ := jobTestStore(t)
	at, err := time.Parse(time.RFC3339, backfillTestAt)
	if err != nil {
		t.Fatal(err)
	}
	c := clock.NewFixedClock(at)
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	return st, pack, c
}

func backfillOpenLiability(reference, amount string, revision int) OpenLiability {
	return OpenLiability{
		LiabilityReference:    reference,
		AccountReference:      liabilityTestAccount,
		RegistrationReference: liabilityTestReg,
		TaxType:               liabilityTestTaxType,
		Currency:              liabilityTestCurrency,
		Origin:                "return",
		PeriodStart:           liabilityTestPeriodStart,
		PeriodEnd:             liabilityTestPeriodEnd,
		DueDate:               liabilityTestDueDate,
		Settlement:            "open",
		OpenByComponent:       map[string]string{liabilityTestComponent: amount},
		Revision:              revision,
	}
}

func TestLiabilityBackfillCreatesFactsOrdersAndResumes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, pack, c := newBackfillJobFixture(t)
	ledger := &backfillLedgerStub{liabilities: []OpenLiability{
		backfillOpenLiability(backfillTestRefOne, backfillTestAmountOne, 1),
		backfillOpenLiability(backfillTestRefTwo, backfillTestAmountTwo, 2),
		backfillOpenLiability(backfillTestRefThree, backfillTestAmountThree, 3),
	}}
	job := LiabilityBackfill{
		Store: st, Pack: pack, Clock: c, Ledger: ledger, PageSize: backfillTestPageSize,
	}
	run := stopBackfillAfterFirstPage(ctx, t, st, c, job)
	assertBackfillStoppedAtFirstPage(t, st, run)
	if err := job.Run(ctx); err != nil {
		t.Fatalf("resume liability backfill: %v", err)
	}
	assertBackfillCompleted(t, st, ledger)
	assertBackfillOrderAmounts(t, st)
	if err := job.Run(ctx); err != nil {
		t.Fatalf("repeat liability backfill: %v", err)
	}
	assertBackfillCounts(t, st, 3, 3, 3)
}

func stopBackfillAfterFirstPage(ctx context.Context, t *testing.T, st *Store,
	c clock.Clock, job LiabilityBackfill,
) JobRun {
	t.Helper()
	worker, err := NewJobWorker(ctx, st, c)
	if err != nil {
		t.Fatal(err)
	}
	run, err := worker.Start(ctx, JobLiabilityBackfill, c.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	item := job.item(backfillTestPageSize)
	stopping := func(ctx context.Context, tx pgx.Tx, current JobRun) (string, error) {
		if current.Processed == 1 {
			return "", ErrStopJob
		}
		return item(ctx, tx, current)
	}
	if err := worker.Run(ctx, JobLiabilityBackfill, run.ID, stopping); !errors.Is(err, ErrStopJob) {
		t.Fatalf("stopped backfill error = %v", err)
	}
	stopped, err := loadJobRun(ctx, st, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	return stopped
}

func assertBackfillStoppedAtFirstPage(t *testing.T, st *Store, run JobRun) {
	t.Helper()
	if run.State != jobStateStopped || run.Processed != 1 || run.Failed != 0 ||
		run.Checkpoint != encodeBackfillCursor(backfillTestRefTwo) {
		t.Fatalf("stopped backfill run = %+v", run)
	}
	assertBackfillCounts(t, st, 2, 2, 2)
}

func assertBackfillCompleted(t *testing.T, st *Store, ledger *backfillLedgerStub) {
	t.Helper()
	wantCursors := []string{"", encodeBackfillCursor(backfillTestRefTwo),
		encodeBackfillCursor(backfillTestRefThree)}
	if !slices.Equal(ledger.cursors, wantCursors) {
		t.Fatalf("backfill cursors = %q, want %q", ledger.cursors, wantCursors)
	}
	var state string
	var processed int64
	err := st.QueryRow(t.Context(), `SELECT state, processed FROM payments.job_run
		WHERE kind = $1 ORDER BY id DESC LIMIT 1`, JobLiabilityBackfill).Scan(&state, &processed)
	if err != nil || state != jobStateFinished || processed != 2 {
		t.Fatalf("finished backfill run = %s/%d, %v", state, processed, err)
	}
	assertBackfillCounts(t, st, 3, 3, 3)
}

func assertBackfillCounts(t *testing.T, st *Store,
	facts, orders, issued int,
) {
	t.Helper()
	ctx := t.Context()
	counts := []struct {
		name  string
		query string
		arg   any
		want  int
	}{
		{"liability facts", `SELECT count(*) FROM payments.liability_fact`, nil, facts},
		{"payment orders", `SELECT count(*) FROM payments.payment_order`, nil, orders},
		{"order issued events", `SELECT count(*) FROM payments.outbox WHERE event_type = $1`,
			PaymentOrderIssuedType, issued},
	}
	for _, tc := range counts {
		var got int
		args := []any{}
		if tc.arg != nil {
			args = append(args, tc.arg)
		}
		if err := st.QueryRow(ctx, tc.query, args...).Scan(&got); err != nil || got != tc.want {
			t.Fatalf("%s = %d, want %d, err %v", tc.name, got, tc.want, err)
		}
	}
}

func assertBackfillOrderAmounts(t *testing.T, st *Store) {
	t.Helper()
	want := []struct {
		reference string
		minor     int64
		revision  int
	}{
		{backfillTestRefOne, 120000, 1},
		{backfillTestRefTwo, 25000, 2},
		{backfillTestRefThree, 7550, 3},
	}
	for _, item := range want {
		assertPaymentOrderForBackfill(t, st, item.reference, item.minor, item.revision)
		assertLiabilityFactRevision(t, st, item.reference, item.revision)
	}
}

func assertPaymentOrderForBackfill(t *testing.T, st *Store,
	liability string, minor int64, revision int,
) {
	t.Helper()
	var amount int64
	var accountRevision int
	var state, reference string
	err := st.QueryRow(t.Context(), `SELECT amount_minor, account_revision, state, reference
		FROM payments.payment_order WHERE liability_reference = $1`, liability).
		Scan(&amount, &accountRevision, &state, &reference)
	if err != nil || amount != minor || accountRevision != revision ||
		state != backfillTestOrderState || reference == "" {
		t.Fatalf("payment order for %s = amount=%d revision=%d state=%q ref=%q, %v",
			liability, amount, accountRevision, state, reference, err)
	}
}

func assertLiabilityFactRevision(t *testing.T, st *Store, liability string, revision int) {
	t.Helper()
	var got int
	err := st.QueryRow(t.Context(), `SELECT revision FROM payments.liability_fact
		WHERE liability_reference = $1`, liability).Scan(&got)
	if err != nil || got != revision {
		t.Fatalf("liability fact %s revision = %d, want %d, %v", liability, got, revision, err)
	}
}

func TestLiabilityBackfillFollowsLiveEventInEitherOrder(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"backfill first", "event first"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assertBackfillEventOrder(t, name == "backfill first")
		})
	}
}

func assertBackfillEventOrder(t *testing.T, backfillFirst bool) {
	t.Helper()
	ctx := t.Context()
	st, pack, c := newBackfillJobFixture(t)
	ledger := &backfillLedgerStub{liabilities: []OpenLiability{
		backfillOpenLiability(liabilityTestRef, liabilityTestAmount, 1),
	}}
	job := LiabilityBackfill{Store: st, Pack: pack, Clock: c, Ledger: ledger}
	receiver := NewLiabilityFactReceiver(st, pack, c)
	event := liabilityTestJSON(t, func(m map[string]any) {
		m[liabilityTestRevisionField] = 2
		m[liabilityTestOpenField] = map[string]any{liabilityTestComponent: backfillTestLaterAmount}
	})
	if backfillFirst {
		if err := job.Run(ctx); err != nil {
			t.Fatalf("backfill before event: %v", err)
		}
		if err := receiver.Receive(ctx, event); err != nil {
			t.Fatalf("event after backfill: %v", err)
		}
	} else {
		if err := receiver.Receive(ctx, event); err != nil {
			t.Fatalf("event before backfill: %v", err)
		}
		if err := job.Run(ctx); err != nil {
			t.Fatalf("backfill after event: %v", err)
		}
	}
	assertLiveEventWins(t, st)
}

func assertLiveEventWins(t *testing.T, st *Store) {
	t.Helper()
	ctx := t.Context()
	var factAmount string
	var factRevision int
	err := st.QueryRow(ctx, `SELECT open_by_component->>'TAXLB', revision
		FROM payments.liability_fact WHERE liability_reference = $1`, liabilityTestRef).
		Scan(&factAmount, &factRevision)
	if err != nil || factAmount != backfillTestLaterAmount || factRevision != 2 {
		t.Fatalf("fact after event = %q/%d, %v", factAmount, factRevision, err)
	}
	var orderAmount int64
	var orderRevision int
	err = st.QueryRow(ctx, `SELECT amount_minor, account_revision FROM payments.payment_order
		WHERE liability_reference = $1`, liabilityTestRef).Scan(&orderAmount, &orderRevision)
	if err != nil || orderAmount != 90000 || orderRevision != 2 {
		t.Fatalf("order after event = %d/%d, %v", orderAmount, orderRevision, err)
	}
}

func TestLiabilityBackfillRejectsUnavailableInput(t *testing.T) {
	t.Parallel()
	at, err := time.Parse(time.RFC3339, backfillTestAt)
	if err != nil {
		t.Fatal(err)
	}
	c := clock.NewFixedClock(at)
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	st := &Store{}
	ledger := &backfillLedgerStub{}
	cases := []struct {
		name string
		job  LiabilityBackfill
	}{
		{"missing store", LiabilityBackfill{Pack: pack, Clock: c, Ledger: ledger}},
		{"missing pack", LiabilityBackfill{Store: st, Clock: c, Ledger: ledger}},
		{"missing clock", LiabilityBackfill{Store: st, Pack: pack, Ledger: ledger}},
		{"missing ledger", LiabilityBackfill{Store: st, Pack: pack, Clock: c}},
	}
	for _, tc := range cases {
		if err := tc.job.Run(t.Context()); !errors.Is(err, domain.ErrUnavailable) {
			t.Fatalf("%s error = %v, want unavailable", tc.name, err)
		}
		if err := tc.job.RunDaily(t.Context(), "daily-run"); !errors.Is(err, domain.ErrUnavailable) {
			t.Fatalf("%s daily error = %v, want unavailable", tc.name, err)
		}
	}
}

func TestLiabilityBackfillStopsOnLedgerError(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, pack, c := newBackfillJobFixture(t)
	ledger := &backfillLedgerStub{err: errors.New("ledger unreadable")}
	job := LiabilityBackfill{Store: st, Pack: pack, Clock: c, Ledger: ledger}
	if err := job.Run(ctx); !errors.Is(err, ledger.err) {
		t.Fatalf("ledger error = %v", err)
	}
	var state string
	var failed int64
	err := st.QueryRow(ctx, `SELECT state, failed FROM payments.job_run
		WHERE kind = $1 ORDER BY id DESC LIMIT 1`, JobLiabilityBackfill).Scan(&state, &failed)
	if err != nil || state != jobStateStopped || failed != 1 {
		t.Fatalf("failed backfill run = %s/%d, %v", state, failed, err)
	}
}

func TestLiabilityBackfillRejectsMalformedLiability(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, pack, c := newBackfillJobFixture(t)
	ledger := &backfillLedgerStub{liabilities: []OpenLiability{
		backfillOpenLiability(backfillTestRefOne, "not-money", 1),
	}}
	job := LiabilityBackfill{Store: st, Pack: pack, Clock: c, Ledger: ledger}
	if err := job.Run(ctx); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("malformed liability error = %v, want malformed payload", err)
	}
	assertBackfillCounts(t, st, 0, 0, 0)
}
