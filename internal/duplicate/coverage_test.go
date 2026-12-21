package duplicate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type failingScanner struct {
	err error
}

func (f failingScanner) Scan(_ ...any) error {
	return f.err
}

func installFailTrigger(t *testing.T, st *store.Store, functionName, table, event, message string) {
	t.Helper()
	functionSQL := fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION '%s'; END; $$`, functionName, message)
	if _, err := st.Exec(t.Context(), functionSQL); err != nil {
		t.Fatalf("create failure function %s: %v", functionName, err)
	}
	triggerSQL := fmt.Sprintf(`CREATE TRIGGER fail_%s BEFORE %s ON %s
		FOR EACH ROW EXECUTE FUNCTION %s()`, functionName, event, table, functionName)
	if _, err := st.Exec(t.Context(), triggerSQL); err != nil {
		t.Fatalf("create failure trigger %s: %v", functionName, err)
	}
}

func TestDefaultsRefusalHelpersAndScannerErrors(t *testing.T) {
	t.Parallel()
	svc, st, pack := newTestService(t)
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		return svc.history(ctx, tx, audit.HistoryRecord{
			Target: "default-target", Action: "defaulted", Actor: domain.PrincipalID("principal"), Outcome: "success",
		})
	}); err != nil {
		t.Fatalf("history defaults error = %v", err)
	}
	if got := scalarInt(t, st,
		`SELECT count(*) FROM history_record WHERE target = 'default-target' AND office = 'unassigned' AND channel = 'service'`); got != 1 {
		t.Fatalf("defaulted history rows = %d, want 1", got)
	}
	if (&Service{pack: nil}).hasOffice("A") {
		t.Fatal("hasOffice with nil pack = true, want false")
	}
	if got := refusalReason(domain.ErrInvalid); got != refusalReasonValidation {
		t.Fatalf("refusalReason invalid = %q", got)
	}
	if got := refusalReason(errors.New("other")); got != "refused" {
		t.Fatalf("refusalReason unknown = %q", got)
	}
	if got := refusalReason(domain.ErrForbidden); got != refusalReasonForbidden {
		t.Fatalf("refusalReason forbidden = %q", got)
	}
	if got := refusalReason(domain.ErrNotFound); got != refusalReasonNotFound {
		t.Fatalf("refusalReason not found = %q", got)
	}
	if got := refusalReason(domain.ErrConflict); got != refusalReasonConflict {
		t.Fatalf("refusalReason conflict = %q", got)
	}
	if got := refusalOffice(auth.Principal{}); got != fallbackOffice {
		t.Fatalf("refusalOffice empty = %q", got)
	}
	if got := refusalOffice(auth.Principal{Office: "B"}); got != "B" {
		t.Fatalf("refusalOffice office = %q", got)
	}
	criterion, _, matched := CompareNames(pack, Names{OfficialName: "Katherine"}, Names{OfficialName: "Kxthxrine"})
	if !matched || criterion != CriterionNameSimilar {
		t.Fatalf("two insertion match = %q/%v, want similarity", criterion, matched)
	}
	below := ScoreNames(pack, Names{OfficialName: "Katherine Johnson"}, Names{OfficialName: "eatherine Jehnson"})
	if below.Matched || below.Band != MatchBandBelowAdvisory {
		t.Fatalf("below-advisory score = %+v, want no match", below)
	}
	if _, err := scanReservation(failingScanner{err: errors.New("scan failed")}); err == nil {
		t.Fatal("scanReservation error = nil, want error")
	}
	if _, err := scanCandidate(failingScanner{err: errors.New("scan failed")}); err == nil {
		t.Fatal("scanCandidate error = nil, want error")
	}
}

func TestReservationRevisionTracksEveryChangedField(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	firstCmd := reservationCommand("application-fields", 1, individualSubject("000000001", "Original Name"))
	firstCmd.Lineage = "lineage-a"
	first, err := svc.Reserve(t.Context(), firstCmd)
	if err != nil {
		t.Fatalf("Reserve first error = %v", err)
	}
	secondCmd := reservationCommand("application-fields", 2, individualSubject("000000001", "Original Name"))
	secondCmd.Subject.TradingName = "Alias One"
	secondCmd.Subject.BirthDate = "1991-02-03"
	secondCmd.Party = "party-proposal"
	secondCmd.Office = "B"
	secondCmd.Lineage = "lineage-b"
	second, err := svc.Reserve(t.Context(), secondCmd)
	if err != nil {
		t.Fatalf("Reserve second error = %v", err)
	}
	assertReservationEqual(t, second, freshReservation(t, st, "application-fields"))
	if second.TradingName != "Alias One" || second.BirthDate != "1991-02-03" || second.Party != "party-proposal" ||
		second.Office != "B" || second.Lineage != "lineage-b" {
		t.Fatalf("revised fields = %+v", second)
	}
	for _, field := range []string{"revision", "trading_name", "birth_date", "party", "office", "lineage"} {
		if got := scalarInt(t, st,
			`SELECT count(*) FROM history_record WHERE target = $1 AND $2 = ANY(changed_fields)`,
			first.Reference, field); got != 1 {
			t.Fatalf("changed field %q history rows = %d, want 1", field, got)
		}
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM history_record WHERE target = $1 AND 'official_name' = ANY(changed_fields)`, first.Reference); got != 0 {
		t.Fatalf("unchanged official_name history rows = %d, want 0", got)
	}
}

func TestStoreHelpersOpenAndClosedPaths(t *testing.T) {
	t.Parallel()
	svc, st, pack := newTestService(t)
	reserved, err := svc.Reserve(t.Context(), reservationCommand("application-open", 1,
		individualSubject("000000001", "Open Helper")))
	if err != nil {
		t.Fatalf("Reserve error = %v", err)
	}
	assertStoreHelperMissingAndDuplicate(t, st, pack, reserved)
	if resolved, err := resolveCandidateUpdate(t.Context(), st, candidateResolution{application: "app", revision: 1, reference: "ref", resolution: ResolutionDistinct, reviewer: "p", reason: "r", now: fixedInstant}); err != nil || resolved {
		t.Fatalf("resolveCandidateUpdate missing = %v/%v, want false nil", resolved, err)
	}
	key, _, _ := NormalizeKey(individualSubject("000000002", "Other"), pack)
	if _, found, err := loadBlockingByPartyKey(t.Context(), st, key, "party-missing"); err != nil || found {
		t.Fatalf("loadBlockingByPartyKey missing = %v/%v", found, err)
	}
	if list, err := listCandidates(t.Context(), st, "application-none", 1); err != nil || len(list) != 0 {
		t.Fatalf("listCandidates missing = %+v/%v", list, err)
	}
	assertStoreHelperTransaction(t, st)
	assertStoreHelperClosedErrors(t, st, key)
}

func assertStoreHelperMissingAndDuplicate(t *testing.T, st *store.Store, pack *countrypack.Pack, reserved Reservation) {
	t.Helper()
	if _, found, err := loadPendingByApplication(t.Context(), st, "missing", false); err != nil || found {
		t.Fatalf("loadPending missing = %v/%v", found, err)
	}
	if _, found, err := loadActiveByParty(t.Context(), st, "missing", false); err != nil || found {
		t.Fatalf("loadActive missing = %v/%v", found, err)
	}
	key, _, _ := NormalizeKey(individualSubject("000000002", "Other"), pack)
	if blocked, err := findBlockingRecord(t.Context(), st, key, "", ""); err != nil || blocked {
		t.Fatalf("findBlocking empty = %v/%v", blocked, err)
	}
	duplicate := reserved
	duplicate.Reference = "identity-direct-duplicate"
	duplicate.Application = "application-open-duplicate"
	if inserted, err := insertReservation(t.Context(), st, duplicate); err != nil || inserted {
		t.Fatalf("insertReservation duplicate = %v/%v, want false nil", inserted, err)
	}
	if err := updateReservationSameKey(t.Context(), st, Reservation{Reference: "identity-missing"}); err == nil {
		t.Fatal("updateReservationSameKey missing = nil, want error")
	}
	moved, err := updateStateByReference(t.Context(), st, reserved.Reference, "wrong", StateActive, "party", fixedInstant)
	if err != nil || moved {
		t.Fatalf("updateState wrong state = %v/%v, want false nil", moved, err)
	}
}

func assertStoreHelperTransaction(t *testing.T, st *store.Store) {
	t.Helper()
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		if _, found, err := loadCandidateForUpdate(ctx, tx, "app", 1, "ref"); err != nil || found {
			t.Fatalf("loadCandidateForUpdate missing = %v/%v", found, err)
		}
		if resolutionErr := swapReservationKey(ctx, tx, Reservation{Reference: "identity-missing"}); resolutionErr == nil {
			t.Fatal("swapReservationKey missing = nil, want error")
		}
		return nil
	}); err != nil {
		t.Fatalf("helper transaction error = %v", err)
	}
}

func assertStoreHelperClosedErrors(t *testing.T, st *store.Store, key Key) {
	t.Helper()
	st.Close()
	if _, _, err := loadPendingByApplication(t.Context(), st, "x", false); err == nil {
		t.Fatal("loadPending closed = nil, want error")
	}
	if _, _, err := loadActiveByParty(t.Context(), st, "x", false); err == nil {
		t.Fatal("loadActive closed = nil, want error")
	}
	if _, err := findBlockingRecord(t.Context(), st, key, "", ""); err == nil {
		t.Fatal("findBlocking closed = nil, want error")
	}
	if _, err := insertReservation(t.Context(), st, Reservation{}); err == nil {
		t.Fatal("insertReservation closed = nil, want error")
	}
	if err := updateReservationSameKey(t.Context(), st, Reservation{}); err == nil {
		t.Fatal("updateReservationSameKey closed = nil, want error")
	}
	if _, err := updateStateByReference(t.Context(), st, "r", StatePending, StateActive, "p", fixedInstant); err == nil {
		t.Fatal("updateStateByReference closed = nil, want error")
	}
	if _, _, err := loadBlockingByPartyKey(t.Context(), st, key, "p"); err == nil {
		t.Fatal("loadBlockingByPartyKey closed = nil, want error")
	}
	if _, err := listScreeningRecords(t.Context(), st, KindIndividual, "a", "a", ""); err == nil {
		t.Fatal("listScreeningRecords closed = nil, want error")
	}
	if _, err := insertCandidate(t.Context(), st, Candidate{}); err == nil {
		t.Fatal("insertCandidate closed = nil, want error")
	}
	if _, err := listCandidates(t.Context(), st, "a", 1); err == nil {
		t.Fatal("listCandidates closed = nil, want error")
	}
	if _, err := resolveCandidateUpdate(t.Context(), st, candidateResolution{application: "a", revision: 1, reference: "r", resolution: ResolutionDistinct, reviewer: "p", reason: "reason", now: fixedInstant}); err == nil {
		t.Fatal("resolveCandidateUpdate closed = nil, want error")
	}
}

func TestAuditFailureReturnsErrorsWithoutSilentSuccess(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	_, err := svc.Reserve(t.Context(), reservationCommand("application-audit-existing", 1,
		individualSubject("000000001", "Katherine Johnson")))
	if err != nil {
		t.Fatalf("Reserve existing error = %v", err)
	}
	if _, err := svc.Reserve(t.Context(), reservationCommand("application-audit-candidate", 1,
		individualSubject("000000002", "Katherine Johnson"))); err != nil {
		t.Fatalf("Reserve candidate error = %v", err)
	}
	screen, err := svc.Screen(t.Context(), screeningCommand("application-audit-review", 1,
		individualSubject("000000003", "Katherine Johnson")))
	if err != nil {
		t.Fatalf("Screen error = %v", err)
	}
	candidateRef := screen.Candidates[0].CandidateReference
	installFailTrigger(t, st, "fail_audit_insert", "audit_record", "INSERT", "forced audit failure")

	actions := []struct {
		name string
		call func() error
		want error
	}{
		{name: "CheckEntry", want: ErrDuplicateIdentity, call: func() error {
			_, err := svc.CheckEntry(t.Context(), EntryCommand{
				Application: "application-other", Subject: individualSubject("000000001", "Other"),
				Actor: domain.PrincipalID("p"), Office: "A", RequestID: "r1",
			})
			return err
		}},
		{name: "Reserve", want: ErrDuplicateIdentity, call: func() error {
			_, err := svc.Reserve(t.Context(), reservationCommand("application-other", 1,
				individualSubject("000000001", "Other")))
			return err
		}},
		{name: "Recheck", want: ErrDuplicateIdentity, call: func() error {
			return svc.Recheck(t.Context(), CheckCommand{
				Application: "application-other", Subject: individualSubject("000000001", "Other"),
			})
		}},
		{name: "CheckApproval", want: ErrDuplicateIdentity, call: func() error {
			_, err := svc.CheckApproval(t.Context(), approvalCommand("application-other", 1,
				individualSubject("000000001", "Other")))
			return err
		}},
		{name: "CheckEntryTx", want: ErrDuplicateIdentity, call: func() error {
			var txErr error
			txErr = withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
				_, txErr = svc.CheckEntryTx(ctx, tx, EntryCommand{
					Application: "application-other-tx", Subject: individualSubject("000000001", "Other"),
				})
				return txErr
			})
			return txErr
		}},
		{name: "ReserveTx", want: ErrDuplicateIdentity, call: func() error {
			var txErr error
			txErr = withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
				_, txErr = svc.ReserveTx(ctx, tx, reservationCommand("application-other-tx", 1,
					individualSubject("000000001", "Other")))
				return txErr
			})
			return txErr
		}},
		{name: "RecheckTx", want: ErrDuplicateIdentity, call: func() error {
			var txErr error
			txErr = withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
				txErr = svc.RecheckTx(ctx, tx, CheckCommand{
					Application: "application-other-tx", Subject: individualSubject("000000001", "Other"),
				})
				return txErr
			})
			return txErr
		}},
		{name: "CheckApprovalTx", want: ErrDuplicateIdentity, call: func() error {
			var txErr error
			txErr = withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
				_, txErr = svc.CheckApprovalTx(ctx, tx, approvalCommand("application-other-tx", 1,
					individualSubject("000000001", "Other")))
				return txErr
			})
			return txErr
		}},
		{name: "Resolve forbidden", want: domain.ErrForbidden, call: func() error {
			_, err := svc.Resolve(t.Context(), ResolveCommand{
				Application: "application-audit-review", Revision: 1, CandidateReference: candidateRef,
				Resolution: ResolutionDistinct, Reason: "reason",
				Actor: auth.Principal{ID: "principal-maker", Roles: []auth.Role{auth.RoleMaker}, Office: "A", Offices: []auth.Office{"A"}},
			})
			return err
		}},
		{name: "ResolveTx not found", want: domain.ErrNotFound, call: func() error {
			var txErr error
			txErr = withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
				_, txErr = svc.ResolveTx(ctx, tx, ResolveCommand{
					Application: "application-audit-review", Revision: 1, CandidateReference: candidateRef,
					Resolution: ResolutionDistinct, Reason: "reason", Actor: checker("B", "principal-checker-b"),
				})
				return txErr
			})
			return txErr
		}},
	}
	for _, action := range actions {
		err := action.call()
		if err == nil {
			t.Fatalf("%s error = nil, want audit failure", action.name)
		}
		if errors.Is(err, action.want) {
			t.Fatalf("%s error = %v, must surface audit failure instead of %v", action.name, err, action.want)
		}
		if !strings.Contains(err.Error(), "forced audit failure") {
			t.Fatalf("%s error = %v, want forced audit failure", action.name, err)
		}
	}
	if fresh := freshCandidate(t, st, "application-audit-review", 1, candidateRef); fresh.Resolution != ResolutionOpen {
		t.Fatalf("candidate changed during audit failures: %+v", fresh)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM identity_record`); got != 2 {
		t.Fatalf("identity rows after audit failures = %d, want 2", got)
	}
}

func TestHistoryFailureRollsBackEveryWrite(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	existing, err := svc.Reserve(t.Context(), reservationCommand("application-existing", 1,
		individualSubject("000000001", "Katherine Johnson")))
	if err != nil {
		t.Fatalf("Reserve existing error = %v", err)
	}
	if _, err := svc.Reserve(t.Context(), reservationCommand("application-active", 1,
		individualSubject("000000004", "Active Party"))); err != nil {
		t.Fatalf("Reserve active error = %v", err)
	}
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		_, err := svc.ConfirmPartyTx(ctx, tx, PartyCommand{Application: "application-active", Revision: 1, Party: "party-active"})
		return err
	}); err != nil {
		t.Fatalf("ConfirmPartyTx setup error = %v", err)
	}
	installFailTrigger(t, st, "fail_history_insert", "history_record", "INSERT", "forced history failure")

	if _, err := svc.Reserve(t.Context(), reservationCommand("application-hfail", 1,
		individualSubject("000000002", "New Reservation"))); err == nil {
		t.Fatal("Reserve with failing history = nil, want error")
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM identity_record WHERE application = 'application-hfail'`); got != 0 {
		t.Fatalf("rolled back new reservation rows = %d, want 0", got)
	}
	if _, err := svc.Reserve(t.Context(), reservationCommand("application-existing", 2,
		individualSubject("000000001", "Changed Name"))); err == nil {
		t.Fatal("revise Reserve with failing history = nil, want error")
	}
	assertReservationEqual(t, existing, freshReservation(t, st, "application-existing"))

	if _, err := svc.Screen(t.Context(), screeningCommand("application-screen", 1,
		individualSubject("000000003", "Katherine Johnson"))); err == nil {
		t.Fatal("Screen with failing history = nil, want error")
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM review_candidate WHERE application = 'application-screen'`); got != 0 {
		t.Fatalf("rolled back screening rows = %d, want 0", got)
	}
	if _, err := svc.CheckApproval(t.Context(), approvalCommand("application-approve", 1,
		individualSubject("000000005", "Katherine Johnson"))); err == nil {
		t.Fatal("CheckApproval with failing screening history = nil, want error")
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM review_candidate WHERE application = 'application-approve'`); got != 0 {
		t.Fatalf("rolled back approval screening rows = %d, want 0", got)
	}

	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		_, err := svc.ConfirmPartyTx(ctx, tx, PartyCommand{Application: "application-existing", Revision: 1, Party: "party-fail"})
		return err
	}); err == nil {
		t.Fatal("ConfirmPartyTx with failing history = nil, want error")
	}
	assertReservationEqual(t, existing, freshReservation(t, st, "application-existing"))
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		_, err := svc.RejectApplicationTx(ctx, tx, TransitionCommand{
			Application: "application-existing", Reason: "reject fail",
		})
		return err
	}); err == nil {
		t.Fatal("RejectApplicationTx with failing history = nil, want error")
	}
	assertReservationEqual(t, existing, freshReservation(t, st, "application-existing"))
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		_, err := svc.ReleaseApplicationTx(ctx, tx, TransitionCommand{
			Application: "application-existing", Reason: "release fail",
		})
		return err
	}); err == nil {
		t.Fatal("ReleaseApplicationTx with failing history = nil, want error")
	}
	assertReservationEqual(t, existing, freshReservation(t, st, "application-existing"))
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		_, err := svc.ArchivePartyTx(ctx, tx, TransitionCommand{Party: "party-active", Reason: "archive fail"})
		return err
	}); err == nil {
		t.Fatal("ArchivePartyTx with failing history = nil, want error")
	}
	active := freshReservation(t, st, "application-active")
	if active.State != StateActive {
		t.Fatalf("active state after failed archive = %q", active.State)
	}
}

func TestCandidateInsertFailureStopsScreenAndApproval(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	if _, err := svc.Reserve(t.Context(), reservationCommand("application-existing", 1,
		individualSubject("000000001", "Katherine Johnson"))); err != nil {
		t.Fatalf("Reserve error = %v", err)
	}
	installFailTrigger(t, st, "fail_candidate_insert", "review_candidate", "INSERT", "forced candidate failure")
	if _, err := svc.Screen(t.Context(), screeningCommand("application-screen", 1,
		individualSubject("000000002", "Katherine Johnson"))); err == nil {
		t.Fatal("Screen with failing candidate insert = nil, want error")
	}
	if _, err := svc.CheckApproval(t.Context(), approvalCommand("application-approve", 1,
		individualSubject("000000003", "Katherine Johnson"))); err == nil {
		t.Fatal("CheckApproval with failing candidate insert = nil, want error")
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM review_candidate`); got != 0 {
		t.Fatalf("candidate rows after failures = %d, want 0", got)
	}
}

func TestCandidateUpdateAndResolutionHistoryFailures(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	if _, err := svc.Reserve(t.Context(), reservationCommand("application-existing", 1,
		individualSubject("000000001", "Katherine Johnson"))); err != nil {
		t.Fatalf("Reserve error = %v", err)
	}
	screen, err := svc.Screen(t.Context(), screeningCommand("application-review", 1,
		individualSubject("000000002", "Katherine Johnson")))
	if err != nil {
		t.Fatalf("Screen error = %v", err)
	}
	ref := screen.Candidates[0].CandidateReference
	installFailTrigger(t, st, "fail_candidate_update", "review_candidate", "UPDATE", "forced candidate update failure")
	if _, err := svc.Resolve(t.Context(), ResolveCommand{
		Application: "application-review", Revision: 1, CandidateReference: ref,
		Resolution: ResolutionDistinct, Reason: "clear", Actor: checker("A", "principal-checker-a"), RequestID: "req-update-fail",
	}); err == nil {
		t.Fatal("Resolve with failing candidate update = nil, want error")
	}
	if fresh := freshCandidate(t, st, "application-review", 1, ref); fresh.Resolution != ResolutionOpen {
		t.Fatalf("candidate after failed update = %+v", fresh)
	}

	if _, err := st.Exec(t.Context(), `DROP TRIGGER fail_fail_candidate_update ON review_candidate`); err != nil {
		t.Fatalf("drop candidate trigger: %v", err)
	}
	installFailTrigger(t, st, "fail_resolve_history", "history_record", "INSERT", "forced resolution history failure")
	if _, err := svc.Resolve(t.Context(), ResolveCommand{
		Application: "application-review", Revision: 1, CandidateReference: ref,
		Resolution: ResolutionDistinct, Reason: "clear", Actor: checker("A", "principal-checker-a"), RequestID: "req-history-fail",
	}); err == nil {
		t.Fatal("Resolve with failing history = nil, want error")
	}
	if fresh := freshCandidate(t, st, "application-review", 1, ref); fresh.Resolution != ResolutionOpen {
		t.Fatalf("candidate after failed history = %+v", fresh)
	}
}

func TestIdentityUpdateTriggerFailures(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	first, err := svc.Reserve(t.Context(), reservationCommand("application-one", 1,
		individualSubject("000000001", "Update One")))
	if err != nil {
		t.Fatalf("Reserve one error = %v", err)
	}
	if _, err := svc.Reserve(t.Context(), reservationCommand("application-two", 1,
		individualSubject("000000002", "Update Two"))); err != nil {
		t.Fatalf("Reserve two error = %v", err)
	}
	if _, err := svc.Reserve(t.Context(), reservationCommand("application-active", 1,
		individualSubject("000000003", "Active Three"))); err != nil {
		t.Fatalf("Reserve active error = %v", err)
	}
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		_, err := svc.ConfirmPartyTx(ctx, tx, PartyCommand{Application: "application-active", Revision: 1, Party: "party-three"})
		return err
	}); err != nil {
		t.Fatalf("Confirm setup error = %v", err)
	}
	installFailTrigger(t, st, "fail_identity_update", "identity_record", "UPDATE", "forced identity update failure")

	if _, err := svc.Reserve(t.Context(), reservationCommand("application-one", 2,
		individualSubject("000000001", "Renamed One"))); err == nil {
		t.Fatal("Reserve same-key update with trigger = nil, want error")
	}
	assertReservationEqual(t, first, freshReservation(t, st, "application-one"))
	if _, err := svc.Reserve(t.Context(), reservationCommand("application-one", 2,
		individualSubject("000000004", "Exchanged One"))); err == nil {
		t.Fatal("Reserve swap update with trigger = nil, want error")
	}
	assertReservationEqual(t, first, freshReservation(t, st, "application-one"))
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		_, err := svc.ConfirmPartyTx(ctx, tx, PartyCommand{Application: "application-one", Revision: 1, Party: "party-one"})
		return err
	}); err == nil {
		t.Fatal("ConfirmPartyTx with update trigger = nil, want error")
	}
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		_, err := svc.RejectApplicationTx(ctx, tx, TransitionCommand{Application: "application-one", Reason: "reject"})
		return err
	}); err == nil {
		t.Fatal("RejectApplicationTx with update trigger = nil, want error")
	}
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		_, err := svc.ReleaseApplicationTx(ctx, tx, TransitionCommand{Application: "application-one", Reason: "release"})
		return err
	}); err == nil {
		t.Fatal("ReleaseApplicationTx with update trigger = nil, want error")
	}
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		_, err := svc.ArchivePartyTx(ctx, tx, TransitionCommand{Party: "party-three", Reason: "archive"})
		return err
	}); err == nil {
		t.Fatal("ArchivePartyTx with update trigger = nil, want error")
	}
	assertReservationEqual(t, first, freshReservation(t, st, "application-one"))
	if got := freshReservation(t, st, "application-active").State; got != StateActive {
		t.Fatalf("active state after failed archive = %q", got)
	}
}

func TestRejectedRecordWithDifferentKeyIsIgnored(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	if _, err := svc.Reserve(t.Context(), reservationCommand("application-old", 1,
		individualSubject("000000001", "Rejected Name"))); err != nil {
		t.Fatalf("Reserve old error = %v", err)
	}
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		_, err := svc.RejectApplicationTx(ctx, tx, TransitionCommand{Application: "application-old", Reason: "rejected"})
		return err
	}); err != nil {
		t.Fatalf("RejectApplicationTx error = %v", err)
	}
	result, err := svc.Screen(t.Context(), screeningCommand("application-new", 1,
		individualSubject("000000002", "Rejected Name")))
	if err != nil {
		t.Fatalf("Screen error = %v", err)
	}
	if len(result.Candidates) != 0 {
		t.Fatalf("different-key rejected candidate = %+v, want none", result)
	}
}
