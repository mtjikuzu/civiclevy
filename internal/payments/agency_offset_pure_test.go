package payments

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestAllocateAgencyOffsets(t *testing.T) {
	t.Parallel()
	first := agencyAllocation{claim: "one", minor: 500}
	second := agencyAllocation{claim: "two", minor: 800}
	claims := []agencyAllocation{first, second}
	for _, tc := range []struct {
		residual int64
		want     []agencyAllocation
	}{
		{0, nil},
		{500, []agencyAllocation{first}},
		{501, []agencyAllocation{first, {claim: second.claim, minor: 1}}},
		{2000, claims},
	} {
		if got := allocateAgencyOffsets(claims, tc.residual); !slices.Equal(got, tc.want) {
			t.Errorf("residual %d: got %+v", tc.residual, got)
		}
	}
	if _, err := first.instruction(RefundClaim{}); err == nil {
		t.Fatal("sent instruction without a currency")
	}
}

func TestDecodeAgencyOffsetReply(t *testing.T) {
	t.Parallel()
	const body = `{"schema_id":"RefundOffsetApplied","schema_version":1,"refund_reference":"RFC-1","payable":"0.00","offsets":[{"agency_code":"a","agency_claim_reference":"A","amount":"10.00"}]}`
	for _, tc := range []struct {
		name, raw string
		want      error
	}{
		{"valid", body, nil},
		{"malformed", "{", domain.ErrMalformedPayload},
		{"version", strings.Replace(body, "version\":1", "version\":2", 1), domain.ErrUnknownVersion},
		{"subject", strings.Replace(body, readyReference, "other", 1), domain.ErrMalformedPayload},
		{"missing payable", strings.Replace(body, "0.00", " ", 1), domain.ErrMalformedPayload},
		{"missing offsets", strings.Replace(body, "offsets", "other", 1), domain.ErrMalformedPayload},
	} {
		e := answerTestEvent(accountingcontract.ActionRefundOffsetApplied, answerEventOne, tc.raw)
		e.Subject = readyReference
		a, keep, err := decodeInstructionAnswer(e)
		if !errors.Is(err, tc.want) || keep != (tc.want == nil) {
			t.Errorf("%s: %+v, %v", tc.name, a, err)
		}
	}
}

func TestReconcileAgencyOffsetsChecksEachInstruction(t *testing.T) {
	t.Parallel()
	pack := refundReadPack(t)
	minor := int64(12500)
	c := RefundClaim{State: RefundClaimStateOffsetting, Currency: pack.Currency, fractionalDigits: pack.FractionalDigits, residualMinor: &minor}
	line := agencyAllocation{key: "one", claim: "original", agency: agencyClaimTestAgency, basis: agencyClaimTestBasis, minor: 10000}
	plan := []agencyAllocation{line}
	valid := AgencyOffset{AgencyClaimReference: line.key, AgencyCode: line.agency, Amount: "100", Basis: "untrusted"}
	answer := InstructionAnswer{Offsets: []AgencyOffset{valid}, NetResidual: "25"}
	got, notice, err := reconcileAgencyOffsets(pack, c, plan, answer)
	if err != nil || got.State != RefundClaimStateAwaitingFunding || got.NetResidual != "25.00" ||
		len(notice) != 1 || notice[0].Basis != line.basis || notice[0].AgencyClaimReference != line.claim {
		t.Fatalf("reconciled = %+v, %+v, %v", got, notice, err)
	}
	if _, _, err := reconcileAgencyOffsets(nil, c, plan, answer); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("missing pack = %v", err)
	}
	for _, tc := range []struct {
		name   string
		change func(*InstructionAnswer)
	}{
		{"wrong agency", func(a *InstructionAnswer) { a.Offsets[0].AgencyCode = offsetSecondAgency }},
		{"wrong reference", func(a *InstructionAnswer) { a.Offsets[0].AgencyClaimReference = "other" }},
		{"wrong amount", func(a *InstructionAnswer) { a.Offsets[0].Amount = "99.99" }},
		{"duplicate", func(a *InstructionAnswer) { a.Offsets = append(a.Offsets, valid) }},
		{"malformed payable", func(a *InstructionAnswer) { a.NetResidual = "bad" }},
	} {
		a := InstructionAnswer{Offsets: []AgencyOffset{valid}, NetResidual: answer.NetResidual}
		tc.change(&a)
		if _, _, err := reconcileAgencyOffsets(pack, c, plan, a); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

func TestAgencyOffsetStorageErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := refundClaims{pack: agencyTestPack(t, true)}
	failure := errors.New("offset store unavailable")
	tx := riskFailTx{queryErr: failure, queryRowErr: failure, execErr: failure}
	c := RefundClaim{State: RefundClaimStateAwaitingFunding}
	a := InstructionAnswer{Offsets: []AgencyOffset{{}}}
	line := agencyAllocation{}
	_, loadErr := loadAgencyOffsets(ctx, tx, readyReference)
	for name, err := range map[string]error{
		"active claims": s.startAgencyOffsets(ctx, tx, &c),
		"lock refund":   s.answerAgencyOffset(ctx, tx, a),
		"read plan":     loadErr,
		"insert":        insertAgencyOffset(ctx, tx, readyReference, 1, line),
		"instruction":   s.applyAgencyOffset(ctx, tx, a, line, historyInstant),
		"agency claim":  s.reduceAgencyClaim(ctx, tx, line, historyInstant, answerEventOne),
		"tax breakdown": s.saveAgencyOffsets(ctx, tx, a, c, c, nil),
	} {
		if !errors.Is(err, failure) {
			t.Errorf("%s = %v", name, err)
		}
	}
	if err := markAgencyOffset(ctx, riskFailTx{}, 1, historyInstant); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("missing offset = %v", err)
	}
	if err := s.answerAgencyOffset(ctx, tx, InstructionAnswer{Outcome: InstructionStateRefused}); err != nil {
		t.Fatalf("refusal = %v", err)
	}
	if err := s.answerAgencyOffset(ctx, tx, InstructionAnswer{}); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("missing breakdown = %v", err)
	}
	if err := s.answerAgencyOffset(ctx, riskFailTx{queryRowErr: domain.ErrNotFound}, a); err != nil {
		t.Fatalf("unrelated answer = %v", err)
	}
}
