package duplicate

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestCheckEntryBlocksWithoutDisclosingHolder(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	existingCmd := reservationCommand("application-existing", 1, individualSubject("000000001", "Ada Lovelace"))
	existing, err := svc.Reserve(t.Context(), existingCmd)
	if err != nil {
		t.Fatalf("Reserve existing error = %v", err)
	}

	result, err := svc.CheckEntry(t.Context(), EntryCommand{
		Application: "application-new",
		Subject:     individualSubject("000 000 001", "Grace Hopper"),
		Actor:       domain.PrincipalID("principal-other"),
		Office:      "B",
		RequestID:   "req-entry-blocked",
	})
	if !errors.Is(err, ErrDuplicateIdentity) {
		t.Fatalf("CheckEntry error = %v, want ErrDuplicateIdentity", err)
	}
	if result.Complete {
		t.Fatalf("blocked entry result = %+v, want not complete", result)
	}
	if strings.Contains(err.Error(), existing.Reference) || strings.Contains(err.Error(), existing.Application) ||
		strings.Contains(err.Error(), "Ada") {
		t.Fatalf("blocked entry error disclosed holder: %q", err.Error())
	}
	if got := scalarInt(t, st,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND actor = 'principal-other' AND office = 'B' AND request_id = 'req-entry-blocked' AND target = 'identity-entry' AND reason = 'duplicate_identity'`); got != 1 {
		t.Fatalf("entry refusal audit rows = %d, want 1", got)
	}

	clearEntry, err := svc.CheckEntry(t.Context(), EntryCommand{
		Application: "application-clear",
		Subject:     individualSubject("000000002", "Grace Hopper"),
		Actor:       domain.PrincipalID("principal-other"),
		Office:      "B",
		RequestID:   "req-entry-clear",
	})
	if err != nil || !clearEntry.Complete || clearEntry.Warning != "" {
		t.Fatalf("clear entry = %+v/%v, want complete", clearEntry, err)
	}
	assertEntryWarnings(t, svc, st)
}

func assertEntryWarnings(t *testing.T, svc *Service, st *store.Store) {
	t.Helper()
	partial, err := svc.CheckEntry(t.Context(), EntryCommand{
		Application: "application-partial",
		Subject:     Subject{Kind: KindIndividual, Issuer: "HOME"},
		Actor:       domain.PrincipalID("principal-other"),
		Office:      "B",
		RequestID:   "req-entry-partial",
	})
	if err != nil || partial.Complete || partial.Warning != WarningIncompleteIdentity {
		t.Fatalf("partial entry = %+v/%v, want incomplete warning", partial, err)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM identity_record`); got != 1 {
		t.Fatalf("identity records after entry checks = %d, want 1", got)
	}
	if _, err := svc.CheckEntry(t.Context(), EntryCommand{
		Subject: Subject{Kind: "trust", Issuer: "HOME", Number: "1"},
	}); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("invalid entry error = %v, want ErrInvalid", err)
	}
	assertEntryTxChecks(t, svc, st)
}

func assertEntryTxChecks(t *testing.T, svc *Service, st *store.Store) {
	t.Helper()
	var txErr error
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		_, txErr = svc.CheckEntryTx(ctx, tx, EntryCommand{
			Application: "application-tx",
			Subject:     individualSubject("000000001", "Grace Hopper"),
			Actor:       domain.PrincipalID("principal-other"),
			Office:      "B",
			RequestID:   "req-entry-tx-blocked",
		})
		return nil
	}); err != nil {
		t.Fatalf("CheckEntryTx transaction error = %v", err)
	}
	if !errors.Is(txErr, ErrDuplicateIdentity) {
		t.Fatalf("CheckEntryTx error = %v, want ErrDuplicateIdentity", txErr)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM audit_record WHERE request_id = 'req-entry-tx-blocked' AND reason = 'duplicate_identity'`); got != 1 {
		t.Fatalf("CheckEntryTx refusal audit rows = %d, want 1", got)
	}
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		res, err := svc.CheckEntryTx(ctx, tx, EntryCommand{
			Application: "application-tx-clear",
			Subject:     individualSubject("000000002", "Grace Hopper"),
		})
		if err != nil || !res.Complete {
			t.Fatalf("CheckEntryTx clear = %+v/%v", res, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("CheckEntryTx clear transaction error = %v", err)
	}
}

func TestReservePersistsNormalisedKeyAndIsIdempotent(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	cmd := reservationCommand("application-1", 1, individualSubject(" 000 000-001 ", "Ada Lovelace"))
	rec, err := svc.Reserve(t.Context(), cmd)
	if err != nil {
		t.Fatalf("Reserve error = %v", err)
	}
	if rec.Key != (Key{Kind: KindIndividual, Issuer: "HOME", DocumentKind: "card", Number: "000000001"}) {
		t.Fatalf("reserved key = %+v", rec.Key)
	}
	if rec.State != StatePending || rec.Office != "A" || rec.Lineage != "application-1" || rec.PackVersion != "EXAMPLE-1" {
		t.Fatalf("reserved record = %+v", rec)
	}
	if !rec.CreatedAt.Equal(fixedInstant) || !rec.UpdatedAt.Equal(fixedInstant) {
		t.Fatalf("reserved times = %v/%v", rec.CreatedAt, rec.UpdatedAt)
	}
	assertReservationEqual(t, rec, freshReservation(t, st, "application-1"))
	if got := scalarInt(t, st,
		`SELECT count(*) FROM history_record WHERE target = $1 AND target_revision = 1 AND action = 'identity_reserved' AND actor = 'principal-maker' AND office = 'A' AND channel = 'service' AND correlation_reference = 'req-application-1' AND next_state = 'pending'`,
		rec.Reference); got != 1 {
		t.Fatalf("reservation history rows = %d, want 1", got)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM audit_record WHERE action = 'refusal'`); got != 0 {
		t.Fatalf("refusal audit rows after success = %d, want 0", got)
	}

	retry, err := svc.Reserve(t.Context(), cmd)
	if err != nil {
		t.Fatalf("retry Reserve error = %v", err)
	}
	assertReservationEqual(t, rec, retry)
	if got := scalarInt(t, st, `SELECT count(*) FROM identity_record WHERE application = 'application-1'`); got != 1 {
		t.Fatalf("reservation rows after retry = %d, want 1", got)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM history_record WHERE target = $1`, rec.Reference); got != 1 {
		t.Fatalf("history rows after retry = %d, want 1", got)
	}

	assertRevisedReservation(t, svc, st, rec)
	assertReservationValidation(t, svc, st)
	assertReservationTxChecks(t, svc, st)
}

func assertRevisedReservation(t *testing.T, svc *Service, st *store.Store, rec Reservation) {
	t.Helper()
	reviseCmd := reservationCommand("application-1", 2, individualSubject("000000001", "Ada Byron"))
	reviseCmd.Subject.Locality = "City"
	revised, err := svc.Reserve(t.Context(), reviseCmd)
	if err != nil {
		t.Fatalf("revise Reserve error = %v", err)
	}
	if revised.Reference != rec.Reference || revised.Revision != 2 || revised.OfficialName != "Ada Byron" || revised.Locality != "City" {
		t.Fatalf("revised reservation = %+v", revised)
	}
	if !revised.CreatedAt.Equal(rec.CreatedAt) || !revised.UpdatedAt.Equal(fixedInstant) {
		t.Fatalf("revised times = %v/%v", revised.CreatedAt, revised.UpdatedAt)
	}
	assertReservationEqual(t, revised, freshReservation(t, st, "application-1"))
	if got := scalarInt(t, st,
		`SELECT count(*) FROM history_record WHERE target = $1 AND target_revision = 2 AND action = 'identity_reserved' AND 'revision' = ANY(changed_fields) AND 'official_name' = ANY(changed_fields) AND 'locality' = ANY(changed_fields)`,
		rec.Reference); got != 1 {
		t.Fatalf("revised reservation history rows = %d, want 1", got)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM identity_record`); got != 1 {
		t.Fatalf("reservation rows after revision = %d, want 1", got)
	}
}

func assertReservationValidation(t *testing.T, svc *Service, st *store.Store) {
	t.Helper()
	validationCases := []struct {
		name string
		cmd  ReservationCommand
		want error
	}{
		{name: "blank application", cmd: ReservationCommand{Application: " ", Revision: 1, Subject: individualSubject("000000002", "A")}, want: domain.ErrInvalid},
		{name: "zero revision", cmd: ReservationCommand{Application: "application-bad", Revision: 0, Subject: individualSubject("000000002", "A")}, want: domain.ErrInvalid},
		{name: "incomplete identity", cmd: reservationCommand("application-partial", 1, Subject{Kind: KindIndividual, Issuer: "HOME"}), want: ErrIncompleteIdentity},
		{name: "invalid kind", cmd: reservationCommand("application-bad", 1, Subject{Kind: "trust", Issuer: "HOME", Number: "1"}), want: domain.ErrInvalid},
		{name: "invalid number", cmd: reservationCommand("application-bad", 1, individualSubject("000/001", "A")), want: domain.ErrInvalid},
	}
	for _, tc := range validationCases {
		if _, err := svc.Reserve(t.Context(), tc.cmd); !errors.Is(err, tc.want) {
			t.Fatalf("%s: error = %v, want %v", tc.name, err, tc.want)
		}
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM identity_record`); got != 1 {
		t.Fatalf("rows after rejected commands = %d, want 1", got)
	}
}

func assertReservationTxChecks(t *testing.T, svc *Service, st *store.Store) {
	t.Helper()
	var txRec Reservation
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		var txErr error
		txRec, txErr = svc.ReserveTx(ctx, tx, reservationCommand("application-tx", 1, individualSubject("000000002", "Grace Hopper")))
		return txErr
	}); err != nil {
		t.Fatalf("ReserveTx commit error = %v", err)
	}
	assertReservationEqual(t, txRec, freshReservation(t, st, "application-tx"))

	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := svc.ReserveTx(ctx, tx, reservationCommand("application-rollback", 1, individualSubject("000000003", "Rolled Back"))); err != nil {
			return err
		}
		return errors.New("injected completion failure")
	}); err == nil {
		t.Fatal("rolled back ReserveTx = nil, want injected error")
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM identity_record WHERE application = 'application-rollback'`); got != 0 {
		t.Fatalf("rolled back reservation rows = %d, want 0", got)
	}

	var dupErr error
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		_, dupErr = svc.ReserveTx(ctx, tx, reservationCommand("application-tx-dup", 1, individualSubject("000000001", "Different Name")))
		return nil
	}); err != nil {
		t.Fatalf("duplicate ReserveTx transaction error = %v", err)
	}
	if !errors.Is(dupErr, ErrDuplicateIdentity) {
		t.Fatalf("duplicate ReserveTx error = %v, want ErrDuplicateIdentity", dupErr)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM audit_record WHERE request_id = 'req-application-tx-dup' AND reason = 'duplicate_identity'`); got != 1 {
		t.Fatalf("ReserveTx refusal audit rows = %d, want 1", got)
	}
}

func TestReserveOrganisationAndDistinctAuthorisedIssuers(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	org, err := svc.Reserve(t.Context(), reservationCommand("application-org-home", 1,
		organisationSubject("0000 1234", "Example Holdings Ltd", "Exco")))
	if err != nil {
		t.Fatalf("Reserve organisation error = %v", err)
	}
	if org.Key != (Key{Kind: KindOrganisation, Issuer: "HOME", DocumentKind: CompanyDocumentKind, Number: "00001234"}) {
		t.Fatalf("organisation key = %+v", org.Key)
	}
	assertReservationEqual(t, org, freshReservation(t, st, "application-org-home"))

	_, err = svc.Reserve(t.Context(), reservationCommand("application-org-dup", 1,
		organisationSubject("00001234", "Another Name", "Different Alias")))
	if !errors.Is(err, ErrDuplicateIdentity) {
		t.Fatalf("same company number different trading name error = %v, want ErrDuplicateIdentity", err)
	}

	awayOrg := organisationSubject("00001234", "Away Company", "Away")
	awayOrg.Issuer = "AWAY"
	awayRec, err := svc.Reserve(t.Context(), reservationCommand("application-org-away", 1, awayOrg))
	if err != nil {
		t.Fatalf("Reserve organisation under AWAY issuer error = %v", err)
	}
	if awayRec.Key.Issuer != "AWAY" {
		t.Fatalf("away organisation issuer = %q", awayRec.Key.Issuer)
	}

	homePass, err := svc.Reserve(t.Context(), reservationCommand("application-pass-home", 1,
		passportSubject("HOME", "AB12 3456", "Passport Holder")))
	if err != nil {
		t.Fatalf("Reserve HOME passport error = %v", err)
	}
	awayPass, err := svc.Reserve(t.Context(), reservationCommand("application-pass-away", 1,
		passportSubject("AWAY", "ab123456", "Passport Holder")))
	if err != nil {
		t.Fatalf("Reserve AWAY passport error = %v", err)
	}
	if homePass.Key.Issuer != "HOME" || awayPass.Key.Issuer != "AWAY" {
		t.Fatalf("passport issuers = %q/%q", homePass.Key.Issuer, awayPass.Key.Issuer)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM identity_record WHERE kind = 'organisation' AND number = '00001234'`); got != 2 {
		t.Fatalf("organisation issuer rows = %d, want 2", got)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM identity_record WHERE kind = 'individual' AND document_kind = 'passport' AND number = 'AB123456'`); got != 2 {
		t.Fatalf("passport issuer rows = %d, want 2", got)
	}
}

func TestPendingActiveAndArchivedRecordsBlockAcrossOffices(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	pendingCmd := reservationCommand("application-pending", 1, individualSubject("000000001", "Ada Lovelace"))
	pending, err := svc.Reserve(t.Context(), pendingCmd)
	if err != nil {
		t.Fatalf("Reserve pending error = %v", err)
	}
	blockedCmd := reservationCommand("application-office-b", 1, individualSubject("000 000 001", "Different Name"))
	blockedCmd.Office = "B"
	if _, err := svc.Reserve(t.Context(), blockedCmd); !errors.Is(err, ErrDuplicateIdentity) {
		t.Fatalf("cross-office Reserve error = %v, want ErrDuplicateIdentity", err)
	}
	if got := scalarInt(t, st,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND office = 'B' AND request_id = 'req-application-office-b' AND target = 'identity-reservation' AND reason = 'duplicate_identity'`); got != 1 {
		t.Fatalf("cross-office refusal audit rows = %d, want 1", got)
	}

	var confirmed Reservation
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		var txErr error
		confirmed, txErr = svc.ConfirmPartyTx(ctx, tx, PartyCommand{
			Application: "application-pending", Revision: 1, Party: "party-001",
			Actor: domain.PrincipalID("principal-service"), Office: "A", RequestID: "req-confirm",
		})
		return txErr
	}); err != nil {
		t.Fatalf("ConfirmPartyTx error = %v", err)
	}
	if confirmed.State != StateActive || confirmed.Party != "party-001" || confirmed.Reference != pending.Reference {
		t.Fatalf("confirmed reservation = %+v", confirmed)
	}
	assertReservationEqual(t, confirmed, freshReservation(t, st, "application-pending"))
	if got := scalarInt(t, st,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'party_identity_confirmed' AND previous_state = 'pending' AND next_state = 'active' AND office = 'A' AND correlation_reference = 'req-confirm'`,
		confirmed.Reference); got != 1 {
		t.Fatalf("confirmation history rows = %d, want 1", got)
	}

	if _, err := svc.Reserve(t.Context(), reservationCommand("application-after-active", 1,
		individualSubject("000000001", "Another Name"))); !errors.Is(err, ErrDuplicateIdentity) {
		t.Fatalf("active collision error = %v, want ErrDuplicateIdentity", err)
	}

	var archived Reservation
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		var txErr error
		archived, txErr = svc.ArchivePartyTx(ctx, tx, TransitionCommand{
			Party: "party-001", Reason: "ceased", Actor: domain.PrincipalID("principal-service"),
			Office: "A", RequestID: "req-archive",
		})
		return txErr
	}); err != nil {
		t.Fatalf("ArchivePartyTx error = %v", err)
	}
	if archived.State != StateArchived {
		t.Fatalf("archived state = %q", archived.State)
	}
	assertReservationEqual(t, archived, freshReservation(t, st, "application-pending"))
	if got := scalarInt(t, st,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'party_identity_archived' AND previous_state = 'active' AND next_state = 'archived' AND reason = 'ceased'`,
		archived.Reference); got != 1 {
		t.Fatalf("archive history rows = %d, want 1", got)
	}
	if _, err := svc.Reserve(t.Context(), reservationCommand("application-after-archive", 1,
		individualSubject("000000001", "Another Name"))); !errors.Is(err, ErrDuplicateIdentity) {
		t.Fatalf("archived collision error = %v, want ErrDuplicateIdentity", err)
	}
}

func TestConcurrentReservationExactlyOneWinnerAndDatabaseConstraint(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	const workers = 8
	results := runConcurrentReservations(t, svc, workers)
	assertConcurrentWinner(t, st, results, workers)
	assertDirectDuplicateConstraint(t, st)
}

func runConcurrentReservations(t *testing.T, svc *Service, workers int) []concurrentReservationResult {
	t.Helper()
	type result = concurrentReservationResult
	start := make(chan struct{})
	results := make(chan result, workers)
	var wg sync.WaitGroup
	for index := 0; index < workers; index++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			application := "application-concurrent-" + string(rune('a'+index))
			cmd := reservationCommand(application, 1, individualSubject("000000001", "Concurrent Name"))
			if index%2 == 1 {
				cmd.Office = "B"
			}
			rec, err := svc.Reserve(t.Context(), cmd)
			results <- result{application: application, rec: rec, err: err}
		}(index)
	}
	close(start)
	wg.Wait()
	close(results)
	all := make([]concurrentReservationResult, 0, workers)
	for res := range results {
		all = append(all, res)
	}
	return all
}

func assertConcurrentWinner(t *testing.T, st *store.Store, results []concurrentReservationResult, workers int) string {
	t.Helper()
	winnerApp := singleReservationWinner(t, results)
	// Results arrive in completion order. Identify the winner before checking
	// any losing response for disclosure of its application reference.
	for _, res := range results {
		if res.err != nil && strings.Contains(res.err.Error(), winnerApp) {
			t.Fatalf("loser error disclosed holder: %q", res.err.Error())
		}
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM identity_record`); got != 1 {
		t.Fatalf("concurrent identity rows = %d, want 1", got)
	}
	if got := scalarString(t, st, `SELECT application FROM identity_record WHERE number = '000000001'`); got != winnerApp {
		t.Fatalf("persisted winner application = %q, want %q", got, winnerApp)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM audit_record WHERE action = 'refusal' AND target = 'identity-reservation' AND reason = 'duplicate_identity'`); got != int64(workers-1) {
		t.Fatalf("concurrent refusal audit rows = %d, want %d", got, workers-1)
	}
	return winnerApp
}

func singleReservationWinner(t *testing.T, results []concurrentReservationResult) string {
	t.Helper()
	winners := 0
	winnerApp := ""
	for _, res := range results {
		if res.err == nil {
			winners++
			winnerApp = res.application
			if res.rec.Application != res.application || res.rec.State != StatePending {
				t.Fatalf("winner reservation = %+v", res.rec)
			}
			continue
		}
		if !errors.Is(res.err, ErrDuplicateIdentity) {
			t.Fatalf("loser %s error = %v, want ErrDuplicateIdentity", res.application, res.err)
		}
	}
	if winners != 1 {
		t.Fatalf("concurrent winners = %d, want 1", winners)
	}
	return winnerApp
}

func assertDirectDuplicateConstraint(t *testing.T, st *store.Store) {
	t.Helper()
	_, err := st.Exec(t.Context(),
		`INSERT INTO identity_record
		 (reference, kind, issuer, document_kind, number, official_name, alias, birth_date,
		  locality, application, revision, lineage, party, office, state, pack_version,
		  created_at, updated_at)
		 VALUES ($1, 'individual', 'HOME', 'card', '000000001', '', '', '', '', $2, 1, $2, '', 'A', 'pending', 'EXAMPLE-1', $3, $3)`,
		"identity-direct-duplicate", "application-direct", fixedInstant,
	)
	if err == nil {
		t.Fatal("direct duplicate insert succeeded, want unique constraint violation")
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("direct duplicate insert error = %v, want PostgreSQL 23505", err)
	}
}

type concurrentReservationResult struct {
	application string
	rec         Reservation
	err         error
}

func TestLifecycleTransitionsRejectAndRelease(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	assertConfirmPartyErrorPaths(t, svc, st)
	assertRejectInvalidCases(t, svc, st)
	assertRejectSuccess(t, svc, st)
	assertReleaseAndArchive(t, svc, st)
}

func assertConfirmPartyErrorPaths(t *testing.T, svc *Service, st *store.Store) {
	t.Helper()
	if _, err := svc.Reserve(t.Context(), reservationCommand("application-mismatch", 1,
		individualSubject("000000001", "Mismatch"))); err != nil {
		t.Fatalf("Reserve mismatch error = %v", err)
	}
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		_, confirmErr := svc.ConfirmPartyTx(ctx, tx, PartyCommand{Application: "application-mismatch", Revision: 2, Party: "party-mismatch"})
		if !errors.Is(confirmErr, domain.ErrConflict) {
			t.Fatalf("ConfirmPartyTx revision mismatch error = %v, want ErrConflict", confirmErr)
		}
		_, confirmErr = svc.ConfirmPartyTx(ctx, tx, PartyCommand{Application: "missing", Revision: 1, Party: "party-missing"})
		if !errors.Is(confirmErr, domain.ErrNotFound) {
			t.Fatalf("ConfirmPartyTx missing error = %v, want ErrNotFound", confirmErr)
		}
		_, confirmErr = svc.ConfirmPartyTx(ctx, tx, PartyCommand{Application: " ", Party: "party"})
		if !errors.Is(confirmErr, domain.ErrInvalid) {
			t.Fatalf("ConfirmPartyTx invalid error = %v, want ErrInvalid", confirmErr)
		}
		return nil
	}); err != nil {
		t.Fatalf("ConfirmPartyTx error-path transaction error = %v", err)
	}
	if fresh := freshReservation(t, st, "application-mismatch"); fresh.State != StatePending {
		t.Fatalf("pending state after failed confirm = %q", fresh.State)
	}
}

func assertRejectInvalidCases(t *testing.T, svc *Service, st *store.Store) {
	t.Helper()
	if _, err := svc.Reserve(t.Context(), reservationCommand("application-reject", 1,
		individualSubject("000000002", "Reject Me"))); err != nil {
		t.Fatalf("Reserve reject error = %v", err)
	}
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		cases := []struct {
			name string
			cmd  TransitionCommand
			want error
		}{
			{name: "blank application", cmd: TransitionCommand{Application: " ", Reason: "r"}, want: domain.ErrInvalid},
			{name: "blank reason", cmd: TransitionCommand{Application: "application-reject"}, want: domain.ErrInvalid},
			{name: "missing pending", cmd: TransitionCommand{Application: "application-missing", Reason: "r"}, want: domain.ErrNotFound},
			{name: "revision mismatch", cmd: TransitionCommand{Application: "application-reject", Revision: 4, Reason: "r"}, want: domain.ErrConflict},
		}
		for _, tc := range cases {
			_, err := svc.RejectApplicationTx(ctx, tx, tc.cmd)
			if !errors.Is(err, tc.want) {
				t.Fatalf("RejectApplicationTx %s error = %v, want %v", tc.name, err, tc.want)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("RejectApplicationTx error-path transaction error = %v", err)
	}
}

func assertRejectSuccess(t *testing.T, svc *Service, st *store.Store) {
	t.Helper()
	var rejected Reservation
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		var txErr error
		rejected, txErr = svc.RejectApplicationTx(ctx, tx, TransitionCommand{
			Application: "application-reject", Revision: 1, Reason: "confirmed duplicate",
			Actor: domain.PrincipalID("principal-checker-a"), Office: "A", RequestID: "req-reject",
		})
		return txErr
	}); err != nil {
		t.Fatalf("RejectApplicationTx error = %v", err)
	}
	if rejected.State != StateRejected {
		t.Fatalf("rejected state = %q", rejected.State)
	}
	assertReservationEqual(t, rejected, freshReservation(t, st, "application-reject"))
	if got := scalarInt(t, st,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'identity_reservation_rejected' AND previous_state = 'pending' AND next_state = 'rejected' AND reason = 'confirmed duplicate'`,
		rejected.Reference); got != 1 {
		t.Fatalf("rejected history rows = %d, want 1", got)
	}
}

func assertReleaseAndArchive(t *testing.T, svc *Service, st *store.Store) {
	t.Helper()
	if _, err := svc.Reserve(t.Context(), reservationCommand("application-release", 1,
		individualSubject("000000003", "Release Me"))); err != nil {
		t.Fatalf("Reserve release error = %v", err)
	}
	var released Reservation
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		var txErr error
		released, txErr = svc.ReleaseApplicationTx(ctx, tx, TransitionCommand{
			Application: "application-release", Revision: 1, Reason: "withdrawn",
			Actor: domain.PrincipalID("principal-owner"), RequestID: "req-release",
		})
		return txErr
	}); err != nil {
		t.Fatalf("ReleaseApplicationTx error = %v", err)
	}
	if released.State != StateReleased {
		t.Fatalf("released state = %q", released.State)
	}
	assertReservationEqual(t, released, freshReservation(t, st, "application-release"))
	if _, err := svc.Reserve(t.Context(), reservationCommand("application-after-reject", 1,
		individualSubject("000000002", "Released Key Reused"))); err != nil {
		t.Fatalf("rejected key should no longer block exact reservation: %v", err)
	}
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := svc.ArchivePartyTx(ctx, tx, TransitionCommand{Party: " ", Actor: domain.PrincipalID("x")}); !errors.Is(err, domain.ErrInvalid) {
			t.Fatalf("ArchivePartyTx invalid error = %v, want ErrInvalid", err)
		}
		if _, err := svc.ArchivePartyTx(ctx, tx, TransitionCommand{Party: "party-absent"}); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("ArchivePartyTx missing error = %v, want ErrNotFound", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("ArchivePartyTx error-path transaction error = %v", err)
	}
}

func TestReservationExchangeOnResubmissionAndSwapConstraints(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	first, err := svc.Reserve(t.Context(), reservationCommand("application-swap", 1,
		individualSubject("000000001", "Swap One")))
	if err != nil {
		t.Fatalf("Reserve swap first error = %v", err)
	}
	second, err := svc.Reserve(t.Context(), reservationCommand("application-swap", 2,
		individualSubject("000000002", "Swap Two")))
	if err != nil {
		t.Fatalf("Reserve swap second error = %v", err)
	}
	if second.Reference != first.Reference || second.Key.Number != "000000002" || second.Revision != 2 {
		t.Fatalf("exchanged reservation = %+v, want same reference with new key", second)
	}
	assertReservationEqual(t, second, freshReservation(t, st, "application-swap"))
	if got := scalarInt(t, st,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'identity_reservation_exchanged' AND 'number' = ANY(changed_fields) AND 'revision' = ANY(changed_fields)`,
		first.Reference); got != 1 {
		t.Fatalf("exchange history rows = %d, want 1", got)
	}

	other, err := svc.Reserve(t.Context(), reservationCommand("application-other", 1,
		individualSubject("000000003", "Other Holder")))
	if err != nil {
		t.Fatalf("Reserve other error = %v", err)
	}
	if _, err := svc.Reserve(t.Context(), reservationCommand("application-swap", 3,
		individualSubject("000000003", "Swap Conflict"))); !errors.Is(err, ErrDuplicateIdentity) {
		t.Fatalf("conflicting exchange error = %v, want ErrDuplicateIdentity", err)
	}
	if fresh := freshReservation(t, st, "application-swap"); fresh.Key.Number != "000000002" || fresh.Revision != 2 {
		t.Fatalf("failed exchange changed record: %+v", fresh)
	}
	assertReservationEqual(t, other, freshReservation(t, st, "application-other"))

	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		conflictRecord := second
		conflictRecord.Key = other.Key
		if err := swapReservationKey(ctx, tx, conflictRecord); !errors.Is(err, ErrDuplicateIdentity) {
			t.Fatalf("direct swap conflict error = %v, want ErrDuplicateIdentity", err)
		}
		if err := swapReservationKey(ctx, tx, Reservation{Reference: "identity-missing"}); err == nil {
			t.Fatal("swap missing reference = nil, want error")
		}
		return nil
	}); err != nil {
		t.Fatalf("direct swap transaction error = %v", err)
	}
	assertReservationEqual(t, second, freshReservation(t, st, "application-swap"))
	assertReservationEqual(t, other, freshReservation(t, st, "application-other"))
}

func TestSamePartyConversionAndAmendmentExclusions(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	activeCmd := reservationCommand("application-active", 1, individualSubject("000000001", "Verified Party"))
	if _, err := svc.Reserve(t.Context(), activeCmd); err != nil {
		t.Fatalf("Reserve active error = %v", err)
	}
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		_, err := svc.ConfirmPartyTx(ctx, tx, PartyCommand{Application: "application-active", Revision: 1, Party: "party-verified"})
		return err
	}); err != nil {
		t.Fatalf("ConfirmPartyTx error = %v", err)
	}

	conversionCmd := reservationCommand("application-conversion", 1, individualSubject("000 000 001", "Verified Party"))
	conversionCmd.Party = "party-verified"
	conversionCmd.ExcludeParty = "party-verified"
	conversion, err := svc.Reserve(t.Context(), conversionCmd)
	if err != nil {
		t.Fatalf("same-party conversion Reserve error = %v", err)
	}
	if conversion.State != StateActive || conversion.Party != "party-verified" {
		t.Fatalf("conversion reservation = %+v, want existing active party identity", conversion)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM identity_record WHERE number = '000000001'`); got != 1 {
		t.Fatalf("conversion created extra identity rows: %d", got)
	}
	if err := svc.Recheck(t.Context(), CheckCommand{
		Application: "application-conversion", Subject: conversionCmd.Subject, ExcludeParty: "party-verified",
	}); err != nil {
		t.Fatalf("same-party Recheck error = %v", err)
	}
	if err := svc.Recheck(t.Context(), CheckCommand{
		Application: "application-conversion", Subject: conversionCmd.Subject,
	}); !errors.Is(err, ErrDuplicateIdentity) {
		t.Fatalf("Recheck without exclusion error = %v, want ErrDuplicateIdentity", err)
	}

	proposalCmd := reservationCommand("application-proposal", 1, individualSubject("000000002", "Verified Party"))
	proposalCmd.Party = "party-verified"
	proposalCmd.ExcludeParty = "party-verified"
	proposal, err := svc.Reserve(t.Context(), proposalCmd)
	if err != nil {
		t.Fatalf("same-party proposal Reserve error = %v", err)
	}
	if proposal.State != StatePending || proposal.Office != "A" {
		t.Fatalf("proposal reservation = %+v", proposal)
	}
	if err := svc.Recheck(t.Context(), CheckCommand{
		Application: "application-amendment", Subject: proposalCmd.Subject, ExcludeParty: "party-verified",
	}); err != nil {
		t.Fatalf("amendment excluding party proposals error = %v", err)
	}
	if err := svc.Recheck(t.Context(), CheckCommand{
		Application: "application-amendment", Subject: proposalCmd.Subject,
	}); !errors.Is(err, ErrDuplicateIdentity) {
		t.Fatalf("amendment without exclusion error = %v, want ErrDuplicateIdentity", err)
	}

	otherHolder, err := svc.Reserve(t.Context(), reservationCommand("application-other-holder", 1,
		individualSubject("000000003", "Someone Else")))
	if err != nil {
		t.Fatalf("Reserve other holder error = %v", err)
	}
	if otherHolder.Key.Number != "000000003" {
		t.Fatalf("other holder key = %+v", otherHolder.Key)
	}
	changedIdentity := individualSubject("000000003", "Verified Party")
	if err := svc.Recheck(t.Context(), CheckCommand{
		Application: "application-amendment", Subject: changedIdentity, ExcludeParty: "party-verified",
	}); !errors.Is(err, ErrDuplicateIdentity) {
		t.Fatalf("changed identity collision error = %v, want ErrDuplicateIdentity", err)
	}
}

func TestRecheckAndApprovalExactCollisionPaths(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	existingCmd := reservationCommand("application-existing", 1, individualSubject("000000001", "Ada Lovelace"))
	if _, err := svc.Reserve(t.Context(), existingCmd); err != nil {
		t.Fatalf("Reserve existing error = %v", err)
	}
	assertRecheckPaths(t, svc, st, existingCmd)
	assertRecheckTxPaths(t, svc, st)
	assertApprovalPaths(t, svc, st, existingCmd)
}

func assertRecheckPaths(t *testing.T, svc *Service, st *store.Store, existingCmd ReservationCommand) {
	t.Helper()
	if err := svc.Recheck(t.Context(), CheckCommand{Application: "application-existing", Subject: existingCmd.Subject}); err != nil {
		t.Fatalf("Recheck own reservation error = %v", err)
	}
	if err := svc.Recheck(t.Context(), CheckCommand{
		Application: "application-other", Subject: individualSubject("000 000 001", "Other"),
		Actor: domain.PrincipalID("principal-service"), Office: "B", RequestID: "req-recheck-dup",
	}); !errors.Is(err, ErrDuplicateIdentity) {
		t.Fatalf("Recheck duplicate error = %v, want ErrDuplicateIdentity", err)
	}
	if got := scalarInt(t, st,
		`SELECT count(*) FROM audit_record WHERE target = 'identity-recheck' AND reason = 'duplicate_identity' AND request_id = 'req-recheck-dup'`); got != 1 {
		t.Fatalf("recheck refusal audit rows = %d, want 1", got)
	}
	if err := svc.Recheck(t.Context(), CheckCommand{Application: " ", Subject: existingCmd.Subject}); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("Recheck blank application error = %v, want ErrInvalid", err)
	}
	if err := svc.Recheck(t.Context(), CheckCommand{Application: "application-other", Subject: Subject{Kind: KindIndividual}}); !errors.Is(err, ErrIncompleteIdentity) {
		t.Fatalf("Recheck incomplete error = %v, want ErrIncompleteIdentity", err)
	}
}

func assertRecheckTxPaths(t *testing.T, svc *Service, st *store.Store) {
	t.Helper()
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		if err := svc.RecheckTx(ctx, tx, CheckCommand{
			Application: "application-tx-check", Subject: individualSubject("000000001", "Other"),
		}); !errors.Is(err, ErrDuplicateIdentity) {
			t.Fatalf("RecheckTx duplicate error = %v, want ErrDuplicateIdentity", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("RecheckTx transaction error = %v", err)
	}
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := svc.ReserveTx(ctx, tx, reservationCommand("application-in-flight", 1,
			individualSubject("000000009", "In Flight"))); err != nil {
			return err
		}
		if err := svc.RecheckTx(ctx, tx, CheckCommand{
			Application: "application-in-flight", Subject: individualSubject("000000009", "In Flight"),
		}); err != nil {
			t.Fatalf("RecheckTx own in-flight reservation error = %v", err)
		}
		if err := svc.RecheckTx(ctx, tx, CheckCommand{
			Application: "application-other", Subject: individualSubject("000000009", "Other"),
		}); !errors.Is(err, ErrDuplicateIdentity) {
			t.Fatalf("RecheckTx sees uncommitted collision error = %v, want ErrDuplicateIdentity", err)
		}
		return errors.New("roll back in-flight check")
	}); err == nil {
		t.Fatal("in-flight transaction error = nil, want injected rollback")
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM identity_record WHERE application = 'application-in-flight'`); got != 0 {
		t.Fatalf("rolled back in-flight rows = %d, want 0", got)
	}
}

func assertApprovalPaths(t *testing.T, svc *Service, st *store.Store, existingCmd ReservationCommand) {
	t.Helper()
	if _, err := svc.CheckApproval(t.Context(), ApprovalCommand{
		Application: "application-other", Revision: 1, Subject: individualSubject("000000001", "Other"),
		Actor: domain.PrincipalID("principal-service"), Office: "A", RequestID: "req-approval-dup",
	}); !errors.Is(err, ErrDuplicateIdentity) {
		t.Fatalf("CheckApproval exact collision error = %v, want ErrDuplicateIdentity", err)
	}
	if got := scalarInt(t, st,
		`SELECT count(*) FROM audit_record WHERE request_id = 'req-approval-dup' AND reason = 'duplicate_identity'`); got != 1 {
		t.Fatalf("approval refusal audit rows = %d, want 1", got)
	}
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := svc.CheckApprovalTx(ctx, tx, approvalCommand("application-other", 1,
			individualSubject("000000001", "Other"))); !errors.Is(err, ErrDuplicateIdentity) {
			t.Fatalf("CheckApprovalTx exact collision error = %v, want ErrDuplicateIdentity", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("CheckApprovalTx transaction error = %v", err)
	}
	if _, err := svc.CheckApproval(t.Context(), ApprovalCommand{Application: " ", Revision: 1, Subject: existingCmd.Subject}); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("CheckApproval invalid error = %v, want ErrInvalid", err)
	}
	if _, err := svc.CheckApproval(t.Context(), ApprovalCommand{Application: "application-other", Revision: 1, Subject: Subject{Kind: KindIndividual}}); !errors.Is(err, ErrIncompleteIdentity) {
		t.Fatalf("CheckApproval incomplete error = %v, want ErrIncompleteIdentity", err)
	}
	own, err := svc.CheckApproval(t.Context(), approvalCommand("application-existing", 1, existingCmd.Subject))
	if err != nil {
		t.Fatalf("CheckApproval own reservation error = %v", err)
	}
	if !own.Allowed || own.Held || own.Open != 0 || own.NewCandidates != 0 {
		t.Fatalf("own approval check = %+v, want allowed", own)
	}
}

func TestFailedStoreOperationsReturnErrors(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	st.Close()
	if _, err := svc.CheckEntry(t.Context(), EntryCommand{
		Application: "application-closed", Subject: individualSubject("000000001", "Closed"),
	}); err == nil {
		t.Fatal("CheckEntry on closed store = nil, want error")
	}
	if _, err := svc.Reserve(t.Context(), reservationCommand("application-closed", 1,
		individualSubject("000000001", "Closed"))); err == nil {
		t.Fatal("Reserve on closed store = nil, want error")
	}
	if err := svc.Recheck(t.Context(), CheckCommand{
		Application: "application-closed", Subject: individualSubject("000000001", "Closed"),
	}); err == nil {
		t.Fatal("Recheck on closed store = nil, want error")
	}
	if _, err := svc.Screen(t.Context(), screeningCommand("application-closed", 1,
		individualSubject("000000001", "Closed"))); err == nil {
		t.Fatal("Screen on closed store = nil, want error")
	}
	if _, err := svc.CheckApproval(t.Context(), approvalCommand("application-closed", 1,
		individualSubject("000000001", "Closed"))); err == nil {
		t.Fatal("CheckApproval on closed store = nil, want error")
	}
	if _, err := svc.Candidates(t.Context(), "application-closed", 1); err == nil {
		t.Fatal("Candidates on closed store = nil, want error")
	}
	if _, err := svc.Candidates(t.Context(), " ", 1); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("Candidates invalid error = %v, want ErrInvalid", err)
	}
}
