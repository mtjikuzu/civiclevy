package accounting

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const settlementEventType = "io.civiclevy.accounting.liability_settlement_changed"

func TestFirstHandoffPublishesSettlementOnceAcrossReplays(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	payload := f.Handoff("FIRST", 120000)
	payload["due_date"] = "2026-02-24"
	first := f.post(t, payload)
	want, err := os.ReadFile("../../api/testdata/balances/liability_settlement_changed.json")
	if err != nil {
		t.Fatal(err)
	}
	var matches bool
	var event settlementEvent
	err = f.store.QueryRow(t.Context(), `SELECT envelope, data=$1::jsonb AND event_time=j.recorded_at
		AND envelope=jsonb_build_object('id',event_id,'type',event_type,'specversion','1.0',
		  'source','urn:civiclevy:accounting','subject',data->>'liability_reference',
		  'sequence',sequence,'revision',1,'time',envelope->>'time','data',data)
		AND (envelope->>'time')::timestamptz=event_time AND subject=data->>'liability_reference'
		AND revision=1 AND source='urn:civiclevy:accounting'
		FROM accounting.outbox CROSS JOIN ledger_journal j WHERE j.id=$2 AND event_type=$3`,
		want, first.JournalID, settlementEventType).Scan(&event, &matches)
	if err != nil || !matches || event.Data.Schema() != domain.VersionOne("LiabilitySettlementChanged") {
		t.Fatalf("settlement and journal match = %t, %v", matches, err)
	}
	if retry := f.post(t, payload); !retry.Replayed || retry.JournalID != first.JournalID {
		t.Fatalf("handoff replay = %+v", retry)
	}
	payload["handoff_reference"] = "SECOND-DELIVERY"
	if retry := f.post(t, payload); retry.JournalID != first.JournalID {
		t.Fatalf("entry replay = %+v", retry)
	}
	checkSettlementAmounts(t, f.store, "1200.00")
}

func checkSettlementAmounts(t *testing.T, st *Store, want ...string) {
	t.Helper()
	var got []string
	err := st.QueryRow(t.Context(), `SELECT array_agg(data->'open_by_component'->>'TAXLB' ORDER BY id)
		FROM accounting.outbox WHERE event_type=$1`, settlementEventType).Scan(&got)
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("settlement amounts = %v, %v, want %v", got, err, want)
	}
}

func TestNilLiabilityPublishesVoidWithZeroPrincipal(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	invalid := f.Handoff("BAD-DATE", 0)
	invalid["statutory_due_date"] = "2026-02-30"
	if _, err := f.apply(t, invalid); err == nil || !strings.Contains(err.Error(), "record liability due dates") {
		t.Fatalf("invalid initial due date = %v", err)
	}
	f.post(t, f.Handoff("NIL", 0))
	f.post(t, f.Handoff("UNCHANGED", 0))
	checkSettlementAmounts(t, f.store, "0.00")
	var matches bool
	err := f.store.QueryRow(t.Context(), `SELECT data->>'settlement'='void' AND o.revision=a.revision
		AND (data->>'revision')::int=a.revision FROM accounting.outbox o
		JOIN taxpayer_account a ON a.account_reference=data->>'account_reference'
		WHERE event_type=$1`, settlementEventType).Scan(&matches)
	if err != nil || !matches {
		t.Fatalf("void settlement at account revision = %t, %v", matches, err)
	}
}

// Exercise the two entries of an amendment at the journal boundary. The
// handler that translates a superseding handoff is a separate movement.
func TestAmendmentPublishesOnlyFinalSettlement(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t, testAssessmentReversal)
	ctx := t.Context()
	const original, amendedAmount = "1200.00", "900.00"
	first := f.entry("original")
	first.Parts[0].Amount = settlementMoney(t, f, original)
	j, err := f.post(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	reversal := f.entry("reverse")
	reversal.Kind = testAssessmentReversal
	reversal.ReversesEntryID = &j.EntryIDs[0]
	part := &reversal.Parts[0]
	part.Credit, part.Debit = part.Debit, postingTarget{}
	part.Amount = first.Parts[0].Amount
	replacement := f.entry("replacement")
	replacement.Parts[0].Amount = settlementMoney(t, f, amendedAmount)
	amended, err := f.post(ctx, reversal, replacement)
	if err != nil {
		t.Fatal(err)
	}
	checkSettlementAmounts(t, f.store, original, amendedAmount)

	// A replacement for the same amount has no net change to publish.
	reversal.BusinessReference, reversal.ReversesEntryID = "undo", &amended.EntryIDs[1]
	replacement.BusinessReference = "same"
	part.Amount = replacement.Parts[0].Amount
	if _, err := f.post(ctx, reversal, replacement); err != nil {
		t.Fatal(err)
	}
	checkSettlementAmounts(t, f.store, original, amendedAmount)
}

func settlementMoney(t *testing.T, f postingFixture, amount string) domain.Money {
	t.Helper()
	m, err := f.pack.Money(amount)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestAllocationReversalPublishesReopenedSettlement(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t, "allocation", "allocation_reversal")
	ctx := t.Context()
	if _, err := f.post(ctx, f.entry("return")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.post(ctx, f.payment()); err != nil {
		t.Fatal(err)
	}
	alloc := f.entry("allocation")
	alloc.Kind, alloc.Source = allocationKind, accountingSource
	alloc.Parts = []postingPart{{Amount: f.amount, TaxType: "vat", Component: "TAXLB",
		Debit:  postingTarget{AccountID: f.account.ID, CreditID: 7},
		Credit: postingTarget{AccountID: f.account.ID, LiabilityID: 42}}}
	if _, err := f.post(ctx, alloc); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Exec(ctx, `UPDATE liability SET settlement='settled', revision=revision+1 WHERE id=42`); err != nil {
		t.Fatal(err)
	}
	reopened, err := f.pack.Money("2.00")
	if err != nil {
		t.Fatal(err)
	}
	reversal := f.entry("reversal")
	reversal.Kind, reversal.Source = "allocation_reversal", accountingSource
	reversal.Parts = []postingPart{{Amount: reopened, TaxType: "vat", Component: "TAXLB",
		Debit:  postingTarget{AccountID: f.account.ID, LiabilityID: 42},
		Credit: postingTarget{AccountID: f.account.ID, CreditID: 7}}}
	err = f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE liability SET settlement='part_settled', revision=revision+1 WHERE id=42`); err != nil {
			return err
		}
		_, err := f.postJournal(ctx, tx, journalRequest{Actor: "worker", Correlation: "reversal", Entries: []postingEntry{reversal}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var matches bool
	err = f.store.QueryRow(ctx, `SELECT data->>'settlement'='part_settled'
		AND data->'open_by_component'->>'TAXLB'='2.00'
		AND (data->>'revision')::int=a.revision
		FROM accounting.outbox o
		JOIN taxpayer_account a ON a.account_reference=data->>'account_reference'
		WHERE o.event_type=$1 AND o.subject='LIAB-42' ORDER BY o.id DESC LIMIT 1`,
		settlementEventType).Scan(&matches)
	if err != nil || !matches {
		t.Fatalf("reopened settlement event = %t, %v", matches, err)
	}
}

func TestSettlementIncludesUnchangedComponentsAtLatestDueDate(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t, "interest")
	ctx := t.Context()
	if _, err := f.post(ctx, f.entry("original")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Exec(ctx, `INSERT INTO liability_due_date
		(liability_id, due_on, statutory_due_on, cause, recorded_at)
		VALUES (42,'2026-01-27','2026-01-25','extension',$1)`, f.clock.Now()); err != nil {
		t.Fatal(err)
	}
	interest := f.entry("charge")
	interest.Kind, interest.Source = "interest", testAccounting
	interest.Parts[0].Component = "INTRES"
	if _, err := f.post(ctx, interest); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err := f.store.QueryRow(ctx, `SELECT data->'open_by_component'='{"TAXLB":"12.34","INTRES":"12.34"}'::jsonb
		AND data->>'due_date'='2026-01-27' AND data->>'revision'='2'
		FROM accounting.outbox WHERE event_type=$1 AND revision=2`, settlementEventType).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("complete updated settlement = %t, %v", ok, err)
	}
}
