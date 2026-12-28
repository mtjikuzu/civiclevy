package audit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestE14pTaskAndCaseKeepDistinctOrigins(t *testing.T) {
	t.Parallel()
	db := storetest.NewRegistry(t)
	ctx := api.WithRequestID(t.Context(), "case-request")
	err := db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := RecordClearanceCreation(ctx, tx, "case-1", fixedTime()); err != nil {
			return err
		}
		job := WithOrigin(auth.WithPrincipal(ctx, auth.Principal{ID: "queue-worker", Roles: []auth.Role{auth.RoleService}}), "task_router")
		return RecordTaskCreation(job, tx, 42, "pending", "task-request", fixedTime())
	})
	if err != nil {
		t.Fatal(err)
	}
	cases, err := ReadMutationAudit(ctx, db, "case-1")
	if err != nil || len(cases) != 1 {
		t.Fatalf("case evidence = %+v, %v", cases, err)
	}
	c := cases[0]
	if c.Actor != "principal-service" || c.Origin != "clearance_case" || c.CorrelationReference != "case-request" || c.Reason != "clearance_opened" || c.NextState != "open" {
		t.Fatal(c)
	}
	tasks, err := ReadMutationAudit(ctx, db, "42")
	if err != nil || len(tasks) != 1 {
		t.Fatalf("task evidence = %+v, %v", tasks, err)
	}
	task := tasks[0]
	if task.Actor != "queue-worker" || task.Origin != "task_router" || task.CorrelationReference != "task-request" || task.NextState != "pending" || !task.RecordedAt.Equal(fixedTime()) {
		t.Fatal(task)
	}
}

func TestE14pHistoryCarriesVersionPairAndStaffDevice(t *testing.T) {
	t.Parallel()
	db := storetest.NewRegistry(t)
	ctx := auth.WithPrincipal(t.Context(), auth.Principal{ID: "officer", Roles: []auth.Role{auth.RoleSupervisor}})
	ctx = auth.WithRequestMetadata(ctx, auth.RequestMetadata{DeviceFingerprint: "office-device"})
	w := NewWriter(clock.NewFixedClock(fixedTime()))
	err := w.WriteHistory(ctx, db, HistoryRecord{
		Target: "case-2", PreviousRevision: 2, TargetRevision: 3, Action: "reviewed", Actor: "officer",
		PreviousState: "open", NextState: "open", Outcome: OutcomeSuccess,
	})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := ReadMutationAudit(ctx, db, "case-2")
	if err != nil || len(entries) != 1 {
		t.Fatalf("case evidence = %+v, %v", entries, err)
	}
	e := entries[0]
	if e.Channel != ChannelStaff || e.DeviceFingerprint != "office-device" || e.Reason != "reviewed" || e.PreviousVersionReference != "case-2@2" || e.VersionReference != "case-2@3" {
		t.Fatal(e)
	}
}
