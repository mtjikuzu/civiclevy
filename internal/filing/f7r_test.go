package filing_test

import (
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestF7rChannelShareCountsNinetyElectronicOfOneHundredFiled(t *testing.T) {
	t.Parallel()
	st, _ := f6iOpenStore(t)
	f6iSeedHundredObligations(t, st)
	at := time.Date(2027, 1, 15, 9, 0, 0, 0, time.UTC)
	for n := 81; n <= 100; n++ {
		channel := filing.ReturnChannelPortal
		if n > 90 {
			channel = filing.ReturnChannelCounter
		}
		id := fmt.Sprintf("%03d", n)
		f6iSeedFiledReturn(t, st, f6iFiledReturnSpec{
			returnRef: "return-perf-" + id, registration: "typereg-perf-" + id, obligation: "ob-perf-" + id,
			kind: "original", state: "submitted", channel: channel, filedAt: at, filedOn: "2027-01-15",
		})
	}
	if _, err := st.Exec(t.Context(), `UPDATE obligation o SET state = 'filed', filed_return = tr.reference,
		first_filed_on = '2027-01-15' FROM tax_return tr WHERE tr.obligation = o.reference AND o.state = 'open'`); err != nil {
		t.Fatal(err)
	}
	f6iSeedView(t, st, "unfiled", "vat", "large")
	f6iSeedObligation(t, st, "unfiled", "unfiled", "2026-12-01", "2027-01-20", "open")
	f6jBuildSnapshot(t, st, f1dReferencePack(t), at)
	snapshot, rows := f6iLoadRows(t, st)
	f6iAssertMeasures(t, rows, "vat", "large", map[string][2]int64{
		filing.PerformanceMeasureFiledElectronically: {90, 101},
	})
	if len(snapshot.ChannelRows) != 1 {
		t.Fatalf("channel rows = %+v, want one group", snapshot.ChannelRows)
	}
	row := snapshot.ChannelRows[0]
	if row.Electronic != 90 || row.Filed != 100 ||
		!maps.Equal(row.ByChannel, map[string]int64{"api": 80, "portal": 10, "counter": 10}) {
		t.Fatalf("channel share = %+v, want 90/100 electronic and 10/100 counter", row)
	}
}

func TestF7rPaperTurnaroundTotalsLocalDaysAndCountsOnlyCompletedSteps(t *testing.T) {
	t.Parallel()
	st, _ := f6iOpenStore(t)
	pack := f1dReferencePack(t)
	pack.Timezone = "Africa/Windhoek"
	// 23:00 UTC is already the next statutory day. Delays are 2, 4 and 6 days.
	for i, day := range []int{2, 4, 6} {
		ref := fmt.Sprintf("paper-%d", i)
		f6iSeedView(t, st, ref, "vat", "small")
		f6iSeedObligation(t, st, ref, ref, "2026-12-01", "2027-01-20", "filed")
		f6iSeedFiledReturn(t, st, f6iFiledReturnSpec{
			returnRef: ref, registration: ref, obligation: ref, kind: "original",
			state: "replaced", channel: filing.ReturnChannelCounter, filedOn: "2027-01-01",
			filedAt: time.Date(2027, 1, day, 23, 0, 0, 0, time.UTC),
		})
	}
	f7rSeedPostings(t, st)
	f6jBuildSnapshot(t, st, pack, time.Date(2027, 1, 10, 23, 0, 0, 0, time.UTC))
	snapshot, _ := f6iLoadRows(t, st)
	if len(snapshot.ChannelRows) != 1 {
		t.Fatalf("channel rows = %+v, want one group", snapshot.ChannelRows)
	}
	row := snapshot.ChannelRows[0]
	if row.Office != "A" || row.ReturnType != "vat_monthly" || row.Filed != 3 ||
		row.CaptureDays != 12 || row.CaptureCount != 3 || row.PostingDays != 17 || row.PostingCount != 2 {
		t.Fatalf("turnaround = %+v, want 12/3 for capture and 17/2 for posting", row)
	}
}

func f7rSeedPostings(t *testing.T, st *store.Store) {
	t.Helper()
	// One auto-corrected return, one later amendment and one post beyond cutoff.
	for i, kind := range []string{"auto_correction", "taxpayer_amendment"} {
		f6iSeedVersion(t, st, f6iVersionSpec{
			returnRef: fmt.Sprintf("paper-%d", i), version: 2, kind: kind, state: "posted",
			channel: filing.ReturnChannelCounter, filedOn: "2027-01-01",
			filedAt: time.Date(2027, 1, 7, 9, 0, 0, 0, time.UTC),
		})
	}
	if _, err := st.Exec(t.Context(), `INSERT INTO return_version_history
		("return", version_no, sequence, from_state, to_state, cause, recorded_at)
		SELECT ref, version, 1, 'handed_over', 'posted', 'acknowledgement', instant::timestamptz
		FROM (VALUES ('paper-0', 2, '2027-01-07 23:00Z'), ('paper-1', 1, '2027-01-10 23:00Z'),
		             ('paper-1', 2, '2027-01-10 23:00Z'), ('paper-2', 1, '2027-01-10 23:01Z'))
		AS posts(ref, version, instant)`); err != nil {
		t.Fatal(err)
	}
}

func TestF7rOutstandingReceiptsSplitByIntakeOfficeAndReturnType(t *testing.T) {
	t.Parallel()
	st, _ := f6iOpenStore(t)
	f6iSeedView(t, st, "reg", "vat", "small")
	for i, ref := range []string{"first", "second", "third", "future"} {
		f6iSeedObligation(t, st, ref, "reg", fmt.Sprintf("2026-%02d-01", 9+i), "2027-01-20", "filed")
	}
	if _, err := st.Exec(t.Context(), `
		UPDATE obligation SET return_type = 'vat_quarterly' WHERE reference = 'third';
		INSERT INTO filing_receipt (reference, kind, serial, digest, issued_at, credential_reference, credential)
		SELECT reference, 'fact_of_filing', reference, repeat('a', 64),
		       CASE WHEN reference = 'future' THEN '2027-01-03' ELSE '2027-01-01' END::timestamptz,
		       reference, 'signed' FROM obligation;
		INSERT INTO paper_document (reference, receipt, registration_reference, return_type,
		                            obligation, stamp_date, office, capture_mode, received_by)
		SELECT reference, reference, registration_reference, return_type, reference, '2027-01-01',
		       CASE WHEN reference = 'first' THEN 'A' ELSE 'B' END, 'single', 'intake'
		FROM obligation`); err != nil {
		t.Fatal(err)
	}
	f6jBuildSnapshot(t, st, f1dReferencePack(t), time.Date(2027, 1, 2, 2, 0, 0, 0, time.UTC))
	snapshot, _ := f6iLoadRows(t, st)
	want := []string{"A/vat_monthly", "B/vat_monthly", "B/vat_quarterly"}
	if len(snapshot.ChannelRows) != len(want) {
		t.Fatalf("channel rows = %+v, want %v", snapshot.ChannelRows, want)
	}
	for i, row := range snapshot.ChannelRows {
		if row.Office+"/"+row.ReturnType != want[i] || row.Filed != 1 || row.ByChannel["counter"] != 1 ||
			row.CaptureCount != 0 || row.PostingCount != 0 || row.CaptureDays != 0 || row.PostingDays != 0 {
			t.Fatalf("channel row = %+v, want one pending receipt for %s", row, want[i])
		}
	}
}
