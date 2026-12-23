package registration

import (
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func approveSubscriberChange(t *testing.T, s *testServer, ref, path, body, approval string) outbox.Event {
	t.Helper()
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, path, body, ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path+"/approve", approval, ""), http.StatusOK)
	rows := readE1aOutbox(t, s.store, ref)
	requireTrue(t, "approval event exists", len(rows) > 0)
	e := rows[len(rows)-1].envelope
	requireTrue(t, "approved declaration link", e.Data.DetailChange != nil)
	requireEqual(t, "approval", e.Data.Action, "details_approved")
	requireEqual(t, "registration", e.Data.RegistrationReference, ref)
	return e
}

const subscriberDay = "2027-08-01"

func subscriberSnapshot(t *testing.T, s *testServer, ref string, at time.Time) Snapshot {
	t.Helper()
	v, err := s.svc.RegistrationSnapshotV1(t.Context(), testPrincipal(t, tokenService), "subscriber-read", ref, subscriberDay, at.Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestE16gChangeDuringSnapshotLoadingAppliesOnce(t *testing.T) {
	t.Parallel()
	s, clk, tin, path := januaryPayroll(t)
	ref := r7dMembershipAt(t, s, tin, subscriberDay)[0].Reference
	reads := 0
	sub := LocalRegistrationSubscriber{Reference: ref, Day: subscriberDay, ReadAt: func(at time.Time) (Snapshot, error) {
		reads++
		return subscriberSnapshot(t, s, ref, at), nil
	}}
	initial := subscriberSnapshot(t, s, ref, clk.Now())
	requireEqual(t, "initial version", initial.DetailsVersion, 1)
	clk.Set(clk.Now().Add(time.Hour))
	e := approveSubscriberChange(t, s, ref, path, juneChange, approveJune)
	requireEqual(t, "source revision", e.Data.Revision, initial.Revision)
	requireTrue(t, "recorded at approval", e.Time.Equal(clk.Now()))
	want := subscriberSnapshot(t, s, ref, clk.Now())
	requireEqual(t, "approved total", *want.Details.Total, 17)
	for _, step := range []struct {
		name        string
		run         func() error
		reads       int
		eligibility string
	}{
		{"during load", func() error { return sub.Receive(e) }, 0, snapshotMissingEvidence},
		{"install and replay", func() error { return sub.Install(initial) }, 1, "eligible"},
		{"retry", func() error { return sub.Receive(e) }, 1, "eligible"},
	} {
		if err := step.run(); err != nil {
			t.Fatal(step.name, err)
		}
		requireEqual(t, step.name, reads, step.reads)
		requireEqual(t, step.name, sub.Eligibility(), step.eligibility)
		if reads > 0 {
			requireTrue(t, step.name, reflect.DeepEqual(sub.view, want))
		}
	}
}

func TestE16gBackdatedCorrectionAfterGapRequiresFreshScopedSnapshot(t *testing.T) {
	t.Parallel()
	s, clk, tin, path := januaryPayroll(t)
	ref := r7dMembershipAt(t, s, tin, subscriberDay)[0].Reference
	sub := LocalRegistrationSubscriber{Reference: ref, Day: subscriberDay}
	initial := subscriberSnapshot(t, s, ref, clk.Now())
	if err := sub.Install(initial); err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "initial eligibility", sub.Eligibility(), "eligible")
	missed := approveSubscriberChange(t, s, ref, path, juneChange, approveJune)
	clk.Set(time.Date(2027, time.August, 1, 12, 0, 0, 0, time.UTC))
	correction := approveSubscriberChange(t, s, ref, path, `{"version":2,"effective_start":"2027-07-01","details":{"permanent":10,"temporary":8,"total":18,"pay_day":31}}`, `{"version":3}`)
	requireEqual(t, "backdated replacement", *correction.Data.DetailChange, outbox.DetailChange{EffectiveDate: "2027-07-01", Version: 3, CorrectsVersion: 2})
	requireTrue(t, "recorded after effective day", correction.Time.Equal(clk.Now()))
	for _, step := range []struct {
		name  string
		event outbox.Event
	}{
		{"gap", correction}, {"late predecessor", missed}, {"retry", correction},
	} {
		if err := sub.Receive(step.event); err != nil {
			t.Fatal(step.name, err)
		}
		requireEqual(t, step.name, sub.Eligibility(), snapshotMissingEvidence)
		requireEqual(t, "last applied version", sub.view.DetailsVersion, 1)
	}
	if !errors.Is(sub.Install(initial), domain.ErrConflict) {
		t.Fatal("stale recovery accepted")
	}
	requireEqual(t, "still blocked", sub.Eligibility(), snapshotMissingEvidence)
	fresh := subscriberSnapshot(t, s, ref, clk.Now())
	requireEqual(t, "corrected total", *fresh.Details.Total, 18)
	if err := sub.Install(fresh); err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "recovered eligibility", sub.Eligibility(), "eligible")
	requireEqual(t, "recovered version", sub.view.DetailsVersion, 3)
	requireTrue(t, "registry agreement", reflect.DeepEqual(sub.view, fresh))
}

func TestE16gSubscriberChecksBeforeReplay(t *testing.T) {
	t.Parallel()
	const ref = "reg-1"
	initial := Snapshot{RegistrationReference: ref, Date: subscriberDay, Cutoff: fixedInstant, Eligibility: "eligible", DatedFacts: &DatedFacts{DetailsVersion: 2}}
	for _, tc := range []struct {
		name     string
		mutate   func(*outbox.Event)
		want     error
		buffered int
	}{
		{"unknown schema", func(e *outbox.Event) { e.Data.SchemaVersion++ }, domain.ErrUnknownVersion, 0},
		{"wrong scope", func(e *outbox.Event) { e.Data.RegistrationReference = "other" }, domain.ErrMalformedPayload, 0},
		{"broken link", func(e *outbox.Event) { e.Data.DetailChange.CorrectsVersion = 2 }, domain.ErrMalformedPayload, 0},
		{"invalid day", func(e *outbox.Event) { e.Data.DetailChange.EffectiveDate = "invalid" }, domain.ErrMalformedPayload, 0},
		{"legacy approval", func(e *outbox.Event) { e.Data.DetailChange = nil }, domain.ErrMalformedPayload, 0},
		{"later effective day", func(e *outbox.Event) { e.Data.DetailChange.EffectiveDate = "2027-08-02" }, nil, 0},
		{"already in snapshot", func(*outbox.Event) {}, nil, 1},
	} {
		e := outbox.NewEvent(outbox.Transition{Subject: ref, Time: fixedInstant, Revision: 1, Action: "details_approved", DetailChange: &outbox.DetailChange{Version: 2, CorrectsVersion: 1, EffectiveDate: subscriberDay}}, 1)
		tc.mutate(&e)
		sub := LocalRegistrationSubscriber{Reference: ref, Day: subscriberDay}
		if err := sub.Receive(e); !errors.Is(err, tc.want) {
			t.Fatalf("%s: %v", tc.name, err)
		}
		requireEqual(t, tc.name, len(sub.buffered), tc.buffered)
		if err := sub.Install(initial); err != nil {
			t.Fatal(err)
		}
		requireEqual(t, tc.name, sub.Eligibility(), "eligible")
	}
}

func TestE16gSubscriberRejectsIncompleteRecovery(t *testing.T) {
	t.Parallel()
	const ref = "reg-1"
	base := Snapshot{RegistrationReference: ref, Date: subscriberDay, Cutoff: fixedInstant, Eligibility: "eligible", DatedFacts: &DatedFacts{DetailsVersion: 2}}
	for _, tc := range []struct {
		name   string
		change func(*Snapshot)
	}{
		{"other registration", func(v *Snapshot) { v.RegistrationReference = "other" }},
		{"other day", func(v *Snapshot) { v.Date = "2027-08-02" }},
		{"missing facts", func(v *Snapshot) { v.DatedFacts = nil }},
		{"unknown eligibility", func(v *Snapshot) { v.Eligibility = snapshotMissingEvidence }},
		{"stale cutoff", func(v *Snapshot) { v.Cutoff = fixedInstant.Add(-time.Hour) }},
		{"older version", func(v *Snapshot) { v.DatedFacts = &DatedFacts{DetailsVersion: 1} }},
	} {
		sub := LocalRegistrationSubscriber{Reference: ref, Day: subscriberDay, ReadAt: func(time.Time) (Snapshot, error) { return Snapshot{}, domain.ErrForbidden }}
		e := outbox.NewEvent(outbox.Transition{Subject: ref, Time: fixedInstant, Revision: 1, Action: "details_approved", DetailChange: &outbox.DetailChange{Version: 2, CorrectsVersion: 1, EffectiveDate: subscriberDay}}, 1)
		if err := sub.Receive(e); err != nil {
			t.Fatal(err)
		}
		start := base
		start.DatedFacts = &DatedFacts{DetailsVersion: 1}
		if !errors.Is(sub.Install(start), domain.ErrForbidden) {
			t.Fatal("expected refused read")
		}
		v := base
		tc.change(&v)
		if !errors.Is(sub.Install(v), domain.ErrConflict) {
			t.Fatal(tc.name)
		}
		requireEqual(t, tc.name, sub.Eligibility(), snapshotMissingEvidence)
		if err := sub.Install(base); err != nil {
			t.Fatal(err)
		}
		requireEqual(t, tc.name, sub.Eligibility(), "eligible")
	}
}
