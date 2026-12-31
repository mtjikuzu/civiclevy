package payments

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func refundSettlementClaim(residual int64) RefundClaim {
	return RefundClaim{
		Reference: "RFC-1", TaxpayerReference: "TP-1", Amount: "200.00",
		Currency: "example", fractionalDigits: 2, residualMinor: &residual,
	}
}

func TestBuildRefundSettledNotifiedReconcilesApprovedLines(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		input      refundSettlementNoticeInput
		wantPaid   string
		wantSetOff int
		wantAgency int
	}{
		{name: "no deductions", input: refundSettlementNoticeInput{
			claim: refundSettlementClaim(20000),
		}, wantPaid: "200.00"},
		{name: "tax set-off and interest", input: refundSettlementNoticeInput{
			claim: refundSettlementClaim(12000), interestMinor: 1500,
			setOffs: []paymentcontract.LiabilityAmount{
				{LiabilityReference: "LIA-1", Amount: "80.00"},
			},
		}, wantPaid: "135.00", wantSetOff: 1},
		{name: "agency offset behind tax set-off", input: refundSettlementNoticeInput{
			claim: refundSettlementClaim(10000), interestMinor: 250,
			setOffs: []paymentcontract.LiabilityAmount{
				{LiabilityReference: "LIA-1", Amount: "50.00"},
			},
			agencyOffsets: []AgencyOffset{{
				AgencyCode: "agency-1", AgencyClaimReference: "AC-1",
				Amount: "50.00", Basis: "basis-1",
			}},
		}, wantPaid: "102.50", wantSetOff: 1, wantAgency: 1},
	} {
		got, err := buildRefundSettledNotified(tc.input)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got.SchemaID != SchemaRefundSettledNotified || got.SchemaVersion != 1 ||
			got.ClaimReference != "RFC-1" || got.RefundReference != "RFC-1" ||
			got.TaxpayerReference != "TP-1" || got.ApprovedAmount != "200.00" ||
			got.AmountPaid != tc.wantPaid || got.SetOffs == nil ||
			len(got.SetOffs) != tc.wantSetOff || len(got.AgencyOffsets) != tc.wantAgency {
			t.Fatalf("%s: notice = %+v", tc.name, got)
		}
		approved, err := refundNoticeAmountMinor(got.ApprovedAmount, 2)
		if err != nil {
			t.Fatal(err)
		}
		paid, err := refundNoticeAmountMinor(got.AmountPaid, 2)
		if err != nil {
			t.Fatal(err)
		}
		interest, err := refundNoticeAmountMinor(got.Interest, 2)
		if err != nil {
			t.Fatal(err)
		}
		net := approved + interest - paid
		for _, line := range got.SetOffs {
			minor, err := refundNoticeAmountMinor(line.Amount, 2)
			if err != nil {
				t.Fatal(err)
			}
			net -= minor
		}
		for _, line := range got.AgencyOffsets {
			minor, err := refundNoticeAmountMinor(line.Amount, 2)
			if err != nil {
				t.Fatal(err)
			}
			net -= minor
		}
		if net != 0 {
			t.Fatalf("%s: lines leave %d minor unaccounted", tc.name, net)
		}
	}
}

func TestBuildRefundSettledNotifiedRejectsInconsistentLines(t *testing.T) {
	t.Parallel()
	valid := func() refundSettlementNoticeInput {
		return refundSettlementNoticeInput{
			claim: refundSettlementClaim(12000),
			setOffs: []paymentcontract.LiabilityAmount{
				{LiabilityReference: "LIA-1", Amount: "80.00"},
			},
		}
	}
	for _, tc := range []struct {
		name   string
		mutate func(*refundSettlementNoticeInput)
	}{
		{"missing claim", func(in *refundSettlementNoticeInput) { in.claim.Reference = "" }},
		{"missing taxpayer", func(in *refundSettlementNoticeInput) { in.claim.TaxpayerReference = "" }},
		{"missing currency", func(in *refundSettlementNoticeInput) { in.claim.Currency = "" }},
		{"negative scale", func(in *refundSettlementNoticeInput) { in.claim.fractionalDigits = -1 }},
		{"missing residual", func(in *refundSettlementNoticeInput) { in.claim.residualMinor = nil }},
		{"negative residual", func(in *refundSettlementNoticeInput) {
			zero := int64(-1)
			in.claim.residualMinor = &zero
		}},
		{"negative interest", func(in *refundSettlementNoticeInput) { in.interestMinor = -1 }},
		{"invalid approved amount", func(in *refundSettlementNoticeInput) { in.claim.Amount = "bad" }},
		{"zero approved amount", func(in *refundSettlementNoticeInput) { in.claim.Amount = "0.00" }},
		{"set-off missing reference", func(in *refundSettlementNoticeInput) { in.setOffs[0].LiabilityReference = " " }},
		{"set-off invalid amount", func(in *refundSettlementNoticeInput) { in.setOffs[0].Amount = "bad" }},
		{"set-off zero amount", func(in *refundSettlementNoticeInput) { in.setOffs[0].Amount = "0.00" }},
		{"set-off exceeds approved", func(in *refundSettlementNoticeInput) { in.setOffs[0].Amount = "200.01" }},
		{"residual mismatch", func(in *refundSettlementNoticeInput) {
			residual := int64(11999)
			in.claim.residualMinor = &residual
		}},
		{"agency missing code", func(in *refundSettlementNoticeInput) {
			in.agencyOffsets = []AgencyOffset{{AgencyClaimReference: "AC-1", Amount: "1.00", Basis: "b"}}
		}},
		{"agency missing claim", func(in *refundSettlementNoticeInput) {
			in.agencyOffsets = []AgencyOffset{{AgencyCode: "a", Amount: "1.00", Basis: "b"}}
		}},
		{"agency missing basis", func(in *refundSettlementNoticeInput) {
			in.agencyOffsets = []AgencyOffset{{AgencyCode: "a", AgencyClaimReference: "AC-1", Amount: "1.00"}}
		}},
		{"agency invalid amount", func(in *refundSettlementNoticeInput) {
			in.agencyOffsets = []AgencyOffset{{AgencyCode: "a", AgencyClaimReference: "AC-1", Amount: "bad", Basis: "b"}}
		}},
		{"agency exceeds remainder", func(in *refundSettlementNoticeInput) {
			in.agencyOffsets = []AgencyOffset{{AgencyCode: "a", AgencyClaimReference: "AC-1", Amount: "120.01", Basis: "b"}}
		}},
		{"interest overflows", func(in *refundSettlementNoticeInput) { in.interestMinor = int64(^uint64(0) >> 1) }},
	} {
		input := valid()
		tc.mutate(&input)
		if _, err := buildRefundSettledNotified(input); !errors.Is(err, domain.ErrUnavailable) {
			t.Errorf("%s: err = %v, want unavailable", tc.name, err)
		}
	}
}

func TestRefundSettledNotifiedIdentifiersAndSubject(t *testing.T) {
	t.Parallel()
	notice := RefundSettledNotified{ClaimReference: "RFC-1"}
	if notice.Subject() != "RFC-1" ||
		RefundSettledNotifiedAction != "refund_settled_notified" ||
		RefundSettledNotifiedType != "io.civiclevy.payments.refund_settled_notified" ||
		SchemaRefundSettledNotified != "RefundSettledNotified" {
		t.Fatalf("identifiers = %q %q %q", notice.Subject(),
			RefundSettledNotifiedType, SchemaRefundSettledNotified)
	}
}

func TestRefundSettlementNoticeStoreErrors(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("notice store failed")
	if _, err := refundNoticeMoney("", 2, 1); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("missing currency money = %v", err)
	}
	if _, err := refundNoticeMoney("example", -1, 1); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("invalid scale money = %v", err)
	}
	claim := refundSettlementClaim(12000)
	if _, err := refundSettlementNotice(context.Background(),
		riskFailTx{queryErr: sentinel}, claim); !errors.Is(err, sentinel) {
		t.Fatalf("set-off query error = %v", err)
	}
	if _, err := formatRefundSettlementAmounts(RefundClaim{Currency: ""}, 1, 1, 0); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("format error = %v", err)
	}
	if _, err := refundNoticeAmountMinor("", 2); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("blank amount = %v", err)
	}
	if err := publishRefundSettledNotified(context.Background(),
		riskFailTx{queryRowErr: sentinel}, claim, RefundSettledNotified{},
		time.Unix(1, 0)); !errors.Is(err, sentinel) {
		t.Fatalf("publish error = %v", err)
	}
}
