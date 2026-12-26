package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type chargeFixture struct {
	postingFixture
	request ChargeRequest
}

func newChargeFixture(t *testing.T) chargeFixture {
	t.Helper()
	f := newPostingFixture(t)
	s, err := NewService(func(kind string) bool {
		_, err := f.pack.ResolvePostingRule(countrypack.PostingKey{Kind: kind}, f.pack.ValidFrom)
		return err == nil
	}, ChargeHandlers(f.pack, f.clock)...)
	if err != nil {
		t.Fatal(err)
	}
	f.service = s
	req := ChargeRequest{
		LiabilityReference: "LIAB-42", Component: "INTRES",
		CoversFrom: "2026-01-01", CoversTo: "2026-01-31",
		Basis: chargeMoney(t, f.pack, 100000), Due: chargeMoney(t, f.pack, 8000),
	}
	return chargeFixture{f, req}
}

func chargeMoney(t *testing.T, p *countrypack.Pack, minor int64) domain.Money {
	t.Helper()
	m, err := domain.NewMoney(p.Currency, p.FractionalDigits, minor)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (f chargeFixture) apply(ctx context.Context) (int64, error) {
	var id int64
	err := f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = f.service.PostCharge(ctx, tx, f.request)
		return err
	})
	return id, err
}

func (f chargeFixture) postCharge(t *testing.T, due int64) int64 {
	t.Helper()
	f.request.Due = chargeMoney(t, f.pack, due)
	id, err := f.apply(t.Context())
	if err != nil || id == 0 {
		t.Fatalf("post charge through %s with due %d = %d, %v", f.request.CoversTo, due, id, err)
	}
	return id
}

func TestChargePostsOnlyRemainderAndReversesExcess(t *testing.T) {
	t.Parallel()
	f := newChargeFixture(t)
	for _, tc := range []struct {
		name, component, kind string
		due, remainder        int64
	}{
		{"increase", "INTRES", "interest", 10000, 2000},
		{"recalculation", "LPPEN", "late_payment_penalty_reversal", 6000, -2000},
		{"filing", "LFPEN", "late_filing_penalty", 10000, 2000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := f
			g.request.Component = tc.component
			g.request.CoversTo = "2026-01-30"
			first := g.postCharge(t, 8000)
			g.request.CoversTo, g.request.Capped = f.request.CoversTo, true
			id := g.postCharge(t, tc.due)
			var ok bool
			err := f.store.QueryRow(t.Context(), `SELECT c.basis_minor=100000 AND c.due_minor=$2
				AND c.posted_minor=$3 AND c.capped AND c.covers_from='2026-01-01'
				AND c.covers_to='2026-01-31' AND e.effective_on=c.covers_to AND e.kind=$4
				AND e.source='urn:civiclevy:accounting' AND j.posting_period='2026-02'
				AND CASE WHEN c.posted_minor<0 THEN e.reverses_entry_id=$5 ELSE e.reverses_entry_id IS NULL END
				AND (SELECT count(*) FROM charge WHERE liability_id=c.liability_id AND component=c.component)=2
				AND l.amount_minor=2000 AND l.component=$6 AND l.liability_id=42
				AND (l.side='debit')=(c.posted_minor>0)
				FROM charge c JOIN ledger_entry e ON e.id=c.entry_id
				JOIN ledger_journal j ON j.id=e.journal_id JOIN ledger_line l ON l.entry_id=e.id
				WHERE c.entry_id=$1 AND l.account_id=$7`, id, tc.due, tc.remainder, tc.kind, first, tc.component, f.account.ID).Scan(&ok)
			if err != nil || !ok {
				t.Fatalf("remainder evidence and lines = %v, %v", ok, err)
			}
			checkLiabilityProjection(t, f.store)
		})
	}
}

func TestConcurrentChargeAndReplayPostOnce(t *testing.T) {
	t.Parallel()
	f := newChargeFixture(t)
	ctx := t.Context()
	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := f.apply(ctx)
			results <- err
		}()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if id, err := f.apply(ctx); id != 0 || err != nil {
		t.Fatalf("replay = %d, %v", id, err)
	}
	var ok bool
	err := f.store.QueryRow(ctx, `SELECT (SELECT count(*) FROM ledger_entry)=1
		AND (SELECT count(*) FROM charge)=1 AND (SELECT count(*) FROM ledger_journal)=1
		AND (SELECT count(*) FROM account_chain)=1
		AND (SELECT count(*)=3 AND count(*) FILTER (WHERE event_type=$1)=1
			AND count(*) FILTER (WHERE event_type='io.civiclevy.accounting.charge_posted')=1
			AND count(*) FILTER (WHERE event_type='io.civiclevy.accounting.account_balance_changed')=1
			FROM accounting.outbox)`, settlementEventType).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("single charge, balance and settlement change = %v, %v", ok, err)
	}
}

func TestChargeRestatementsPublishSignedAmounts(t *testing.T) {
	t.Parallel()
	f := newChargeFixture(t)
	ctx := t.Context()
	f.postCharge(t, 8000)
	f.request.Capped = true
	id := f.postCharge(t, 6000)
	var event accountingEvent[ChargePosted]
	err := f.store.QueryRow(ctx, `SELECT o.envelope FROM accounting.outbox o
		JOIN ledger_entry e ON e.id=$1 JOIN ledger_journal j ON j.id=e.journal_id
		WHERE o.event_type='io.civiclevy.accounting.charge_posted'
		AND o.subject=$2 AND o.revision=2 AND o.event_time=j.recorded_at
		AND o.data=o.envelope->'data' AND o.event_id=o.envelope->>'id'`, id, f.request.LiabilityReference).Scan(&event)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../api/testdata/charges/charge_posted.json")
	if err != nil {
		t.Fatal(err)
	}
	var want ChargePosted
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if event.Data != want || event.Subject != want.LiabilityReference || event.Source != testAccounting ||
		event.SpecVersion != "1.0" || !event.Time.Equal(f.clock.Now()) || event.Sequence <= 0 {
		t.Fatalf("charge event = %+v, want %+v", event, want)
	}
	// Reduce again, restore the original amount, and repeat the first correction.
	for _, due := range []int64{0, 8000, 6000} {
		f.postCharge(t, due)
	}
	var valid bool
	err = f.store.QueryRow(ctx, `SELECT array_agg(posted_minor ORDER BY entry_id)=ARRAY[8000,-2000,-6000,8000,-2000]::bigint[]
		AND (SELECT count(*)=10 AND count(*) FILTER (WHERE event_type='io.civiclevy.accounting.charge_posted')=5
			AND array_agg(data->'open_by_component'->>'INTRES' ORDER BY revision) FILTER (WHERE event_type=$2)
			    = ARRAY['80.00','60.00','0.00','80.00','60.00']
			FROM accounting.outbox WHERE subject=$1) FROM charge`, want.LiabilityReference, settlementEventType).Scan(&valid)
	if err != nil || !valid {
		t.Fatalf("signed charge history = %v, %v", valid, err)
	}
}

func TestChargeRefusalsLeaveNoPosting(t *testing.T) {
	t.Parallel()
	f := newChargeFixture(t)
	ctx := t.Context()
	if err := f.service.DispatchMovement(ctx, MovementInstruction{Kind: "interest", Source: testAccounting}); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("missing charge request = %v", err)
	}
	for _, tc := range []struct {
		change func(*ChargeRequest)
		want   error
	}{
		{func(r *ChargeRequest) { r.Component = "TAXLB" }, ErrKindUnknown},
		{func(r *ChargeRequest) { r.LiabilityReference = "missing" }, domain.ErrNotFound},
		{func(r *ChargeRequest) { r.CoversFrom = "2026-02-01" }, domain.ErrMalformedPayload},
		{func(r *ChargeRequest) { r.Basis = domain.Money{} }, ErrCurrencyNotLedgerCurrency},
		{func(r *ChargeRequest) { r.Due = domain.Money{} }, ErrCurrencyNotLedgerCurrency},
		{func(r *ChargeRequest) { r.Due = chargeMoney(t, f.pack, -1) }, domain.ErrMalformedPayload},
	} {
		g := f
		tc.change(&g.request)
		if _, err := g.apply(ctx); !errors.Is(err, tc.want) {
			t.Errorf("charge %+v = %v, want %v", g.request, err, tc.want)
		}
	}
	f.request.RunID = 99
	_, err := f.apply(ctx)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
		t.Fatalf("missing job run = %v", err)
	}
	var empty bool
	err = f.store.QueryRow(ctx, `SELECT NOT EXISTS (SELECT FROM ledger_entry)
		AND NOT EXISTS (SELECT FROM accounting.outbox) AND NOT EXISTS (SELECT FROM liability_balance)`).Scan(&empty)
	if err != nil || !empty {
		t.Fatalf("rolled back journal, events and projection = %v, %v", empty, err)
	}
}
