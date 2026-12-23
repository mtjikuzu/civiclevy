package registration

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbound"
)

func e5aApproved(t *testing.T, s *testServer) Application {
	t.Helper()
	return approveIndividual(t, s)
}

func e5aEnqueuePromotion(t *testing.T, s *testServer, app Application) outbound.Request {
	t.Helper()
	req := outbound.SectorTransferRequest(app.Reference, app.Party, app.TaxpayerRef, "6201", "4690", fixedInstant)
	if err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := outbound.EnqueueTx(ctx, tx, req)
		return err
	}); err != nil {
		t.Fatalf("enqueue promotion request: %v", err)
	}
	return req
}

func e5aExec(t *testing.T, s *testServer, sql string, args ...any) {
	t.Helper()
	if _, err := s.store.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("exec %q: %v", sql, err)
	}
}

func e5aBlockInsert(t *testing.T, s *testServer, table, name string) {
	t.Helper()
	e5aExec(t, s, `CREATE OR REPLACE FUNCTION `+name+`() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'blocked'; END $$`)
	e5aExec(t, s, `CREATE TRIGGER `+name+` BEFORE INSERT ON `+table+`
FOR EACH ROW EXECUTE FUNCTION `+name+`()`)
}

func TestE5aRelocationLookupAndAuthorizationFailures(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := e5aApproved(t, s)

	_, err := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-invalid-tin",
		"not-a-tin", RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"})
	if err == nil {
		t.Fatal("invalid TIN relocation = nil, want validation error")
	}
	issued, _, issueErr := s.pack.TINRule().Issue(42)
	if issueErr != nil {
		t.Fatalf("issue TIN: %v", issueErr)
	}
	_, err = s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-missing-tin",
		issued, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"})
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing taxpayer relocation = %v, want not found", err)
	}
	if _, err = s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOther), "req-other",
		approved.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("other applicant relocation = %v, want not found", err)
	}
	if _, err = s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenMakerB), "req-maker-b",
		approved.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("maker B relocation = %v, want not found", err)
	}
	if _, err = s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenService), "req-service",
		approved.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("service relocation = %v, want forbidden", err)
	}
	if _, err = s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenAuditorA), "req-auditor",
		approved.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("auditor relocation = %v, want forbidden", err)
	}
	if _, err = s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenMakerA), "req-maker-a",
		approved.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"}); err != nil {
		t.Fatalf("maker A relocation error = %v", err)
	}

	// Inactive taxpayer is refused.
	s2 := newTestServer(t)
	inactive := e5aApproved(t, s2)
	e5aExec(t, s2, `UPDATE taxpayer SET status = 'suspended' WHERE reference = $1`, inactive.TaxpayerRef)
	if _, err = s2.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-inactive",
		inactive.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("inactive taxpayer relocation = %v, want conflict", err)
	}

	// Missing profile is an internal error.
	s3 := newTestServer(t)
	noProfile := e5aApproved(t, s3)
	e5aExec(t, s3, `DELETE FROM party_profile_version WHERE party = $1`, noProfile.Party)
	if _, err = s3.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-no-profile",
		noProfile.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"}); err == nil {
		t.Fatal("missing profile relocation = nil, want error")
	}

	// Database failure during a plain lookup propagates as an error.
	s4 := newTestServer(t)
	broken := e5aApproved(t, s4)
	e5aExec(t, s4, `ALTER TABLE party_profile_version RENAME TO party_profile_version_gone`)
	if _, err = s4.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-db-error",
		broken.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"}); err == nil {
		t.Fatal("database error relocation = nil, want error")
	}
}

func TestE5aRelocationValidationAndDistrictBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := e5aApproved(t, s)

	missingUse := relocationAddress("HOME")
	missingUse.Use = nil
	if _, err := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-no-use",
		approved.Taxpayer.TIN, RelocationRequest{Address: missingUse, Reason: "move"}); err == nil {
		t.Fatal("missing address use = nil, want validation error")
	}
	postal := relocationAddress("HOME")
	postal.Use = transferPtr("postal")
	if _, err := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-postal",
		approved.Taxpayer.TIN, RelocationRequest{Address: postal, Reason: "move"}); err == nil {
		t.Fatal("postal relocation address = nil, want validation error")
	}
	if _, err := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-long-reason",
		approved.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: strings.Repeat("x", transferReasonMaxLength+1)}); err == nil {
		t.Fatal("long reason = nil, want validation error")
	}
	badPostcode := relocationAddress("HOME")
	badPostcode.PostalCode = transferPtr("bad")
	if _, err := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-bad-postcode",
		approved.Taxpayer.TIN, RelocationRequest{Address: badPostcode, Reason: "move"}); err == nil {
		t.Fatal("invalid postcode = nil, want validation error")
	}
	// NORTH resolves to the pack default office A.
	north := relocationAddress("HOME")
	north.Region = transferPtr("NORTH")
	if got := s.svc.districtOffice(north); got != s.pack.Routing.Default || got != "A" {
		t.Fatalf("north destination office = %q, want default A", got)
	}
	if _, err := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-north", approved.Taxpayer.TIN, RelocationRequest{Address: north, Reason: "move"}); err == nil {
		t.Fatal("same-office relocation accepted")
	}

	// A pack whose homeSouth office is not configured makes the district unverified.
	badPack := *s.pack
	badPack.Routing.HomeSouth = "Z"
	sBad := newTestServerWithPack(t, &badPack)
	subject := e5aApproved(t, sBad)
	_, err := sBad.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-bad-district",
		subject.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"})
	if err == nil || !strings.Contains(err.Error(), "district_unverified") {
		t.Fatalf("unverified district error = %v, want district_unverified", err)
	}
	if got := transferCaseCount(t, sBad, subject.TaxpayerRef); got != 0 {
		t.Fatalf("cases after unverified district = %d, want 0", got)
	}
}

func TestE5aCompanyVerificationMissingEvidenceAndFaults(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := e2gApproveCompany(t, s, e2gCompanyProfile("6201", "02-28", "1 Main St"))
	e5aExec(t, s, `UPDATE party_profile_version SET profile = profile #- '{evidence}' WHERE party = $1`, approved.Party)
	if _, err := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-no-evidence",
		approved.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"}); err == nil {
		t.Fatal("missing company evidence = nil, want verification error")
	}

	s2 := newTestServer(t)
	missingField := e2gApproveCompany(t, s2, e2gCompanyProfile("6201", "02-28", "1 Main St"))
	e5aExec(t, s2, `UPDATE party_profile_version
SET profile = jsonb_set(profile, '{registered_name}', '""'::jsonb) WHERE party = $1`, missingField.Party)
	if _, err := s2.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-missing-field",
		missingField.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"}); err == nil {
		t.Fatal("missing company field = nil, want verification error")
	}

	s3 := newTestServer(t)
	faulted := e2gApproveCompany(t, s3, e2gCompanyProfile("6201", "02-28", "1 Main St"))
	s3.svc.simulations[company] = simulation{fault: "pending"}
	if _, err := s3.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-fault",
		faulted.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"}); err == nil {
		t.Fatal("pending company check = nil, want verification error")
	}

	s4 := newTestServer(t)
	blocked := e2gApproveCompany(t, s4, e2gCompanyProfile("6201", "02-28", "1 Main St"))
	s4.svc.simulations[company] = simulation{}
	if _, err := s4.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-blocked",
		blocked.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"}); err == nil {
		t.Fatal("blocked company check = nil, want verification error")
	}
}

func TestE5aSegmentChangeValidationAndAuthorizationBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := e5aApproved(t, s)

	if _, err := s.svc.ChangeSegment(t.Context(), testPrincipal(t, tokenOwner), "req-seg-owner",
		approved.Taxpayer.TIN, SegmentChangeRequest{Segment: "large", Reason: "review"}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("owner segment change = %v, want forbidden", err)
	}
	if _, err := s.svc.ChangeSegment(t.Context(), testPrincipal(t, tokenMakerB), "req-seg-maker-b",
		approved.Taxpayer.TIN, SegmentChangeRequest{Segment: "large", Reason: "review"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("maker B segment change = %v, want not found", err)
	}
	if _, err := s.svc.ChangeSegment(t.Context(), testPrincipal(t, tokenService), "req-seg-service",
		approved.Taxpayer.TIN, SegmentChangeRequest{Segment: "large", Reason: "review"}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("service segment change = %v, want forbidden", err)
	}
	if _, err := s.svc.ChangeSegment(t.Context(), testPrincipal(t, tokenMakerBadOffice), "req-seg-bad-office",
		approved.Taxpayer.TIN, SegmentChangeRequest{Segment: "large", Reason: "review"}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("unscoped officer segment change = %v, want forbidden", err)
	}
	if _, err := s.svc.ChangeSegment(t.Context(), testPrincipal(t, tokenMakerA), "req-seg-empty",
		approved.Taxpayer.TIN, SegmentChangeRequest{}); err == nil {
		t.Fatal("empty segment = nil, want validation error")
	}
	if _, err := s.svc.ChangeSegment(t.Context(), testPrincipal(t, tokenMakerA), "req-seg-long",
		approved.Taxpayer.TIN, SegmentChangeRequest{Segment: strings.Repeat("x", transferSegmentMaxLength+1), Reason: "review"}); err == nil {
		t.Fatal("long segment = nil, want validation error")
	}
	if _, err := s.svc.ChangeSegment(t.Context(), testPrincipal(t, tokenMakerA), "req-seg-reason",
		approved.Taxpayer.TIN, SegmentChangeRequest{Segment: "large", Reason: strings.Repeat("x", transferReasonMaxLength+1)}); err == nil {
		t.Fatal("long segment reason = nil, want validation error")
	}
	if _, err := s.svc.ChangeSegment(t.Context(), testPrincipal(t, tokenMakerA), "req-seg-office",
		approved.Taxpayer.TIN, SegmentChangeRequest{Segment: "large", Office: "Z", Reason: "review"}); err == nil {
		t.Fatal("unknown segment office = nil, want validation error")
	}
	// Changing to the current segment conflicts.
	if current := scalarString(t, s.store,
		`SELECT service_group FROM segmentation_decision WHERE party = $1 ORDER BY profile_revision DESC, id DESC LIMIT 1`,
		approved.Party); current != "" {
		if _, err := s.svc.ChangeSegment(t.Context(), testPrincipal(t, tokenMakerA), "req-seg-same",
			approved.Taxpayer.TIN, SegmentChangeRequest{Segment: current, Reason: "review"}); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("unchanged segment = %v, want conflict", err)
		}
	}

	// A non-large segment with no requested office falls back to the current home office.
	s2 := newTestServer(t)
	other := e5aApproved(t, s2)
	c, err := s2.svc.ChangeSegment(t.Context(), testPrincipal(t, tokenMakerA), "req-seg-fallback",
		other.Taxpayer.TIN, SegmentChangeRequest{Segment: "medium", Reason: "review"})
	if err != nil {
		t.Fatalf("segment fallback error = %v", err)
	}
	if c.ToOffice != "A" || c.ToSegment != "medium" || c.FromOffice != "A" {
		t.Fatalf("segment fallback case = %+v", c)
	}

	// Invalid TIN and missing taxpayer propagate from the shared loader.
	s3 := newTestServer(t)
	if _, err := s3.svc.ChangeSegment(t.Context(), testPrincipal(t, tokenMakerA), "req-seg-tin",
		"bad", SegmentChangeRequest{Segment: "large", Reason: "review"}); err == nil {
		t.Fatal("invalid TIN segment change = nil, want error")
	}
}

// TestE5aPromotionDailyRunFailsClosed checks that a promotion the daily run
// cannot route or resolve fails the whole run and opens nothing.
func TestE5aPromotionDailyRunFailsClosed(t *testing.T) {
	t.Parallel()
	noOffice := func(t *testing.T) (*testServer, Application) {
		t.Helper()
		base := newTestServer(t)
		pack := *base.pack
		pack.ProfileFollowUp.LargeTaxpayerOffice = ""
		s := newTestServerWithPack(t, &pack)
		app := e5aApproved(t, s)
		e5aEnqueuePromotion(t, s, app)
		return s, app
	}
	missingTaxpayer := func(t *testing.T) (*testServer, Application) {
		t.Helper()
		s := newTestServer(t)
		app := e5aApproved(t, s)
		e5aEnqueuePromotion(t, s, app)
		e5aExec(t, s, `DELETE FROM taxpayer WHERE reference = $1`, app.TaxpayerRef)
		return s, app
	}
	withFault := func(sql ...string) func(*testing.T) (*testServer, Application) {
		return func(t *testing.T) (*testServer, Application) {
			t.Helper()
			s := newTestServer(t)
			app := e5aApproved(t, s)
			e5aEnqueuePromotion(t, s, app)
			for _, statement := range sql {
				e5aExec(t, s, statement)
			}
			return s, app
		}
	}
	for _, tc := range []struct {
		name  string
		setup func(*testing.T) (*testServer, Application)
	}{
		{"large-taxpayer office not configured", noOffice},
		{"queued taxpayer no longer exists", missingTaxpayer},
		{"promotion queue unavailable", withFault(`ALTER TABLE outbound_request RENAME TO outbound_request_gone`)},
		{"size recommendation cannot be cleared", withFault(
			// Fail only the clear that follows an opened promotion case, not the
			// annual review's earlier clears in the same run.
			`CREATE FUNCTION block_recommendation_clear() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF EXISTS (SELECT 1 FROM transfer_case WHERE trigger_source = 'strategic_sector_promotion') THEN
    RAISE EXCEPTION 'blocked';
  END IF;
  RETURN NULL;
END $$`,
			`CREATE TRIGGER block_recommendation_clear BEFORE DELETE ON segmentation_transfer
FOR EACH STATEMENT EXECUTE FUNCTION block_recommendation_clear()`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, app := tc.setup(t)
			rec := s.request(t, tokenService, http.MethodPost, "/api/v1/due-work",
				mustJSON(t, map[string]any{"date": fixedInstant.Format(isoDateLayout)}), "")
			assertStatus(t, rec, http.StatusInternalServerError)
			requireEqual(t, "transfer cases", transferCaseCount(t, s, app.TaxpayerRef), int64(0))
			requireEqual(t, "reservations", transferReservationCount(t, s, app.TaxpayerRef), int64(0))
		})
	}
}

// TestE5aDirectOpenOnReservedTaxpayerConflicts checks the opener's reservation
// guard below the routes: a second case for a reserved taxpayer is refused.
func TestE5aDirectOpenOnReservedTaxpayerConflicts(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	reserved := e5aApproved(t, s)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, e5RelocationPath(reserved.Taxpayer.TIN),
		mustJSON(t, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"}), ""), http.StatusOK)
	req := e5aEnqueuePromotion(t, s, reserved)
	if err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		open := transferOpen{
			taxpayer: *reserved.Taxpayer, party: partyRecord{Reference: reserved.Party},
			fromOffice: "A", toOffice: "B", trigger: TransferTriggerStrategicSectorPromotion,
			state: TransferStatePending, sourceKey: req.Key,
		}
		_, err := s.svc.openTransferCaseTx(ctx, tx, ScheduledServicePrincipal(), "req-open", open, fixedInstant)
		return err
	}); !errors.Is(err, ErrTaxpayerReserved) {
		t.Fatalf("direct open on reserved taxpayer = %v, want reserved conflict", err)
	}
	requireEqual(t, "transfer cases", transferCaseCount(t, s, reserved.TaxpayerRef), int64(1))
}

func TestE5aTransferStorageErrorBranches(t *testing.T) {
	t.Parallel()
	// Insert failure on transfer_case rolls back and leaves no reservation.
	s := newTestServer(t)
	subject := e5aApproved(t, s)
	e5aBlockInsert(t, s, "transfer_case", "block_transfer_insert")
	if _, err := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-insert-error",
		subject.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"}); err == nil {
		t.Fatal("blocked transfer insert = nil, want error")
	}
	if got := transferReservationCount(t, s, subject.TaxpayerRef); got != 0 {
		t.Fatalf("reservations after insert failure = %d, want 0", got)
	}

	// Reservation insert failure rolls back the case.
	s2 := newTestServer(t)
	subject2 := e5aApproved(t, s2)
	e5aBlockInsert(t, s2, "registration_reservation", "block_reservation_insert")
	if _, err := s2.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-reserve-error",
		subject2.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"}); err == nil {
		t.Fatal("blocked reservation insert = nil, want error")
	}
	if got := transferCaseCount(t, s2, subject2.TaxpayerRef); got != 0 {
		t.Fatalf("cases after reservation failure = %d, want 0", got)
	}

	// History write failure propagates.
	s3 := newTestServer(t)
	subject3 := e5aApproved(t, s3)
	e5aBlockInsert(t, s3, "history_record", "block_history_insert")
	if _, err := s3.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-history-error",
		subject3.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"}); err == nil {
		t.Fatal("blocked history insert = nil, want error")
	}

	// Failure recording an audit refusal also propagates.
	s4 := newTestServer(t)
	subject4 := e5aApproved(t, s4)
	e5aBlockInsert(t, s4, "audit_record", "block_audit_insert")
	if _, err := s4.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-audit-error",
		subject4.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("ZZ"), Reason: "move"}); err == nil {
		t.Fatal("blocked audit insert = nil, want error")
	}

	// Duplicate reservation insert returns the reserved conflict directly.
	s5 := newTestServer(t)
	subject5 := e5aApproved(t, s5)
	if err := s5.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return reserveTaxpayer(ctx, tx, subject5.TaxpayerRef, "holder-one", fixedInstant)
	}); err != nil {
		t.Fatalf("first reservation: %v", err)
	}
	if err := reserveTaxpayer(t.Context(), s5.store, subject5.TaxpayerRef, "holder-two", fixedInstant); !errors.Is(err, ErrTaxpayerReserved) {
		t.Fatalf("duplicate reserveTaxpayer = %v, want ErrTaxpayerReserved", err)
	}

	// A taxpayer that does not exist cannot be locked for a transfer.
	s6 := newTestServer(t)
	if err := s6.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := s6.svc.openTransferCaseTx(ctx, tx, ScheduledServicePrincipal(), "req-no-taxpayer", transferOpen{
			taxpayer: TaxpayerSummary{Reference: "taxpayer-missing"}, party: partyRecord{Reference: "party-missing"},
			fromOffice: "A", toOffice: "B", trigger: TransferTriggerRelocation, state: TransferStatePending,
		}, fixedInstant)
		if !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("open without taxpayer = %v, want not found", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("missing taxpayer tx: %v", err)
	}

	// Store helpers wire table errors and scan failures.
	s7 := newTestServer(t)
	subject7 := e5aApproved(t, s7)
	if got := scalarInt(t, s7.store, `SELECT count(*) FROM transfer_case`); got != 0 {
		t.Fatalf("initial transfer cases = %d, want 0", got)
	}
	e5aExec(t, s7, `ALTER TABLE registration_reservation RENAME TO taxpayer_reservation_gone`)
	if _, err := taxpayerReservationHolder(t.Context(), s7.store, subject7.TaxpayerRef); err == nil {
		t.Fatal("reservation holder with missing table = nil, want error")
	}
	e5aExec(t, s7, `ALTER TABLE transfer_case RENAME TO transfer_case_gone`)
	if _, _, err := loadTransferCaseBySourceKey(t.Context(), s7.store, "key"); err == nil {
		t.Fatal("source key lookup with missing table = nil, want error")
	}
	if _, err := listTransferCases(t.Context(), s7.store, ""); err == nil {
		t.Fatal("list cases with missing table = nil, want error")
	}
	if _, err := listTransferCases(t.Context(), s7.store, subject7.TaxpayerRef); err == nil {
		t.Fatal("list taxpayer cases with missing table = nil, want error")
	}
	if _, err := scanTransferCase(errScanner{}); err == nil {
		t.Fatal("scanTransferCase error = nil, want error")
	}
}

type errScanner struct{}

func (errScanner) Scan(...any) error { return errors.New("scan failed") }

func TestE5aTransferReadBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := e5aApproved(t, s)
	if _, err := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-read-open",
		approved.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"}); err != nil {
		t.Fatalf("open relocation error = %v", err)
	}

	if _, err := s.svc.ListTransferCases(t.Context(), testPrincipal(t, tokenOwner), "bad"); err == nil {
		t.Fatal("ListTransferCases invalid TIN = nil, want error")
	}
	issued, _, issueErr := s.pack.TINRule().Issue(43)
	if issueErr != nil {
		t.Fatalf("issue TIN: %v", issueErr)
	}
	if _, err := s.svc.ListTransferCases(t.Context(), testPrincipal(t, tokenOwner), issued); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("ListTransferCases missing taxpayer = %v, want not found", err)
	}
	if _, err := s.svc.ListTransferCases(t.Context(), testPrincipal(t, tokenOther), approved.Taxpayer.TIN); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("ListTransferCases other applicant = %v, want forbidden", err)
	}
	if _, err := s.svc.ListTransferCases(t.Context(), testPrincipal(t, tokenMakerB), approved.Taxpayer.TIN); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("ListTransferCases wrong office = %v, want not found", err)
	}
	view, err := s.svc.ListTransferCases(t.Context(), testPrincipal(t, tokenMakerA), approved.Taxpayer.TIN)
	if err != nil {
		t.Fatalf("ListTransferCases staff error = %v", err)
	}
	if len(view.Cases) != 1 || view.HomeOffice != "A" {
		t.Fatalf("ListTransferCases staff view = %+v", view)
	}

	// Store failure paths in the read.
	s2 := newTestServer(t)
	other := e5aApproved(t, s2)
	e5aExec(t, s2, `ALTER TABLE registration_reservation RENAME TO taxpayer_reservation_gone`)
	if _, err := s2.svc.ListTransferCases(t.Context(), testPrincipal(t, tokenOwner), other.Taxpayer.TIN); err == nil {
		t.Fatal("ListTransferCases reservation error = nil, want error")
	}
	s3 := newTestServer(t)
	other3 := e5aApproved(t, s3)
	e5aExec(t, s3, `ALTER TABLE transfer_case RENAME TO transfer_case_gone`)
	if _, err := s3.svc.ListTransferCases(t.Context(), testPrincipal(t, tokenOwner), other3.Taxpayer.TIN); err == nil {
		t.Fatal("ListTransferCases case error = nil, want error")
	}
	s4 := newTestServer(t)
	other4 := e5aApproved(t, s4)
	e5aExec(t, s4, `ALTER TABLE party RENAME TO party_gone`)
	if _, err := s4.svc.ListTransferCases(t.Context(), testPrincipal(t, tokenOwner), other4.Taxpayer.TIN); err == nil {
		t.Fatal("ListTransferCases party error = nil, want error")
	}
}

func TestE5aOpenerReturnsCaseForConsumedSourceKey(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	if _, found, err := loadTransferCaseBySourceKey(t.Context(), s.store, ""); err != nil || found {
		t.Fatalf("empty source key = found %v err %v, want false/nil", found, err)
	}
	app := e5aApproved(t, s)
	req := e5aEnqueuePromotion(t, s, app)
	r7cRunDueWork(t, s, fixedInstant.Format(isoDateLayout))
	requireEqual(t, "cases opened by the daily run", transferCaseCount(t, s, app.TaxpayerRef), int64(1))
	if err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		existing, err := s.svc.openTransferCaseTx(ctx, tx, ScheduledServicePrincipal(), "req-direct-existing", transferOpen{
			taxpayer: *app.Taxpayer, party: partyRecord{Reference: app.Party},
			fromOffice: "A", toOffice: "B", trigger: TransferTriggerStrategicSectorPromotion,
			state: TransferStatePending, sourceKey: req.Key,
		}, fixedInstant)
		if err != nil {
			return err
		}
		if existing.SourceKey != req.Key {
			t.Fatalf("direct existing source key = %q", existing.SourceKey)
		}
		return nil
	}); err != nil {
		t.Fatalf("direct existing open: %v", err)
	}
}

func TestE5aScannerAndIterationErrorBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	_ = e5aApproved(t, s)
	// A scan error inside listTransferCases is propagated.
	e5aExec(t, s, `ALTER TABLE transfer_case RENAME TO original_transfer_case`)
	e5aExec(t, s, `CREATE VIEW transfer_case AS SELECT
		NULL::text AS reference, ''::text AS taxpayer, ''::text AS party,
		''::text AS from_office, ''::text AS to_office, ''::text AS from_segment,
		''::text AS to_segment, ''::text AS trigger_source, ''::text AS state,
		false AS district_verified, false AS company_verified, ''::text AS source_key,
		''::text AS destination_country, ''::text AS destination_region, ''::text AS reason,
		''::text AS requested_by, ''::text AS approved_by, NULL::timestamptz AS approved_at,
		'{}'::text[] AS evidence_references, '[]'::jsonb AS handover_warnings,
		1 AS revision, now() AS created_at, now() AS updated_at, NULL::jsonb AS destination_address`)
	if _, err := listTransferCases(t.Context(), s.store, ""); err == nil {
		t.Fatal("listTransferCases with bad column type = nil, want scan error")
	}
	if _, found, err := loadTransferCaseBySourceKey(t.Context(), s.store, "no-such-key"); err != nil || found {
		t.Fatalf("missing source key = found %v err %v, want false/nil", found, err)
	}
}
