package payments_test

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	_ "github.com/jackc/pgx/v5/stdlib" // registers the pgx database/sql driver

	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

const (
	// lastBuildBeforeCardReceiptIndex is the newest Payments migration of the
	// build that predates the unique card receipt index.
	lastBuildBeforeCardReceiptIndex = 117

	sharedReceipt = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	otherReceipt  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	thirdReceipt  = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
)

// upgradableDatabase returns a database an older build left behind: Payments
// at the last migration before the card receipt index, holding card payouts
// A and B on one receipt, card payout C and a cash desk payout D on others,
// and a cash desk payout E that reuses the shared digest, which the index
// does not cover.
func upgradableDatabase(t *testing.T) (string, *pgx.Conn) {
	t.Helper()
	url := storetest.FreshModuleURL(t, payments.Schema, storetest.MigrationsThrough(t, payments.Migrations(), lastBuildBeforeCardReceiptIndex))
	admin := connectAdmin(t, url)
	for _, payout := range []struct{ claim, mode, receipt string }{
		{"CLM-A", "card", sharedReceipt},
		{"CLM-B", "card", sharedReceipt},
		{"CLM-C", "card", otherReceipt},
		{"CLM-D", "cash_desk", thirdReceipt},
		{"CLM-E", "cash_desk", sharedReceipt},
	} {
		insertLegacyPayout(t, admin, payout.claim, payout.mode, payout.receipt)
	}
	return url, admin
}

func stdlibDB(t *testing.T, url string) *sql.DB {
	t.Helper()
	db, err := sql.Open("pgx", url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func insertLegacyPayout(t *testing.T, conn *pgx.Conn, claim, mode, receipt string) {
	t.Helper()
	if _, err := conn.Exec(t.Context(), `INSERT INTO payments.tourist_claim
		(reference,state,traveller_document_cipher,traveller_document_index,planned_departure,
		 payout_mode,verification_code_hash,invoice_count,currency,fractional_digits,pack_version,issued_at)
		VALUES ($1,'paid','\x01','index','2026-12-20',$2,'hash',1,'EXA',2,'EXAMPLE-1','2026-12-15T12:00:00Z')`,
		claim, mode); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(t.Context(), `INSERT INTO payments.tourist_payout
		(claim,mode,amount_minor,paying_account,evidence_sha256,state,recorded_by,recorded_at,confirmed_at)
		VALUES ($1,$2,1000,'refunds',$3,'paid','desk-officer',
		        '2026-12-16T09:00:00Z'::timestamptz + make_interval(mins => ascii(right($1, 1))),
		        '2026-12-16T09:00:00Z')`, claim, mode, receipt); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeIsRefusedNamingDuplicateCardReceiptsAndChangesNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	url, admin := upgradableDatabase(t)
	st, err := payments.OpenStore(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)

	err = st.Init(ctx)
	var blocked *payments.DuplicateCardReceiptsError
	if !errors.As(err, &blocked) {
		t.Fatalf("Init = %v, want a duplicate card receipt refusal", err)
	}
	for _, want := range []string{sharedReceipt, "CLM-A, CLM-B", payments.CardReceiptGuide, "civiclevy upgrade-preflight"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q does not mention %q", err, want)
		}
	}
	for _, unwanted := range []string{otherReceipt, thirdReceipt, "CLM-C", "CLM-D", "CLM-E"} {
		if strings.Contains(err.Error(), unwanted) {
			t.Errorf("refusal %q names %q, which does not conflict", err, unwanted)
		}
	}
	if len(blocked.Receipts) != 1 || blocked.Receipts[0].EvidenceSHA256 != sharedReceipt ||
		len(blocked.Receipts[0].Payouts) != 2 {
		t.Fatalf("blocking receipts = %+v", blocked.Receipts)
	}
	first, second := blocked.Receipts[0].Payouts[0], blocked.Receipts[0].Payouts[1]
	if first.Claim != "CLM-A" || second.Claim != "CLM-B" || first.AmountMinor != 1000 ||
		first.State != "paid" || first.RecordedBy != "desk-officer" || !first.RecordedAt.Before(second.RecordedAt) {
		t.Fatalf("payouts = %+v", blocked.Receipts[0].Payouts)
	}

	if version := queryCount(t, admin, `SELECT max(version_id) FROM payments.goose_db_version`); version != lastBuildBeforeCardReceiptIndex {
		t.Fatalf("payments version = %d after a refused upgrade, want %d", version, lastBuildBeforeCardReceiptIndex)
	}
	if queryBool(t, admin, `SELECT to_regclass('payments.tourist_payout_card_evidence_idx') IS NOT NULL`) {
		t.Fatal("the receipt index exists after a refused upgrade")
	}
	if n := queryCount(t, admin, `SELECT count(*) FROM payments.tourist_payout`); n != 5 {
		t.Fatalf("payout rows = %d after a refused upgrade, want 5", n)
	}
}

func TestUpgradeProceedsOnceDuplicateCardReceiptIsReconciled(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	url, admin := upgradableDatabase(t)
	st, err := payments.OpenStore(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.Init(ctx); err == nil {
		t.Fatal("upgrade started with a duplicate card receipt")
	}

	// The runbook's correction, run by the schema owner.
	if _, err := admin.Exec(ctx, `UPDATE payments.tourist_payout SET evidence_sha256 = $1
		WHERE claim = 'CLM-B' AND mode = 'card'`, strings.Repeat("d", 64)); err != nil {
		t.Fatal(err)
	}
	receipts, err := payments.FindDuplicateCardReceipts(ctx, stdlibDB(t, url))
	if err != nil || len(receipts) != 0 {
		t.Fatalf("receipts after reconciliation = %+v, %v", receipts, err)
	}
	if err := st.Init(ctx); err != nil {
		t.Fatalf("Init after reconciliation: %v", err)
	}
	if version := schemaVersion(t, st); version != wantPaymentsVersion {
		t.Fatalf("payments version = %d, want %d", version, wantPaymentsVersion)
	}
	if n := queryCount(t, admin, `SELECT count(*) FROM payments.tourist_payout`); n != 5 {
		t.Fatalf("payout rows = %d after the upgrade, want 5", n)
	}
	if _, err := admin.Exec(ctx, `UPDATE payments.tourist_payout SET evidence_sha256 = $1
		WHERE claim = 'CLM-B'`, sharedReceipt); err == nil {
		t.Fatal("the receipt index accepted a duplicate card receipt again")
	}
}

func TestDuplicateCardReceiptCheckIgnoresFreshAndUpgradedDatabases(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fresh := stdlibDB(t, storetest.MigratedURL(t))
	if receipts, err := payments.FindDuplicateCardReceipts(ctx, fresh); err != nil || len(receipts) != 0 {
		t.Fatalf("fresh database = %+v, %v", receipts, err)
	}
	if err := payments.CheckCardReceipts(ctx, fresh); err != nil {
		t.Fatalf("fresh database refused: %v", err)
	}
	// Payments has no tables yet on a database that only has the registry.
	bare := stdlibDB(t, storetest.FreshModuleURL(t, payments.Schema, storetest.MigrationsThrough(t, payments.Migrations(), 1)))
	if err := payments.CheckCardReceipts(ctx, bare); err != nil {
		t.Fatalf("database without payout table refused: %v", err)
	}
	closed := stdlibDB(t, storetest.MigratedURL(t))
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := payments.FindDuplicateCardReceipts(ctx, closed); err == nil {
		t.Fatal("a closed database reported no duplicates")
	}
}

func TestDuplicateCardReceiptCheckReportsAQueryFailure(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	url, admin := upgradableDatabase(t)
	// A payout table missing its receipt column cannot be read.
	if _, err := admin.Exec(ctx, `ALTER TABLE payments.tourist_payout RENAME COLUMN evidence_sha256 TO receipt`); err != nil {
		t.Fatal(err)
	}
	_, err := payments.FindDuplicateCardReceipts(ctx, stdlibDB(t, url))
	if err == nil || !strings.Contains(err.Error(), "list duplicate card receipts") {
		t.Fatalf("error = %v", err)
	}
	if err := payments.CheckCardReceipts(ctx, stdlibDB(t, url)); err == nil {
		t.Fatal("a failed listing let the upgrade continue")
	}
}
