package main

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestUpgradePreflightCommandFailsWithoutAUsableDatabase(t *testing.T) {
	t.Parallel()
	for _, url := range []string{"", "://bad", "postgres://nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=1"} {
		var out bytes.Buffer
		if start(t.Context(), func(string) string { return url }, &out, "upgrade-preflight") != 1 || out.Len() != 0 {
			t.Fatalf("url %q: unexpected success or output %q", url, out.String())
		}
	}
}

func TestUpgradePreflightCommandFindsNothingOnAFreshDatabase(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	url := storetest.MigratedURL(t)
	if start(t.Context(), func(string) string { return url }, &out, "upgrade-preflight") != 0 ||
		out.String() != "upgrade preflight: no blockers found\n" {
		t.Fatalf("fresh database output %q", out.String())
	}
}

const sharedReceipt = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// upgradedDatabaseWithDuplicateReceipt returns a database an older build left
// behind, with card payouts CLM-A and CLM-B on sharedReceipt.
func upgradedDatabaseWithDuplicateReceipt(t *testing.T) string {
	t.Helper()
	ctx := t.Context()
	url := storetest.FreshModuleURL(t, payments.Schema, storetest.MigrationsThrough(t, payments.Migrations(), 117))
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	for i, claim := range []string{"CLM-A", "CLM-B"} {
		if _, err := conn.Exec(ctx, `INSERT INTO payments.tourist_claim
			(reference,state,traveller_document_cipher,traveller_document_index,planned_departure,
			 payout_mode,verification_code_hash,invoice_count,currency,fractional_digits,pack_version,issued_at)
			VALUES ($1,'paid','\x01','index','2026-12-20','card','hash',1,'EXA',2,'EXAMPLE-1','2026-12-15T12:00:00Z')`,
			claim); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, `INSERT INTO payments.tourist_payout
			(claim,mode,amount_minor,paying_account,evidence_sha256,state,recorded_by,recorded_at,confirmed_at)
			VALUES ($1,'card',$2,'refunds',$3,'paid','desk-officer',
			        '2026-12-16T09:00:00Z'::timestamptz + make_interval(mins => $4::int),'2026-12-16T09:00:00Z')`,
			claim, 1000*(i+1), sharedReceipt, i); err != nil {
			t.Fatal(err)
		}
	}
	return url
}

func TestUpgradePreflightCommandListsDuplicateCardReceiptsOfAnUpgradedDatabase(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	url := upgradedDatabaseWithDuplicateReceipt(t)
	const receipt = sharedReceipt
	var out bytes.Buffer
	if start(ctx, func(string) string { return url }, &out, "upgrade-preflight") != 1 {
		t.Fatalf("a blocked upgrade exited 0: %q", out.String())
	}
	for _, want := range []string{
		"blocked by 1 card receipt digest(s)", "receipt " + receipt,
		"claim CLM-A  amount_minor 1000  state paid  recorded_by desk-officer  recorded_at 2026-12-16T09:00:00Z",
		"claim CLM-B  amount_minor 2000  state paid  recorded_by desk-officer  recorded_at 2026-12-16T09:01:00Z",
		payments.CardReceiptGuide,
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

type failingWriter struct{ after int }

func (w *failingWriter) Write(p []byte) (int, error) {
	if w.after == 0 {
		return 0, errors.New("write refused")
	}
	w.after--
	return len(p), nil
}

func TestWriteDuplicateCardReceiptsStopsAtTheFirstWriteError(t *testing.T) {
	t.Parallel()
	receipts := []payments.DuplicateCardReceipt{{EvidenceSHA256: "digest", Payouts: []payments.DuplicateCardPayout{{Claim: "CLM-A"}}}}
	for after := range 4 {
		if err := writeDuplicateCardReceipts(&failingWriter{after: after}, receipts); err == nil {
			t.Fatalf("write error after %d lines was swallowed", after)
		}
	}
	if err := writeDuplicateCardReceipts(&failingWriter{after: 4}, receipts); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradePreflightReportsUnwritableOutputAndUnparsableURLs(t *testing.T) {
	t.Parallel()
	url := storetest.MigratedURL(t)
	if err := upgradePreflight(t.Context(), func(string) string { return url }, &failingWriter{}); err == nil {
		t.Fatal("an unwritable clean report was treated as delivered")
	}
	if err := upgradePreflight(t.Context(), func(string) string { return "postgres://host:not-a-port/db" }, io.Discard); err == nil {
		t.Fatal("an unparsable database URL was accepted")
	}
}

func TestStartRefusesUnknownCommands(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"unknown"}, {"upgrade-preflight", "extra"}} {
		if start(t.Context(), func(string) string { return "" }, io.Discard, args...) != 1 {
			t.Fatalf("accepted %v", args)
		}
	}
}

func TestUpgradePreflightReportsAnUnwritableBlockedReport(t *testing.T) {
	t.Parallel()
	url := upgradedDatabaseWithDuplicateReceipt(t)
	err := upgradePreflight(t.Context(), func(string) string { return url }, &failingWriter{})
	var blocked *payments.DuplicateCardReceiptsError
	if err == nil || errors.As(err, &blocked) {
		t.Fatalf("an unwritable report = %v, want the write error", err)
	}
}
