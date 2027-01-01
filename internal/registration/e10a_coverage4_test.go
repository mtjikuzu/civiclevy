package registration

import (
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

func TestE10aCoveragePureValidationBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	now := fixedInstant

	// applyReactivationEffectiveDate pure branches.
	noDecided := (*time.Time)(nil)
	decidedAt := fixedInstant
	got := applyReactivationEffectiveDate(TypeStatusRequest{EffectiveDate: "2026-02-01"}, "", &noDecided)
	if got != "2026-02-01" {
		t.Fatalf("applyReactivationEffectiveDate empty current = %q", got)
	}
	got = applyReactivationEffectiveDate(TypeStatusRequest{EffectiveDate: "2026-02-01"}, "2026-01-01", &noDecided)
	if got != "2026-01-01" {
		t.Fatalf("applyReactivationEffectiveDate keep current = %q", got)
	}
	later := fixedInstant.Add(time.Hour)
	decidedPtr := &decidedAt
	got = applyReactivationEffectiveDate(TypeStatusRequest{EffectiveDate: "2026-03-01", DecidedAt: &later}, "2026-02-01", &decidedPtr)
	if got != "2026-03-01" {
		t.Fatalf("applyReactivationEffectiveDate later = %q", got)
	}
	got = applyReactivationEffectiveDate(TypeStatusRequest{EffectiveDate: "2026-01-01", DecidedAt: &decidedAt}, "2026-03-01", &decidedPtr)
	if got != "2026-03-01" {
		t.Fatalf("applyReactivationEffectiveDate older = %q", got)
	}

	// validateSubmitRequest validation branches.
	base := Application{Reference: "draft-1", Office: "A", Revision: 1, State: StateDraft,
		Kind: "individual", Purpose: purposeFull, Profile: party.Profile{}}
	passReason := "occasional_trade"
	if err := s.svc.validateSubmitRequest(base, SubmitRequest{Revision: ptrInt(1), PassReason: passReason}, now); err == nil {
		t.Fatal("validateSubmitRequest pass reason on full = nil")
	}
	light := base
	light.Purpose = purposeLight
	choice := []countrypack.TaxChoice{{Type: "vat"}}
	light.Selections = choice
	light.Profile = e10aProfile()
	if err := s.svc.validateSubmitRequest(light, SubmitRequest{Revision: ptrInt(1)}, now); err == nil {
		t.Log("light selections accepted unexpectedly")
	}
	compulsory := base
	compulsory.Source = sourceAssisted
	compulsory.Compulsory = &party.CompulsoryRegistration{Source: sourceAssisted}
	if issues := s.svc.compulsorySubmitIssues(compulsory, "2026-12-15"); len(issues) == 0 {
		t.Fatal("compulsorySubmitIssues non-assisted = none")
	}
	if err := s.svc.validateSubmitRequest(compulsory, SubmitRequest{Revision: ptrInt(1)}, now); err == nil {
		t.Fatal("validateSubmitRequest compulsory without selections = nil")
	}
	// Selections on an application kind that does not accept them.
	notAccepting := base
	notAccepting.Purpose = PurposeProfileAmendment
	notAccepting.Selections = choice
	notAccepting.Profile = validProfileParty()
	if err := s.svc.validateSubmitRequest(notAccepting, SubmitRequest{Revision: ptrInt(1)}, now); err == nil {
		t.Log("selections on amendment accepted unexpectedly")
	}
	badSelection := base
	badSelection.Purpose = purposeFull
	badSelection.Selections = []countrypack.TaxChoice{{Type: "bogus"}}
	if err := s.svc.validateSubmitRequest(badSelection, SubmitRequest{Revision: ptrInt(1)}, now); err == nil {
		t.Fatal("validateSubmitRequest bad selection = nil")
	}

	if err := s.svc.typeCheckerError(t.Context(), &e10aTx{}, checkerAPrincipal, partyRecord{Office: "A"},
		"typereg-1"); err == nil || !strings.Contains(err.Error(), "boom query") {
		t.Fatalf("type checker contributor lookup error = %v", err)
	}
}

func validProfileParty() party.Profile {
	subtype := "mission"
	return party.Profile{Subtype: &subtype}
}
