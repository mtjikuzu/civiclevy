package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func handoffJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestHandoffValidatesEveryEntry(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../api/testdata/handoff/liability_handoff_requested.json")
	if err != nil {
		t.Fatal(err)
	}
	const invalidPeriod = "period_invalid"
	f := acctest.New(t)
	for _, tc := range []struct {
		change func(*LiabilityHandoffRequested)
		want   string
	}{
		{func(r *LiabilityHandoffRequested) { r.Entries[1].Amount = "-0.10" }, ""},
		{func(r *LiabilityHandoffRequested) { r.Entries[1].Amount = "-1.230" }, "amount_scale_invalid"},
		{func(r *LiabilityHandoffRequested) { r.Entries[0].Currency = "other" }, "currency_not_ledger_currency"},
		{func(r *LiabilityHandoffRequested) { r.TaxType = "other" }, "tax_type_unknown"},
		{func(r *LiabilityHandoffRequested) { r.PeriodStart = "2027-02-30" }, invalidPeriod},
		{func(r *LiabilityHandoffRequested) { r.PeriodEnd = "2026-12-31" }, invalidPeriod},
		{func(r *LiabilityHandoffRequested) { r.PeriodEnd = r.PeriodStart }, invalidPeriod},
	} {
		r, err := ReadLiabilityHandoffRequested(raw)
		if err != nil {
			t.Fatal(err)
		}
		tc.change(&r)
		if got := r.refusalReason(f.Pack); got != tc.want {
			t.Errorf("reason = %q, want %q for %+v", got, tc.want, r)
		}
	}
}

func TestMalformedHandoffEntriesFailBeforePackValidation(t *testing.T) {
	t.Parallel()
	f := acctest.New(t)
	for _, field := range []string{"kind", "amount", "business_reference", "reverses"} {
		payload := f.Handoff("RET", 1)
		payload["entries"].([]acctest.Payload)[0][field] = "bad"
		if _, err := ReadLiabilityHandoffRequested(handoffJSON(t, payload)); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("invalid %s: %v", field, err)
		}
	}
}

func TestReverseMustNamePostOnSameReturnVersion(t *testing.T) {
	t.Parallel()
	f := acctest.New(t)
	request := f.Handoff("RET", 100)
	entry := request["entries"].([]acctest.Payload)[0]
	entry["kind"], entry["business_reference"] = "reverse", "RET/v1/reverse/1"
	for _, ref := range []string{"", "bad", "RET/v1/reverse/2", "RET/v2/post/1", "OTHER/v1/post/1"} {
		entry["reverses"] = ref
		_, err := (HandoffIntake{}).Apply(t.Context(), nil, handoffJSON(t, request), nil)
		if err == nil || err.Error() != "malformed-payload" {
			t.Errorf("reverses %q: got %v", ref, err)
		}
	}
}

// Supply the journal header only. Intake never posts entries.
func stubHandoffJournal(ctx context.Context, tx pgx.Tx, r LiabilityHandoffRequested) (int64, error) {
	j, err := (journalRequest{Actor: "worker"}).insertJournal(ctx, tx, r.FiledAt, r.FiledAt.Format("2006-01"), "test")
	return j.ID, err
}

func TestHandoffRefusalDoesNotReserveReference(t *testing.T) {
	t.Parallel()
	f := acctest.New(t)
	st := accountStore(t)
	ctx := t.Context()
	intake := HandoffIntake{Pack: f.Pack, Clock: f.Clock}
	payload := f.Handoff("RET", 1234)
	entry := payload["entries"].([]acctest.Payload)[0]
	const amount = "amount"
	entry[amount] = "12.340"
	receive := func(want string) HandoffResult {
		t.Helper()
		raw := handoffJSON(t, payload)
		var got HandoffResult
		err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			got, err = intake.Apply(ctx, tx, raw, stubHandoffJournal)
			return err
		})
		if err != nil || got.Refusal != want {
			t.Fatalf("intake = %+v, %v, want reason %q", got, err, want)
		}
		return got
	}
	receive("amount_scale_invalid")
	// A failed handler must leave the instruction available to retry.
	entry[amount] = "12.34"
	raw := handoffJSON(t, payload)
	failure := errors.New("handler failed")
	err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := intake.Apply(ctx, tx, raw, func(context.Context, pgx.Tx, LiabilityHandoffRequested) (int64, error) {
			return 0, failure
		})
		return err
	})
	if !errors.Is(err, failure) {
		t.Fatalf("handler failure = %v", err)
	}
	first := receive("")
	if first.JournalID == 0 || first.Replayed || !first.AppliedAt.Equal(f.Clock.Now()) {
		t.Fatalf("first = %+v", first)
	}
	payload["refund_verify_hold"] = true
	receive("handoff_reference_conflict")
	payload["refund_verify_hold"] = false
	if got := receive(""); !got.Replayed || got.JournalID != first.JournalID || !got.AppliedAt.Equal(first.AppliedAt) {
		t.Fatalf("replay = %+v", got)
	}
	var ok bool
	err = st.QueryRow(ctx, `SELECT (SELECT count(*) FROM instruction) = 1
		AND (SELECT count(*) FROM ledger_journal) = 1
		AND (SELECT array_agg(reason ORDER BY id) FROM instruction_refusal
		     WHERE source=$1 AND message=$2 AND reference='HO-RET') =
		     ARRAY['amount_scale_invalid','handoff_reference_conflict']`, testFiling, handoffMessage).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("applied instruction and refusal log = %v, %v", ok, err)
	}
}

func TestHandoffDigestPreservesExtensionsAndEntryOrder(t *testing.T) {
	t.Parallel()
	digest := func(raw string) string {
		t.Helper()
		got, err := instructionDigest([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	original := digest(`{"entries":[1,2],"extra":9007199254740992}`)
	if original != digest(`{ "extra": 9007199254740992, "entries": [1, 2] }`) {
		t.Fatal("JSON formatting changed identity")
	}
	if original == digest(`{"entries":[2,1],"extra":9007199254740992}`) ||
		original == digest(`{"entries":[1,2],"extra":9007199254740993}`) {
		t.Fatal("digest lost entry order or numeric precision")
	}
}

func TestConcurrentHandoffRetriesApplyOnce(t *testing.T) {
	t.Parallel()
	f := acctest.New(t)
	st := accountStore(t)
	intake := HandoffIntake{Pack: f.Pack, Clock: f.Clock}
	raw := handoffJSON(t, f.Handoff("RET", 0))
	var wg sync.WaitGroup
	var results [2]HandoffResult
	for i := range results {
		wg.Go(func() {
			err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
				var err error
				results[i], err = intake.Apply(ctx, tx, raw, stubHandoffJournal)
				return err
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	a, b := results[0], results[1]
	if a.JournalID == 0 || a.JournalID != b.JournalID || a.Replayed == b.Replayed {
		t.Fatalf("concurrent results = %+v", results)
	}
}

func TestUnknownHandoffVersionDeadLettersWithoutRefusal(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.NewAdmin(t)
	f := acctest.New(t)
	intake := HandoffIntake{Pack: f.Pack, Clock: f.Clock}
	event := delivery.Event{
		ID: "future", SpecVersion: "1.0", Source: testFiling, Type: "io.civiclevy.filing.liability_handoff_requested",
		Subject: "RET", Revision: 1, Sequence: 1, Time: f.Clock.Now(),
		Data: json.RawMessage(`{"schema_id":"LiabilityHandoffRequested","schema_version":2}`),
	}
	_, err := st.Exec(ctx, `INSERT INTO filing.outbox
		(event_id,specversion,source,event_type,subject,revision,sequence,event_time,data,envelope)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, event.ID, event.SpecVersion, event.Source,
		event.Type, event.Subject, event.Revision, event.Sequence, event.Time, event.Data, event)
	if err != nil {
		t.Fatal(err)
	}
	registry := delivery.NewRegistry()
	err = registry.Register(delivery.Destination{
		ID: "accounting", Grant: auth.Principal{Fields: []string{"*"}},
		Subscriptions: []delivery.Subscription{{Source: "filing", EventType: event.Type}},
		EventSender: delivery.EventSenderFunc(func(ctx context.Context, _ string, e delivery.Event) error {
			return st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
				_, err := intake.Apply(ctx, tx, e.Data, nil)
				return err
			})
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	source := delivery.Source{
		Name: "filing", CloudEventsSource: testFiling,
		Tables: delivery.TableNames{Outbox: "filing.outbox", Deliveries: "filing.event_delivery",
			Attempts: "filing.event_delivery_attempt", DeadLetters: "filing.event_dead_letter"},
		Decode: func(raw []byte) (delivery.Event, error) {
			var e delivery.Event
			err := json.Unmarshal(raw, &e)
			return e, err
		},
	}
	d := delivery.NewDispatcher(st, f.Clock, delivery.Config{MaxAttempts: 1}, registry, delivery.WithSource(source))
	if result, err := d.DispatchDue(ctx); err != nil || result.DeadLettered != 1 {
		t.Fatalf("dispatch = %+v, %v", result, err)
	}
	var ok bool
	err = st.QueryRow(ctx, `SELECT last_error = 'unknown-version'
		AND NOT EXISTS (SELECT FROM accounting.instruction_refusal)
		AND NOT EXISTS (SELECT FROM accounting.outbox)
		FROM filing.event_dead_letter WHERE event_id=$1`, event.ID).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("unknown-version without refusal = %v, %v", ok, err)
	}
}
