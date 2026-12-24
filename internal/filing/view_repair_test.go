package filing_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/jobs"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type testRepairJobs struct {
	st    *store.Store
	clock clock.Clock
}

func (j testRepairJobs) Claim(ctx context.Context, key filing.RepairJobKey, cutoff time.Time) (filing.RepairJobLease, error) {
	lease, err := jobs.Claim(ctx, j.st, j.clock,
		jobs.Key{Job: key.Job, Scope: key.Scope, Window: key.Window}, cutoff)
	if err != nil || lease == nil {
		return nil, err
	}
	return testRepairLease{Lease: lease}, nil
}

type testRepairLease struct {
	*jobs.Lease
}

func newRepairHarness(t *testing.T, reader filing.SnapshotReader, c clock.Clock) (*filing.ViewReceiver, *filing.ViewRepairer, *store.Store, *store.Store) {
	t.Helper()
	registry, st := openFilingTestStores(t)
	projector := filing.NewViewProjector(reader, c)
	inbox := filing.NewInbox(st, c, filing.WithInboxApply(projector.Apply))
	receiver := filing.NewViewReceiver(inbox)
	repairer := filing.NewViewRepairer(st, testRepairJobs{st: st, clock: c}, reader, c)
	return receiver, repairer, registry, st
}

func versionedSnapshot(ref string, version int) filing.Snapshot {
	snap := monthlySnapshot(ref)
	snap.Facts.DetailsVersion = version
	snap.Facts.Revision = version + 1
	return snap
}

func setReaderSnapshot(reader *fakeSnapshotReader, ref string, snap filing.Snapshot) {
	reader.mu.Lock()
	reader.responses[ref] = snapshotResponse{snapshot: snap}
	reader.mu.Unlock()
}

func setReaderError(reader *fakeSnapshotReader, ref string, err error) {
	reader.mu.Lock()
	reader.responses[ref] = snapshotResponse{err: err}
	reader.mu.Unlock()
}

func detailsEventAtVersion(t *testing.T, id, registration string, version int) filing.Event {
	t.Helper()
	payload := validInboxPayload(filing.EventTypeDetailsApproved, map[string]any{
		"target": registration, "registration_reference": registration, "ordering_key": registration,
		"detail_change": map[string]any{
			"effective_date": "2026-12-15", "version": version, "corrects_version": version - 1,
		},
	})
	return filing.Event{
		ID: id, Source: "urn:civiclevy:registry", Type: filing.EventTypeDetailsApproved,
		Subject: registration, Time: inboxInstant, Data: inboxPayload(t, payload),
	}
}

func runViewCommand(ctx context.Context, st *store.Store, ref string) error {
	return st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := filing.RequireReadyView(ctx, tx, ref)
		return err
	})
}

func assertViewNotReadyConflict(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("command = nil, want 409 registration_view_not_ready")
	}
	var conflict domain.ConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("command error = %T %v, want ConflictError", err, err)
	}
	info := conflict.Conflict()
	if info.Reason != domain.ReasonRegistrationViewNotReady || info.Pointer != "/registration_reference" || info.Detail == "" {
		t.Fatalf("conflict = %+v, want registration_view_not_ready at /registration_reference", info)
	}
	if got := api.Status(err); got != 409 {
		t.Fatalf("status = %d, want 409", got)
	}
}

func assertViewCommandRefusedUnchanged(t *testing.T, st *store.Store, ref string) {
	t.Helper()
	before := readViewFingerprint(t, st, ref)
	assertViewNotReadyConflict(t, runViewCommand(t.Context(), st, ref))
	if after := readViewFingerprint(t, st, ref); after != before {
		t.Fatalf("refused command changed snapshot: before=%+v after=%+v", before, after)
	}
}

type viewFingerprint struct {
	view        storedView
	facts, rows int
}

func readViewFingerprint(t *testing.T, st *store.Store, ref string) viewFingerprint {
	t.Helper()
	fp := viewFingerprint{view: readStoredView(t, st, ref)}
	if err := st.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM registration_view_fact WHERE registration_reference = $1),
		        (SELECT count(*) FROM inbox_event)`, ref).Scan(&fp.facts, &fp.rows); err != nil {
		t.Fatalf("read view fingerprint counts: %v", err)
	}
	return fp
}

func completedRepairJobs(t *testing.T, registry *store.Store, ref string) int {
	t.Helper()
	var count int
	if err := registry.QueryRow(t.Context(),
		`SELECT count(*) FROM job_run
		 WHERE job = $1 AND scope = $2 AND completed_at IS NOT NULL`,
		filing.ViewRepairJob, ref).Scan(&count); err != nil {
		t.Fatalf("count completed repair jobs for %s: %v", ref, err)
	}
	return count
}

func makeReadyVersion(t *testing.T, receiver *filing.ViewReceiver, reader *fakeSnapshotReader, ref string) {
	t.Helper()
	setReaderSnapshot(reader, ref, versionedSnapshot(ref, 2))
	if err := receiver.Receive(t.Context(), filing.Destination,
		viewStartEvent(t, "evt-start-"+ref, ref)); err != nil {
		t.Fatalf("receive start for %s: %v", ref, err)
	}
}

func makeStaleGap(t *testing.T, receiver *filing.ViewReceiver, reader *fakeSnapshotReader, ref string) {
	t.Helper()
	makeReadyVersion(t, receiver, reader, ref)
	if err := receiver.Receive(t.Context(), filing.Destination,
		detailsEventAtVersion(t, "evt-gap-"+ref, ref, 4)); err != nil {
		t.Fatalf("receive gap event for %s: %v", ref, err)
	}
}

func TestF1cDetailGapMarksViewStaleAndRefusesCommand(t *testing.T) {
	t.Parallel()
	const ref = "typereg-1"
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		ref: {snapshot: versionedSnapshot(ref, 2)},
	}}
	receiver, st := newTestViewReceiver(t, reader)
	setReaderSnapshot(reader, ref, versionedSnapshot(ref, 2))
	if err := receiver.Receive(t.Context(), filing.Destination,
		viewStartEvent(t, "evt-start-1", ref)); err != nil {
		t.Fatalf("receive start: %v", err)
	}
	if err := runViewCommand(t.Context(), st, ref); err != nil {
		t.Fatalf("command on ready view = %v, want success", err)
	}
	ready := readStoredView(t, st, ref)
	if ready.viewState != filing.ViewReady || ready.detailsVersion != 2 {
		t.Fatalf("ready view = %+v, want ready at version 2", ready)
	}

	updated := versionedSnapshot(ref, 4)
	updated.Cutoff = inboxInstant.Add(time.Minute)
	updated.Facts.Frequency = "quarterly"
	setReaderSnapshot(reader, ref, updated)
	if err := receiver.Receive(t.Context(), filing.Destination,
		detailsEventAtVersion(t, "evt-gap-1", ref, 4)); err != nil {
		t.Fatalf("receive gap event: %v", err)
	}
	if reader.calls != 1 {
		t.Fatalf("snapshot reads after gap = %d, want only the start read", reader.calls)
	}
	stale := readStoredView(t, st, ref)
	if stale.viewState != filing.ViewStale || stale.detailsVersion != 4 ||
		stale.frequency != ready.frequency || stale.owner != ready.owner {
		t.Fatalf("stale view = %+v, want stale at required version 4 with held facts", stale)
	}
	loaded, found, err := filing.LoadRegistrationView(t.Context(), st, ref)
	if err != nil || !found || loaded.ViewState != filing.ViewStale ||
		loaded.Frequency != ready.frequency || loaded.OwnerPrincipal != ready.owner {
		t.Fatalf("existing read = %+v found=%v err=%v, want stale held view", loaded, found, err)
	}
	assertViewCommandRefusedUnchanged(t, st, ref)
}

func TestF1cRepairJobRestoresFreshSnapshotAndStaysStaleOnOlder(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(inboxInstant)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{}}
	receiver, repairer, registry, st := newRepairHarness(t, reader, c)

	const fresh = "typereg-fresh"
	makeStaleGap(t, receiver, reader, fresh)
	updated := versionedSnapshot(fresh, 4)
	updated.Cutoff = inboxInstant.Add(time.Minute)
	updated.Facts.Frequency = "quarterly"
	updated.Office = "C"
	setReaderSnapshot(reader, fresh, updated)

	result, err := repairer.RepairRegistration(t.Context(), fresh)
	if err != nil || result.Status != filing.ViewRepairRestored {
		t.Fatalf("repair fresh = %+v, %v, want restored", result, err)
	}
	restored := readStoredView(t, st, fresh)
	if restored.viewState != filing.ViewReady || restored.detailsVersion != 4 ||
		restored.sourceRevision != 5 || restored.frequency != "quarterly" ||
		restored.office != "C" || !restored.cutoff.Equal(updated.Cutoff) {
		t.Fatalf("restored view = %+v, want ready version 4 from snapshot", restored)
	}
	if err := runViewCommand(t.Context(), st, fresh); err != nil {
		t.Fatalf("command after repair = %v, want success", err)
	}
	if got := completedRepairJobs(t, registry, fresh); got != 1 {
		t.Fatalf("completed repair jobs = %d, want 1", got)
	}
	repeated, err := repairer.RepairRegistration(t.Context(), fresh)
	if err != nil || repeated.Status != filing.ViewRepairSkipped {
		t.Fatalf("repeated repair = %+v, %v, want skipped claimed window", repeated, err)
	}
	if got := readStoredView(t, st, fresh); got.revision != restored.revision {
		t.Fatalf("repeated repair changed view revision %d -> %d", restored.revision, got.revision)
	}

	for i, tc := range []struct {
		name string
		snap func(string) filing.Snapshot
	}{
		{"lower detail version", func(ref string) filing.Snapshot {
			s := versionedSnapshot(ref, 3)
			s.Cutoff = inboxInstant.Add(time.Minute)
			return s
		}},
		{"lower source revision", func(ref string) filing.Snapshot {
			s := versionedSnapshot(ref, 4)
			s.Facts.Revision = 2
			s.Cutoff = inboxInstant.Add(time.Minute)
			return s
		}},
		{"older cutoff", func(ref string) filing.Snapshot {
			s := versionedSnapshot(ref, 4)
			s.Cutoff = inboxInstant.Add(-time.Minute)
			return s
		}},
	} {
		ref := fmt.Sprintf("typereg-older-%d", i)
		makeStaleGap(t, receiver, reader, ref)
		setReaderSnapshot(reader, ref, tc.snap(ref))
		before := readViewFingerprint(t, st, ref)
		result, err := repairer.RepairRegistration(t.Context(), ref)
		if err != nil || result.Status != filing.ViewRepairStale {
			t.Fatalf("%s repair = %+v, %v, want stale", tc.name, result, err)
		}
		if after := readViewFingerprint(t, st, ref); after != before {
			t.Fatalf("%s older snapshot changed view: before=%+v after=%+v", tc.name, before, after)
		}
		assertViewCommandRefusedUnchanged(t, st, ref)
	}
}

func TestF1cNextEventRestoresStaleViewAndRefusesOlderSnapshot(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(inboxInstant)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{}}
	receiver, _, _, st := newRepairHarness(t, reader, c)

	const activationRef = "typereg-activation"
	makeStaleGap(t, receiver, reader, activationRef)
	activationSnap := versionedSnapshot(activationRef, 4)
	activationSnap.Cutoff = inboxInstant.Add(time.Minute)
	activationSnap.Facts.Frequency = "quarterly"
	setReaderSnapshot(reader, activationRef, activationSnap)
	if err := receiver.Receive(t.Context(), filing.Destination,
		viewActivationEvent(t, "evt-activate-1", activationRef)); err != nil {
		t.Fatalf("receive activation on stale view: %v", err)
	}
	restored := readStoredView(t, st, activationRef)
	if restored.viewState != filing.ViewReady || restored.detailsVersion != 4 || restored.frequency != "quarterly" {
		t.Fatalf("view after activation repair = %+v, want ready version 4", restored)
	}
	if err := runViewCommand(t.Context(), st, activationRef); err != nil {
		t.Fatalf("command after activation repair = %v", err)
	}

	const boundRef = "typereg-bound"
	makeStaleGap(t, receiver, reader, boundRef)
	boundSnap := versionedSnapshot(boundRef, 4)
	boundSnap.Cutoff = inboxInstant.Add(time.Minute)
	setReaderSnapshot(reader, boundRef, boundSnap)
	bound := boundEvent(t, "evt-bound-repair", map[string]any{
		"target": "party-1", "actor": "principal-final",
	})
	if err := receiver.Receive(t.Context(), filing.Destination, bound); err != nil {
		t.Fatalf("receive account_bound on stale view: %v", err)
	}
	boundView := readStoredView(t, st, boundRef)
	if boundView.viewState != filing.ViewReady || boundView.detailsVersion != 4 || boundView.owner != "principal-final" {
		t.Fatalf("view after account_bound repair = %+v, want ready version 4 with new owner", boundView)
	}

	const olderRef = "typereg-next-older"
	makeStaleGap(t, receiver, reader, olderRef)
	older := versionedSnapshot(olderRef, 3)
	older.Cutoff = inboxInstant.Add(2 * time.Minute)
	setReaderSnapshot(reader, olderRef, older)
	if err := receiver.Receive(t.Context(), filing.Destination,
		viewActivationEvent(t, "evt-activate-older", olderRef)); err != nil {
		t.Fatalf("receive activation with older snapshot: %v", err)
	}
	if got := readStoredView(t, st, olderRef); got.viewState != filing.ViewStale || got.detailsVersion != 4 {
		t.Fatalf("view after older next event = %+v, want stale at version 4", got)
	}

	const nextDetailsRef = "typereg-next-details"
	makeStaleGap(t, receiver, reader, nextDetailsRef)
	nextDetails := versionedSnapshot(nextDetailsRef, 5)
	nextDetails.Cutoff = inboxInstant.Add(time.Minute)
	setReaderSnapshot(reader, nextDetailsRef, nextDetails)
	if err := receiver.Receive(t.Context(), filing.Destination,
		detailsEventAtVersion(t, "evt-details-5", nextDetailsRef, 5)); err != nil {
		t.Fatalf("receive details on stale view: %v", err)
	}
	if got := readStoredView(t, st, nextDetailsRef); got.viewState != filing.ViewReady || got.detailsVersion != 5 {
		t.Fatalf("view after details repair = %+v, want ready at version 5", got)
	}
}

func TestF1cFailedSnapshotReadsMarkViewStale(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(inboxInstant)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{}}
	receiver, repairer, _, st := newRepairHarness(t, reader, c)

	const failedRef = "typereg-failed"
	makeReadyVersion(t, receiver, reader, failedRef)
	setReaderError(reader, failedRef, errors.New("snapshot unavailable"))
	if err := receiver.Receive(t.Context(), filing.Destination,
		viewActivationEvent(t, "evt-activate-fail", failedRef)); err != nil {
		t.Fatalf("receive activation with failed snapshot: %v", err)
	}
	if got := readStoredView(t, st, failedRef); got.viewState != filing.ViewStale || got.detailsVersion != 2 {
		t.Fatalf("view after failed activation snapshot = %+v, want stale", got)
	}
	assertViewCommandRefusedUnchanged(t, st, failedRef)
	setReaderSnapshot(reader, failedRef, versionedSnapshot(failedRef, 4))
	if result, err := repairer.RepairRegistration(t.Context(), failedRef); err != nil || result.Status != filing.ViewRepairRestored {
		t.Fatalf("repair after failed snapshot = %+v, %v", result, err)
	}

	const detailFailedRef = "typereg-detail-failed"
	makeReadyVersion(t, receiver, reader, detailFailedRef)
	setReaderError(reader, detailFailedRef, errors.New("snapshot unavailable"))
	if err := receiver.Receive(t.Context(), filing.Destination,
		detailsEventAtVersion(t, "evt-details-fail", detailFailedRef, 3)); err != nil {
		t.Fatalf("receive details with failed snapshot: %v", err)
	}
	if got := readStoredView(t, st, detailFailedRef); got.viewState != filing.ViewStale || got.detailsVersion != 3 {
		t.Fatalf("view after failed details snapshot = %+v, want stale at required version 3", got)
	}
}

func TestF1cDetailsRefreshRejectsBadSnapshots(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(inboxInstant)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{}}
	receiver, _, _, st := newRepairHarness(t, reader, c)
	for i, tc := range []struct {
		name string
		snap func(string) filing.Snapshot
	}{
		{"mismatched snapshot", func(string) filing.Snapshot {
			s := versionedSnapshot("other", 3)
			s.Cutoff = inboxInstant.Add(time.Minute)
			return s
		}},
		{"missing evidence", func(ref string) filing.Snapshot {
			return filing.Snapshot{
				RegistrationReference: ref, Date: "2026-12-15", Cutoff: inboxInstant.Add(time.Minute),
				Eligibility: filing.SnapshotMissingEvidence,
			}
		}},
		{"older detail snapshot", func(ref string) filing.Snapshot {
			s := versionedSnapshot(ref, 2)
			s.Cutoff = inboxInstant.Add(time.Minute)
			return s
		}},
	} {
		ref := fmt.Sprintf("typereg-details-fail-%d", i)
		makeReadyVersion(t, receiver, reader, ref)
		setReaderSnapshot(reader, ref, tc.snap(ref))
		if err := receiver.Receive(t.Context(), filing.Destination,
			detailsEventAtVersion(t, "evt-details-fail-"+ref, ref, 3)); err != nil {
			t.Fatalf("%s receive details: %v", tc.name, err)
		}
		if got := readStoredView(t, st, ref); got.viewState != filing.ViewStale || got.detailsVersion != 3 {
			t.Fatalf("%s view = %+v, want stale at required version 3", tc.name, got)
		}
	}
}

func TestF1cContiguousDetailsAdvanceAndIgnoreOlderEvents(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(inboxInstant)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{}}
	receiver, _, _, st := newRepairHarness(t, reader, c)

	const advanceRef = "typereg-advance"
	makeReadyVersion(t, receiver, reader, advanceRef)
	advance := versionedSnapshot(advanceRef, 3)
	advance.Cutoff = inboxInstant.Add(time.Minute)
	advance.Facts.Frequency = "quarterly"
	setReaderSnapshot(reader, advanceRef, advance)
	eventTime := inboxInstant.Add(time.Hour)
	details := detailsEventAtVersion(t, "evt-details-3", advanceRef, 3)
	details.Time = eventTime
	if err := receiver.Receive(t.Context(), filing.Destination, details); err != nil {
		t.Fatalf("receive contiguous details: %v", err)
	}
	view := readStoredView(t, st, advanceRef)
	if view.viewState != filing.ViewReady || view.detailsVersion != 3 || view.frequency != "quarterly" || view.revision != 2 {
		t.Fatalf("view after contiguous details = %+v, want ready version 3", view)
	}
	var recorded time.Time
	if err := st.QueryRow(t.Context(),
		`SELECT recorded_at FROM registration_view_fact
		 WHERE registration_reference = $1 AND kind = $2 ORDER BY id DESC LIMIT 1`,
		advanceRef, filing.FactFrequency).Scan(&recorded); err != nil {
		t.Fatalf("read frequency fact recorded_at: %v", err)
	}
	if !recorded.Equal(eventTime) {
		t.Fatalf("frequency fact recorded_at = %s, want event recording instant %s",
			recorded.Format(time.RFC3339), eventTime.Format(time.RFC3339))
	}
	calls := reader.calls
	if err := receiver.Receive(t.Context(), filing.Destination,
		detailsEventAtVersion(t, "evt-details-dup", advanceRef, 3)); err != nil {
		t.Fatalf("receive duplicate details version: %v", err)
	}
	if reader.calls != calls || readStoredView(t, st, advanceRef).revision != view.revision {
		t.Fatalf("duplicate details version changed view or read snapshot: calls %d -> %d", calls, reader.calls)
	}
	if err := receiver.Receive(t.Context(), filing.Destination,
		detailsEventAtVersion(t, "evt-details-unknown", "typereg-unknown", 2)); err != nil {
		t.Fatalf("receive details for unknown view: %v", err)
	}
	var unknownRows int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM registration_view WHERE registration_reference = $1`, "typereg-unknown").Scan(&unknownRows); err != nil || unknownRows != 0 {
		t.Fatalf("unknown details created rows = %d, %v, want 0", unknownRows, err)
	}
}

func TestF1cRepairMissingViewBootstrappingAndUnchanged(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(inboxInstant)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{}}
	receiver, repairer, _, st := newRepairHarness(t, reader, c)

	const missingRef = "typereg-missing"
	setReaderSnapshot(reader, missingRef, versionedSnapshot(missingRef, 4))
	result, err := repairer.RepairRegistration(t.Context(), missingRef)
	if err != nil || result.Status != filing.ViewRepairRestored {
		t.Fatalf("repair missing view = %+v, %v, want restored", result, err)
	}
	if got := readStoredView(t, st, missingRef); got.viewState != filing.ViewReady || got.detailsVersion != 4 {
		t.Fatalf("missing view repaired to %+v, want ready version 4", got)
	}
	if err := runViewCommand(t.Context(), st, missingRef); err != nil {
		t.Fatalf("command after missing view repair = %v", err)
	}

	const evidenceRef = "typereg-evidence"
	setReaderSnapshot(reader, evidenceRef, filing.Snapshot{
		RegistrationReference: evidenceRef, Date: "2026-12-15",
		Cutoff: inboxInstant.Add(time.Minute), Eligibility: filing.SnapshotMissingEvidence,
	})
	result, err = repairer.RepairRegistration(t.Context(), evidenceRef)
	if err != nil || result.Status != filing.ViewRepairBootstrapping {
		t.Fatalf("repair missing evidence = %+v, %v, want bootstrapping", result, err)
	}
	if got := readStoredView(t, st, evidenceRef); got.viewState != filing.ViewBootstrapping {
		t.Fatalf("missing evidence view = %+v, want bootstrapping", got)
	}

	const staleEvidenceRef = "typereg-stale-evidence"
	makeStaleGap(t, receiver, reader, staleEvidenceRef)
	setReaderSnapshot(reader, staleEvidenceRef, filing.Snapshot{
		RegistrationReference: staleEvidenceRef, Date: "2026-12-15",
		Cutoff: inboxInstant.Add(2 * time.Minute), Eligibility: filing.SnapshotMissingEvidence,
	})
	result, err = repairer.RepairRegistration(t.Context(), staleEvidenceRef)
	if err != nil || result.Status != filing.ViewRepairStale {
		t.Fatalf("repair stale view with missing evidence = %+v, %v, want stale", result, err)
	}
	if got := readStoredView(t, st, staleEvidenceRef); got.viewState != filing.ViewStale || got.detailsVersion != 4 {
		t.Fatalf("stale view with missing evidence = %+v, want still stale", got)
	}

	const unchangedRef = "typereg-unchanged"
	makeReadyVersion(t, receiver, reader, unchangedRef)
	result, err = repairer.RepairRegistration(t.Context(), unchangedRef)
	if err != nil || result.Status != filing.ViewRepairUnchanged {
		t.Fatalf("repair ready view = %+v, %v, want unchanged", result, err)
	}
}

func TestF1cRunDailyRepairsStaleViews(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(inboxInstant)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{}}
	receiver, repairer, registry, st := newRepairHarness(t, reader, c)
	const dailyOne = "typereg-daily-1"
	const dailyTwo = "typereg-daily-2"
	for _, ref := range []string{dailyOne, dailyTwo} {
		makeStaleGap(t, receiver, reader, ref)
		daily := versionedSnapshot(ref, 4)
		daily.Cutoff = inboxInstant.Add(time.Minute)
		setReaderSnapshot(reader, ref, daily)
	}
	if err := repairer.RunDaily(t.Context(), "request-1"); err != nil {
		t.Fatalf("RunDaily: %v", err)
	}
	for _, ref := range []string{dailyOne, dailyTwo} {
		if got := readStoredView(t, st, ref); got.viewState != filing.ViewReady || got.detailsVersion != 4 {
			t.Fatalf("daily repaired view %s = %+v, want ready version 4", ref, got)
		}
		if got := completedRepairJobs(t, registry, ref); got != 1 {
			t.Fatalf("daily completed jobs for %s = %d, want 1", ref, got)
		}
	}
	if repairer.Name() != filing.ViewRepairJob {
		t.Fatalf("repairer name = %q, want %q", repairer.Name(), filing.ViewRepairJob)
	}
}

func TestF1cStaleViewAssignmentEventRestoresFromSnapshot(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(inboxInstant)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{}}
	receiver, _, _, st := newRepairHarness(t, reader, c)
	const ref = "typereg-assignment-stale"
	makeStaleGap(t, receiver, reader, ref)
	fresh := versionedSnapshot(ref, 4)
	fresh.Cutoff = inboxInstant.Add(time.Minute)
	fresh.Office = "B"
	fresh.Segment = "large"
	setReaderSnapshot(reader, ref, fresh)
	event := assignmentEvent(t, "evt-assignment-repair", filing.EventTypeOfficeAssigned, map[string]any{
		"taxpayer_reference": "taxpayer-1", "office": "C", "segment": "small",
	})
	if err := receiver.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("receive assignment on stale view: %v", err)
	}
	view := readStoredView(t, st, ref)
	if view.viewState != filing.ViewReady || view.detailsVersion != 4 || view.office != "C" || view.segment != "small" {
		t.Fatalf("view after stale assignment repair = %+v, want ready version 4 at C/small", view)
	}

	const olderRef = "typereg-assignment-older"
	makeStaleGap(t, receiver, reader, olderRef)
	older := versionedSnapshot(olderRef, 3)
	older.Cutoff = inboxInstant.Add(2 * time.Minute)
	setReaderSnapshot(reader, olderRef, older)
	olderEvent := assignmentEvent(t, "evt-assignment-older", filing.EventTypeOfficeAssigned, map[string]any{
		"taxpayer_reference": "taxpayer-1", "office": "C", "segment": "small",
	})
	if err := receiver.Receive(t.Context(), filing.Destination, olderEvent); err != nil {
		t.Fatalf("receive assignment with older snapshot: %v", err)
	}
	if got := readStoredView(t, st, olderRef); got.viewState != filing.ViewStale || got.detailsVersion != 4 {
		t.Fatalf("view after older assignment snapshot = %+v, want stale at version 4", got)
	}
}

func TestF1cRepairErrorsLeaveStaleView(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(inboxInstant)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{}}
	receiver, repairer, registry, st := newRepairHarness(t, reader, c)

	const failedRead = "typereg-repair-read-fail"
	makeStaleGap(t, receiver, reader, failedRead)
	setReaderError(reader, failedRead, errors.New("snapshot unavailable"))
	before := readViewFingerprint(t, st, failedRead)
	if _, err := repairer.RepairRegistration(t.Context(), failedRead); err == nil {
		t.Fatal("repair with failed snapshot read = nil, want error")
	}
	if after := readViewFingerprint(t, st, failedRead); after != before {
		t.Fatalf("failed repair changed view: before=%+v after=%+v", before, after)
	}
	if got := completedRepairJobs(t, registry, failedRead); got != 0 {
		t.Fatalf("failed repair completed jobs = %d, want 0", got)
	}

	const mismatched = "typereg-repair-mismatch"
	setReaderSnapshot(reader, mismatched, versionedSnapshot("other", 4))
	if _, err := repairer.RepairRegistration(t.Context(), mismatched); err == nil {
		t.Fatal("repair with mismatched snapshot = nil, want error")
	}

	if _, err := repairer.RepairRegistration(t.Context(), ""); err == nil {
		t.Fatal("repair with empty reference = nil, want error")
	}
	unavailable := filing.NewViewRepairer(nil, nil, nil, nil)
	if _, err := unavailable.RepairRegistration(t.Context(), "typereg-1"); err == nil {
		t.Fatal("repair without store = nil, want error")
	}
	if _, err := unavailable.RepairStaleViews(t.Context()); err == nil {
		t.Fatal("RepairStaleViews without store = nil, want error")
	}
}

type failingRow struct{ err error }

func (r failingRow) Scan(...any) error { return r.err }

type failingQueryer struct{ err error }

func (q failingQueryer) QueryRow(context.Context, string, ...any) pgx.Row {
	return failingRow(q)
}

func TestF1cGateRefusesUnavailableViews(t *testing.T) {
	t.Parallel()
	readErr := errors.New("view query failed")
	for _, tc := range []struct {
		name string
		q    filing.ViewQueryer
	}{
		{"nil queryer", nil},
		{"failed query", failingQueryer{err: readErr}},
	} {
		if _, _, err := filing.LoadRegistrationView(t.Context(), tc.q, "typereg-1"); err == nil {
			t.Fatalf("%s load = nil, want error", tc.name)
		}
		if _, err := filing.RequireReadyView(t.Context(), tc.q, "typereg-1"); err == nil {
			t.Fatalf("%s require = nil, want error", tc.name)
		}
	}
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{}}
	_, _, _, st := newRepairHarness(t, reader, clock.NewFixedClock(inboxInstant))
	if _, found, err := filing.LoadRegistrationView(t.Context(), st, "typereg-absent"); err != nil || found {
		t.Fatalf("missing view load found=%v err=%v, want absent", found, err)
	}
	assertViewNotReadyConflict(t, runViewCommand(t.Context(), st, "typereg-absent"))
}

func TestF1cZeroCutoffBootstrappingAndNilReaderEdges(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(inboxInstant)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{}}
	receiver, _, _, st := newRepairHarness(t, reader, c)
	const zeroRef = "typereg-zero-cutoff"
	zero := versionedSnapshot(zeroRef, 2)
	zero.Cutoff = time.Time{}
	setReaderSnapshot(reader, zeroRef, zero)
	if err := receiver.Receive(t.Context(), filing.Destination,
		viewStartEvent(t, "evt-start-zero", zeroRef)); err != nil {
		t.Fatalf("receive start with zero cutoff: %v", err)
	}
	if got := readStoredView(t, st, zeroRef); got.viewState != filing.ViewReady || !got.cutoff.Equal(inboxInstant) {
		t.Fatalf("zero cutoff view = %+v, want ready at clock cutoff", got)
	}

	const bootRef = "typereg-bootstrapping"
	setReaderSnapshot(reader, bootRef, filing.Snapshot{
		RegistrationReference: bootRef, Date: "2026-12-15", Cutoff: inboxInstant,
		Eligibility: filing.SnapshotMissingEvidence,
	})
	if err := receiver.Receive(t.Context(), filing.Destination,
		viewStartEvent(t, "evt-start-boot", bootRef)); err != nil {
		t.Fatalf("receive bootstrapping start: %v", err)
	}
	if err := receiver.Receive(t.Context(), filing.Destination,
		detailsEventAtVersion(t, "evt-details-boot", bootRef, 2)); err != nil {
		t.Fatalf("receive details on bootstrapping view: %v", err)
	}
	if got := readStoredView(t, st, bootRef); got.viewState != filing.ViewBootstrapping {
		t.Fatalf("bootstrapping view after details = %+v, want unchanged", got)
	}

	const nilReaderRef = "typereg-nil-reader"
	makeReadyVersion(t, receiver, reader, nilReaderRef)
	projector := filing.NewViewProjector(nil, c)
	if err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return projector.Apply(ctx, tx, detailsEventAtVersion(t, "evt-details-nil-reader", nilReaderRef, 3))
	}); err != nil {
		t.Fatalf("apply details with nil reader: %v", err)
	}
	if got := readStoredView(t, st, nilReaderRef); got.viewState != filing.ViewStale || got.detailsVersion != 3 {
		t.Fatalf("view after nil-reader details = %+v, want stale at version 3", got)
	}
	if err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return projector.Apply(ctx, tx, boundEvent(t, "evt-bound-nil-reader", map[string]any{
			"target": "party-1", "actor": "principal-nil-reader",
		}))
	}); err != nil {
		t.Fatalf("apply account_bound with nil reader: %v", err)
	}
	if got := readStoredView(t, st, nilReaderRef); got.viewState != filing.ViewStale || got.owner != "principal-nil-reader" {
		t.Fatalf("stale view after nil-reader bound = %+v", got)
	}
	if err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		event := filing.Event{
			ID: "evt-details-empty", Source: "urn:civiclevy:registry", Type: filing.EventTypeDetailsApproved,
			Subject: nilReaderRef, Time: inboxInstant,
			Data: inboxPayload(t, validInboxPayload(filing.EventTypeDetailsApproved, nil)),
		}
		return projector.Apply(ctx, tx, event)
	}); err != nil {
		t.Fatalf("apply details without change: %v", err)
	}
}

func TestF1cStaleViewAccountBoundSnapshots(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(inboxInstant)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{}}
	receiver, _, _, st := newRepairHarness(t, reader, c)
	const boundStaleRef = "typereg-bound-stale"
	makeStaleGap(t, receiver, reader, boundStaleRef)
	setReaderError(reader, boundStaleRef, errors.New("snapshot unavailable"))
	if err := receiver.Receive(t.Context(), filing.Destination, boundEvent(t, "evt-bound-fail", map[string]any{
		"target": "party-1", "actor": "principal-one",
	})); err == nil {
		t.Fatal("account_bound with failed snapshot on stale view = nil, want error")
	}
	setReaderSnapshot(reader, boundStaleRef, versionedSnapshot("other", 4))
	if err := receiver.Receive(t.Context(), filing.Destination, boundEvent(t, "evt-bound-mismatch", map[string]any{
		"target": "party-1", "actor": "principal-two",
	})); err == nil {
		t.Fatal("account_bound with mismatched snapshot on stale view = nil, want error")
	}
	setReaderSnapshot(reader, boundStaleRef, filing.Snapshot{
		RegistrationReference: boundStaleRef, Date: "2026-12-15",
		Cutoff: inboxInstant.Add(time.Minute), Eligibility: filing.SnapshotMissingEvidence,
	})
	if err := receiver.Receive(t.Context(), filing.Destination, boundEvent(t, "evt-bound-missing", map[string]any{
		"target": "party-1", "actor": "principal-three",
	})); err != nil {
		t.Fatalf("account_bound with missing evidence on stale view: %v", err)
	}
	if got := readStoredView(t, st, boundStaleRef); got.viewState != filing.ViewStale {
		t.Fatalf("stale view after missing snapshot bound = %+v, want stale", got)
	}
	olderBound := versionedSnapshot(boundStaleRef, 4)
	olderBound.Cutoff = inboxInstant.Add(-time.Minute)
	setReaderSnapshot(reader, boundStaleRef, olderBound)
	if err := receiver.Receive(t.Context(), filing.Destination, boundEvent(t, "evt-bound-older", map[string]any{
		"target": "party-1", "actor": "principal-four",
	})); err != nil {
		t.Fatalf("account_bound with older snapshot on stale view: %v", err)
	}
	if got := readStoredView(t, st, boundStaleRef); got.viewState != filing.ViewStale {
		t.Fatalf("stale view after older snapshot bound = %+v, want stale", got)
	}
	const boundEmptyRef = "typereg-bound-empty-ref"
	makeStaleGap(t, receiver, reader, boundEmptyRef)
	emptyRefBound := versionedSnapshot("", 4)
	emptyRefBound.RegistrationReference = ""
	emptyRefBound.Cutoff = inboxInstant.Add(2 * time.Minute)
	setReaderSnapshot(reader, boundEmptyRef, emptyRefBound)
	if err := receiver.Receive(t.Context(), filing.Destination, boundEvent(t, "evt-bound-empty-ref", map[string]any{
		"target": "party-1", "actor": "principal-empty-ref",
	})); err != nil {
		t.Fatalf("account_bound with empty snapshot reference on stale view: %v", err)
	}
	if got := readStoredView(t, st, boundEmptyRef); got.viewState != filing.ViewReady || got.detailsVersion != 4 {
		t.Fatalf("view after empty snapshot reference bound = %+v, want ready version 4", got)
	}
	freshBound := versionedSnapshot(boundStaleRef, 4)
	freshBound.Cutoff = inboxInstant.Add(3 * time.Minute)
	setReaderSnapshot(reader, boundStaleRef, freshBound)
	if err := receiver.Receive(t.Context(), filing.Destination, boundEvent(t, "evt-bound-fresh", map[string]any{
		"target": "party-1", "actor": "principal-five",
	})); err != nil {
		t.Fatalf("account_bound with fresh snapshot on stale view: %v", err)
	}
	if got := readStoredView(t, st, boundStaleRef); got.viewState != filing.ViewReady || got.detailsVersion != 4 {
		t.Fatalf("repaired stale bound view = %+v, want ready version 4", got)
	}
}

func TestF1cDetailsRefreshOlderAndEmptyReferenceSnapshots(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(inboxInstant)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{}}
	receiver, _, _, st := newRepairHarness(t, reader, c)
	const olderDetailsRef = "typereg-details-older-snapshot"
	makeReadyVersion(t, receiver, reader, olderDetailsRef)
	olderDetails := versionedSnapshot(olderDetailsRef, 3)
	olderDetails.Cutoff = inboxInstant.Add(-time.Minute)
	setReaderSnapshot(reader, olderDetailsRef, olderDetails)
	if err := receiver.Receive(t.Context(), filing.Destination,
		detailsEventAtVersion(t, "evt-details-older", olderDetailsRef, 3)); err != nil {
		t.Fatalf("receive details with older cutoff snapshot: %v", err)
	}
	if got := readStoredView(t, st, olderDetailsRef); got.viewState != filing.ViewStale || got.detailsVersion != 3 {
		t.Fatalf("view after older cutoff details = %+v, want stale at version 3", got)
	}
	const emptyDetailsRef = "typereg-details-empty-ref"
	makeReadyVersion(t, receiver, reader, emptyDetailsRef)
	emptyDetails := versionedSnapshot(emptyDetailsRef, 3)
	emptyDetails.RegistrationReference = ""
	emptyDetails.Cutoff = inboxInstant.Add(time.Minute)
	setReaderSnapshot(reader, emptyDetailsRef, emptyDetails)
	if err := receiver.Receive(t.Context(), filing.Destination,
		detailsEventAtVersion(t, "evt-details-empty-ref", emptyDetailsRef, 3)); err != nil {
		t.Fatalf("receive details with empty snapshot reference: %v", err)
	}
	if got := readStoredView(t, st, emptyDetailsRef); got.viewState != filing.ViewReady || got.detailsVersion != 3 {
		t.Fatalf("view after empty reference details = %+v, want ready at version 3", got)
	}
}

type failingRepairJobs struct{ err error }

func (j failingRepairJobs) Claim(context.Context, filing.RepairJobKey, time.Time) (filing.RepairJobLease, error) {
	return nil, j.err
}

type failingRepairStore struct {
	err error
}

func (s failingRepairStore) QueryRow(context.Context, string, ...any) pgx.Row {
	return failingRow(s)
}

func (s failingRepairStore) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, s.err
}

func (s failingRepairStore) WithTx(context.Context, func(context.Context, pgx.Tx) error) error {
	return s.err
}

type callbackSnapshotReader struct {
	snap filing.Snapshot
	run  func()
}

func (r callbackSnapshotReader) RegistrationSnapshot(context.Context, string) (filing.Snapshot, error) {
	if r.run != nil {
		r.run()
	}
	return r.snap, nil
}

func TestF1cRepairerEdgeCoverage(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(inboxInstant)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{}}
	receiver, repairer, _, st := newRepairHarness(t, reader, c)

	const emptyRefSnap = "typereg-empty-ref-snapshot"
	emptySnap := versionedSnapshot("", 4)
	emptySnap.RegistrationReference = ""
	setReaderSnapshot(reader, emptyRefSnap, emptySnap)
	result, err := repairer.RepairRegistration(t.Context(), emptyRefSnap)
	if err != nil || result.Status != filing.ViewRepairRestored {
		t.Fatalf("repair empty snapshot reference = %+v, %v, want restored", result, err)
	}

	if _, err := filing.NewViewRepairer(st, testRepairJobs{st: st, clock: c}, nil, c).
		RepairRegistration(t.Context(), emptyRefSnap); err == nil {
		t.Fatal("repair with nil reader = nil, want error")
	}
	if _, err := filing.NewViewRepairer(st, failingRepairJobs{err: errors.New("claim failed")}, reader, c).
		RepairRegistration(t.Context(), emptyRefSnap); err == nil {
		t.Fatal("repair with failed claim = nil, want error")
	}

	const dailyFail = "typereg-daily-fail"
	const dailyOK = "typereg-daily-ok"
	makeStaleGap(t, receiver, reader, dailyFail)
	makeStaleGap(t, receiver, reader, dailyOK)
	setReaderError(reader, dailyFail, errors.New("snapshot unavailable"))
	daily := versionedSnapshot(dailyOK, 4)
	daily.Cutoff = inboxInstant.Add(time.Minute)
	setReaderSnapshot(reader, dailyOK, daily)
	results, err := repairer.RepairStaleViews(t.Context())
	if err == nil {
		t.Fatal("RepairStaleViews with failed snapshot = nil error, want joined error")
	}
	if len(results) != 1 || results[0].RegistrationReference != dailyOK || results[0].Status != filing.ViewRepairRestored {
		t.Fatalf("RepairStaleViews results = %+v, want the healthy registration restored", results)
	}

	const racedRef = "typereg-raced-repair"
	makeStaleGap(t, receiver, reader, racedRef)
	racedSnap := versionedSnapshot(racedRef, 4)
	racedSnap.Cutoff = inboxInstant.Add(2 * time.Minute)
	raced := filing.NewViewRepairer(st, testRepairJobs{st: st, clock: c}, callbackSnapshotReader{
		snap: racedSnap,
		run: func() {
			if _, err := st.Exec(t.Context(),
				`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
				racedRef, filing.ViewReady); err != nil {
				t.Errorf("mark raced view ready: %v", err)
			}
		},
	}, c)
	result, err = raced.RepairRegistration(t.Context(), racedRef)
	if err != nil || result.Status != filing.ViewRepairUnchanged {
		t.Fatalf("raced repair = %+v, %v, want unchanged", result, err)
	}

	storeErr := errors.New("view store failed")
	failing := filing.NewViewRepairer(failingRepairStore{err: storeErr}, testRepairJobs{st: st, clock: c}, reader, c)
	if _, err := failing.RepairRegistration(t.Context(), "typereg-store-fail"); !errors.Is(err, storeErr) {
		t.Fatalf("repair with failing view store = %v, want %v", err, storeErr)
	}
	if _, err := failing.RepairStaleViews(t.Context()); !errors.Is(err, storeErr) {
		t.Fatalf("RepairStaleViews with failing view store = %v, want %v", err, storeErr)
	}
	setReaderSnapshot(reader, "typereg-tx-fail", versionedSnapshot("typereg-tx-fail", 4))
	txFail := filing.NewViewRepairer(txFailingStore{err: storeErr}, testRepairJobs{st: st, clock: c}, reader, c)
	if _, err := txFail.RepairRegistration(t.Context(), "typereg-tx-fail"); !errors.Is(err, storeErr) {
		t.Fatalf("repair with failing transaction = %v, want %v", err, storeErr)
	}
}

type txFailingStore struct {
	err error
}

func (s txFailingStore) QueryRow(context.Context, string, ...any) pgx.Row {
	return failingRow{err: pgx.ErrNoRows}
}

func (s txFailingStore) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, s.err
}

func (s txFailingStore) WithTx(context.Context, func(context.Context, pgx.Tx) error) error {
	return s.err
}
