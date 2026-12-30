package payments

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	offsetMaker        = "maker"
	offsetChecker      = "checker"
	offsetResidual     = "500.00"
	offsetOutstanding  = "2000.00"
	offsetSecondAgency = "sample_agency"
)

type agencyOffsetFixture struct {
	*refundApprovalRuntime
	agency *AgencyClaimService
	claim  RefundClaim
}

func newAgencyOffsetFixture(t *testing.T) agencyOffsetFixture {
	t.Helper()
	rt := newRefundApprovalRuntime(t, offsetResidual, false)
	rt.pack.Payments.Refunds.AgencyOffsets.Enabled = true
	svc := NewAgencyClaimService(AgencyClaimDeps{Store: rt.store, Pack: rt.pack, Clock: rt.clock})
	c := rt.reserve(t, rt.open(t, payoutOwner(), offsetResidual))
	rt.recommend(t, refundOfficer(offsetMaker), c.Reference, refundRecommendationWhy)
	c = rt.decide(t, refundApprover(offsetChecker), c.Reference,
		RefundDecisionRequest{Decision: RefundDecisionApprove, Rationale: refundApprovalReason})
	return agencyOffsetFixture{rt, svc, c}
}

func (f agencyOffsetFixture) activate(t *testing.T, agency, amount string) AgencyClaim {
	t.Helper()
	request := validAgencyClaimRequest()
	request.TaxpayerReference = f.claim.TaxpayerReference
	request.Agency, request.AmountOutstanding = agency, amount
	c, err := f.agency.Create(t.Context(), refundOfficer(offsetMaker), "create", request)
	if err != nil {
		t.Fatal(err)
	}
	active, err := f.agency.Decide(t.Context(), refundApprover(offsetChecker), "confirm", c.Reference,
		AgencyClaimDecisionRequest{Decision: AgencyClaimDecisionApprove})
	if err != nil {
		t.Fatal(err)
	}
	return active
}

func (f agencyOffsetFixture) ready(t *testing.T, state string, want []string) {
	t.Helper()
	e := answerTestEvent(RefundReadyAction, "ready", fmt.Sprintf(
		`{"schema_id":"RefundReady","schema_version":1,"refund_reference":%q,"set_offs":[],"net_residual":%q,"voucher_number":%q}`,
		f.claim.Reference, f.claim.Amount, readyVoucher))
	e.Subject = f.claim.Reference
	if err := f.consumer.Consume(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	got := f.readClaim(t, payoutOwner(), e.Subject)
	if got.State != state || got.NetResidual != f.claim.Amount {
		t.Fatalf("ready claim = %+v", got)
	}
	var refs []string
	err := f.store.QueryRow(t.Context(), `SELECT array_agg(data->>'agency_claim_reference' ORDER BY sequence)
		FROM payments.outbox WHERE subject=$1 AND event_type=$2`, e.Subject,
		paymentcontractType(paymentcontract.RefundAgencyOffsetAction)).Scan(&refs)
	if err != nil || !slices.Equal(refs, want) {
		t.Fatalf("instructions = %v, want %v, %v", refs, want, err)
	}
}

func (f agencyOffsetFixture) applied(payable string, lines ...AgencyOffset) delivery.Event {
	raw, _ := json.Marshal(lines)
	e := answerTestEvent(accountingcontract.ActionRefundOffsetApplied, fmt.Sprintf("offset-%d", len(lines)), fmt.Sprintf(
		`{"schema_id":"RefundOffsetApplied","schema_version":1,"refund_reference":%q,"offsets":%s,"payable":%q}`,
		f.claim.Reference, raw, payable))
	e.Subject = f.claim.Reference
	return e
}

func (f agencyOffsetFixture) assertSettled(t *testing.T, want []AgencyOffset) {
	t.Helper()
	c := f.readClaim(t, payoutOwner(), f.claim.Reference)
	if c.State != RefundClaimStateSettledBySetOff || c.NetResidual != "0.00" {
		t.Fatalf("settled claim = %+v", c)
	}
	var notice RefundSetOffNotified
	err := f.store.QueryRow(t.Context(), `SELECT data FROM payments.outbox WHERE subject=$1 AND event_type=$2`,
		c.Reference, RefundSetOffNotifiedType).Scan(&notice)
	if err != nil || !slices.Equal(notice.AgencyOffsets, want) || notice.NetResidual != c.NetResidual || notice.SetOffs == nil {
		t.Fatalf("notice = %+v, %v", notice, err)
	}
}

func TestAgencyOffsetCapsAtResidualAndReplayDebitsOnce(t *testing.T) {
	t.Parallel()
	f := newAgencyOffsetFixture(t)
	c := f.activate(t, agencyClaimTestAgency, offsetOutstanding)
	f.ready(t, RefundClaimStateOffsetting, []string{c.Reference})
	line := AgencyOffset{AgencyCode: c.Agency, AgencyClaimReference: c.Reference, Amount: offsetResidual}
	if err := f.consumer.Consume(t.Context(), f.applied("1.00", line)); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("unbalanced payable = %v", err)
	}
	event := f.applied("0.00", line)
	for range 2 {
		if err := f.consumer.Consume(t.Context(), event); err != nil {
			t.Fatal(err)
		}
	}
	line.Basis = c.Basis
	f.assertSettled(t, []AgencyOffset{line})
	got, err := f.agency.Get(t.Context(), refundOfficer("reader"), "read", c.Reference)
	if err != nil || got.AmountOutstanding != "1500.00" || got.State != AgencyClaimStateActive || got.Revision != c.Revision+1 {
		t.Fatalf("partial deduction = %+v, %v", got, err)
	}
	var count int
	err = f.store.QueryRow(t.Context(), `SELECT count(*) FROM payments.agency_offset o
		JOIN payments.instruction i ON i.id=o.instruction_id
		WHERE o.refund_reference=$1 AND o.applied_at IS NOT NULL AND i.state='answered'`, f.claim.Reference).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("applied offsets = %d, %v", count, err)
	}
}

func TestAgencyOffsetDisabledLeavesResidualIntact(t *testing.T) {
	t.Parallel()
	f := newAgencyOffsetFixture(t)
	f.activate(t, agencyClaimTestAgency, offsetOutstanding)
	f.pack.Payments.Refunds.AgencyOffsets.Enabled = false
	f.ready(t, RefundClaimStateAwaitingFunding, nil)
}

func TestAgencyOffsetsWaitForCumulativeAnswerInPackOrder(t *testing.T) {
	t.Parallel()
	f := newAgencyOffsetFixture(t)
	second := f.activate(t, offsetSecondAgency, offsetOutstanding)
	first := f.activate(t, agencyClaimTestAgency, agencyClaimTestAmount)
	f.ready(t, RefundClaimStateOffsetting, []string{first.Reference, second.Reference})
	f.assertPendingWithdrawalBlocked(t, first)
	one := AgencyOffset{AgencyCode: first.Agency, AgencyClaimReference: first.Reference, Amount: first.AmountOutstanding}
	two := AgencyOffset{AgencyCode: second.Agency, AgencyClaimReference: second.Reference, Amount: "375.00"}
	for range 2 {
		if err := f.consumer.Consume(t.Context(), f.applied(two.Amount, one)); err != nil {
			t.Fatal(err)
		}
	}
	interim := f.readClaim(t, payoutOwner(), f.claim.Reference)
	if interim.State != RefundClaimStateOffsetting || interim.NetResidual != two.Amount {
		t.Fatalf("interim = %+v", interim)
	}
	var notified bool
	err := f.store.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM payments.outbox WHERE event_type=$1)`,
		RefundSetOffNotifiedType).Scan(&notified)
	if err != nil || notified {
		t.Fatalf("premature notice = %v, %v", notified, err)
	}
	if err := f.consumer.Consume(t.Context(), f.applied("0.00", one, two)); err != nil {
		t.Fatal(err)
	}
	one.Basis, two.Basis = first.Basis, second.Basis
	f.assertSettled(t, []AgencyOffset{one, two})
}

func (f agencyOffsetFixture) assertPendingWithdrawalBlocked(t *testing.T, c AgencyClaim) {
	t.Helper()
	req := AgencyClaimDecisionRequest{Decision: AgencyClaimDecisionWithdraw}
	if _, err := f.agency.Decide(t.Context(), refundOfficer(offsetMaker), "request", c.Reference, req); err != nil {
		t.Fatal(err)
	}
	if _, err := f.agency.Decide(t.Context(), refundApprover(offsetChecker), "withdraw", c.Reference, req); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("withdrawal during offset = %v", err)
	}
}

func TestAgencyOffsetCanCollectRemainingBalanceOnLaterRefund(t *testing.T) {
	t.Parallel()
	f := newAgencyOffsetFixture(t)
	c := f.activate(t, agencyClaimTestAgency, "1000.00")
	key := c.Reference
	for range 2 {
		f.ready(t, RefundClaimStateOffsetting, []string{key})
		line := AgencyOffset{AgencyCode: c.Agency, AgencyClaimReference: key, Amount: offsetResidual}
		if err := f.consumer.Consume(t.Context(), f.applied("0.00", line)); err != nil {
			t.Fatal(err)
		}
		line.AgencyClaimReference, line.Basis = c.Reference, c.Basis
		f.assertSettled(t, []AgencyOffset{line})
		if key == c.Reference {
			f.pack.Payments.Risk.AutomaticBand = offsetResidual
			f.claim = f.reserve(t, f.open(t, payoutOwner(), offsetResidual))
			if f.claim.State != refundApproved || !f.claim.ApprovedBySystem {
				t.Fatalf("second refund approval = %+v", f.claim)
			}
			key += ":" + f.claim.Reference
		}
	}
	got, err := f.agency.Get(t.Context(), refundOfficer("reader"), "read", c.Reference)
	if err != nil || got.State != AgencyClaimStateSatisfied || got.Revision != c.Revision+2 {
		t.Fatalf("second deduction = %+v, %v", got, err)
	}
}
