package accounting

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/disputecontract"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestDisputedPrincipalBalanceAndAllocation(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	postHoldAssessment(t, f, "DISPUTED", 5_000_000)
	holds := Holds{Store: f.store, Pack: f.Pack, Clock: f.Clock}
	_, err := holds.Place(t.Context(), HoldPlacement{Source: holdAuditSource, Reference: "D-1", Kind: holdDisputeKind,
		Account: f.firstAccountReference(t), Liability: timelineLiability, Amount: holdMoney(t, f.Pack, 3_500_000), EffectiveFrom: f.Clock.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if run := processRecalculation(t, f); run.Processed != 1 || run.Failed != 0 {
		t.Fatalf("dispute recalculation: %+v", run)
	}
	t.Run("balance shows the disputed slice separately", func(t *testing.T) {
		lookup := func(context.Context, string, domain.PrincipalID) (domain.PrincipalID, []AccountMandate, error) {
			return "owner", nil, nil
		}
		h := NewAccountHandler(f.store, f.Pack, f.Clock, lookup, projectedOffice)
		actor := auth.Principal{ID: "owner", Roles: []auth.Role{auth.RoleApplicant}}
		var b ConsolidatedBalance
		getLedgerResource(t, h, actor, "/api/v1/taxpayers/"+f.Taxpayer+"/account-balance", http.StatusOK, &b)
		if b.CollectableArrears != "15000.00" || b.DisputedAmount != "35000.00" || b.Balance != "50000.00" {
			t.Fatalf("dispute balance = %v", b)
		}
	})
	if err := f.pay(t, "ORDINARY", 2_000_000); err != nil {
		t.Fatal(err)
	}
	var spent, available int64
	err = f.store.QueryRow(t.Context(), "SELECT spent_minor,available_minor FROM credit_balance").Scan(&spent, &available)
	if err != nil || spent != 1_500_000 || available != 500_000 {
		t.Errorf("spent %d, credit %d, %v", spent, available, err)
	}
	if sweep := runCreditSweep(t, f, CreditSweepRequest{}); len(sweep.Allocations) != 0 {
		t.Fatalf("sweep spent the remaining credit on disputed debt: %+v", sweep.Allocations)
	}
	if err := f.payEarmarked(t, "DEPOSIT", 1_000_000, acctest.Payload{"liability_reference": timelineLiability}); err != nil {
		t.Fatal(err)
	}
	if got := openTaxMinor(t, f, liabilityIDAt(t, f)); got != 2_500_000 {
		t.Errorf("after deposit = %d", got)
	}
}

func TestDisputeReceiverAndHistoricalCutoffs(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	postHoldAssessment(t, f, "AUDIT", 5_000_000)
	placed := f.Clock.Now().Add(time.Hour)
	lifted := placed.Add(time.Hour)
	holds := Holds{Store: f.store, Pack: f.Pack, Clock: clock.NewFixedClock(placed)}
	const disputed = "35000.00"
	change := disputecontract.Change{HoldReference: "D-2", LiabilityReference: timelineLiability, Amount: disputed, EffectiveAt: f.Clock.Now()}
	const conflict = "instruction_reference_conflict"
	var refusal string
	publish := func(_ context.Context, _ pgx.Tx, _ string, _ time.Time, r InstructionRefused) error {
		refusal = r.Reason
		return nil
	}
	receive := func(action, want string) {
		t.Helper()
		refusal = ""
		payload := disputecontract.Payload{PayloadSchema: domain.VersionOne(disputecontract.Schema(action)), Change: change}
		err := holds.ReceiveDispute(t.Context(), holdAuditSource, "audit-test", action, change.LiabilityReference, handoffJSON(t, payload), publish)
		if err != nil || refusal != want {
			t.Fatalf("%s refusal = %q, %v", action, refusal, err)
		}
	}
	change.LiabilityReference = "unknown"
	receive(disputecontract.Placed, "liability_unknown")
	change.LiabilityReference = timelineLiability
	receive(disputecontract.Placed, "")
	receive(disputecontract.Placed, "")
	change.Amount = "1"
	receive(disputecontract.Lifted, conflict)
	change.Amount = disputed
	change.EffectiveAt = lifted
	receive(disputecontract.Placed, conflict)
	receive(disputecontract.Lifted, "")
	receive(disputecontract.Lifted, "")
	f.Clock = clock.NewFixedClock(placed)
	processRecalculation(t, f)
	q := RefundableBalanceQuery{Store: f.store, Pack: f.Pack}
	for at, want := range map[time.Time]string{placed.Add(-time.Hour): "0.00", placed: disputed, lifted: "0.00"} {
		b, err := q.RefundableBalance(t.Context(), f.Taxpayer, at)
		if err != nil || b.DisputedAmount != want {
			t.Fatalf("at %v, disputed %q, want %s, %v", at, b.DisputedAmount, want, err)
		}
	}
}

func TestDisputeReceiverChecksAuthorityAndVersion(t *testing.T) {
	t.Parallel()
	holds := Holds{Pack: acctest.New(t).Pack}
	const raw = `{"schema_id":"DisputeHoldPlaced","schema_version":1,"hold_reference":"D","liability_reference":"LIAB-1","amount":"2","effective_at":"2026-02-15T12:00:00Z"}`
	for _, tc := range []struct {
		source, action, body string
		want                 error
	}{
		{"other", disputecontract.Placed, raw, ErrSourceNotAuthorised},
		{holdAuditSource, "other", raw, ErrKindUnknown},
		{holdAuditSource, disputecontract.Placed, "{}", domain.ErrMalformedPayload},
		{holdAuditSource, disputecontract.Placed, strings.Replace(raw, `"schema_version":1`, `"schema_version":2`, 1), domain.ErrUnknownVersion},
		{holdAuditSource, disputecontract.Placed, strings.Replace(raw, timelineLiability, "other", 1), domain.ErrMalformedPayload},
		{holdAuditSource, disputecontract.Placed, strings.Replace(raw, `"2"`, `"0"`, 1), domain.ErrMalformedPayload},
	} {
		if err := holds.ReceiveDispute(t.Context(), tc.source, "id", tc.action, timelineLiability, []byte(tc.body), nil); !errors.Is(err, tc.want) {
			t.Errorf("input %s, got %v want %v", tc.body, err, tc.want)
		}
	}
}
