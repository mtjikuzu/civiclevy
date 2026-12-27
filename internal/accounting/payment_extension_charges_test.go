package accounting

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	extensionDue     = "2026-04-25"
	extensionThrough = "2026-04-30"
)

func (f requestFixture) approveExtension(t *testing.T, body string) {
	t.Helper()
	r := f.extend(t, body)
	f.call(t, f.other, RequestsPath+r.Reference+decisionPath, approveTwo, 200, "")
}

func (f requestFixture) runExtensionCharges(t *testing.T, day string) {
	t.Helper()
	s := f.service
	run, err := StartChargesRun(t.Context(), s.store, s.clock, s.pack, day)
	if err != nil {
		t.Fatal(err)
	}
	done, err := ProcessChargesRun(t.Context(), s.store, s.clock, s.pack, run.ID)
	if err != nil || done.State != finished {
		t.Fatalf("charges through %s = %+v, %v", day, done, err)
	}
}

func TestJL39ExtensionChargeDates(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, interestFrom string
		interestMinor      int64
		stopInterest       bool
	}{
		{"reference pack", "2026-03-25", 12164, false},
		{"interest suspended", extensionDue, 1973, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := extensionSetup(t, 1_000_000)
			s := f.service
			if tc.stopInterest {
				s.pack = holdPackWith(t, s.pack, "extension", countrypack.HoldPolicy{
					StopsInterest: true, StopsPenalty: true, StopsCollection: true,
				})
			}
			f.approveExtension(t, firstExtension)
			f.runExtensionCharges(t, extensionThrough)
			// 12% simple interest for 37 or 6 inclusive days and one 10% month.
			var ok bool
			err := s.store.QueryRow(t.Context(), `SELECT
				EXISTS (SELECT FROM charge WHERE component='INTRES' AND covers_from=$1::text::date
					AND basis_minor=1000000 AND posted_minor=$2)
				AND EXISTS (SELECT FROM charge WHERE component='LPPEN' AND covers_from='2026-04-25'
					AND basis_minor=1000000 AND posted_minor=100000)
				AND EXISTS (SELECT FROM hold WHERE kind='extension' AND stops_interest=$3
					AND stops_penalty AND stops_collection AND effective_from='2026-03-25T00:00:00Z'
					AND effective_to='2026-04-25T00:00:00Z')
				AND EXISTS (SELECT FROM recalculation WHERE from_day='2026-03-25' AND cause='hold_placed')`,
				tc.interestFrom, tc.interestMinor, tc.stopInterest).Scan(&ok)
			if err != nil || !ok {
				t.Fatalf("expected interest from %s and one April penalty month, err = %v", tc.interestFrom, err)
			}
		})
	}
}

func TestJL39ExtensionReversesPostedPenaltyOnceWhileInterestRuns(t *testing.T) {
	t.Parallel()
	f := extensionSetup(t, 1_000_000)
	s := f.service
	s.clock = clock.NewFixedClock(holdDay(t, "2026-03-31"))
	f.runExtensionCharges(t, "2026-03-31")
	cutoff := s.clock.Now()
	s.clock = clock.NewFixedClock(holdDay(t, "2026-04-10"))
	f.approveExtension(t, firstExtension)
	before, err := BuildPrincipalTimeline(t.Context(), s.store, s.pack, timelineLiability, cutoff)
	if err != nil || len(before) != 1 || before[0].Stops.StopsPenalty {
		t.Fatalf("grant changed a frozen cutoff: %+v, %v", before, err)
	}
	run, err := jobWorker(t, s.store, s.clock.Now()).ProcessRecalculation(t.Context(), s.pack)
	if err != nil || run.Processed != 1 || run.State != finished {
		t.Fatalf("extension recalculation = %+v, %v", run, err)
	}
	f.runExtensionCharges(t, "2026-04-11")
	var ok bool
	err = s.store.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM recalculation)=1
		AND (SELECT count(*) FROM charge WHERE component='LPPEN')=2
		AND EXISTS (SELECT FROM charge c JOIN ledger_entry e ON e.id=c.entry_id
			JOIN charge original ON original.entry_id=e.reverses_entry_id
			WHERE e.kind='late_payment_penalty_reversal' AND original.posted_minor=100000
			AND c.posted_minor=-100000 AND c.due_minor=0 AND c.covers_to='2026-03-31' AND c.run_id=$1)
		AND (SELECT sum(posted_minor) FROM charge WHERE component='INTRES')=5918`, run.ID).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("expected one reversal and 18 days of interest, err = %v", err)
	}
}

func TestJL39PenaltyUsesLaterOfFilingAndPaymentDates(t *testing.T) {
	t.Parallel()
	f := extensionSetup(t, 1_000_000)
	f.approveExtension(t, firstExtension)
	s := f.service
	receiver := DueDateReceiver{Store: s.store, Clock: s.clock,
		ObligationReference: func(_, _, _ string) string { return "monthly" }}
	previous := "2026-03-25"
	for _, tc := range []struct{ filing, through string }{
		{"2026-03-22", extensionThrough},
		{"2026-04-28", "2026-05-01"},
	} {
		change := dueDateChange{PayloadSchema: domain.VersionOne("ObligationDueDateChanged"),
			Obligation: "monthly", PreviousDueDate: previous, NewDueDate: tc.filing, Cause: "extension"}
		if err := receiver.Receive(t.Context(), tc.filing, "CLREG-0000000000000001", handoffJSON(t, change)); err != nil {
			t.Fatal(err)
		}
		f.runExtensionCharges(t, tc.through)
		var from string
		err := s.store.QueryRow(t.Context(), `SELECT covers_from::text FROM charge
			WHERE component='LPPEN' ORDER BY entry_id DESC LIMIT 1`).Scan(&from)
		if err != nil || from != max(tc.filing, extensionDue) {
			t.Fatalf("penalty start with Filing due %s = %s, %v", tc.filing, from, err)
		}
		previous = tc.filing
	}
}

func TestJL39SecondExtensionRemainsEffectiveAfterExpiry(t *testing.T) {
	t.Parallel()
	f := extensionSetup(t, 1_000_000)
	s := f.service
	s.pack.Timezone = "Etc/GMT-2"
	f.approveExtension(t, firstExtension)
	f.approveExtension(t, secondExtension)
	s.clock = clock.NewFixedClock(holdDay(t, "2026-05-10"))
	expiry := HoldExpiry{Store: s.store, Clock: s.clock, Pack: s.pack}
	if err := expiry.RunDaily(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	f.runExtensionCharges(t, "2026-05-10")
	f.runExtensionCharges(t, "2026-05-11")
	var ok bool
	err := s.store.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM hold WHERE state='lifted' AND kind='extension')=2
		AND (SELECT count(*) FROM charge WHERE component='LPPEN')=1
		AND EXISTS (SELECT FROM charge WHERE component='LPPEN' AND posted_minor=100000
			AND covers_from='2026-05-10' AND covers_to='2026-05-11')`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("expected the first penalty only after the second extended date, err = %v", err)
	}
}
