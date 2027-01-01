package accounting

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

const (
	nextW1Voucher     = "26W1000002"
	restoredLiability = "LIAB-42"
	restorationDay    = "2026-03-13"
	reinstateRoute    = "/api/v1/write-offs/WO-1/reinstatements"
	restoredAmount    = "12000.00"
	alreadyReinstated = "write_off_already_reinstated"
)

func saveReinstatement(t *testing.T, f requestFixture, body string) Request {
	t.Helper()
	raw := f.call(t, f.maker, reinstateRoute, body, http.StatusOK, "")
	var draft Request
	if err := json.Unmarshal([]byte(raw), &draft); err != nil || draft.Kind != "reinstatement" || draft.State != draftState || draft.Taxpayer != "tp-1" {
		t.Fatal(raw)
	}
	return draft
}

func TestReinstatementRestoresW2OnceAtOriginalAge(t *testing.T) {
	t.Parallel()
	f, p := writeOffSetup(t, 1200000)
	original := saveWriteOff(t, f, `{"tier":"W2"}`)
	path := RequestsPath + original.Reference
	f.submitVoucher(t, path, revOne, "26W2000001")
	signer := checker(firstSigner, supervisorRole)
	f.call(t, signer, path+decisionPath, approveTwo, 200, "")

	f.key = "reinstate"
	draft := saveReinstatement(t, f, "{}")
	if replay := saveReinstatement(t, f, "{}"); replay.Reference != draft.Reference || draft.Amount != restoredAmount {
		t.Fatal(replay)
	}
	f.key = ""
	duplicate := saveReinstatement(t, f, "{}")
	path = RequestsPath + draft.Reference
	f.submitVoucher(t, path, revOne, "26W2000002")
	duplicateSubmit := RequestsPath + duplicate.Reference + submitPath
	f.call(t, f.maker, duplicateSubmit, revOne, 409, "journal_lock_active")
	f.assertCounts(t, 1, 2)

	p.clock = clock.NewFixedClock(p.clock.Now().AddDate(0, 0, 40))
	f.service.clock = p.clock
	f.call(t, signer, path+decisionPath, approveTwo, 200, "")
	f.assertRequest(t, f.maker, path, completedState, 4, restoredAmount)
	f.call(t, f.maker, duplicateSubmit, revOne, 409, alreadyReinstated)
	f.assertCounts(t, 2, 3)
	checkReinstatedLiability(t, p, draft.Reference)
}

func checkReinstatedLiability(t *testing.T, p postingFixture, ref string) {
	t.Helper()
	var linked bool
	err := p.store.QueryRow(t.Context(), `SELECT e.kind='write_off_reinstatement'
		AND e.reverses_entry_id=w.entry_id AND e.business_reference=$1
		FROM write_off w JOIN ledger_entry e ON e.id=w.reinstated_by_entry_id WHERE w.liability_id=42`, ref).Scan(&linked)
	if err != nil || !linked {
		t.Fatalf("reinstatement link = %t, %v", linked, err)
	}
	h := NewAccountHandler(p.store, p.pack, p.clock, nil, projectedOffice)
	var detail liabilityDetail
	getLedgerResource(t, h, accountOfficer(), liabilityURL+restoredLiability, http.StatusOK, &detail)
	if detail.Open != restoredAmount || detail.Collectable != restoredAmount || detail.Settlement != liabilityOpen || detail.DueOn != "2026-01-25" || len(detail.DueDates) != 1 {
		t.Fatalf("reinstated liability = %+v", detail)
	}
	balance, interim, consolidated := writeOffStatements(t, p)
	if balance.CollectableArrears != restoredAmount || consolidated.CollectableArrears != restoredAmount || len(interim.WrittenOff)+len(consolidated.WrittenOff) != 0 {
		t.Fatalf("restored balance = %+v, statements = %+v, %+v", balance, interim, consolidated)
	}
	checkLiabilityProjection(t, p.store)
	checkRestoredTimeline(t, p)
}

func checkRestoredTimeline(t *testing.T, p postingFixture) {
	t.Helper()
	timeline, err := BuildPrincipalTimeline(t.Context(), p.store, p.pack, restoredLiability, p.clock.Now())
	if err != nil || len(timeline) != 3 || timeline[1].From != "2026-02-01" || timeline[1].Until != restorationDay || timeline[1].Unpaid.MinorUnits() != 0 || timeline[2].Unpaid.MinorUnits() != 1200000 {
		t.Fatalf("principal timeline = %+v, %v", timeline, err)
	}
	checkReinstatementCharges(t, p, timeline, "31.56", "1200.00")
	p.pack.Accounting.WriteOffs.AccrueDuringWriteOff = true
	timeline, err = BuildPrincipalTimeline(t.Context(), p.store, p.pack, restoredLiability, p.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	checkReinstatementCharges(t, p, timeline, "189.37", "3600.00")
}

// Seven days precede the write-off, then forty days pass before approval.
// The reinstatement day earns interest again. Two month starts fall in the gap.
func checkReinstatementCharges(t *testing.T, p postingFixture, timeline PrincipalTimeline, interest, penalty string) {
	t.Helper()
	got, err := InterestDue(p.pack, timeline, restorationDay)
	if err != nil || got.Amount.String() != interest {
		t.Fatalf("interest = %v, %v, want %s", got, err, interest)
	}
	fees, err := LatePaymentPenalty(p.pack, timeline, restorationDay)
	if err != nil || fees.Amount.String() != penalty {
		t.Fatalf("penalty = %v, %v, want %s", fees, err, penalty)
	}
}

func TestReinstatementDraftScopeAndFinalVoteRecheck(t *testing.T) {
	t.Parallel()
	f, p := writeOffSetup(t, 30000)
	draft := saveWriteOff(t, f, `{"tier":"W1"}`)
	path := RequestsPath + draft.Reference
	f.submitVoucher(t, path, revOne, writeOffW1)
	signer := checker(firstSigner, supervisorRole)
	f.call(t, signer, path+decisionPath, approveTwo, 200, "")
	f.call(t, signer, reinstateRoute, "{}", 403, "role_missing")
	f.call(t, f.maker, reinstateRoute, `{"tier":"W1"}`, 400, "")
	f.call(t, f.maker, "/api/v1/write-offs/WO-99/reinstatements", "{}", 404, "")
	edit := func(ref string) string { return `{"request_reference":"` + ref + `","revision":1}` }
	f.call(t, f.maker, reinstateRoute, edit(draft.Reference), 404, "")
	// A pack may omit this kind from its taxpayer lock. Two pending
	// requests must still never restore the same write-off twice.
	p.pack.Accounting.Locks.OneOpenJournalPerTaxpayer = []string{writeOffKind}
	first := saveReinstatement(t, f, "{}")
	second := saveReinstatement(t, f, "{}")
	f.call(t, checker("another", officer), reinstateRoute, edit(second.Reference), 404, "")
	if edited := saveReinstatement(t, f, edit(second.Reference)); edited.Revision != 2 {
		t.Fatal(edited)
	}
	path = RequestsPath + first.Reference
	other := RequestsPath + second.Reference
	f.submitVoucher(t, path, revOne, nextW1Voucher)
	f.submitVoucher(t, other, revTwo, "26W1000003")
	f.call(t, signer, path+decisionPath, approveTwo, 200, "")
	f.call(t, signer, other+decisionPath, approveThree, 409, alreadyReinstated)
	f.assertRequest(t, f.maker, other, pendingReview, 3, second.Amount)
	f.assertCounts(t, 2, 3)
	if _, err := p.store.Exec(t.Context(), `UPDATE registration_view SET office='B'`); err != nil {
		t.Fatal(err)
	}
	f.call(t, f.maker, reinstateRoute, "{}", 404, "")
}
