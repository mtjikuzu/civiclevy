package wiring

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

type fakeSnapshotService struct {
	snapshot registration.Snapshot
	err      error
	request  string
	ref      string
}

func (f *fakeSnapshotService) RegistrationSnapshotForService(_ context.Context, requestID, ref string) (registration.Snapshot, error) {
	f.request, f.ref = requestID, ref
	return f.snapshot, f.err
}

func TestFilingSnapshotReaderTranslatesRegistrationSnapshot(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	recorded := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	fake := &fakeSnapshotService{snapshot: registration.Snapshot{
		RegistrationReference: "typereg-1",
		Date:                  "2026-12-15",
		Cutoff:                c.Now(),
		Eligibility:           "eligible",
		TaxpayerReference:     "taxpayer-1",
		TIN:                   "000000001",
		Office:                "B",
		Segment:               "large",
		OwnerPrincipal:        "principal-owner",
		PartyReference:        "party-1",
		DatedFacts: &registration.DatedFacts{
			ParentState: "active", ParentRevision: 2, EffectiveEnd: "2027-01-01",
			DetailsVersion: 3, DetailsStart: "2026-12-15", DetailsEnd: "2027-06-30",
			Provisional: true, Type: "vat", Revision: 4, State: "active",
			RecordedAt: recorded, EffectiveStart: "2026-12-15", FIN: "FIN-1",
			BranchReference: "branch-1", Frequency: "monthly", Dormant: true, Exempt: false,
		},
	}}
	reader := newFilingSnapshotReader(fake, pack)
	if reader == nil {
		t.Fatal("newFilingSnapshotReader returned nil")
	}
	got, err := reader.RegistrationSnapshot(t.Context(), "typereg-1")
	if err != nil {
		t.Fatalf("RegistrationSnapshot: %v", err)
	}
	if fake.request != "filing-view:typereg-1" || fake.ref != "typereg-1" {
		t.Fatalf("snapshot service call = %q/%q", fake.request, fake.ref)
	}
	if got.RegistrationReference != "typereg-1" || got.Date != "2026-12-15" ||
		got.Eligibility != "eligible" || !got.Cutoff.Equal(c.Now()) ||
		got.TaxpayerReference != "taxpayer-1" || got.TIN != "000000001" ||
		got.Office != "B" || got.Segment != "large" ||
		got.OwnerPrincipal != "principal-owner" || got.PartyReference != "party-1" ||
		got.FiscalYearEnd != pack.Taxes.FiscalYearEnd || got.Facts == nil {
		t.Fatalf("translated snapshot = %+v", got)
	}
	facts := got.Facts
	if facts.ParentState != "active" || facts.ParentRevision != 2 ||
		facts.EffectiveEnd != "2027-01-01" || facts.DetailsVersion != 3 ||
		facts.DetailsStart != "2026-12-15" || facts.DetailsEnd != "2027-06-30" ||
		!facts.Provisional || facts.TaxType != "vat" || facts.Revision != 4 ||
		facts.State != "active" || !facts.RecordedAt.Equal(recorded) ||
		facts.EffectiveStart != "2026-12-15" || facts.FIN != "FIN-1" ||
		facts.BranchReference != "branch-1" || facts.Frequency != "monthly" ||
		!facts.Dormant || facts.Exempt {
		t.Fatalf("translated facts = %+v", facts)
	}

	fake.snapshot.FiscalYearEnd = "06-30"
	fake.snapshot.DatedFacts = nil
	income, err := newFilingSnapshotReader(fake, nil).RegistrationSnapshot(t.Context(), "typereg-2")
	if err != nil {
		t.Fatalf("RegistrationSnapshot without facts: %v", err)
	}
	if income.Facts != nil || income.FiscalYearEnd != "06-30" {
		t.Fatalf("income snapshot = %+v", income)
	}
}

func TestFilingSnapshotReaderWrapsErrorsAndAllowsNilService(t *testing.T) {
	t.Parallel()
	if newFilingSnapshotReader(nil, nil) != nil {
		t.Fatal("newFilingSnapshotReader(nil) is not nil")
	}
	failure := errors.New("snapshot failed")
	fake := &fakeSnapshotService{err: failure}
	_, err := newFilingSnapshotReader(fake, nil).RegistrationSnapshot(t.Context(), "typereg-1")
	if !errors.Is(err, failure) {
		t.Fatalf("snapshot error = %v, want wrapped sentinel", err)
	}
	if reader := newFilingSnapshotReader(&fakeSnapshotService{}, nil); reader == nil {
		t.Fatal("reader interface is nil")
	}
}
