package registration

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func lifecycleCounts(t *testing.T, s *testServer) [2]int64 {
	t.Helper()
	return [2]int64{scalarInt(t, s.store, "SELECT count(*) FROM history_record"), scalarInt(t, s.store, "SELECT count(*) FROM domain_events_outbox")}
}

func TestE14tFailedGateCannotCompletePendingClearance(t *testing.T) {
	t.Parallel()
	fx, _, ref := e3fOpenPendingCase(t, "000000906", "Sami", "Stone")
	s := fx.s
	_, err := s.svc.RecordSuspensionGate(t.Context(), e3bFinalChecker, "failed", ref, SuspensionCheckBalances, SuspensionGateDecisionRequest{Outcome: e3bStringPtr(SuspensionCheckFailed)})
	if err != nil {
		t.Fatal(err)
	}
	before := lifecycleCounts(t, s)
	assertStatus(t, s.request(t, tokenCheckerFields, http.MethodPost, "/api/v1/suspension-cases/"+ref+"/approve", e3fReasonBody(t, "failed gate"), ""), http.StatusConflict)
	if _, err := s.store.Exec(t.Context(), `UPDATE suspension_case SET state='cleared' WHERE reference=$1`, ref); err == nil {
		t.Fatal("database allowed clearance with a failed gate")
	}
	if lifecycleCounts(t, s) != before || e3fCaseState(t, s, ref) != SuspensionCaseStateBlocked {
		t.Fatal("refused approval changed case, history or outbox")
	}
	event := e9aEvent(t, s, "clearance_blocked", ref)
	if event.Data.PreviousState != SuspensionCaseStateOpened || event.Data.Revision != 2 {
		t.Fatal(event)
	}
}

func TestE14tDeregistrationFailedGateLeavesHistoryAndOutboxUntouched(t *testing.T) {
	t.Parallel()
	for _, late := range []bool{false, true} {
		fx := newE4cFixture(t, "000000951", "Una", "Umber")
		block := func() {
			fx.open.SeedOpenCase(OpenCase{Reference: "audit-1", TaxType: "vat", Kind: "audit", State: "open"})
		}
		if !late {
			block()
		}
		req := e4cProposeDeregistration(t, fx, "CESS-GATES")
		if late {
			block()
		}
		before := lifecycleCounts(t, fx.s)
		e4cAssertBlockedApproval(t, e4cAttemptApproval(t, fx, req.Reference))
		if got := lifecycleCounts(t, fx.s); got != before {
			t.Fatalf("late=%v: refused approval changed history/outbox from %v to %v", late, before, got)
		}
	}
}

func TestE14tReplacementOrderedEventsAndCommitFailure(t *testing.T) {
	t.Parallel()
	s, c, app, serial := expiringRegistration(t)
	const key = "replace-atomic"
	if err := outbox.AppendProfileReplacement(t.Context(), s.store, key, app.TaxpayerRef, c.Now()); err != nil {
		t.Fatal(err)
	}
	signer, err := credential.NewSigner(s.pack)
	if err != nil {
		t.Fatal(err)
	}
	consumer := NewCredentialConsumer(s.store, c, signer)
	event := e9aEvent(t, s, outbox.ActionCertificateReplacement, key)
	_, err = s.store.Exec(t.Context(), `CREATE FUNCTION fail_commit() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'replacement commit refused'; END $$;
 CREATE CONSTRAINT TRIGGER fail_commit AFTER INSERT ON issued_credential DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION fail_commit()`)
	if err != nil {
		t.Fatal(err)
	}
	before := lifecycleCounts(t, s)
	if err = consumer.Receive(t.Context(), outbox.DestinationCredentials, event); err == nil {
		t.Fatal("expected commit failure")
	}
	if lifecycleCounts(t, s) != before || currentSerial(t, s) != serial {
		t.Fatal("failed commit leaked changes")
	}
	if _, err = s.store.Exec(t.Context(), "DROP TRIGGER fail_commit ON issued_credential"); err != nil {
		t.Fatal(err)
	}
	deliverCredential(t, s, outbox.ActionCertificateReplacement, key)
	if currentSerial(t, s) == serial || scalarInt(t, s.store, "SELECT count(*) FROM issued_credential WHERE status='invalid' AND serial=$1", serial) != 1 {
		t.Fatal("replacement did not retire the original serial")
	}
	if got := lifecycleCounts(t, s); got != [2]int64{before[0] + 2, before[1] + 2} {
		t.Fatalf("history and events before %v after %v", before, got)
	}
	assertCredentialOrder(t, s, serial, currentSerial(t, s))
}

func assertCredentialOrder(t *testing.T, s *testServer, old, current string) {
	t.Helper()
	rows, err := s.store.Query(t.Context(), `SELECT envelope FROM domain_events_outbox WHERE data->>'target_kind'='credential' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var events []outbox.Event
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var e outbox.Event
		if err := json.Unmarshal(raw, &e); err != nil {
			t.Fatal(err)
		}
		events = append(events, e)
	}
	if rows.Err() != nil || len(events) != 3 {
		t.Fatalf("events %+v: %v", events, rows.Err())
	}
	for i, action := range []string{"credential_issued", "credential_revoked", "credential_issued"} {
		e := events[i]
		if e.SpecVersion != outbox.SpecVersion || e.Type != outbox.EventType(action) || e.Subject != events[0].Subject || e.Data.Revision != i+1 || e.Data.BasisReference != "cred-"+[]string{old, old, current}[i] {
			t.Fatal(e)
		}
	}
}

func TestE14tExpiryOnlyOnceAfterInclusiveEnd(t *testing.T) {
	t.Parallel()
	s, c, _, _ := expiringRegistration(t)
	for _, day := range []int{31, 32, 33} {
		c.Set(december(day))
		e3aRunDaily(t, s.svc, "expiry")
		if got := scalarInt(t, s.store, `SELECT count(*) FROM domain_events_outbox WHERE data->>'action'='credential_expired'`); got != int64(min(day-31, 1)) {
			t.Fatalf("day %d: %d expiry events", day, got)
		}
	}
}

func TestE14tHandoverAndAcceptanceFollowCaseRevisions(t *testing.T) {
	t.Parallel()
	fx := newE5bFixture(t)
	ref := fx.transfer.Reference
	before := lifecycleCounts(t, fx.s)
	assertStatus(t, fx.s.request(t, tokenSupervisorB, http.MethodPost, e5cAcceptPath(ref), "", "early"), http.StatusConflict)
	if lifecycleCounts(t, fx.s) != before {
		t.Fatal("early acceptance changed history or outbox")
	}
	if _, err := fx.s.svc.ApproveTransfer(t.Context(), testPrincipal(t, tokenSupervisor), "handover", ref); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, fx.s.request(t, tokenSupervisorB, http.MethodPost, e5cAcceptPath(ref), "", "accept"), http.StatusOK)
	for i, action := range []string{ActionTransferCaseOpened, ActionTransferHandedOver, ActionTransferAccepted} {
		event := e9aEvent(t, fx.s, action, ref)
		if event.Data.Revision != i+1 || event.Data.NextState != []string{TransferStatePending, TransferStateTransferred, TransferStateAccepted}[i] {
			t.Fatal(event)
		}
	}
}

func TestE14tClearanceRejectsSkippedAndTerminalTransitions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ from, to string }{
		{SuspensionCaseStateOpened, SuspensionCaseStateExecuted},
		{SuspensionCaseStateBlocked, SuspensionCaseStateExecuted},
		{SuspensionCaseStateCleared, SuspensionCaseStateExecuted},
		{SuspensionCaseStateOpened, SuspensionCaseStateCleared},
		{SuspensionCaseStateExecuted, SuspensionCaseStateOpened},
		{SuspensionCaseStateRejected, SuspensionCaseStateCleared},
		{SuspensionCaseStateWithdrawn, SuspensionCaseStateBlocked},
	} {
		c := SuspensionCase{State: tc.from, Checks: []SuspensionCheck{{Kind: SuspensionCheckBalances, Outcome: SuspensionCheckFailed}}}
		if _, err := c.transition(tc.to); err == nil {
			t.Fatalf("permitted %s to %s", tc.from, tc.to)
		}
	}
	if _, err := (DeregistrationClearance{State: clearancePending}).transition(StateCompleted); err == nil {
		t.Fatal("pending clearance completed directly")
	}
}

func TestE14tFailedClearanceHistoryRollsBackGatesAndExecution(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000605", "Rami", "River")
	s := fx.s
	c := e3bOpenCase(t, fx, "clearance history")
	before := lifecycleCounts(t, s)
	withTriggerFailure(t, s, "deny_gate", "history_record", "clearance_blocked", func() {
		_, err := s.svc.RecordSuspensionGate(t.Context(), e3bFinalChecker, "gate", c.Reference, SuspensionCheckBalances, SuspensionGateDecisionRequest{Outcome: e3bStringPtr(SuspensionCheckFailed)})
		if err == nil {
			t.Fatal("gate committed without history")
		}
	})
	withTriggerFailure(t, s, "deny_clearance", "history_record", "clearance_cleared", func() {
		_, err := s.svc.EvaluateSuspensionCaseChecks(t.Context(), e3bFinalChecker, "recheck", c.Reference)
		if err == nil {
			t.Fatal("recheck committed without history")
		}
	})
	if lifecycleCounts(t, s) != before || e3bCaseState(t, fx, c.Reference) != SuspensionCaseStateOpened || scalarInt(t, s.store, "SELECT count(*) FROM suspension_check WHERE case_ref=$1", c.Reference) != 0 {
		t.Fatal("failed evaluation retained gate or event")
	}
	e3bEvaluate(t, fx, c.Reference)
	e5cRaiseTrigger(t, s, "suspension_case", "UPDATE", "deny_execution")
	e3bAssertApprovalFails(t, fx, c, "execution", "execution should fail")
	e3bAssertExecutionRolledBack(t, fx, c, 0)
}

func TestE14tFailedExpiryEventCanBeRetried(t *testing.T) {
	t.Parallel()
	s, c, _, _ := expiringRegistration(t)
	c.Set(december(32))
	before := lifecycleCounts(t, s)
	withTriggerFailure(t, s, "deny_expiry", "history_record", "credential_expired", func() {
		if _, err := s.svc.RunDailyWork(t.Context(), ScheduledServicePrincipal(), "failed-expiry"); err == nil {
			t.Fatal("expiry committed without history")
		}
	})
	if scalarInt(t, s.store, "SELECT count(*) FROM issued_credential WHERE expiry_recorded_at IS NOT NULL") != 0 || lifecycleCounts(t, s)[1] != before[1] {
		t.Fatal("failure left expiry or outbox rows")
	}
	e3aRunDaily(t, s.svc, "retry-expiry")
	if scalarInt(t, s.store, "SELECT count(*) FROM issued_credential WHERE expiry_recorded_at IS NOT NULL") != 1 {
		t.Fatal("retry did not record expiry")
	}
}
