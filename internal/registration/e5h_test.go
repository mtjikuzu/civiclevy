package registration

import (
	"errors"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func (f *e5bFixture) closeCase(t *testing.T, token, action string, revision, want int) {
	t.Helper()
	body := mustJSON(t, map[string]any{"revision": revision, "reason": "  destination incorrect  "})
	rec := f.s.request(t, token, http.MethodPost, "/api/v1/transfers/"+f.transfer.Reference+"/"+action, body, "e5h-"+token+action)
	assertStatus(t, rec, want)
}

func (f *e5bFixture) assertClosed(t *testing.T, state string) {
	t.Helper()
	if f.transferState(t) != state || transferReservationCount(t, f.s, f.taxpayer) != 0 || f.grantCount(t) != 0 {
		t.Fatalf("expected %s without reservations or grants", state)
	}
	if got := scalarString(t, f.s.store, `SELECT office FROM party WHERE reference=$1`, f.app.Party); got != "A" {
		t.Fatalf("home office = %s", got)
	}
	if got := scalarInt(t, f.s.store, `SELECT count(*) FROM history_record WHERE target=$1 AND reason='destination incorrect'`, f.transfer.Reference); got != 1 {
		t.Fatalf("closure history count = %d", got)
	}
}

func TestE5hOwnerWithdrawalAllowsImmediateMaintenance(t *testing.T) {
	t.Parallel()
	f := newE5bFixture(t)
	f.closeCase(t, tokenOwner, "withdraw", 1, http.StatusOK)
	f.closeCase(t, tokenOwner, "withdraw", 1, http.StatusOK)
	f.assertClosed(t, "withdrawn")
	allowNewBankToken(t, f.s)
	submitBankAmendment(t, f.s, e2eNewBankToken, http.StatusOK)
}

func TestE5hReceivingRejectionRevokesDossierAndKeepsHomeOffice(t *testing.T) {
	t.Parallel()
	f, c := e5cFixture(t)
	if err := f.bCanReadDossier(t); err != nil {
		t.Fatal(err)
	}
	f.closeCase(t, tokenSupervisorB, "reject", c.Revision, http.StatusOK)
	f.assertClosed(t, "rejected")
	if tasks, err := f.s.svc.ListTransferAcceptanceTasks(t.Context(), testPrincipal(t, tokenSupervisorB), "after-rejection"); err != nil || len(tasks) != 0 {
		t.Fatalf("receiving queue=%v err=%v", tasks, err)
	}
	if err := f.bCanReadDossier(t); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("B dossier read = %v", err)
	}
	if got := scalarString(t, f.s.store, `SELECT state FROM transfer_acceptance_task WHERE transfer=$1`, c.Reference); got != "rejected" {
		t.Fatalf("task state = %s", got)
	}
}

func TestE5hLosingOfficeCannotRejectAfterHandover(t *testing.T) {
	t.Parallel()
	f, c := e5cFixture(t)
	f.closeCase(t, tokenSupervisor, "reject", c.Revision, http.StatusNotFound)
	if f.transferState(t) != TransferStateTransferred || f.grantCount(t) != 1 || transferReservationCount(t, f.s, f.taxpayer) != 1 {
		t.Fatal("refusal changed handover")
	}
}

func TestE5hPendingRejectionRequiresSendingSupervisor(t *testing.T) {
	t.Parallel()
	f := newE5bFixture(t)
	f.closeCase(t, tokenSupervisorB, "reject", 1, http.StatusNotFound)
	f.closeCase(t, tokenMakerA, "reject", 1, http.StatusForbidden)
	f.closeCase(t, tokenSupervisor, "reject", 1, http.StatusOK)
	f.assertClosed(t, "rejected")
	f.closeCase(t, tokenOwner, "withdraw", 2, http.StatusConflict)
}

func TestE5hScopedMakerWithdrawalRequiresReasonAndRevision(t *testing.T) {
	t.Parallel()
	f := newE5bFixture(t)
	f.closeCase(t, tokenMakerB, "withdraw", 1, http.StatusNotFound)
	path := "/api/v1/transfers/" + f.transfer.Reference + "/withdraw"
	for _, tc := range []struct {
		body string
		want int
	}{
		{`{"revision":1,"reason":"  "}`, http.StatusUnprocessableEntity},
		{`{"revision":1}`, http.StatusUnprocessableEntity},
		{`{"revision":2,"reason":"error"}`, http.StatusConflict},
		{`{`, http.StatusBadRequest},
	} {
		assertStatus(t, f.s.request(t, tokenMakerA, http.MethodPost, path, tc.body, ""), tc.want)
	}
	f.closeCase(t, tokenMakerA, "withdraw", 1, http.StatusOK)
	f.assertClosed(t, "withdrawn")
}

func TestE5hFailedRejectionRollsBackHandoverChanges(t *testing.T) {
	t.Parallel()
	f, c := e5cFixture(t)
	f.closeCase(t, tokenOwner, "withdraw", c.Revision, http.StatusConflict)
	e5cRaiseTrigger(t, f.s, "history_record", "INSERT", "fail_closure_history")
	f.closeCase(t, tokenSupervisorB, "reject", c.Revision, http.StatusInternalServerError)
	if f.transferState(t) != TransferStateTransferred || f.grantCount(t) != 1 || transferReservationCount(t, f.s, f.taxpayer) != 1 {
		t.Fatal("failed rejection changed handover")
	}
	if got := scalarString(t, f.s.store, `SELECT state FROM transfer_acceptance_task WHERE transfer=$1`, c.Reference); got != "pending" {
		t.Fatalf("task state = %s", got)
	}
}
