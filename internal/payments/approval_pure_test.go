package payments

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/approval"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	approvalTestRefundKind = "refund_claim"
	approvalTestTarget     = "RC-1"
	approvalTestMaker      = "maker"
	approvalTestSnapshot   = "60000.00"
)

func approvalTestPack(t *testing.T) *countrypack.Pack {
	t.Helper()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	pack, err := testpack.Default(clock.NewFixedClock(now))
	if err != nil {
		t.Fatal(err)
	}
	return pack
}

func TestPinApprovalReviewPinsScheduleAndPackIdentity(t *testing.T) {
	t.Parallel()
	pack := approvalTestPack(t)
	pin, err := pinApprovalReview(pack, OpenReview{
		TargetKind: approvalTestRefundKind, TargetReference: approvalTestTarget,
		Maker: approvalTestMaker, Amount: approvalTestSnapshot,
	})
	if err != nil {
		t.Fatal(err)
	}
	if pin.Amount != approvalTestSnapshot || pin.Edition != pack.Edition ||
		pin.Checksum != pack.Checksum() || len(pin.Chain) != 2 ||
		pin.Chain[0].Role != RoleRefundApprover || pin.Chain[1].Role != "supervisor" {
		t.Fatalf("pinned schedule = %+v", pin)
	}
	raw, err := json.Marshal(pin)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := decodePinnedApproval(raw)
	if err != nil || decoded.Edition != pin.Edition || len(decoded.Chain) != len(pin.Chain) {
		t.Fatalf("decoded pin = %+v, %v", decoded, err)
	}
}

func TestPinApprovalReviewRejectsInvalidTarget(t *testing.T) {
	t.Parallel()
	pack := approvalTestPack(t)
	for name, target := range map[string]OpenReview{
		"unknown kind": {TargetKind: "unknown", TargetReference: approvalTestTarget,
			Maker: approvalTestMaker, Amount: approvalTestSnapshot},
		"blank reference": {TargetKind: approvalTestRefundKind, TargetReference: " ",
			Maker: approvalTestMaker, Amount: approvalTestSnapshot},
		"blank maker": {TargetKind: approvalTestRefundKind, TargetReference: approvalTestTarget,
			Maker: " ", Amount: approvalTestSnapshot},
		"blank amount": {TargetKind: approvalTestRefundKind, TargetReference: approvalTestTarget,
			Maker: approvalTestMaker, Amount: " "},
		"malformed amount": {TargetKind: approvalTestRefundKind, TargetReference: approvalTestTarget,
			Maker: approvalTestMaker, Amount: "not-money"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := pinApprovalReview(pack, target); err == nil {
				t.Fatalf("pinned invalid target %+v", target)
			}
		})
	}
	gapped := approvalTestPack(t)
	gapped.Payments.Approvals[approvalTestRefundKind] = countrypack.ApprovalSchedule{
		Bands: []countrypack.ApprovalBand{{
			From: "100.00", Chain: []approval.Level{{Role: RoleRefundApprover, Minimum: 1}},
		}},
	}
	if _, err := pinApprovalReview(gapped, OpenReview{
		TargetKind: approvalTestRefundKind, TargetReference: approvalTestTarget,
		Maker: approvalTestMaker, Amount: "1.00",
	}); err == nil {
		t.Fatal("routed an amount below the first band")
	}
}

func TestDecodePinnedApprovalRejectsIncompletePin(t *testing.T) {
	t.Parallel()
	for name, raw := range map[string]string{
		"malformed":        `{`,
		"missing chain":    `{"amount":"1.00","edition":"E","checksum":"C"}`,
		"missing amount":   `{"chain":[{"role":"refund_approver","minimum":1}],"edition":"E","checksum":"C"}`,
		"missing edition":  `{"chain":[{"role":"refund_approver","minimum":1}],"amount":"1.00","checksum":"C"}`,
		"missing checksum": `{"chain":[{"role":"refund_approver","minimum":1}],"amount":"1.00","edition":"E"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := decodePinnedApproval([]byte(raw)); err == nil {
				t.Fatalf("decoded invalid pin %s", raw)
			}
		})
	}
}

func TestPinnedScheduleSurvivesLaterPackChange(t *testing.T) {
	t.Parallel()
	pack := approvalTestPack(t)
	pin, err := pinApprovalReview(pack, OpenReview{
		TargetKind: approvalTestRefundKind, TargetReference: approvalTestTarget,
		Maker: approvalTestMaker, Amount: approvalTestSnapshot,
	})
	if err != nil {
		t.Fatal(err)
	}
	delete(pack.Payments.Approvals, approvalTestRefundKind)
	review := approval.Review{
		Maker: approvalTestMaker, Roles: pinnedRoles(pin.Chain),
		Schedule: approval.Schedule{Chain: pin.Chain},
	}
	progress, err := review.Evaluate([]approval.Vote{
		{Signer: "first", Role: pin.Chain[0].Role},
	})
	if err != nil || progress.Complete || progress.NextRole != "supervisor" {
		t.Fatalf("pinned progress = %+v, %v", progress, err)
	}
	progress, err = review.Evaluate([]approval.Vote{
		{Signer: "first", Role: pin.Chain[0].Role},
		{Signer: "second", Role: pin.Chain[1].Role},
	})
	if err != nil || !progress.Complete {
		t.Fatalf("completed pinned progress = %+v, %v", progress, err)
	}
	roles := pinnedRoles([]approval.Level{{Role: "a"}, {Role: "b"}, {Role: "a"}})
	if len(roles) != 2 || roles[0] != "a" || roles[1] != "b" {
		t.Fatalf("pinned roles = %v", roles)
	}
}

func TestApprovalConstraintErrorsMapToConflicts(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		err    error
		mapErr func(error) error
		reason domain.Code
	}{
		{"target duplicate", &pgconn.PgError{Code: "23505", ConstraintName: approvalTargetKey},
			approvalInsertError, domain.ReasonInvalidState},
		{"vote duplicate", &pgconn.PgError{Code: "23505", ConstraintName: approvalVoteActorKey},
			approvalVoteInsertError, domain.ReasonAlreadyVoted},
		{"other constraint", &pgconn.PgError{Code: "23505", ConstraintName: "other"},
			approvalInsertError, ""},
		{"other code", &pgconn.PgError{Code: "23514", ConstraintName: approvalTargetKey},
			approvalInsertError, ""},
		{"plain error", errors.New("other"), approvalVoteInsertError, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tc.mapErr(tc.err)
			if tc.reason == "" {
				if !errors.Is(got, tc.err) {
					t.Fatalf("mapped %v, want original", got)
				}
				return
			}
			fields, ok := api.ConflictFields(got)
			if !ok || api.Status(got) != http.StatusConflict ||
				fields[0].Reason != string(tc.reason) {
				t.Fatalf("mapped = %v, fields %+v", got, fields)
			}
		})
	}
}

func TestApprovalServiceRequiresDependencies(t *testing.T) {
	t.Parallel()
	var missing *ApprovalService
	if _, err := missing.Open(t.Context(), OpenReview{}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil service Open = %v", err)
	}
	if _, err := (&ApprovalService{}).Vote(t.Context(), CastVote{}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("empty service Vote = %v", err)
	}
	if service := NewApprovalService(nil, nil, nil); service.clock == nil {
		t.Fatal("NewApprovalService left clock nil")
	}
}
