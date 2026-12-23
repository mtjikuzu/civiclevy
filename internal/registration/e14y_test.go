package registration

import (
	"testing"
	"time"
)

const holdCount = "SELECT count(*) FROM customs_hold_receipt"

func TestE14yVATSuspensionForNonComplianceHoldsNewDeclarations(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	tin := approveBusiness(t, s, "000000091", "Sara", "Sierra", "500000.00", []any{}).Taxpayer.TIN
	vat := activateTypes(t, s, tin, fixedInstant.Format(time.DateOnly), "vat")["vat"]
	for _, step := range []struct {
		state    string
		receipts int64
	}{
		{TypeRegistrationStateActive, 0}, {TypeRegistrationStateSuspended, 1},
	} {
		if step.state == TypeRegistrationStateSuspended {
			vat = proposeAndApproveStatus(t, s, tin, vat.Reference, TypeStatusProposalSuspended, "non-compliance", nil)
		}
		requireEqual(t, "VAT state", vat.State, step.state)
		requireEqual(t, "declaration holds", scalarInt(t, s.store, holdCount), step.receipts)
	}
	assertTimelyHold(t, s, tin, vat.Reference, ActionTypeRegistrationSuspended)
}

func assertTimelyHold(t *testing.T, s *testServer, tin, ref, action string) {
	t.Helper()
	requireEqual(t, "source event", scalarInt(t, s.store, "SELECT count(*) FROM history_record WHERE target=$1 AND action=$2", ref, action), 1)
	requireEqual(t, "timely hold", scalarInt(t, s.store, `SELECT count(*) FROM customs_hold_receipt r JOIN customs_hold h USING(position)
 WHERE r.trader_id=$1 AND h.target=$2 AND h.action=$3 AND r.instruction='hold_new_declarations'
 AND r.received_at BETWEEN h.queued_at AND h.queued_at+interval '60 seconds'
 AND r.elapsed_ms BETWEEN 0 AND 60000 AND NOT h.missed_deadline`, tin, ref, action), 1)
}

func TestE14yCustomsDeregistrationReplayCausesNoSecondAction(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	tin := approveNewProfile(t, s, "organisation", validOrganisation()).Taxpayer.TIN
	today := fixedInstant.Format(time.DateOnly)
	reg := activateTypes(t, s, tin, today, "customs_excise")["customs_excise"]
	requireEqual(t, "activation holds", scalarInt(t, s.store, holdCount), 0)
	for _, step := range []string{"closure", "redelivery"} {
		t.Log(step)
		if step == "closure" {
			reg = proposeAndApproveStatus(t, s, tin, reg.Reference, TypeStatusProposalClose, "cessation", map[string]any{"supporting_reference": "CEASE-SAME-DAY", "event_date": today})
		} else {
			e5aExec(t, s, "UPDATE customs_hold SET delivered_at=NULL")
			if err := s.svc.DispatchCustomsHolds(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		requireEqual(t, "customs state", reg.State, TypeRegistrationStateClosed)
		requireEqual(t, "single receipt", scalarInt(t, s.store, holdCount), 1)
		assertTimelyHold(t, s, tin, reg.Reference, ActionTypeRegistrationClosed)
	}
}

func TestE14yOutageRetriesInOrderAndFlagsMissedDeadline(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clock := useMutableClock(t, s)
	tin := approveBusiness(t, s, "000000091", "Sara", "Sierra", "500000.00", []any{}).Taxpayer.TIN
	vat := activateTypes(t, s, tin, fixedInstant.Format(time.DateOnly), "vat")["vat"]
	e5aExec(t, s, "UPDATE customs_hold_receiver SET available=false")
	proposeAndApproveStatus(t, s, tin, vat.Reference, TypeStatusProposalSuspended, "non-compliance", nil)
	requireEqual(t, "queued suspension", scalarInt(t, s.store, "SELECT count(*) FROM customs_hold WHERE delivered_at IS NULL"), 1)
	clock.Set(fixedInstant.Add(30 * time.Second))
	suspendParent(t, s, tin, "compliance suspension")
	requireEqual(t, "pending holds", scalarInt(t, s.store, "SELECT count(*) FROM customs_hold WHERE delivered_at IS NULL"), 2)
	for _, step := range []struct {
		seconds          int
		available        bool
		missed, receipts int64
	}{
		{60, false, 0, 0}, {61, false, 1, 0}, {90, true, 1, 2}, {120, true, 1, 2},
	} {
		clock.Set(fixedInstant.Add(time.Duration(step.seconds) * time.Second))
		e5aExec(t, s, "UPDATE customs_hold_receiver SET available=$1", step.available)
		if err := s.svc.DispatchCustomsHolds(t.Context()); err != nil {
			t.Fatal(err)
		}
		requireEqual(t, "missed deadlines", scalarInt(t, s.store, "SELECT count(*) FROM customs_hold WHERE missed_deadline"), step.missed)
		requireEqual(t, "receipts", scalarInt(t, s.store, holdCount), step.receipts)
	}
	requireEqual(t, "delivery order and elapsed milliseconds", scalarString(t, s.store, `SELECT string_agg(action||'='||elapsed_ms,',' ORDER BY receipt_order)
 FROM customs_hold_receipt JOIN customs_hold USING(position)`), "type_registration_suspended=90000,taxpayer_suspended=60000")
}

func TestE14yHoldTransitions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		eligibility, action string
		want                bool
	}{
		{"vat", ActionTypeRegistrationSuspended, true},
		{"vat", ActionTypeRegistrationClosed, true},
		{"customs_excise", ActionTypeRegistrationSuspended, true},
		{"customs_excise", ActionTypeRegistrationClosed, true},
		{"vat", ActionTypeRegistrationReactivated, false},
		{"customs_excise", ActionTypeRegistrationActivated, false},
		{"income_tax", ActionTypeRegistrationClosed, false},
		{"paye", ActionTypeRegistrationSuspended, false},
	} {
		requireEqual(t, tc.eligibility+" "+tc.action, requiresTypeHold(tc.eligibility, tc.action), tc.want)
	}
}
