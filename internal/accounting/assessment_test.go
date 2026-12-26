package accounting

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

type assessmentFixture struct {
	acctest.Fixtures
	store   *Store
	service *Service
}

func newAssessmentFixture(t *testing.T) assessmentFixture {
	t.Helper()
	f := acctest.New(t)
	st := accountStore(t)
	if err := st.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := LoadChart(t.Context(), st, f.Pack.Accounting.Chart); err != nil {
		t.Fatal(err)
	}
	s, err := NewService(func(kind string) bool {
		_, err := f.Pack.ResolvePostingRule(countrypack.PostingKey{Kind: kind}, f.Pack.ValidFrom)
		return err == nil
	}, AssessmentHandler(f.Pack, f.Clock))
	if err != nil {
		t.Fatal(err)
	}
	return assessmentFixture{f, st, s}
}

func (f assessmentFixture) apply(t *testing.T, payload acctest.Payload) (HandoffResult, error) {
	t.Helper()
	intake := HandoffIntake{Pack: f.Pack, Clock: f.Clock}
	raw := handoffJSON(t, payload)
	var result HandoffResult
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = intake.Apply(ctx, tx, raw, f.service.PostAssessment)
		return err
	})
	return result, err
}

func (f assessmentFixture) post(t *testing.T, payload acctest.Payload) HandoffResult {
	t.Helper()
	result, err := f.apply(t, payload)
	if err != nil || result.Refusal != "" || result.JournalID == 0 {
		t.Fatalf("assessment = %+v, %v", result, err)
	}
	checkLiabilityProjection(t, f.store)
	return result
}

func checkLiabilityProjection(t *testing.T, st *Store) {
	t.Helper()
	var mismatches int
	err := st.QueryRow(t.Context(), `WITH totals AS (
		SELECT liability_id, component,
			sum(CASE WHEN side='debit' THEN amount_minor ELSE 0 END) AS debit,
			sum(CASE WHEN side='credit' THEN amount_minor ELSE 0 END) AS credit
		FROM ledger_line WHERE liability_id IS NOT NULL GROUP BY liability_id, component
	)
	SELECT count(*) FROM totals FULL JOIN liability_balance USING (liability_id, component)
	WHERE debit IS DISTINCT FROM debit_minor OR credit IS DISTINCT FROM credit_minor`).Scan(&mismatches)
	if err != nil || mismatches != 0 {
		t.Fatalf("liability components differing from journal = %d, %v", mismatches, err)
	}
}

func TestAssessmentOpensLiabilityOnDueDate(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	payload := f.Handoff("RET-1", 100000)
	payload["period_start"], payload["period_end"] = "2025-12-01", "2026-01-01"
	payload["due_date"] = "2026-01-25"
	payload["statutory_due_date"] = "2026-01-20"
	payload["lateness"] = acctest.Payload{"days_late": 22, "late_filings_in_lookback": 3, "nil": false, "deemed": true}
	first := f.post(t, payload)
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT l.settlement='open' AND l.origin='deemed'
		AND b.component='TAXLB' AND b.debit_minor=100000 AND b.credit_minor=0
		AND d.due_on=e.effective_on AND e.effective_on='2026-01-25' AND d.statutory_due_on='2026-01-20'
		AND d.recorded_at=j.recorded_at AND h.recorded_at=j.recorded_at
		AND h.next_state=l.settlement AND h.target_revision=l.revision AND l.revision=1
		AND a.return_reference='RET-1' AND a.version_no=1 AND a.amount_minor=100000
		AND a.filed_on='2026-02-16' AND a.first_filed_on=a.filed_on AND a.cause='first_posting'
		AND a.days_late=22 AND a.late_filings_in_lookback=3 AND a.deemed AND NOT a.nil
		FROM liability l JOIN liability_balance b ON b.liability_id=l.id
		JOIN liability_due_date d USING (liability_id) JOIN assessment a USING (liability_id)
		JOIN ledger_entry e ON e.id=a.entry_id JOIN ledger_journal j ON j.id=e.journal_id
		JOIN core.history_record h ON h.target=l.liability_reference
		WHERE j.id=$1`, first.JournalID).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("open tax, dates, history and filing facts = %v, %v", ok, err)
	}
	if got := f.post(t, payload); !got.Replayed || got.JournalID != first.JournalID {
		t.Fatalf("retry = %+v", got)
	}
	payload["handoff_reference"] = "ANOTHER-DELIVERY"
	if got := f.post(t, payload); got.JournalID != first.JournalID {
		t.Fatalf("business replay = %+v", got)
	}
	ledger, err := acctest.Load(t.Context(), f.store)
	if err != nil || ledger.Chart["1100"].Debit != 100000 || ledger.Chart["4100"].Credit != 100000 {
		t.Fatalf("assessment chart = %+v, %v", ledger.Chart, err)
	}
}

func TestZeroAssessmentKeepsNilEntryAndAccountNet(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.post(t, f.Handoff("TAX", 1234))
	zero := f.Handoff("ZERO", 0)
	zero["period_start"], zero["period_end"] = "2026-02-01", "2026-03-01"
	result := f.post(t, zero)
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT e.nil AND a.amount_minor=0 AND a.nil AND l.settlement='void'
		AND NOT EXISTS (SELECT FROM ledger_line WHERE entry_id=e.id)
		AND (SELECT sum(CASE side WHEN 'debit' THEN amount_minor ELSE -amount_minor END)
		     FROM ledger_line WHERE account_id=l.account_id)=1234
		FROM ledger_entry e JOIN assessment a ON a.entry_id=e.id
		JOIN liability l ON l.id=a.liability_id WHERE e.journal_id=$1`, result.JournalID).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("nil posting with unchanged taxpayer net = %v, %v", ok, err)
	}
}

func TestAssessmentProjectionAccumulatesByLiabilityAndComponent(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.post(t, f.Handoff("FIRST", 100))
	f.post(t, f.Handoff("NEXT", 55))
	other := f.Handoff("OTHER", 23)
	other["return_type"] = "other_return"
	f.post(t, other)
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT array_agg(debit_minor ORDER BY debit_minor)=ARRAY[23,155]::bigint[]
		AND (SELECT count(*) FROM liability_due_date)=2
		AND (SELECT count(*) FROM assessment)=3 FROM liability_balance`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("return type and period identity = %v, %v", ok, err)
	}
	err = f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "RESET ROLE; UPDATE liability_balance SET debit_minor=0")
		return err
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		t.Fatalf("projection decrease = %v", err)
	}
}

func TestAssessmentFailureLeavesNoLiabilityOrJournal(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	const firstFiled = "first_filed_on"
	payload := f.Handoff("RETRY", 100)
	// Fail the assessment evidence insert after the journal and lines.
	payload[firstFiled] = "2026-02-30"
	if _, err := f.apply(t, payload); err == nil {
		t.Fatal("invalid filing date accepted")
	}
	var empty bool
	err := f.store.QueryRow(t.Context(), `SELECT NOT EXISTS (SELECT FROM taxpayer_account)
		AND NOT EXISTS (SELECT FROM liability) AND NOT EXISTS (SELECT FROM ledger_journal)
		AND NOT EXISTS (SELECT FROM liability_balance) AND NOT EXISTS (SELECT FROM instruction)`).Scan(&empty)
	if err != nil || !empty {
		t.Fatalf("rollback = %t, %v", empty, err)
	}
	payload[firstFiled] = "2026-02-15"
	f.post(t, payload)
	payload["handoff_reference"] = "CHANGED"
	payload[firstFiled] = "2026-02-14"
	if _, err := f.apply(t, payload); !errors.Is(err, ErrBusinessReferenceConflict) {
		t.Fatalf("changed filing facts = %v", err)
	}
	payload[firstFiled] = "2026-02-15"
	payload["entries"].([]acctest.Payload)[0]["amount"] = "1.01"
	if _, err := f.apply(t, payload); !errors.Is(err, ErrBusinessReferenceConflict) {
		t.Fatalf("changed assessment = %v", err)
	}
}

func TestAssessmentExcludesNegativeAmountsAndReversals(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	if _, err := f.apply(t, f.Handoff("CREDIT", -1)); err == nil {
		t.Fatal("negative assessment posted")
	}
	payload := f.Handoff("REV", 1)
	e := payload["entries"].([]acctest.Payload)[0]
	e["kind"], e["business_reference"], e["reverses"] = "reverse", "REV/v1/reverse/1", "REV/v1/post/1"
	if _, err := f.apply(t, payload); !errors.Is(err, ErrKindUnknown) {
		t.Fatalf("reverse = %v", err)
	}
}

func TestLiabilityProjectionKeepsBothSidesAndComponents(t *testing.T) {
	t.Parallel()
	db := chainDB(t)
	writeChainJournal(t, db, "DEBIT", taxpayerLines)
	writeChainJournal(t, db, "CREDIT", `INSERT INTO ledger_line
		(entry_id,line_no,ledger_account,side,amount_minor,account_id,liability_id,component)
		VALUES ($1,1,'recv','debit',3,1,42,'INTRES'), ($1,2,'recv','credit',3,1,42,'TAXLB')`)
	var ok bool
	err := db.QueryRow(t.Context(), `SELECT debit_minor=4 AND credit_minor=3
		AND (SELECT debit_minor=3 AND credit_minor=0 FROM liability_balance WHERE component='INTRES')
		FROM liability_balance WHERE component='TAXLB'`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("debit and credit projection = %t, %v", ok, err)
	}
}
