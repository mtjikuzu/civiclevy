package payments_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/approval"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	approvalKind      = "refund_claim"
	approvalFirstRole = "refund_approver"
	approvalNextRole  = "supervisor"
	approvalMakerID   = "maker"
	approvalFirstID   = "voter-one"
	approvalSecondID  = "voter-two"
	approvalTargetOne = "RC-1"
	approvalTargetTwo = "RC-2"
	approvalAmount    = "60000.00"
	approvalSmall     = "100.00"
)

func approvalFixture(t *testing.T) (*payments.ApprovalService, *payments.Store, *countrypack.Pack) {
	t.Helper()
	ctx := t.Context()
	st, err := payments.OpenStore(ctx, storetest.MigratedURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.ApplyRuntimeGrants(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	pack, err := testpack.Default(clock.NewFixedClock(now))
	if err != nil {
		t.Fatal(err)
	}
	return payments.NewApprovalService(st, pack, clock.NewFixedClock(now)), st, pack
}

func approvalActor(id string, roles ...string) auth.Principal {
	converted := make([]auth.Role, len(roles))
	for i, role := range roles {
		converted[i] = auth.Role(role)
	}
	return auth.Principal{ID: domain.PrincipalID(id), Roles: converted}
}

func requireConflict(t *testing.T, err error, reason domain.Code) {
	t.Helper()
	fields, ok := api.ConflictFields(err)
	if !ok || api.Status(err) != http.StatusConflict || len(fields) != 1 ||
		fields[0].Reason != string(reason) {
		t.Fatalf("error = %v, fields %+v; want 409 %s", err, fields, reason)
	}
}

func requireForbidden(t *testing.T, err error, reason domain.Code) {
	t.Helper()
	fields, ok := api.ConflictFields(err)
	if !ok || api.Status(err) != http.StatusForbidden || len(fields) != 1 ||
		fields[0].Reason != string(reason) {
		t.Fatalf("error = %v, fields %+v; want 403 %s", err, fields, reason)
	}
}

func requireCheckViolation(t *testing.T, err error, fragment string) {
	t.Helper()
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok || pgErr.Code != "23514" || !strings.Contains(pgErr.Message, fragment) {
		t.Fatalf("trigger error = %v, want 23514 containing %q", err, fragment)
	}
}

func TestApprovalPinsScheduleAndCompletesAcrossPackChange(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	service, st, pack := approvalFixture(t)
	opened, err := service.Open(ctx, payments.OpenReview{
		TargetKind: approvalKind, TargetReference: approvalTargetOne,
		Maker: approvalMakerID, Amount: approvalAmount,
	})
	if err != nil {
		t.Fatal(err)
	}
	assertOpenedApproval(t, opened, pack)
	first, err := service.Vote(ctx, payments.CastVote{
		ApprovalID: opened.ID, Actor: approvalActor(approvalFirstID, approvalFirstRole),
	})
	if err != nil {
		t.Fatal(err)
	}
	if first.Complete || first.NextRole != approvalNextRole || first.Remaining != 1 ||
		first.Approval.State != payments.ApprovalOpen {
		t.Fatalf("first vote = %+v", first)
	}
	assertVoteRefusals(t, service, opened.ID)
	delete(pack.Payments.Approvals, approvalKind)
	last, err := service.Vote(ctx, payments.CastVote{
		ApprovalID: opened.ID, Actor: approvalActor(approvalSecondID, approvalNextRole),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !last.Complete || last.NextRole != "" || last.Remaining != 0 ||
		last.Approval.State != payments.ApprovalClosed || last.Approval.ClosedAt == nil {
		t.Fatalf("last vote = %+v", last)
	}
	_, err = service.Vote(ctx, payments.CastVote{
		ApprovalID: opened.ID, Actor: approvalActor("voter-three", approvalNextRole),
	})
	requireConflict(t, err, domain.ReasonInvalidState)
	assertApprovalStored(t, st, opened.ID)
	assertVoteImmutability(t, st, opened.ID)
}

func assertOpenedApproval(t *testing.T, opened payments.Approval, pack *countrypack.Pack) {
	t.Helper()
	if opened.State != payments.ApprovalOpen || opened.ClosedAt != nil ||
		opened.Amount != approvalAmount || opened.Edition != pack.Edition ||
		opened.Checksum != pack.Checksum() || len(opened.Chain) != 2 ||
		opened.Chain[0] != (approval.Level{Role: approvalFirstRole, Minimum: 1}) ||
		opened.Chain[1] != (approval.Level{Role: approvalNextRole, Minimum: 1}) {
		t.Fatalf("opened approval = %+v", opened)
	}
}

func assertVoteRefusals(t *testing.T, service *payments.ApprovalService, id int64) {
	t.Helper()
	ctx := t.Context()
	_, err := service.Vote(ctx, payments.CastVote{
		ApprovalID: id, Actor: approvalActor(approvalFirstID, approvalFirstRole),
	})
	requireConflict(t, err, domain.ReasonAlreadyVoted)
	_, err = service.Vote(ctx, payments.CastVote{
		ApprovalID: id, Actor: approvalActor("wrong", payments.RolePaymentsOfficer),
	})
	requireForbidden(t, err, domain.ReasonRoleNotInBand)
	_, err = service.Vote(ctx, payments.CastVote{
		ApprovalID: id, Actor: approvalActor(approvalMakerID, approvalNextRole),
	})
	requireForbidden(t, err, domain.ReasonMakerIsApprover)
	_, err = service.Vote(ctx, payments.CastVote{
		ApprovalID: id, Actor: auth.Principal{},
	})
	requireForbidden(t, err, domain.ReasonRoleMissing)
	_, err = service.Vote(ctx, payments.CastVote{ApprovalID: 0})
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("invalid approval id = %v", err)
	}
	_, err = service.Vote(ctx, payments.CastVote{
		ApprovalID: id + 999, Actor: approvalActor(approvalSecondID, approvalNextRole),
	})
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing approval = %v", err)
	}
}

func assertApprovalStored(t *testing.T, st *payments.Store, id int64) {
	t.Helper()
	var state string
	var closed bool
	var votes int
	err := st.QueryRow(t.Context(), `SELECT a.state, a.closed_at IS NOT NULL,
		(SELECT count(*) FROM payments.approval_vote v WHERE v.approval_id = a.id)
		FROM payments.approval a WHERE a.id = $1`, id).Scan(&state, &closed, &votes)
	if err != nil || state != payments.ApprovalClosed || !closed || votes != 2 {
		t.Fatalf("stored approval state=%q closed=%t votes=%d err=%v", state, closed, votes, err)
	}
}

func assertVoteImmutability(t *testing.T, st *payments.Store, id int64) {
	t.Helper()
	ctx := t.Context()
	if _, err := st.Exec(ctx, `UPDATE payments.approval_vote SET role = $2 WHERE approval_id = $1`,
		id, approvalNextRole); err == nil {
		t.Fatal("updated an immutable approval vote")
	}
	if _, err := st.Exec(ctx, `DELETE FROM payments.approval_vote WHERE approval_id = $1`, id); err == nil {
		t.Fatal("deleted an immutable approval vote")
	}
	_, err := st.Exec(ctx, `INSERT INTO payments.approval_vote(approval_id, role, actor, voted_at)
		VALUES ($1, $2, $3, now())`, id, approvalNextRole, "late-voter")
	requireCheckViolation(t, err, "closed")
}

func TestApprovalTriggerRefusesMakerAndDuplicateTarget(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	service, st, _ := approvalFixture(t)
	opened, err := service.Open(ctx, payments.OpenReview{
		TargetKind: approvalKind, TargetReference: approvalTargetTwo,
		Maker: approvalMakerID, Amount: approvalSmall,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Exec(ctx, `INSERT INTO payments.approval_vote(approval_id, role, actor, voted_at)
		VALUES ($1, $2, $3, now())`, opened.ID, approvalFirstRole, approvalMakerID)
	requireCheckViolation(t, err, "maker")
	_, err = st.Exec(ctx, `INSERT INTO payments.approval_vote(approval_id, role, actor, voted_at)
		VALUES ($1, $2, $3, now())`, opened.ID, approvalFirstRole, approvalFirstID)
	if err != nil {
		t.Fatalf("direct non-maker vote = %v", err)
	}
	_, err = service.Vote(ctx, payments.CastVote{
		ApprovalID: opened.ID, Actor: approvalActor(approvalSecondID, approvalFirstRole),
	})
	requireConflict(t, err, domain.ReasonInvalidState)
	_, err = service.Open(ctx, payments.OpenReview{
		TargetKind: approvalKind, TargetReference: approvalTargetTwo,
		Maker: approvalMakerID, Amount: approvalSmall,
	})
	requireConflict(t, err, domain.ReasonInvalidState)
}
