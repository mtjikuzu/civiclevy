package accounting

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestPostJournalPublishesOneBalancePerAccountInReferenceOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newPostingFixture(t)
	if _, err := f.post(ctx, f.payment()); err != nil {
		t.Fatal(err)
	}
	other := f.openSecondAccount(t)
	assessment := f.entry("return")
	assessment.Parts = append(assessment.Parts, assessment.Parts[0])
	assessment.Parts[0].Debit = postingTarget{AccountID: other, LiabilityID: 43}
	payment := f.payment()
	payment.BusinessReference = "next-payment"
	j, err := f.post(ctx, assessment, payment)
	if err != nil {
		t.Fatal(err)
	}
	events := f.balanceEvents(t, j)
	if len(events) != 2 || events[0].Sequence >= events[1].Sequence {
		t.Fatalf("expected two events in account order, got %+v", events)
	}
	raw, err := os.ReadFile("../../api/testdata/balances/account_balance_changed.json")
	if err != nil {
		t.Fatal(err)
	}
	var want AccountBalanceChanged
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if events[0].Data != want {
		t.Errorf("first balance = %+v, want %+v", events[0].Data, want)
	}
	want.AccountReference, want.RegistrationReference, want.TaxpayerReference = "ACC-2", "reg-2", "tp-2"
	want.Revision, want.Credit, want.AvailableCredit, want.Cause = 1, "0.00", "0.00", testAssessment
	if events[1].Data != want {
		t.Errorf("second balance = %+v, want %+v", events[1].Data, want)
	}
}

func (f postingFixture) balanceEvents(t *testing.T, j postedJournal) []balanceEvent {
	t.Helper()
	rows, err := f.store.Query(t.Context(), `SELECT envelope FROM accounting.outbox
		WHERE subject = envelope->>'subject' AND revision = (envelope->>'revision')::int
		  AND sequence = (envelope->>'sequence')::int AND data = envelope->'data'
		  AND event_type = 'io.civiclevy.accounting.account_balance_changed'
		  AND data->>'journal_reference' = $1 ORDER BY id`, j.Reference)
	if err != nil {
		t.Fatal(err)
	}
	events, err := pgx.CollectRows(rows, pgx.RowTo[balanceEvent])
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.Data.Schema() != domain.VersionOne("AccountBalanceChanged") || event.ID == "" || event.SpecVersion != "1.0" || event.Source != testAccounting ||
			event.Type != "io.civiclevy.accounting.account_balance_changed" || !event.Time.Equal(j.RecordedAt) ||
			event.Subject != event.Data.AccountReference || event.Revision != event.Data.Revision {
			t.Errorf("invalid balance envelope %+v", event)
		}
	}
	return events
}

func TestPostJournalOutboxFailureRollsBackPosting(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `RESET ROLE;
			ALTER TABLE accounting.outbox ADD CONSTRAINT fail_balance CHECK (false);
			SET ROLE civiclevy_accounting_runtime`); err != nil {
			return err
		}
		_, err := f.postJournal(ctx, tx, journalRequest{Actor: "worker", Entries: []postingEntry{f.payment()}})
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "fail_balance") {
		t.Fatalf("outbox failure returned %v", err)
	}
	f.checkEmpty(t)
}
