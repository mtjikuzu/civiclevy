package clearance

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
)

func TestE14pClearanceTaskInventory(t *testing.T) {
	t.Parallel()
	svc, db, _ := newTestService(t, newStepClock(testInstant))
	ctx := auth.WithPrincipal(t.Context(), auth.Principal{ID: "officer", Roles: []auth.Role{auth.RoleMaker}})
	for range 2 {
		c, err := svc.CommitCase(ctx, refundCase("clearance", "retry"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.EscalateDue(t.Context(), c.Tasks[0].Deadline, "daily"); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.AcknowledgeNotice(ctx, c.Tasks[0].ID); err != nil {
			t.Fatal(err)
		}
	}
	for action, actor := range map[string]string{"clearance_opened": "officer", "task_enqueued": "officer", "task_escalated": "principal-service", "task_acknowledged": "officer"} {
		if n := scalarCount(t, db, `SELECT count(*) FROM mutation_audit WHERE action=$1 AND actor=$2 AND reason<>''`, action, actor); n != 1 {
			t.Errorf("%s evidence count = %d", action, n)
		}
	}
}
