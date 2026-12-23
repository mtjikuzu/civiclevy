package registration

import (
	"net/http"
	"testing"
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
	requireEqual(t, "B dossier read before rejection", f.dossierStatus(t, tokenMakerB), http.StatusOK)
	f.closeCase(t, tokenSupervisorB, "reject", c.Revision, http.StatusOK)
	f.assertClosed(t, "rejected")
	requireEqual(t, "B's acceptance tasks after rejection", len(e5AcceptanceTasks(t, f.s, tokenSupervisorB)), 0)
	requireEqual(t, "B dossier read after rejection", f.dossierStatus(t, tokenMakerB), http.StatusNotFound)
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

// TestE5hSegmentationCaseCanBeWithdrawnOrRejected closes a case that the
// segmentation evaluation opened, not a person. A company declares a turnover
// above the large-taxpayer threshold; approving the amendment opens one
// pending case for the scheduled service, and the next daily run opens no
// second one. The owner did not request it and cannot withdraw it. A maker in
// the sending office withdraws it, or the sending supervisor rejects it; either
// way the reservation is released, the home office stays A, and the closure
// reason, actor and office are in history with one outbox event.
func TestE5hSegmentationCaseCanBeWithdrawnOrRejected(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name, token, action, state string
	}{
		{"a maker in the sending office withdraws it", tokenMakerA, "withdraw", TransferStateWithdrawn},
		{"the sending supervisor rejects it", tokenSupervisor, "reject", TransferStateRejected},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			app := e2gApproveCompany(t, s, e2gCompanyProfile("6201", "02-28", "1 Main St"))
			profile := e2gCompanyProfile("6201", "02-28", "1 Main St")
			profile["annual_turnover"] = "10000000.00"
			amendment := e2gCompanyAmendment(t, s, profile)
			assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment), reviewApproveBody(t, 1), ""), http.StatusOK)
			r7cRunDueWork(t, s, fixedInstant.Format(isoDateLayout))
			view := e5TransferView(t, s, tokenOwner, app.Taxpayer.TIN)
			requireEqual(t, "cases opened", len(view.Cases), 1)
			c := view.Cases[0]
			requireEqual(t, "opened by segmentation", c.TriggerSource+":"+c.RequestedBy+":"+c.State,
				purposeSegmentation+":"+string(ScheduledServicePrincipal().ID)+":"+TransferStatePending)
			requireEqual(t, "route", c.FromOffice+">"+c.ToOffice, "A>"+s.pack.LargeTaxpayerOfficeCode())
			requireEqual(t, "reservation holder", view.ReservationHolder, c.Reference)

			path := "/api/v1/transfers/" + c.Reference + "/" + row.action
			body := actionBody(t, c.Revision, "  segment review was wrong  ")
			if row.action == "withdraw" {
				assertStatus(t, s.request(t, tokenOwner, http.MethodPost, path, body, ""), http.StatusNotFound)
			}
			rec := s.request(t, row.token, http.MethodPost, path, body, "")
			assertStatus(t, rec, http.StatusOK)
			requireEqual(t, "response state", decodeTransferCase(t, rec).State, row.state)
			requireEqual(t, "stored state", scalarString(t, s.store,
				`SELECT state || '@' || revision FROM transfer_case WHERE reference = $1`, c.Reference), row.state+"@2")
			requireEqual(t, "reservations", transferReservationCount(t, s, app.TaxpayerRef), int64(0))
			requireEqual(t, "home office", e5HomeOffice(t, s, app), "A")
			action := ActionTransferWithdrawn
			if row.action == "reject" {
				action = ActionTransferRejected
			}
			requireEqual(t, "closure history", scalarString(t, s.store,
				`SELECT actor || '|' || office || '|' || reason FROM history_record WHERE target = $1 AND action = $2`,
				c.Reference, action), string(testPrincipal(t, row.token).ID)+"|A|segment review was wrong")
			requireEqual(t, "closure event", e9aEvent(t, s, action, c.Reference).Data.NextState, row.state)
			requireEqual(t, "cases after closing", transferCaseCount(t, s, app.TaxpayerRef), int64(1))
		})
	}
}
