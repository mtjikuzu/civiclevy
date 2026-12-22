package registration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func e5eArchivePath(reference string) string {
	return "/api/v1/transfers/" + reference + "/archive-receipt"
}

// e5eFixture opens a transfer from A to B, hands it over from A and accepts it
// at B so the archive receipt tests start from one accepted transfer.
func e5eFixture(t *testing.T, archiveEnabled bool) (*e5bFixture, TransferCase) {
	t.Helper()
	open := NewLocalOpenCasesAdapter()
	filing := NewLocalSuspensionFilingAdapter()
	base := newTestServer(t)
	pack := *base.pack
	pack.PhysicalArchive.Enabled = archiveEnabled
	s := newTestServerWithPack(t, &pack, WithOpenCasesPort(open), WithSuspensionFilingPort(filing))
	app := approveIndividual(t, s)
	transfer, err := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner),
		"req-e5e-open", app.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"})
	if err != nil {
		t.Fatalf("RequestRelocation: %v", err)
	}
	if _, err := s.svc.ApproveTransfer(t.Context(), testPrincipal(t, tokenSupervisor),
		"req-e5e-handover", transfer.Reference); err != nil {
		t.Fatalf("ApproveTransfer: %v", err)
	}
	fx := &e5bFixture{
		s: s, app: app, open: open, filing: filing, transfer: transfer,
		taxpayer: app.TaxpayerRef, tin: app.Taxpayer.TIN, requestID: "req-e5e-open",
	}
	if archiveEnabled {
		rec := s.request(t, tokenSupervisorB, http.MethodPost, e5cAcceptPath(transfer.Reference), "", "req-e5e-accept")
		assertStatus(t, rec, http.StatusOK)
	}
	return fx, transfer
}

// E5e case 1: Given 1 transfer with no paper barcode, when A transmits the
// dossier, then B can accept immediately and the taxpayer becomes Active.
func TestE5eCase1NoPaperBarcodeAllowsImmediateAcceptanceAndActiveTaxpayer(t *testing.T) {
	t.Parallel()
	fx, transfer := e5eFixture(t, false)
	rec := fx.s.request(t, tokenSupervisorB, http.MethodPost, e5cAcceptPath(transfer.Reference), "", "req-e5e-case1")
	assertStatus(t, rec, http.StatusOK)
	var accepted TransferCase
	if err := json.NewDecoder(rec.Body).Decode(&accepted); err != nil {
		t.Fatalf("decode acceptance: %v", err)
	}
	if accepted.State != TransferStateAccepted {
		t.Fatalf("accepted state = %q, want accepted", accepted.State)
	}
	if got := scalarString(t, fx.s.store, `SELECT office FROM party WHERE reference = $1`, fx.app.Party); got != "B" {
		t.Fatalf("home office = %q, want B", got)
	}
	if got := scalarString(t, fx.s.store, `SELECT status FROM taxpayer WHERE reference = $1`, fx.taxpayer); got != TaxpayerStatusActive {
		t.Fatalf("taxpayer status = %q, want active", got)
	}
	if got := scalarInt(t, fx.s.store, `SELECT count(*) FROM physical_archive_receipt WHERE transfer = $1`, transfer.Reference); got != 0 {
		t.Fatalf("archive receipts without barcode = %d, want 0", got)
	}
	if got := transferReservationCount(t, fx.s, fx.taxpayer); got != 0 {
		t.Fatalf("reservations after acceptance = %d, want 0", got)
	}
}

// E5e case 2: Given 1 accepted transfer, when B records the same archive
// barcode twice, then history shows 1 receipt without changing the office.
func TestE5eCase2DuplicateArchiveBarcodeYieldsOneReceiptAndKeepsOffice(t *testing.T) {
	t.Parallel()
	fx, transfer := e5eFixture(t, true)
	body := mustJSON(t, map[string]any{"barcode": "ar-12345678"})
	first := fx.s.request(t, tokenSupervisorB, http.MethodPost, e5eArchivePath(transfer.Reference), body, "")
	assertStatus(t, first, http.StatusOK)
	second := fx.s.request(t, tokenSupervisorB, http.MethodPost, e5eArchivePath(transfer.Reference), body, "")
	assertStatus(t, second, http.StatusOK)
	var firstReceipt, secondReceipt PhysicalArchiveReceipt
	if err := json.Unmarshal(first.Body.Bytes(), &firstReceipt); err != nil {
		t.Fatalf("decode first receipt: %v", err)
	}
	if err := json.Unmarshal(second.Body.Bytes(), &secondReceipt); err != nil {
		t.Fatalf("decode second receipt: %v", err)
	}
	if firstReceipt.Reference == "" || firstReceipt.Reference != secondReceipt.Reference {
		t.Fatalf("receipt references = %q / %q, want same nonempty reference", firstReceipt.Reference, secondReceipt.Reference)
	}
	if firstReceipt.Barcode != "AR12345678" || firstReceipt.Office != "B" ||
		firstReceipt.Transfer != transfer.Reference || firstReceipt.ReceivedBy != "principal-supervisor-b" {
		t.Fatalf("receipt = %+v", firstReceipt)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM physical_archive_receipt WHERE transfer = $1 AND barcode = $2`,
		transfer.Reference, "AR12345678"); got != 1 {
		t.Fatalf("stored receipts = %d, want 1", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		transfer.Reference, ActionArchiveReceiptRecorded); got != 1 {
		t.Fatalf("archive receipt history rows = %d, want 1", got)
	}
	if got := scalarString(t, fx.s.store, `SELECT office FROM party WHERE reference = $1`, fx.app.Party); got != "B" {
		t.Fatalf("home office after duplicate receipt = %q, want B", got)
	}
	if got := scalarString(t, fx.s.store, `SELECT state FROM transfer_case WHERE reference = $1`, transfer.Reference); got != TransferStateAccepted {
		t.Fatalf("transfer state after duplicate receipt = %q, want accepted", got)
	}
}

func TestE5eArchiveReceiptValidationAuthorizationAndStateRefusals(t *testing.T) {
	t.Parallel()
	fx, transfer := e5eFixture(t, true)

	// The pack must enable physical archive tracking.
	disabled, disabledTransfer := e5eFixture(t, false)
	rec := disabled.s.request(t, tokenSupervisorB, http.MethodPost, e5eArchivePath(disabledTransfer.Reference),
		mustJSON(t, map[string]any{"barcode": "AR12345678"}), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if got := scalarInt(t, disabled.s.store, `SELECT count(*) FROM physical_archive_receipt`); got != 0 {
		t.Fatalf("receipts with disabled archive = %d, want 0", got)
	}

	// Missing and malformed barcodes are refused without writing history.
	assertStatus(t, fx.s.request(t, tokenSupervisorB, http.MethodPost, e5eArchivePath(transfer.Reference),
		`{}`, ""), http.StatusUnprocessableEntity)
	assertStatus(t, fx.s.request(t, tokenSupervisorB, http.MethodPost, e5eArchivePath(transfer.Reference),
		mustJSON(t, map[string]any{"barcode": "not-a-valid-barcode"}), ""), http.StatusUnprocessableEntity)
	// Another office, other roles, anonymous callers and unknown transfers fail.
	assertStatus(t, fx.s.request(t, tokenSupervisor, http.MethodPost, e5eArchivePath(transfer.Reference),
		mustJSON(t, map[string]any{"barcode": "AR12345678"}), ""), http.StatusNotFound)
	assertStatus(t, fx.s.request(t, tokenOwner, http.MethodPost, e5eArchivePath(transfer.Reference),
		mustJSON(t, map[string]any{"barcode": "AR12345678"}), ""), http.StatusForbidden)
	assertStatus(t, fx.s.request(t, "", http.MethodPost, e5eArchivePath(transfer.Reference),
		mustJSON(t, map[string]any{"barcode": "AR12345678"}), ""), http.StatusUnauthorized)
	assertStatus(t, fx.s.request(t, tokenSupervisorB, http.MethodPost, e5eArchivePath("transfer-missing"),
		mustJSON(t, map[string]any{"barcode": "AR12345678"}), ""), http.StatusNotFound)
	assertStatus(t, fx.s.request(t, tokenSupervisorB, http.MethodGet, e5eArchivePath(transfer.Reference), "", ""),
		http.StatusMethodNotAllowed)
	assertStatus(t, fx.s.request(t, tokenSupervisorB, http.MethodPost, e5eArchivePath(transfer.Reference),
		"{", ""), http.StatusBadRequest)

	// A pending or merely transferred case cannot record an archive receipt.
	pending := newE5bFixture(t)
	if _, err := pending.s.svc.ApproveTransfer(t.Context(), testPrincipal(t, tokenSupervisor),
		"req-e5e-state-approve", pending.transfer.Reference); err != nil {
		t.Fatalf("ApproveTransfer: %v", err)
	}
	enabledPack := *fx.s.pack
	pending.s.svc.pack = &enabledPack
	if _, err := pending.s.svc.RecordArchiveReceipt(t.Context(), testPrincipal(t, tokenSupervisorB),
		"req-e5e-state", pending.transfer.Reference, RecordArchiveReceiptRequest{Barcode: ptrString("AR12345678")}); err == nil {
		t.Fatal("receipt on transferred case = nil, want state refusal")
	}
	if got := scalarInt(t, pending.s.store, `SELECT count(*) FROM physical_archive_receipt`); got != 0 {
		t.Fatalf("receipts before acceptance = %d, want 0", got)
	}
}

func TestE5eArchiveReceiptUniqueConflictReturnsStoredReceipt(t *testing.T) {
	t.Parallel()
	fx, transfer := e5eFixture(t, true)
	accepted, foundCase, err := loadTransferCase(t.Context(), fx.s.store, transfer.Reference, false)
	if err != nil || !foundCase {
		t.Fatalf("load accepted transfer: %+v, %v", accepted, err)
	}
	stored, found, err := loadPhysicalArchiveReceipt(t.Context(), fx.s.store, transfer.Reference, "AR12345678")
	if err != nil || found || stored.Reference != "" {
		t.Fatalf("receipt before insert = %+v, found %v, %v", stored, found, err)
	}
	actor := testPrincipal(t, tokenSupervisorB)
	if err := fx.s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		first, err := fx.s.svc.storeArchiveReceiptTx(ctx, tx, actor,
			"req-e5e-first", accepted, "AR12345678", fixedInstant)
		if err != nil {
			return err
		}
		second, err := fx.s.svc.storeArchiveReceiptTx(ctx, tx, actor,
			"req-e5e-second", accepted, "AR12345678", fixedInstant)
		if err != nil {
			return err
		}
		if second.Reference != first.Reference {
			t.Fatalf("duplicate store references = %q / %q", first.Reference, second.Reference)
		}
		return nil
	}); err != nil {
		t.Fatalf("store duplicate receipt: %v", err)
	}
	if got := scalarInt(t, fx.s.store, `SELECT count(*) FROM physical_archive_receipt WHERE transfer = $1`, transfer.Reference); got != 1 {
		t.Fatalf("receipts after conflict = %d, want 1", got)
	}
	if got := scalarInt(t, fx.s.store, `SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		transfer.Reference, ActionArchiveReceiptRecorded); got != 1 {
		t.Fatalf("history rows after conflict = %d, want 1", got)
	}
}

func TestE5eArchiveReceiptServiceBranchesAndStorageFailures(t *testing.T) {
	t.Parallel()
	e5eAssertArchiveReceiptServiceBranches(t)

	t.Run("history write failure", func(t *testing.T) {
		t.Parallel()
		sub, subTransfer := e5eFixture(t, true)
		installTriggerFailure(t, sub.s.store, "e5e_fail_archive_history", ActionArchiveReceiptRecorded)
		e5eAssertRecordArchiveReceiptFails(t, sub, subTransfer, "req-e5e-history",
			"archive history failure = nil, want error")
		if got := scalarInt(t, sub.s.store, `SELECT count(*) FROM physical_archive_receipt`); got != 0 {
			t.Fatalf("receipts after rolled-back history = %d, want 0", got)
		}
	})
	t.Run("receipt insert failure", func(t *testing.T) {
		t.Parallel()
		sub, subTransfer := e5eFixture(t, true)
		e5cRaiseTrigger(t, sub.s, "physical_archive_receipt", "INSERT", "e5e_block_receipt_insert")
		e5eAssertRecordArchiveReceiptFails(t, sub, subTransfer, "req-e5e-insert",
			"blocked receipt insert = nil, want error")
	})
	t.Run("transfer load failure", func(t *testing.T) {
		t.Parallel()
		e5eAssertArchiveReceiptStoragePathFails(t,
			`ALTER TABLE transfer_case RENAME TO e5e_transfer_case_gone`,
			"req-e5e-load", "record with missing transfer table = nil, want error")
	})
	t.Run("receipt lookup failure after acceptance", func(t *testing.T) {
		t.Parallel()
		e5eAssertArchiveReceiptStoragePathFails(t,
			`ALTER TABLE physical_archive_receipt RENAME TO e5e_receipt_gone`,
			"req-e5e-lookup", "record with missing receipt table = nil, want error")
	})
	t.Run("store conflict branches", func(t *testing.T) {
		t.Parallel()
		e5eAssertArchiveReceiptStoreConflicts(t)
	})
	t.Run("refusal audit failure", func(t *testing.T) {
		t.Parallel()
		sub, subTransfer := e5eFixture(t, true)
		cleanup := failRelation(t, sub.s, "e5e_fail_refusal_audit", "audit_record", "INSERT")
		defer cleanup()
		if _, err := sub.s.svc.RecordArchiveReceipt(t.Context(), testPrincipal(t, tokenSupervisor), "req-e5e-audit",
			subTransfer.Reference, RecordArchiveReceiptRequest{Barcode: ptrString("AR12345678")}); err == nil {
			t.Fatal("archive refusal with blocked audit = nil, want error")
		}
	})
}

func e5eAssertArchiveReceiptServiceBranches(t *testing.T) {
	t.Helper()
	if _, err := (&Service{}).RecordArchiveReceipt(t.Context(), auth.Principal{}, "req-nil-store", "transfer-x",
		RecordArchiveReceiptRequest{}); err == nil {
		t.Fatal("record with nil store = nil, want error")
	}
	fx, transfer := e5eFixture(t, true)
	if _, err := fx.s.svc.RecordArchiveReceipt(t.Context(), auth.Principal{}, "req-anon", transfer.Reference,
		RecordArchiveReceiptRequest{Barcode: ptrString("AR12345678")}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("anonymous record = %v, want forbidden", err)
	}
	if _, err := fx.s.svc.RecordArchiveReceipt(t.Context(), testPrincipal(t, tokenSupervisorB), "req-encode",
		transfer.Reference, RecordArchiveReceiptRequest{Barcode: ptrString("AR12345678")}); err != nil {
		t.Fatalf("record valid receipt: %v", err)
	}

	boom := errors.New("boom")
	if _, _, err := loadPhysicalArchiveReceipt(t.Context(), errDBTX{err: boom}, "transfer-x", "AR12345678"); err == nil {
		t.Fatal("load receipt error = nil, want error")
	}
	if _, err := insertPhysicalArchiveReceipt(t.Context(), errDBTX{err: boom}, PhysicalArchiveReceipt{Reference: "r"}); err == nil {
		t.Fatal("insert receipt error = nil, want error")
	}
}

func e5eAssertRecordArchiveReceiptFails(t *testing.T, fx *e5bFixture, transfer TransferCase,
	requestID, message string) {
	t.Helper()
	if _, err := fx.s.svc.RecordArchiveReceipt(t.Context(), testPrincipal(t, tokenSupervisorB),
		requestID, transfer.Reference,
		RecordArchiveReceiptRequest{Barcode: ptrString("AR12345678")}); err == nil {
		t.Fatal(message)
	}
}

func e5eAssertArchiveReceiptStoragePathFails(t *testing.T, sql, requestID, message string) {
	t.Helper()
	sub, subTransfer := e5eFixture(t, true)
	e5aExec(t, sub.s, sql)
	e5eAssertRecordArchiveReceiptFails(t, sub, subTransfer, requestID, message)
}

func e5eAssertArchiveReceiptStoreConflicts(t *testing.T) {
	t.Helper()
	sub, subTransfer := e5eFixture(t, true)
	accepted, found, loadErr := loadTransferCase(t.Context(), sub.s.store, subTransfer.Reference, false)
	if loadErr != nil || !found {
		t.Fatalf("load accepted transfer: %+v, %v", accepted, loadErr)
	}
	boomRow := func(_ ...any) error { return errors.New("boom") }
	if _, err := sub.s.svc.storeArchiveReceiptTx(t.Context(), &e12eScriptedTx{rows: []e12eRow{boomRow}},
		testPrincipal(t, tokenSupervisorB), "req-e5e-store-err", accepted, "AR12345678", fixedInstant); err == nil {
		t.Fatal("store conflict with lookup error = nil, want error")
	}
	if _, err := sub.s.svc.storeArchiveReceiptTx(t.Context(), &e12eScriptedTx{rows: []e12eRow{
		func(_ ...any) error { return pgx.ErrNoRows },
	}}, testPrincipal(t, tokenSupervisorB), "req-e5e-store-missing", accepted, "AR12345678", fixedInstant); err == nil {
		t.Fatal("store conflict without stored receipt = nil, want error")
	}
}
