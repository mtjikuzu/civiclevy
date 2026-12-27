package accounting

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const timelineLiability = "LIAB-1"

type segmentWant struct {
	from, until, unpaid string
	stops               HoldStops
}

func formatTimeline(timeline PrincipalTimeline) string {
	parts := make([]string, 0, len(timeline))
	for _, segment := range timeline {
		parts = append(parts, formatSegment(segment))
	}
	return fmt.Sprint(parts)
}

func formatSegment(segment PrincipalSegment) string {
	return fmt.Sprintf("{%s,%s,%s,interest=%t,penalty=%t,collection=%t}",
		segment.From, segment.Until, segment.Unpaid.String(),
		segment.Stops.StopsInterest, segment.Stops.StopsPenalty, segment.Stops.StopsCollection)
}

func assertTimeline(t *testing.T, got PrincipalTimeline, want ...segmentWant) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("timeline = %s, want %+v", formatTimeline(got), want)
	}
	for i, expected := range want {
		segment := got[i]
		if segment.From != expected.from || segment.Until != expected.until ||
			segment.Unpaid.String() != expected.unpaid || segment.Stops != expected.stops {
			t.Fatalf("segment %d = %s, want %+v", i, formatSegment(segment), expected)
		}
	}
}

func assertTimelineShape(t *testing.T, timeline PrincipalTimeline, dueDay string) {
	t.Helper()
	if len(timeline) == 0 || timeline[0].From != dueDay {
		t.Fatalf("timeline start = %s, want %s", formatTimeline(timeline), dueDay)
	}
	for i, segment := range timeline {
		if i > 0 && segment.From != timeline[i-1].Until {
			t.Fatalf("timeline gap at %s: %s", segment.From, formatTimeline(timeline))
		}
		if i == len(timeline)-1 {
			if segment.Until != "" {
				t.Fatalf("timeline last segment is closed: %s", formatTimeline(timeline))
			}
			continue
		}
		if segment.Until == "" || segment.Until <= segment.From {
			t.Fatalf("timeline segment has invalid end: %s", formatTimeline(timeline))
		}
	}
}

func assertTimelineEnd(t *testing.T, timeline PrincipalTimeline, minor int64) {
	t.Helper()
	if len(timeline) == 0 {
		t.Fatal("timeline is empty")
	}
	if got := timeline[len(timeline)-1].Unpaid.MinorUnits(); got != minor {
		t.Fatalf("timeline last value = %d, want %d: %s", got, minor, formatTimeline(timeline))
	}
}

func daysBetween(t *testing.T, from, until string) int {
	t.Helper()
	first, err := time.Parse(time.DateOnly, from)
	if err != nil {
		t.Fatal(err)
	}
	last, err := time.Parse(time.DateOnly, until)
	if err != nil {
		t.Fatal(err)
	}
	return int(last.Sub(first) / (24 * time.Hour))
}

func liabilityIDAt(t *testing.T, f assessmentFixture) int64 {
	t.Helper()
	var id int64
	err := f.store.QueryRow(t.Context(), `SELECT id FROM liability WHERE liability_reference=$1`, timelineLiability).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func openTaxMinor(t *testing.T, f assessmentFixture, liabilityID int64) int64 {
	t.Helper()
	var minor int64
	err := f.store.QueryRow(t.Context(), `SELECT coalesce(max(debit_minor-credit_minor),0)
		FROM liability_balance WHERE liability_id=$1 AND component='TAXLB'`, liabilityID).Scan(&minor)
	if err != nil {
		t.Fatal(err)
	}
	return minor
}

func timelineAt(t *testing.T, f assessmentFixture, cutoff time.Time) PrincipalTimeline {
	t.Helper()
	timeline, err := BuildPrincipalTimeline(t.Context(), f.store, f.Pack, timelineLiability, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	return timeline
}

func (f assessmentFixture) payValue(t *testing.T, reference, day string, minor int64) {
	t.Helper()
	payment := f.ClearedPayment(reference, minor)
	payment["value_date"] = day
	if err := f.service.ReceivePayment(t.Context(), paymentcontract.Source, reference, handoffJSON(t, payment)); err != nil {
		t.Fatal(err)
	}
}

type timelineLineSpec struct {
	account, side, component, taxType string
	amount                            int64
	accountID, liabilityID, creditID  int64
}

type timelineEntrySpec struct {
	source, kind, businessReference, effective string
	reverses                                   int64
	lines                                      []timelineLineSpec
}

func insertTimelineJournal(t *testing.T, f assessmentFixture, reference string, recordedAt time.Time, entries ...timelineEntrySpec) []int64 {
	t.Helper()
	ids := make([]int64, len(entries))
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var journalID int64
		err := tx.QueryRow(ctx, `INSERT INTO ledger_journal
			(journal_reference, recorded_at, posting_period, actor, pack_version)
			VALUES ($1,$2,'2026-02','system',$3) RETURNING id`,
			reference, recordedAt, f.Pack.Edition).Scan(&journalID)
		if err != nil {
			return err
		}
		for i, entry := range entries {
			var entryID int64
			err := tx.QueryRow(ctx, `INSERT INTO ledger_entry
				(journal_id, source, kind, business_reference, content_sha256, effective_on, currency, reverses_entry_id)
				VALUES ($1,$2,$3,$4,repeat('a',64),$5,$6,nullif($7::bigint,0)) RETURNING id`,
				journalID, entry.source, entry.kind, entry.businessReference, entry.effective,
				f.Pack.Currency, entry.reverses).Scan(&entryID)
			if err != nil {
				return err
			}
			ids[i] = entryID
			for n, line := range entry.lines {
				_, err := tx.Exec(ctx, `INSERT INTO ledger_line
					(entry_id,line_no,ledger_account,side,amount_minor,account_id,liability_id,credit_id,component,tax_type)
					VALUES ($1,$2,$3,$4,$5,nullif($6::bigint,0),nullif($7::bigint,0),nullif($8::bigint,0),$9,$10)`,
					entryID, n+1, line.account, line.side, line.amount, line.accountID, line.liabilityID,
					line.creditID, line.component, line.taxType)
				if err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestPrincipalTimelineShowsTenDaysThenReduced(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	payload := f.Handoff("TIMELINE", 1_000_000)
	payload["due_date"], payload["statutory_due_date"] = "2026-02-01", "2026-02-01"
	f.post(t, payload)
	f.payValue(t, "TIMELINE-PAY", "2026-02-11", 400_000)
	timeline := timelineAt(t, f, f.Clock.Now())
	assertTimeline(t, timeline,
		segmentWant{from: "2026-02-01", until: "2026-02-11", unpaid: "10000.00"},
		segmentWant{from: "2026-02-11", until: "", unpaid: "6000.00"})
	if days := daysBetween(t, timeline[0].From, timeline[0].Until); days != 10 {
		t.Fatalf("days at 10000.00 = %d, want 10", days)
	}
	assertTimelineEnd(t, timeline, openTaxMinor(t, f, liabilityIDAt(t, f)))
}

func TestPrincipalTimelineUsesCreditEffectiveDayBeforeRecording(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	payload := f.Handoff("BACKDATED", 1_000_000)
	payload["due_date"], payload["statutory_due_date"] = "2026-01-15", "2026-01-15"
	f.post(t, payload)
	f.payValue(t, "BACKDATED-PAY", "2026-01-25", 400_000)
	var recorded time.Time
	var effective string
	err := f.store.QueryRow(t.Context(), `SELECT j.recorded_at, to_char(c.effective_on,'YYYY-MM-DD')
		FROM receipt r JOIN credit c ON c.id=r.credit_id
		JOIN ledger_entry e ON e.id=r.entry_id JOIN ledger_journal j ON j.id=e.journal_id
		WHERE r.payment_reference=$1`, "BACKDATED-PAY").Scan(&recorded, &effective)
	if err != nil || !recorded.Equal(f.Clock.Now()) || effective != "2026-01-25" {
		t.Fatalf("payment recorded %v effective %q: %v", recorded, effective, err)
	}
	timeline := timelineAt(t, f, f.Clock.Now())
	assertTimeline(t, timeline,
		segmentWant{from: "2026-01-15", until: "2026-01-25", unpaid: "10000.00"},
		segmentWant{from: "2026-01-25", until: "", unpaid: "6000.00"})
}

func TestPrincipalTimelineUsesCreditEffectiveDayForAllocation(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	payload := f.Handoff("ALLOC-CREDIT", 1_000_000)
	payload["due_date"], payload["statutory_due_date"] = "2026-02-01", "2026-02-01"
	f.post(t, payload)
	liabilityID := liabilityIDAt(t, f)
	var accountID int64
	if err := f.store.QueryRow(t.Context(), `SELECT account_id FROM liability WHERE id=$1`, liabilityID).Scan(&accountID); err != nil {
		t.Fatal(err)
	}
	day := "2026-02-16"
	paymentRule, err := f.Pack.ResolvePostingRule(countrypack.PostingKey{Kind: "payment", BankAccount: "collections"}, day)
	if err != nil {
		t.Fatal(err)
	}
	allocationRule, err := f.Pack.ResolvePostingRule(countrypack.PostingKey{Kind: "allocation", TaxType: "vat", Component: "TAXLB"}, day)
	if err != nil {
		t.Fatal(err)
	}
	var creditID int64
	if err := f.store.QueryRow(t.Context(), `INSERT INTO credit (account_id,origin,origin_reference,effective_on)
		VALUES ($1,'payment','synthetic-payment','2026-02-05') RETURNING id`, accountID).Scan(&creditID); err != nil {
		t.Fatal(err)
	}
	ids := insertTimelineJournal(t, f, "JRN-ALLOC-CREDIT", f.Clock.Now(),
		timelineEntrySpec{
			source: paymentcontract.Source, kind: "payment", businessReference: "synthetic-payment",
			effective: "2026-02-05", lines: []timelineLineSpec{
				{account: paymentRule.Debit, side: "debit", amount: 400_000, taxType: "vat"},
				{account: paymentRule.Credit, side: "credit", amount: 400_000, accountID: accountID, creditID: creditID, taxType: "vat"},
			},
		},
		timelineEntrySpec{
			source: accountingSource, kind: "allocation", businessReference: "allocation/synthetic",
			effective: "2026-02-12", lines: []timelineLineSpec{
				{account: allocationRule.Debit, side: "debit", amount: 400_000, accountID: accountID, creditID: creditID, taxType: "vat"},
				{account: allocationRule.Credit, side: "credit", amount: 400_000, accountID: accountID,
					liabilityID: liabilityID, component: "TAXLB", taxType: "vat"},
			},
		})
	err = f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO allocation
			(entry_id,credit_id,liability_id,component,amount_minor,policy)
			VALUES ($1,$2,$3,'TAXLB',400000,'{}'::jsonb)`, ids[1], creditID, liabilityID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	timeline := timelineAt(t, f, f.Clock.Now())
	assertTimeline(t, timeline,
		segmentWant{from: "2026-02-01", until: "2026-02-05", unpaid: "10000.00"},
		segmentWant{from: "2026-02-05", until: "", unpaid: "6000.00"})
}

func TestPrincipalTimelineAppliesAssessmentReversalAndReplacement(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.post(t, f.Handoff("RET", 1_000_000))
	f.post(t, f.amendment(amendCause, 1_000_000, 700_000))
	timeline := timelineAt(t, f, f.Clock.Now())
	assertTimeline(t, timeline, segmentWant{from: "2026-02-20", until: "", unpaid: "7000.00"})
	assertTimelineEnd(t, timeline, openTaxMinor(t, f, liabilityIDAt(t, f)))
}

func TestPrincipalTimelineAppliesAllocationReversal(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	payload := f.Handoff("REVERSED-PAY", 1_000_000)
	payload["due_date"], payload["statutory_due_date"] = "2026-02-01", "2026-02-01"
	f.post(t, payload)
	f.payValue(t, "REVERSED-PAY", "2026-02-11", 400_000)
	var allocationEntryID, creditID, allocationID, liabilityID, accountID int64
	err := f.store.QueryRow(t.Context(), `SELECT a.entry_id,a.credit_id,a.id,a.liability_id,l.account_id
		FROM allocation a JOIN liability l ON l.id=a.liability_id`).
		Scan(&allocationEntryID, &creditID, &allocationID, &liabilityID, &accountID)
	if err != nil {
		t.Fatal(err)
	}
	rule, err := f.Pack.ResolvePostingRule(countrypack.PostingKey{Kind: "allocation_reversal", TaxType: "vat", Component: "TAXLB"}, "2026-02-16")
	if err != nil {
		t.Fatal(err)
	}
	ids := insertTimelineJournal(t, f, "JRN-ALLOCATION-REVERSAL", f.Clock.Now(), timelineEntrySpec{
		source: accountingSource, kind: "allocation_reversal", businessReference: "allocation/reversal",
		effective: "2026-02-16", reverses: allocationEntryID, lines: []timelineLineSpec{
			{account: rule.Debit, side: "debit", amount: 400_000, accountID: accountID,
				liabilityID: liabilityID, component: "TAXLB", taxType: "vat"},
			{account: rule.Credit, side: "credit", amount: 400_000, accountID: accountID, creditID: creditID, taxType: "vat"},
		},
	})
	err = f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO allocation
			(entry_id,credit_id,liability_id,component,amount_minor,policy,reverses_allocation_id)
			VALUES ($1,$2,$3,'TAXLB',400000,'{}'::jsonb,$4)`, ids[0], creditID, liabilityID, allocationID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	timeline := timelineAt(t, f, f.Clock.Now())
	assertTimeline(t, timeline, segmentWant{from: "2026-02-01", until: "", unpaid: "10000.00"})
	assertTimelineEnd(t, timeline, openTaxMinor(t, f, liabilityID))
}

type timelineHoldSpec struct {
	reference                     string
	kind                          string
	accountWide                   bool
	interest, penalty, collection bool
	from, until, state            string
}

func insertTimelineHold(t *testing.T, f assessmentFixture, spec timelineHoldSpec) {
	t.Helper()
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "RESET ROLE"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO accounting.hold
			(source,hold_reference,kind,account_id,liability_id,amount_minor,
			 stops_interest,stops_penalty,stops_collection,effective_from,effective_to,state,revision)
			SELECT 'urn:civiclevy:test',$1,$2,l.account_id,CASE WHEN $3 THEN NULL ELSE l.id END,NULL,
			 $4,$5,$6,$7::timestamptz,nullif($8,'')::timestamptz,$9,1
			FROM accounting.liability l WHERE l.liability_reference=$10`,
			spec.reference, spec.kind, spec.accountWide, spec.interest, spec.penalty, spec.collection,
			spec.from, spec.until, spec.state, timelineLiability); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "SET ROLE "+RuntimeRole)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPrincipalTimelineMarksHoldWindows(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	payload := f.Handoff("HELD", 1_000_000)
	payload["due_date"], payload["statutory_due_date"] = "2026-02-20", "2026-02-20"
	f.post(t, payload)
	penalty, collection := HoldStops{StopsPenalty: true}, HoldStops{StopsCollection: true}
	for _, spec := range []timelineHoldSpec{
		{reference: "DISPUTE", kind: "dispute", interest: true, penalty: true,
			from: "2026-02-22T00:00:00Z", until: "2026-02-25T00:00:00Z", state: "active"},
		{reference: "RELIEF", kind: "relief", accountWide: true, collection: true,
			from: "2026-02-24T00:00:00Z", state: "active"},
		{reference: "LIFTED-PAST", kind: "dispute", penalty: true,
			from: "2026-02-21T00:00:00Z", until: "2026-02-22T00:00:00Z", state: "lifted"},
		{reference: "LIFTED-OPEN", kind: "dispute", interest: true,
			from: "2026-02-26T00:00:00Z", state: "lifted"},
	} {
		insertTimelineHold(t, f, spec)
	}
	timeline := timelineAt(t, f, f.Clock.Now())
	assertTimeline(t, timeline,
		segmentWant{from: "2026-02-20", until: "2026-02-21", unpaid: "10000.00"},
		segmentWant{from: "2026-02-21", until: "2026-02-22", unpaid: "10000.00", stops: penalty},
		segmentWant{from: "2026-02-22", until: "2026-02-24", unpaid: "10000.00",
			stops: HoldStops{StopsInterest: true, StopsPenalty: true}},
		segmentWant{from: "2026-02-24", until: "2026-02-25", unpaid: "10000.00",
			stops: HoldStops{StopsInterest: true, StopsPenalty: true, StopsCollection: true}},
		segmentWant{from: "2026-02-25", until: "", unpaid: "10000.00", stops: collection})
}

func TestPrincipalTimelineUsesDueDateRecordedByCutoff(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.post(t, f.Handoff("DUE-CHANGE", 1_000_000))
	liabilityID := liabilityIDAt(t, f)
	changedAt := f.Clock.Now().Add(time.Hour)
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO liability_due_date (liability_id,due_on,statutory_due_on,cause,recorded_at)
			VALUES ($1,'2026-02-25','2026-02-20','extension',$2)`, liabilityID, changedAt)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	before := timelineAt(t, f, changedAt.Add(-time.Nanosecond))
	assertTimeline(t, before, segmentWant{from: "2026-02-20", until: "", unpaid: "10000.00"})
	after := timelineAt(t, f, changedAt)
	assertTimeline(t, after, segmentWant{from: "2026-02-25", until: "", unpaid: "10000.00"})
}

func TestPrincipalTimelineRefusesInvalidInputsAndEmptyCutoff(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	now := f.Clock.Now()
	cases := []struct {
		name string
		call func() error
	}{
		{"missing database", func() error {
			_, err := BuildPrincipalTimeline(t.Context(), nil, f.Pack, timelineLiability, now)
			return err
		}},
		{"missing pack", func() error {
			_, err := BuildPrincipalTimeline(t.Context(), f.store, nil, timelineLiability, now)
			return err
		}},
		{"blank currency", func() error {
			_, err := BuildPrincipalTimeline(t.Context(), f.store, &countrypack.Pack{Currency: " "}, timelineLiability, now)
			return err
		}},
		{"zero cutoff", func() error {
			_, err := BuildPrincipalTimeline(t.Context(), f.store, f.Pack, timelineLiability, time.Time{})
			return err
		}},
		{"blank reference", func() error {
			_, err := BuildPrincipalTimeline(t.Context(), f.store, f.Pack, " ", now)
			return err
		}},
	}
	for _, tc := range cases {
		if err := tc.call(); !errors.Is(err, domain.ErrInvalid) {
			t.Fatalf("%s error = %v, want invalid", tc.name, err)
		}
	}
	if _, err := BuildPrincipalTimeline(t.Context(), f.store, f.Pack, "missing", now); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing liability error = %v, want not found", err)
	}
	f.post(t, f.Handoff("EARLY-CUTOFF", 100))
	early := timelineAt(t, f, time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC))
	if len(early) != 0 {
		t.Fatalf("timeline before first recording = %s, want empty", formatTimeline(early))
	}
}

func TestPrincipalTimelineAssemblesChangesAndHolds(t *testing.T) {
	t.Parallel()
	pack := &countrypack.Pack{Currency: "XTS", FractionalDigits: 2}
	changes := []principalChange{
		{day: "2026-01-05", delta: 0},
		{day: "2026-01-03", delta: -40},
		{day: "2026-01-01", delta: 100},
		{day: "2025-12-20", delta: 50},
		{day: "2026-01-03", delta: -10},
	}
	interest := HoldStops{StopsInterest: true}
	holds := []holdWindow{
		{from: "2025-12-01", until: "", stops: interest},
		{from: "2026-01-02", until: "2026-01-04", stops: HoldStops{StopsPenalty: true}},
		{from: "2026-01-02", until: "2026-01-03", stops: HoldStops{StopsCollection: true}},
		{from: "2026-01-05", until: "2026-01-06", stops: interest},
	}
	timeline, err := assemblePrincipalTimeline(pack, "2026-01-01", changes, holds)
	if err != nil {
		t.Fatal(err)
	}
	assertTimeline(t, timeline,
		segmentWant{from: "2026-01-01", until: "2026-01-02", unpaid: "1.50", stops: interest},
		segmentWant{from: "2026-01-02", until: "2026-01-03", unpaid: "1.50",
			stops: HoldStops{StopsInterest: true, StopsPenalty: true, StopsCollection: true}},
		segmentWant{from: "2026-01-03", until: "2026-01-04", unpaid: "1.00",
			stops: HoldStops{StopsInterest: true, StopsPenalty: true}},
		segmentWant{from: "2026-01-04", until: "", unpaid: "1.00", stops: interest})
	if _, err := assemblePrincipalTimeline(nil, "2026-01-01", nil, nil); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("nil pack error = %v, want invalid", err)
	}
	if _, err := assemblePrincipalTimeline(&countrypack.Pack{Currency: "XTS", FractionalDigits: 2}, "bad", nil, nil); err == nil {
		t.Fatal("invalid due day accepted")
	}
}

func TestPrincipalTimelineHoldWindowDays(t *testing.T) {
	t.Parallel()
	pack := &countrypack.Pack{Timezone: "Etc/GMT-2"}
	from := time.Date(2026, 2, 22, 23, 0, 0, 0, time.UTC)
	midnight := time.Date(2026, 2, 24, 22, 0, 0, 0, time.UTC)
	midday := time.Date(2026, 2, 25, 5, 0, 0, 0, time.UTC)
	cases := []struct {
		name, kind, from, until string
		window                  *time.Time
		empty                   bool
	}{
		{"midnight end is exclusive", holdDisputeKind, "2026-02-23", "2026-02-25", &midnight, false},
		{"midday end covers the day", holdDisputeKind, "2026-02-23", "2026-02-26", &midday, false},
		{"relief resumes on lift day", reliefKind, "2026-02-23", "2026-02-25", &midday, false},
		{"open ended", holdDisputeKind, "2026-02-23", "", nil, false},
		{"empty window", holdDisputeKind, "", "", &from, true},
	}
	for _, tc := range cases {
		window := tc.window
		gotFrom, gotUntil, err := holdWindowDays(pack, tc.kind, from, window)
		if err != nil {
			t.Fatal(err)
		}
		if tc.empty {
			if gotFrom != "" || gotUntil != "" {
				t.Fatalf("%s = %q..%q, want empty", tc.name, gotFrom, gotUntil)
			}
			continue
		}
		if gotFrom != tc.from || gotUntil != tc.until {
			t.Fatalf("%s = %q..%q, want %q..%q", tc.name, gotFrom, gotUntil, tc.from, tc.until)
		}
	}
}

func TestPrincipalTimelineMarksHoldSlices(t *testing.T) {
	t.Parallel()
	pack := &countrypack.Pack{Currency: "XTS", FractionalDigits: 2}
	slice := int64(3_500_000)
	holds := []holdWindow{
		{from: "2026-01-01", until: "", amount: &slice,
			stops: HoldStops{StopsInterest: true, StopsPenalty: true}},
	}
	changes := []principalChange{{day: "2026-01-01", delta: 5_000_000}, {day: "2026-01-10", delta: -2_000_000}}
	timeline, err := assemblePrincipalTimeline(pack, "2026-01-01", changes, holds)
	if err != nil {
		t.Fatal(err)
	}
	if len(timeline) != 2 {
		t.Fatalf("timeline = %s, want two segments", formatTimeline(timeline))
	}
	first, second := timeline[0], timeline[1]
	if first.Stops != (HoldStops{StopsInterest: true, StopsPenalty: true}) ||
		first.Held != (HoldSlices{Interest: 3_500_000, Penalty: 3_500_000}) {
		t.Fatalf("first held slice = %+v %+v", first.Stops, first.Held)
	}
	if second.Unpaid.String() != "30000.00" ||
		second.Held != (HoldSlices{Interest: 3_000_000, Penalty: 3_000_000}) {
		t.Fatalf("capped held slice = %s %+v", formatSegment(second), second.Held)
	}
	whole, err := assemblePrincipalTimeline(pack, "2026-01-01",
		[]principalChange{{day: "2026-01-01", delta: 5_000_000}},
		[]holdWindow{{from: "2026-01-01", until: "", stops: HoldStops{StopsCollection: true}}})
	if err != nil || len(whole) != 1 || whole[0].Held != (HoldSlices{Collection: 5_000_000}) {
		t.Fatalf("whole liability hold = %s, %v", formatTimeline(whole), err)
	}
}

func TestOverlappingHoldsAccumulateSeparatelyByStop(t *testing.T) {
	t.Parallel()
	first, second := int64(30), int64(50)
	stops, held, _ := holdMarksOn("2026-01-10", []holdWindow{
		{from: "2026-01-01", amount: &first, stops: HoldStops{StopsInterest: true, StopsPenalty: true}},
		{from: "2026-01-10", amount: &second, stops: HoldStops{StopsInterest: true, StopsCollection: true}},
	}, 75)
	if !stops.StopsInterest || held != (HoldSlices{Interest: 75, Penalty: 30, Collection: 50}) {
		t.Fatalf("overlapping holds = %+v, %+v", stops, held)
	}
}

func TestPrincipalTimelineLastValueEqualsOpenTax(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	ctx := t.Context()
	f.post(t, f.Handoff("PROPERTY", 100_000))
	liabilityID := liabilityIDAt(t, f)
	var accountID int64
	var liabilityAccount, counterAccount string
	err := f.store.QueryRow(ctx, `SELECT l.account_id,
		(SELECT code FROM ledger_account WHERE taxpayer_level AND leaf AND active AND component='TAXLB' ORDER BY code LIMIT 1),
		(SELECT code FROM ledger_account WHERE NOT taxpayer_level AND leaf AND active ORDER BY code LIMIT 1)
		FROM liability l WHERE l.id=$1`, liabilityID).Scan(&accountID, &liabilityAccount, &counterAccount)
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewPCG(41, 97))
	base := f.Clock.Now().Add(time.Hour)
	outstanding := int64(100_000)
	type event struct {
		recordedAt time.Time
		delta      int64
	}
	var events []event
	for i := range 24 {
		recordedAt := base.Add(time.Duration(i) * time.Hour)
		var delta int64
		if rng.IntN(2) == 0 || outstanding == 0 {
			delta = int64(rng.IntN(50_000) + 1)
		} else {
			delta = -int64(rng.IntN(int(outstanding)) + 1)
		}
		day := fmt.Sprintf("2026-%02d-%02d", 1+rng.IntN(2), 1+rng.IntN(28))
		lines := []timelineLineSpec{
			{account: liabilityAccount, side: "debit", amount: delta, accountID: accountID,
				liabilityID: liabilityID, component: "TAXLB", taxType: "vat"},
			{account: counterAccount, side: "credit", amount: delta},
		}
		if delta < 0 {
			lines = []timelineLineSpec{
				{account: counterAccount, side: "debit", amount: -delta},
				{account: liabilityAccount, side: "credit", amount: -delta, accountID: accountID,
					liabilityID: liabilityID, component: "TAXLB", taxType: "vat"},
			}
		}
		insertTimelineJournal(t, f, fmt.Sprintf("JRN-PROPERTY-%03d", i), recordedAt, timelineEntrySpec{
			source: accountingSource, kind: "adjustment", businessReference: fmt.Sprintf("property/%03d", i),
			effective: day, lines: lines,
		})
		events = append(events, event{recordedAt: recordedAt, delta: delta})
		outstanding += delta
	}
	cutoffs := []time.Time{f.Clock.Now()}
	for _, item := range events {
		cutoffs = append(cutoffs, item.recordedAt)
	}
	cutoffs = append(cutoffs, base.Add(time.Duration(len(events)+1)*time.Hour))
	expected := int64(100_000)
	for i, cutoff := range cutoffs {
		if i > 0 && i <= len(events) {
			expected += events[i-1].delta
		}
		timeline := timelineAt(t, f, cutoff)
		assertTimelineShape(t, timeline, "2026-02-20")
		assertTimelineEnd(t, timeline, expected)
	}
	final := timelineAt(t, f, cutoffs[len(cutoffs)-1])
	projected := openTaxMinor(t, f, liabilityID)
	if projected != outstanding {
		t.Fatalf("projection open tax = %d, generated outstanding = %d", projected, outstanding)
	}
	assertTimelineEnd(t, final, projected)
}
