package registration

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

type failingScanner struct {
	err error
}

func (f failingScanner) Scan(_ ...any) error {
	return f.err
}

func TestStoreHelperErrorAndScanPaths(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()

	if _, err := s.store.Exec(ctx,
		`INSERT INTO party_application
		 (reference, kind, purpose, state, owner, source, maker, office,
		  pack_version, revision, lineage, created_at, updated_at)
		 VALUES ('bad-profile', 'individual', 'full', 'submitted', '', 'self_service', 'maker', 'A',
		         'EXAMPLE-1', 1, 'bad-profile', $1, $1)`, fixedInstant); err != nil {
		t.Fatalf("insert malformed application: %v", err)
	}
	if _, err := s.store.Exec(ctx,
		`INSERT INTO party_application_version (application, revision, profile, recorded_at)
		 VALUES ('bad-profile', 1, '"broken"', $1)`, fixedInstant); err != nil {
		t.Fatalf("insert malformed version: %v", err)
	}
	if _, _, err := loadApplication(ctx, s.store, "bad-profile", false); err == nil {
		t.Fatal("loadApplication with malformed profile = nil, want error")
	}
	if _, err := listQueue(ctx, s.store, "A"); err == nil {
		t.Fatal("listQueue with malformed profile = nil, want error")
	}
	if _, err := scanApplication(nil, failingScanner{err: errors.New("scan failed")}); err == nil {
		t.Fatal("scanApplication with failing scanner = nil, want error")
	}
	if _, err := s.svc.ReviewQueue(ctx, auth.Principal{
		ID: "principal-checker-a", Roles: []auth.Role{auth.RoleChecker},
		Office: "A", Offices: []auth.Office{"A"},
	}, "req-queue-error"); err == nil {
		t.Fatal("ReviewQueue with malformed row = nil, want error")
	}
	if err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.svc.writeHistory(ctx, tx, historyInput{target: "target", revision: 1, action: "test_action", actor: "actor", office: "", previous: "", next: "", changed: nil, reason: "", purpose: "purpose", channel: "service", requestID: "req"})
	}); err != nil {
		t.Fatalf("writeHistory with nil changed fields: %v", err)
	}

	s.store.Close()
	if _, _, err := loadApplication(ctx, s.store, "x", false); err == nil {
		t.Fatal("loadApplication on closed store = nil, want error")
	}
	if _, err := listQueue(ctx, s.store, "A"); err == nil {
		t.Fatal("listQueue on closed store = nil, want error")
	}
	if _, err := loadContributors(ctx, s.store, "x"); err == nil {
		t.Fatal("loadContributors on closed store = nil, want error")
	}
	if err := addContributor(ctx, s.store, "x", "principal"); err == nil {
		t.Fatal("addContributor on closed store = nil, want error")
	}
	if err := insertApplicationVersion(ctx, s.store, "x", 1, party.Profile{}, fixedInstant); err == nil {
		t.Fatal("insertApplicationVersion on closed store = nil, want error")
	}
	if _, err := pinSubmission(ctx, s.store, submissionPinInput{reference: "x", revision: 1, fromState: StateDraft, toState: StateSubmitted, packVersion: "EXAMPLE-1", now: fixedInstant, holds: nil, passReason: ""}); err == nil {
		t.Fatal("pinSubmission on closed store = nil, want error")
	}
	if _, err := updateApplicationState(ctx, s.store, applicationStateInput{reference: "x", revision: 1, fromState: StateDraft, toState: StateCancelled, holds: nil, now: fixedInstant}); err == nil {
		t.Fatal("updateApplicationState on closed store = nil, want error")
	}
	if _, err := reviseApplication(ctx, s.store, applicationRevisionInput{reference: "x", expectedRevision: 1, nextRevision: 2, selections: nil, fromState: StateDraft, now: fixedInstant}); err == nil {
		t.Fatal("reviseApplication on closed store = nil, want error")
	}
	if _, err := completeApplication(ctx, s.store, applicationCompletionInput{reference: "x", revision: 1, fromState: StateSubmitted, partyRef: "party", taxpayerRef: "taxpayer", completedAt: fixedInstant}); err == nil {
		t.Fatal("completeApplication on closed store = nil, want error")
	}
	if err := insertDecision(ctx, s.store, Decision{
		Target: "x", Revision: 1, Action: DecisionSubmitted, Actor: "actor", Office: "A",
		PackVersion: "EXAMPLE-1", RecordedAt: fixedInstant,
	}); err == nil {
		t.Fatal("insertDecision on closed store = nil, want error")
	}
	if _, err := loadDecisions(ctx, s.store, "x"); err == nil {
		t.Fatal("loadDecisions on closed store = nil, want error")
	}
	if _, _, err := candidateCountsTx(ctx, s.store, "x", 1); err == nil {
		t.Fatal("candidateCountsTx on closed store = nil, want error")
	}
	if err := insertParty(ctx, s.store, partyRecord{
		Reference: "party", Application: "x", Kind: "individual", Office: "A",
		PackVersion: "EXAMPLE-1", Revision: 1, DisplayName: "Name",
		CreatedAt: fixedInstant, UpdatedAt: fixedInstant,
	}); err == nil {
		t.Fatal("insertParty on closed store = nil, want error")
	}
	if err := insertPartyProfile(ctx, s.store, "party", 1, party.Profile{}, fixedInstant); err == nil {
		t.Fatal("insertPartyProfile on closed store = nil, want error")
	}
	if _, _, err := loadPartyByOwner(ctx, s.store, "owner"); err == nil {
		t.Fatal("loadPartyByOwner on closed store = nil, want error")
	}
	if _, _, _, err := loadPartyByTIN(ctx, s.store, "000000012"); err == nil {
		t.Fatal("loadPartyByTIN on closed store = nil, want error")
	}
	if _, _, err := loadTaxpayerByParty(ctx, s.store, "party"); err == nil {
		t.Fatal("loadTaxpayerByParty on closed store = nil, want error")
	}
	if _, _, err := loadTaxpayerByReference(ctx, s.store, "taxpayer"); err == nil {
		t.Fatal("loadTaxpayerByReference on closed store = nil, want error")
	}
	if _, _, err := loadPartyProfile(ctx, s.store, "party", 1); err == nil {
		t.Fatal("loadPartyProfile on closed store = nil, want error")
	}
	if err := s.svc.hydrate(ctx, auth.Principal{}, &Application{Reference: "x", Revision: 1}); err == nil {
		t.Fatal("hydrate on closed store = nil, want error")
	}
	if _, err := s.svc.Get(ctx, auth.Principal{ID: "actor"}, "req", "x"); err == nil {
		t.Fatal("Get on closed store = nil, want error")
	}
	if _, err := s.svc.ReviewQueue(ctx, auth.Principal{ID: "checker", Roles: []auth.Role{auth.RoleChecker}, Office: "A", Offices: []auth.Office{"A"}}, "req"); err == nil {
		t.Fatal("ReviewQueue on closed store = nil, want error")
	}
	if _, err := s.svc.LookupByTIN(ctx, auth.Principal{ID: "checker", Roles: []auth.Role{auth.RoleChecker}, Office: "A", Offices: []auth.Office{"A"}}, "req", "000000012"); err == nil {
		t.Fatal("LookupByTIN on closed store = nil, want error")
	}
	if _, err := s.svc.OwnProfile(ctx, auth.Principal{ID: "owner"}, "req"); err == nil {
		t.Fatal("OwnProfile on closed store = nil, want error")
	}
}
