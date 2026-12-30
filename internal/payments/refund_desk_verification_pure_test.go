package payments

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const refundVerificationTestDigest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestRefundVerificationOutcomeValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		req        RefundVerificationOutcomeRequest
		pointer    string
		reason     string
		wantIssues int
	}{
		{"approve", RefundVerificationOutcomeRequest{Recommendation: " approve ", EvidenceSHA256: strings.ToUpper(refundVerificationTestDigest)}, "", "", 0},
		{"reduce", RefundVerificationOutcomeRequest{Recommendation: "reduce", EvidenceSHA256: refundVerificationTestDigest}, "", "", 0},
		{"reject", RefundVerificationOutcomeRequest{Recommendation: "reject", EvidenceSHA256: refundVerificationTestDigest, Rationale: " why "}, "", "", 0},
		{"unknown", RefundVerificationOutcomeRequest{Recommendation: "maybe", EvidenceSHA256: refundVerificationTestDigest}, refundVerificationRecommendationPointer, refundReasonRecommendationUnknown, 1},
		{"missing evidence", RefundVerificationOutcomeRequest{Recommendation: "approve"}, refundVerificationEvidencePointer, refundReasonVerificationEvidence, 1},
		{"malformed evidence", RefundVerificationOutcomeRequest{Recommendation: "approve", EvidenceSHA256: "bad"}, refundVerificationEvidencePointer, refundReasonVerificationEvidence, 1},
		{"both invalid", RefundVerificationOutcomeRequest{}, refundVerificationRecommendationPointer, refundReasonRecommendationUnknown, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := validateRefundVerificationOutcome(tc.req)
			if tc.wantIssues == 0 {
				if err != nil || got.recommendation != strings.TrimSpace(tc.req.Recommendation) ||
					got.evidenceSHA256 != refundVerificationTestDigest ||
					got.rationale != strings.TrimSpace(tc.req.Rationale) {
					t.Fatalf("validated = %+v, %v", got, err)
				}
				return
			}
			var validation *payoutValidationError
			if !errors.As(err, &validation) || len(validation.Issues) != tc.wantIssues ||
				validation.Issues[0].Pointer != tc.pointer || validation.Issues[0].Reason != tc.reason {
				t.Fatalf("validation = %#v, %v", validation, err)
			}
		})
	}
}

func TestRefundLaneOverrideValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		req        RefundLaneOverrideRequest
		pointer    string
		reason     string
		wantIssues int
	}{
		{"amber", RefundLaneOverrideRequest{Lane: " AMBER ", Rationale: " evidence reviewed "}, "", "", 0},
		{"green", RefundLaneOverrideRequest{Lane: "green", Rationale: "verified"}, "", "", 0},
		{"red", RefundLaneOverrideRequest{Lane: "red", Rationale: "kept"}, "", "", 0},
		{"invalid lane", RefundLaneOverrideRequest{Lane: "blue", Rationale: "why"}, refundLanePointer, refundReasonLaneInvalid, 1},
		{"blank lane", RefundLaneOverrideRequest{Lane: " ", Rationale: "why"}, refundLanePointer, refundReasonLaneInvalid, 1},
		{"blank rationale", RefundLaneOverrideRequest{Lane: "amber", Rationale: " "}, refundRationalePointer, refundReasonRationaleRequired, 1},
		{"both invalid", RefundLaneOverrideRequest{}, refundLanePointer, refundReasonLaneInvalid, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lane, rationale, err := validateRefundLaneOverride(tc.req)
			if tc.wantIssues == 0 {
				if err != nil || lane != strings.ToLower(strings.TrimSpace(tc.req.Lane)) ||
					rationale != strings.TrimSpace(tc.req.Rationale) {
					t.Fatalf("validated = %q %q %v", lane, rationale, err)
				}
				return
			}
			var validation *payoutValidationError
			if !errors.As(err, &validation) || len(validation.Issues) != tc.wantIssues ||
				validation.Issues[0].Pointer != tc.pointer || validation.Issues[0].Reason != tc.reason {
				t.Fatalf("validation = %#v, %v", validation, err)
			}
		})
	}
}

func TestRefundLaneOrderAndStateChecks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		current, target string
		want            bool
	}{
		{"red", "amber", true},
		{"red", "green", true},
		{"amber", "green", true},
		{"amber", "amber", false},
		{"green", "amber", false},
		{"red", "red", false},
		{"unknown", "green", false},
		{"amber", "unknown", false},
	} {
		if got := refundLaneLower(tc.current, tc.target); got != tc.want {
			t.Errorf("lower(%q, %q) = %t, want %t", tc.current, tc.target, got, tc.want)
		}
	}
	for _, lane := range []string{"green", "amber", "red", "unknown"} {
		want := map[string]int{"green": 0, "amber": 1, "red": 2}[lane]
		if lane == "unknown" {
			want = -1
		}
		if got := refundLaneRank(lane); got != want {
			t.Errorf("rank(%q) = %d, want %d", lane, got, want)
		}
	}
	if err := checkRefundVerificationState(RefundClaim{State: refundVerifying},
		RefundRiskScore{Lane: "amber"}); err != nil {
		t.Fatalf("amber verifying = %v", err)
	}
	if err := checkRefundVerificationState(RefundClaim{State: refundVerifying},
		RefundRiskScore{Lane: "red"}); err != nil {
		t.Fatalf("red verifying = %v", err)
	}
	for _, tc := range []struct {
		claim RefundClaim
		lane  string
	}{
		{RefundClaim{State: refundReserved}, "amber"},
		{RefundClaim{State: refundVerifying}, "green"},
	} {
		if err := checkRefundVerificationState(tc.claim, RefundRiskScore{Lane: tc.lane}); conflictReason(err) != domain.ReasonInvalidState {
			t.Fatalf("verification state %+v / %s = %v", tc.claim, tc.lane, err)
		}
	}
	if err := checkRefundLaneState(RefundClaim{State: refundVerifying}); err != nil {
		t.Fatalf("verifying lane override = %v", err)
	}
	if err := checkRefundLaneState(RefundClaim{State: refundPendingApproval}); conflictReason(err) != domain.ReasonInvalidState {
		t.Fatalf("pending lane override = %v", err)
	}
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.FixedZone("x", 3600))
	at := now.Add(time.Hour)
	override := storedRefundLaneOverride{
		ClaimReference: "RFC-1", FromLane: "red", ToLane: "amber", Score: 75,
		Rationale: "why", RequestedBy: "officer-1", ConfirmedBy: "officer-2",
		State: RefundLaneOverrideConfirmed, RequestedAt: now, ConfirmedAt: &at,
	}
	view := override.view()
	if view.RequestedAt.Location() != time.UTC || view.ConfirmedAt == nil ||
		view.ConfirmedAt.Location() != time.UTC || view.Score != 75 {
		t.Fatalf("view = %+v", view)
	}
}
