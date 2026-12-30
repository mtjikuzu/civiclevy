package payments

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	setOffClaimReference  = "RFC-SETOFF"
	setOffFactDay         = "2027-01-10"
	setOffAmount          = "105.00"
	setOffDefaultWatchDay = "2027-01-16"
)

func planSetOffRefs() []string {
	refs := make([]string, 10)
	for index := range refs {
		refs[index] = "LIA-S" + strconv.Itoa(index+1)
	}
	return refs
}

func planSetOffDueDates() []string {
	return []string{"2027-01-01", "2027-02-01", "2027-03-01", "2027-04-01", "2027-05-01",
		"2027-06-01", "2027-07-01", "2027-08-01", "2027-09-01", "2027-10-01"}
}

func newSetOffPlanFixture(t *testing.T) watchFixture {
	t.Helper()
	f := newWatchFixture(t)
	svc := NewPayoutAccountService(PayoutAccountDeps{
		Store: f.store, Pack: f.pack, Clock: clock.NewFixedClock(watchDay(t, watchBaseDay)),
		Registry: payoutRegistry(), StepUp: payoutTestStepUp{valid: payoutTestCode},
	})
	payout := createPayoutTestAccount(t, svc)
	_, err := f.store.Exec(t.Context(), `INSERT INTO payments.refund_claim
		(reference, taxpayer, account_reference, tax_type, payout_account_reference,
		 amount_minor, currency, fractional_digits, intake, state, requested_by,
		 created_at, pack_version)
		VALUES ($1, $2, $3, 'vat', $4, 250000, $5, $6, 'claim', 'submitted',
		 'principal-owner', $7, $8)`,
		setOffClaimReference, watchTaxpayer, watchAccount, payout.Reference,
		f.pack.Currency, f.pack.FractionalDigits, watchDay(t, watchBaseDay), f.pack.Edition)
	if err != nil {
		t.Fatalf("insert set-off claim: %v", err)
	}
	refs := planSetOffRefs()
	f.seedPlan(t, planSetOffDueDates(), refs)
	claim := RefundClaim{
		Reference: setOffClaimReference, Currency: f.pack.Currency,
		fractionalDigits: f.pack.FractionalDigits,
		SetOffs: []paymentcontract.LiabilityAmount{
			{LiabilityReference: refs[9], Amount: setOffAmount},
			{LiabilityReference: refs[8], Amount: setOffAmount},
			{LiabilityReference: refs[7], Amount: "52.50"},
		},
	}
	err = f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return recordRefundSetOffs(ctx, tx, claim, []int64{10500, 10500, 5250})
	})
	if err != nil {
		t.Fatalf("record set-offs: %v", err)
	}
	at := watchDay(t, setOffFactDay)
	f.seedFact(t, refs[7], planSetOffDueDates()[7], liabilitySettlementPartSettled, 1, at)
	f.seedFact(t, refs[8], planSetOffDueDates()[8], liabilitySettlementSettled, 1, at)
	f.seedFact(t, refs[9], planSetOffDueDates()[9], liabilitySettlementSettled, 1, at)
	return f
}

func readPlanReduced(t *testing.T, f watchFixture) PlanReduced {
	t.Helper()
	var raw []byte
	err := f.store.QueryRow(t.Context(), `SELECT data FROM payments.outbox
		WHERE event_type = $1 AND subject = $2`, PlanReducedType, watchPlanRef).Scan(&raw)
	if err != nil {
		t.Fatalf("read plan reduced event: %v", err)
	}
	var notice PlanReduced
	if err := json.Unmarshal(raw, &notice); err != nil {
		t.Fatalf("decode plan reduced: %v", err)
	}
	return notice
}

func assertOnePlanReducedNotice(t *testing.T, f watchFixture, notice PlanReduced) {
	t.Helper()
	if got := watchCount(t, f.store, PlanReducedType); got != 1 {
		t.Fatalf("plan reduced notices = %d, want 1", got)
	}
	if notice.PayloadSchema.SchemaID != SchemaPlanReduced || notice.PayloadSchema.SchemaVersion != 1 ||
		notice.Reference != watchPlanRef || notice.AccountReference != watchAccount ||
		notice.TaxpayerReference != watchTaxpayer || notice.Currency != f.pack.Currency ||
		notice.LastDueDay != "2027-08-01" || len(notice.SettledInstalments) != 2 ||
		notice.SettledInstalments[0] != 9 || notice.SettledInstalments[1] != 10 ||
		len(notice.Instalments) != 8 {
		t.Fatalf("plan reduced notice = %+v", notice)
	}
	for index, item := range notice.Instalments {
		if item.Number != index+1 || item.State != planInstalmentOpen ||
			item.Capital != "100.00" || item.Interest != "5.00" {
			t.Fatalf("reduced instalment %d = %+v", index, item)
		}
	}
}

func assertPlanInstalmentSettledOn(t *testing.T, f watchFixture, number int, want string) {
	t.Helper()
	var settledOn string
	err := f.store.QueryRow(t.Context(), `SELECT COALESCE(settled_on::text, '')
		FROM payments.plan_instalment WHERE plan_reference = $1 AND number = $2`,
		watchPlanRef, number).Scan(&settledOn)
	if err != nil || settledOn != want {
		t.Fatalf("instalment %d settled_on = %q, want %q, err %v", number, settledOn, want, err)
	}
}

func TestPlanTailSetOffPublishesReducedNoticeAndMarksSettled(t *testing.T) {
	t.Parallel()
	f := newSetOffPlanFixture(t)
	assertOnePlanReducedNotice(t, f, readPlanReduced(t, f))
	assertPlanInstalmentSettledOn(t, f, 9, setOffFactDay)
	assertPlanInstalmentSettledOn(t, f, 10, setOffFactDay)
	f.seedFact(t, planSetOffRefs()[9], planSetOffDueDates()[9], liabilitySettlementSettled, 1,
		watchDay(t, setOffFactDay))
	if got := watchCount(t, f.store, PlanReducedType); got != 1 {
		t.Fatalf("plan reduced notices after replay = %d, want 1", got)
	}
}

func TestPlanReducedBySetOffStillDefaultsLikeAnyPlan(t *testing.T) {
	t.Parallel()
	f := newSetOffPlanFixture(t)
	assertOnePlanReducedNotice(t, f, readPlanReduced(t, f))
	runWatch(t, f, setOffDefaultWatchDay, "plan-reduced-default")
	state, revision := watchPlanState(t, f.store)
	if state != PlanStateInGrace || revision != 2 {
		t.Fatalf("reduced plan after missed instalment = %s rev %d, want in_grace rev 2", state, revision)
	}
	if got := watchCount(t, f.store, PlanInGraceType); got != 1 {
		t.Fatalf("plan default warnings = %d, want 1", got)
	}
	assertWatchWarning(t, f.store)
}
