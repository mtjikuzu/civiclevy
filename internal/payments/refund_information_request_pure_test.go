package payments

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const informationTestEvidence = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestRefundInformationRequestValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		req      RefundInformationRequestInput
		wantDesc string
	}{
		{"trimmed", RefundInformationRequestInput{Description: "  Supply the bank statement.  "}, "Supply the bank statement."},
		{"blank", RefundInformationRequestInput{Description: "   "}, ""},
		{"missing", RefundInformationRequestInput{}, ""},
	} {
		got, err := validateRefundInformationRequestInput(tc.req)
		if tc.wantDesc == "" {
			assertPayoutRefusal(t, err, "validation", "/description", "description_required", "")
			continue
		}
		if err != nil || got != tc.wantDesc {
			t.Fatalf("%s: description = %q, %v; want %q", tc.name, got, err, tc.wantDesc)
		}
	}
	for _, tc := range []struct {
		name, raw, want string
		valid           bool
	}{
		{"lowercase", informationTestEvidence, informationTestEvidence, true},
		{"uppercase trimmed", "  " + strings.ToUpper(informationTestEvidence) + " ", informationTestEvidence, true},
		{"short", "0123", "0123", false},
		{"not hex", strings.Repeat("z", 64), strings.Repeat("z", 64), false},
		{"blank", " ", "", false},
	} {
		got, err := validateRefundInformationResponse(RefundInformationRequestResponse{EvidenceSHA256: tc.raw})
		if !tc.valid {
			assertPayoutRefusal(t, err, "validation", "/evidence_sha256", "evidence_required", "")
			continue
		}
		if err != nil || got != tc.want {
			t.Fatalf("%s: evidence = %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
}

func TestRefundInformationRequestViewStates(t *testing.T) {
	t.Parallel()
	requested := time.Date(2026, time.January, 5, 8, 0, 0, 0, time.UTC)
	responded := time.Date(2026, time.January, 10, 9, 0, 0, 0, time.UTC)
	open := refundInformationRequestView(storedRefundInformationRequest{
		ClaimReference: "RFC-1", Number: 1, Description: "Supply evidence.",
		RequestedAt: requested, RequestedBy: "officer",
	})
	if open.State != RefundInformationRequestStateOpen || open.RespondedAt != nil ||
		!open.RequestedAt.Equal(requested) || open.RequestedBy != "officer" {
		t.Fatalf("open view = %+v", open)
	}
	answered := refundInformationRequestView(storedRefundInformationRequest{
		ClaimReference: "RFC-1", Number: 1, Description: "Supply evidence.",
		RequestedAt: requested, RequestedBy: "officer", EvidenceSHA256: informationTestEvidence,
		RespondedAt: &responded, RespondedBy: "owner",
	})
	if answered.State != RefundInformationRequestStateResponded || answered.RespondedAt == nil ||
		!answered.RespondedAt.Equal(responded) || answered.RespondedBy != "owner" ||
		answered.EvidenceSHA256 != informationTestEvidence {
		t.Fatalf("responded view = %+v", answered)
	}
}

func TestRefundInformationRequestCloseInstantBounds(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.January, 5, 8, 0, 0, 0, time.UTC)
	pack, err := testpack.Default(staticClock{at: now})
	if err != nil {
		t.Fatal(err)
	}
	policy := RefundPolicy{LimitDays: 30, DayKind: RefundDayKindCalendar, InformationRequestDays: 15}
	closing := time.Date(2026, time.January, 19, 23, 59, 59, 999999999, time.UTC)
	for _, tc := range []struct {
		name      string
		pack      *countrypack.Pack
		policy    RefundPolicy
		responded time.Time
		want      time.Time
	}{
		{"during window", pack, policy, time.Date(2026, time.January, 10, 9, 0, 0, 0, time.UTC),
			time.Date(2026, time.January, 10, 9, 0, 0, 0, time.UTC)},
		{"at closing", pack, policy, closing, closing},
		{"after window", pack, policy, time.Date(2026, time.January, 20, 1, 0, 0, 0, time.UTC), closing},
	} {
		got, err := informationRequestCloseInstant(tc.pack, tc.policy, now, tc.responded)
		if err != nil || !got.Equal(tc.want) {
			t.Fatalf("%s: close instant = %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}
	badZone := *pack
	badZone.Timezone = "Invalid/Zone"
	for _, tc := range []struct {
		pack   *countrypack.Pack
		policy RefundPolicy
	}{
		{nil, policy}, {pack, RefundPolicy{LimitDays: 30, DayKind: RefundDayKindCalendar}},
		{&badZone, policy},
	} {
		if _, err := informationRequestCloseInstant(tc.pack, tc.policy, now, now); !errors.Is(err, domain.ErrUnavailable) {
			t.Fatalf("invalid close instant error = %v", err)
		}
	}
}

func TestRefundClaimOpenForInformationStates(t *testing.T) {
	t.Parallel()
	for _, state := range []string{refundSubmitted, refundVerifying, refundReserved} {
		if err := refundClaimOpenForInformation(RefundClaim{State: state}); err != nil {
			t.Fatalf("state %q refused: %v", state, err)
		}
	}
	err := refundClaimOpenForInformation(RefundClaim{State: refundRefused})
	if got := conflictReason(err); got != domain.ReasonInvalidState {
		t.Fatalf("refused claim conflict = %q, %v", got, err)
	}
}

func TestRefundInformationClosePauseRejectsUnconfiguredPack(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.January, 5, 8, 0, 0, 0, time.UTC)
	pack, err := testpack.Default(staticClock{at: now})
	if err != nil {
		t.Fatal(err)
	}
	row := storedRefundInformationRequest{RequestedAt: now}
	service := refundClaims{pack: pack}
	if err := service.closeInformationPause(t.Context(), nil, RefundClaim{TaxType: "paye"}, row, now); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("claim without refund policy error = %v", err)
	}
	badZone := *pack
	badZone.Timezone = "Invalid/Zone"
	service.pack = &badZone
	if err := service.closeInformationPause(t.Context(), nil, RefundClaim{TaxType: "vat"}, row, now); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("bad pack zone error = %v", err)
	}
}

func TestRefundInformationRequestUnavailableWithoutDependencies(t *testing.T) {
	t.Parallel()
	var empty refundClaims
	if _, err := empty.openInformationRequest(t.Context(), payoutOwner(), "RFC-1",
		RefundInformationRequestInput{Description: "Supply evidence."}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("open without dependencies = %v", err)
	}
	if _, err := empty.respondInformationRequest(t.Context(), payoutOwner(), "RFC-1", 1,
		RefundInformationRequestResponse{EvidenceSHA256: informationTestEvidence}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("respond without dependencies = %v", err)
	}
	now := time.Date(2026, time.January, 5, 8, 0, 0, 0, time.UTC)
	pack, err := testpack.Default(staticClock{at: now})
	if err != nil {
		t.Fatal(err)
	}
	ready := refundClaims{db: &Store{}, pack: pack, clock: staticClock{at: now},
		writer: audit.NewWriter(staticClock{at: now})}
	officer := auth.Principal{ID: "reviewer", Roles: []auth.Role{RoleRefundOfficer}}
	if _, err := ready.openInformationRequest(t.Context(), officer, " ", RefundInformationRequestInput{
		Description: "Supply evidence.",
	}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("blank claim reference = %v", err)
	}
	if _, err := ready.openInformationRequest(t.Context(), payoutOwner(), "RFC-1",
		RefundInformationRequestInput{Description: "Supply evidence."}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("open without officer = %v", err)
	}
	if _, err := ready.openInformationRequest(t.Context(), officer, "RFC-1",
		RefundInformationRequestInput{}); err == nil {
		t.Fatal("blank description accepted")
	}
	if _, err := ready.respondInformationRequest(t.Context(), payoutOwner(), "RFC-1", 1,
		RefundInformationRequestResponse{EvidenceSHA256: informationTestEvidence}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("respond without registry = %v", err)
	}
	withRegistry := ready
	withRegistry.registry = payoutRegistry()
	if _, err := withRegistry.respondInformationRequest(t.Context(), payoutOwner(), "RFC-1", 0,
		RefundInformationRequestResponse{EvidenceSHA256: informationTestEvidence}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("non-positive number = %v", err)
	}
	if _, err := withRegistry.respondInformationRequest(t.Context(), payoutOwner(), "RFC-1", 1,
		RefundInformationRequestResponse{}); err == nil {
		t.Fatal("blank evidence accepted")
	}
	withoutPauseReason := *pack
	withoutPauseReason.Payments.Refunds.PauseReasons = nil
	noReason := refundClaims{db: &Store{}, pack: &withoutPauseReason, clock: staticClock{at: now},
		writer: audit.NewWriter(staticClock{at: now})}
	if _, err := noReason.openInformationRequest(t.Context(), officer, "RFC-1",
		RefundInformationRequestInput{Description: "Supply evidence."}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("open without pack pause reason = %v", err)
	}
}
