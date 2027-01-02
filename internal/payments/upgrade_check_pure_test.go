package payments

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func duplicateReceipts(groups, payouts int) []DuplicateCardReceipt {
	receipts := make([]DuplicateCardReceipt, groups)
	for g := range receipts {
		receipts[g].EvidenceSHA256 = fmt.Sprintf("receipt-%d", g)
		for p := range payouts {
			receipts[g].Payouts = append(receipts[g].Payouts, DuplicateCardPayout{Claim: fmt.Sprintf("claim-%d-%d", g, p)})
		}
	}
	return receipts
}

func TestDuplicateCardReceiptsErrorListsEveryShortGroup(t *testing.T) {
	t.Parallel()
	text := (&DuplicateCardReceiptsError{Receipts: duplicateReceipts(2, 2)}).Error()
	for _, want := range []string{
		"2 card receipt digest(s)", "receipt-0 on claims claim-0-0, claim-0-1",
		"receipt-1 on claims claim-1-0, claim-1-1", CardReceiptGuide, "civiclevy upgrade-preflight",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("%q lacks %q", text, want)
		}
	}
	if strings.Contains(text, "; and ") || strings.Contains(text, ", and ") {
		t.Errorf("%q truncates a short list", text)
	}
}

func TestDuplicateCardReceiptsErrorTruncatesLongLists(t *testing.T) {
	t.Parallel()
	text := (&DuplicateCardReceiptsError{Receipts: duplicateReceipts(8, 7)}).Error()
	for _, want := range []string{"8 card receipt digest(s)", "receipt-4", "claim-0-4, and 2 more", "; and 3 more."} {
		if !strings.Contains(text, want) {
			t.Errorf("%q lacks %q", text, want)
		}
	}
	for _, unwanted := range []string{"receipt-5", "claim-0-5"} {
		if strings.Contains(text, unwanted) {
			t.Errorf("%q names %q past the limit", text, unwanted)
		}
	}
}

// receiptDriver answers the two queries of FindDuplicateCardReceipts without a
// database, so the tests can return rows a real schema never would.
type receiptDriver struct {
	rows    [][]driver.Value
	nextErr error
}

func (d *receiptDriver) Open(string) (driver.Conn, error) { return receiptConn{d}, nil }

type receiptConn struct{ d *receiptDriver }

func (c receiptConn) Prepare(query string) (driver.Stmt, error) {
	return receiptStmt{c.d, strings.Contains(query, "to_regclass")}, nil
}
func (receiptConn) Close() error              { return nil }
func (receiptConn) Begin() (driver.Tx, error) { return nil, errors.New("no transactions") }

type receiptStmt struct {
	d       *receiptDriver
	pending bool
}

func (receiptStmt) Close() error  { return nil }
func (receiptStmt) NumInput() int { return -1 }
func (receiptStmt) Exec([]driver.Value) (driver.Result, error) {
	return nil, errors.New("no statements")
}
func (s receiptStmt) Query([]driver.Value) (driver.Rows, error) {
	if s.pending {
		return &receiptRows{columns: []string{"pending"}, rows: [][]driver.Value{{true}}}, nil
	}
	return &receiptRows{columns: []string{"digest", "claim", "amount", "state", "by", "at"}, rows: s.d.rows, err: s.d.nextErr}, nil
}

type receiptRows struct {
	columns []string
	rows    [][]driver.Value
	err     error
	next    int
}

func (r *receiptRows) Columns() []string { return r.columns }
func (*receiptRows) Close() error        { return nil }
func (r *receiptRows) Next(dest []driver.Value) error {
	if r.next == len(r.rows) {
		if r.err != nil {
			return r.err
		}
		return io.EOF
	}
	copy(dest, r.rows[r.next])
	r.next++
	return nil
}

var receiptDrivers atomic.Int32

func receiptDB(t *testing.T, d *receiptDriver) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("receipt-test-%d", receiptDrivers.Add(1))
	sql.Register(name, d)
	db, err := sql.Open(name, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestFindDuplicateCardReceiptsGroupsRowsByDigest(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	db := receiptDB(t, &receiptDriver{rows: [][]driver.Value{
		{"d1", "A", int64(10), "paid", "officer", at},
		{"d1", "B", int64(20), "queued", "officer", at},
		{"d2", "C", int64(30), "paid", "officer", at},
		{"d2", "D", int64(40), "paid", "officer", at},
	}})
	receipts, err := FindDuplicateCardReceipts(t.Context(), db)
	if err != nil || len(receipts) != 2 || len(receipts[0].Payouts) != 2 || receipts[1].EvidenceSHA256 != "d2" ||
		receipts[1].Payouts[1].Claim != "D" || receipts[0].Payouts[1].AmountMinor != 20 {
		t.Fatalf("receipts = %+v, %v", receipts, err)
	}
	err = CheckCardReceipts(t.Context(), db)
	var blocked *DuplicateCardReceiptsError
	if !errors.As(err, &blocked) || len(blocked.Receipts) != 2 {
		t.Fatalf("CheckCardReceipts = %v", err)
	}
}

func TestFindDuplicateCardReceiptsReportsUnreadableRows(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	for name, d := range map[string]*receiptDriver{
		"unscannable amount": {rows: [][]driver.Value{{"d1", "A", "not a number", "paid", "officer", at}}},
		"broken cursor":      {nextErr: errors.New("connection lost")},
	} {
		if receipts, err := FindDuplicateCardReceipts(t.Context(), receiptDB(t, d)); err == nil || receipts != nil {
			t.Errorf("%s: receipts=%+v err=%v", name, receipts, err)
		}
	}
}
