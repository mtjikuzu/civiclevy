package accounting

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// ReceiptEvidenceKind names whether one evidence reference is a receipt or
// the reversal of a receipt.
const (
	ReceiptEvidenceKindReceipt  = "receipt"
	ReceiptEvidenceKindReversal = "reversal"
)

// Ledger kinds that count as receipt evidence. Non-tax receipts and their
// reversals are receipt evidence too, even though they clear revenue directly.
const (
	receiptLedgerKinds         = "('" + paymentKind + "','" + NonTaxReceiptKind + "')"
	reversalLedgerKinds        = "('" + paymentReversalKind + "','" + nonTaxReceiptReversalKind + "')"
	receiptEvidenceLedgerKinds = "('" + paymentKind + "','" + NonTaxReceiptKind +
		"','" + paymentReversalKind + "','" + nonTaxReceiptReversalKind + "')"
)

// ReceiptRange selects receipts and reversals of one source and bank account
// whose value day falls between FromOn and ToOn, both inclusive.
type ReceiptRange struct {
	Source      string `json:"source"`
	BankAccount string `json:"bank_account"`
	FromOn      string `json:"from_on"`
	ToOn        string `json:"to_on"`
}

// ReceiptDay selects one page of receipt evidence references for one value day.
type ReceiptDay struct {
	Source      string `json:"source"`
	BankAccount string `json:"bank_account"`
	Day         string `json:"day"`
	Cursor      string `json:"cursor,omitempty"`
	Limit       int    `json:"limit"`
}

// ReceiptTotal is the count and sum of one side of receipt evidence.
type ReceiptTotal struct {
	Count int    `json:"count"`
	Sum   string `json:"sum"`
}

// ReceiptTotals reports the count and sum of received receipts and of their
// reversals for one source, bank account and value day range.
type ReceiptTotals struct {
	Source      string       `json:"source"`
	BankAccount string       `json:"bank_account"`
	FromOn      string       `json:"from_on"`
	ToOn        string       `json:"to_on"`
	Currency    string       `json:"currency"`
	Received    ReceiptTotal `json:"received"`
	Reversed    ReceiptTotal `json:"reversed"`
}

// ReceiptEvidence is one receipt or reversal evidence reference recorded on
// the ledger. Reference is the source's business reference for the evidence,
// such as the payment reference.
type ReceiptEvidence struct {
	Kind      string `json:"kind"`
	Reference string `json:"reference"`
}

// ReceiptReferencePage is one page of evidence references in reference order
// and the opaque cursor for the next page. NextCursor is empty on the last page.
type ReceiptReferencePage struct {
	References []ReceiptEvidence `json:"references"`
	NextCursor string            `json:"next_cursor,omitempty"`
}

// ReceiptTotalsQuery is Accounting's published query for the count and sum of
// receipts and reversals on one source and bank account over a range of value
// days. It never writes.
type ReceiptTotalsQuery struct {
	Store *Store
	Pack  *countrypack.Pack
}

// ReceiptReferencesQuery is Accounting's published query for the paged evidence
// references of receipts and reversals on one value day. It never writes.
type ReceiptReferencesQuery struct {
	Store *Store
	Pack  *countrypack.Pack
}

// Both receipt entries and reversal entries carry one cash line on the bank's
// chart account and the receipt's value day as their effective day. The cash
// line is on the bank account whether the entry is a receipt or a reversal.
const receiptTotalsSQL = `SELECT
	(count(*) FILTER (WHERE e.kind IN ` + receiptLedgerKinds + `))::bigint,
	coalesce(sum(l.amount_minor) FILTER (WHERE e.kind IN ` + receiptLedgerKinds + `), 0)::bigint,
	(count(*) FILTER (WHERE e.kind IN ` + reversalLedgerKinds + `))::bigint,
	coalesce(sum(l.amount_minor) FILTER (WHERE e.kind IN ` + reversalLedgerKinds + `), 0)::bigint
FROM ledger_entry e
JOIN ledger_line l ON l.entry_id=e.id AND l.ledger_account=$2
WHERE e.source=$1 AND e.kind IN ` + receiptEvidenceLedgerKinds + `
  AND l.bank_account=$3
  AND e.effective_on BETWEEN $4::text::date AND $5::text::date`

const receiptReferencesSQL = `SELECT e.business_reference, e.kind
FROM ledger_entry e
WHERE e.source=$1 AND e.kind IN ` + receiptEvidenceLedgerKinds + `
  AND e.effective_on=$2::text::date
  AND EXISTS (SELECT FROM ledger_line l
       WHERE l.entry_id=e.id AND l.ledger_account=$3 AND l.bank_account=$4)
  AND ($5='' OR e.business_reference COLLATE "C" > $5
       OR (e.business_reference=$5 AND e.kind COLLATE "C" > $6))
ORDER BY e.business_reference COLLATE "C", e.kind COLLATE "C"
LIMIT $7`

// ReceiptTotals returns the count and sum of receipts and reversals on one
// source and bank account over the inclusive range of value days.
func (q ReceiptTotalsQuery) ReceiptTotals(ctx context.Context, query ReceiptRange) (ReceiptTotals, error) {
	if q.Store == nil || q.Pack == nil {
		return ReceiptTotals{}, ErrBalanceUnavailable
	}
	clean, err := normalizeReceiptRange(query)
	if err != nil {
		return ReceiptTotals{}, err
	}
	ledgerAccount, ok := bankLedgerAccount(q.Pack, clean.BankAccount)
	if !ok {
		return ReceiptTotals{}, domain.ErrNotFound
	}
	var result ReceiptTotals
	err = q.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var received, reversed, receivedMinor, reversedMinor int64
		err := tx.QueryRow(ctx, receiptTotalsSQL, clean.Source, ledgerAccount, clean.BankAccount,
			clean.FromOn, clean.ToOn).Scan(&received, &receivedMinor, &reversed, &reversedMinor)
		if err != nil {
			return err
		}
		result = ReceiptTotals{
			Source: clean.Source, BankAccount: clean.BankAccount, FromOn: clean.FromOn,
			ToOn: clean.ToOn, Currency: q.Pack.Currency,
			Received: ReceiptTotal{Count: int(received)},
			Reversed: ReceiptTotal{Count: int(reversed)},
		}
		return formatLedgerAmounts(q.Pack,
			ledgerAmount{receivedMinor, &result.Received.Sum},
			ledgerAmount{reversedMinor, &result.Reversed.Sum})
	})
	if err != nil {
		return ReceiptTotals{}, balanceFailure(err)
	}
	return result, nil
}

// ReceiptReferences returns one page of receipt and reversal evidence
// references for one value day in stable reference order.
func (q ReceiptReferencesQuery) ReceiptReferences(ctx context.Context, query ReceiptDay) (ReceiptReferencePage, error) {
	if q.Store == nil || q.Pack == nil {
		return ReceiptReferencePage{}, ErrBalanceUnavailable
	}
	clean, err := normalizeReceiptDay(query)
	if err != nil {
		return ReceiptReferencePage{}, err
	}
	ledgerAccount, ok := bankLedgerAccount(q.Pack, clean.BankAccount)
	if !ok {
		return ReceiptReferencePage{}, domain.ErrNotFound
	}
	after, err := decodeReceiptReferenceCursor(clean.Cursor)
	if err != nil {
		return ReceiptReferencePage{}, err
	}
	var page ReceiptReferencePage
	err = q.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var readErr error
		page, readErr = q.readReferences(ctx, tx, clean, ledgerAccount, after)
		return readErr
	})
	if err != nil {
		return ReceiptReferencePage{}, balanceFailure(err)
	}
	return page, nil
}

type receiptReferenceRow struct {
	reference, ledgerKind string
}

func (q ReceiptReferencesQuery) readReferences(ctx context.Context, tx pgx.Tx, query ReceiptDay,
	ledgerAccount string, after receiptReferenceCursor,
) (ReceiptReferencePage, error) {
	rows, err := tx.Query(ctx, receiptReferencesSQL, query.Source, query.Day, ledgerAccount,
		query.BankAccount, after.Reference, after.Kind, query.Limit+1)
	if err != nil {
		return ReceiptReferencePage{}, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (receiptReferenceRow, error) {
		var item receiptReferenceRow
		err := row.Scan(&item.reference, &item.ledgerKind)
		return item, err
	})
	if err != nil {
		return ReceiptReferencePage{}, err
	}
	more := len(items) > query.Limit
	if more {
		items = items[:query.Limit]
	}
	page := ReceiptReferencePage{References: make([]ReceiptEvidence, 0, len(items))}
	for _, item := range items {
		kind, ok := receiptEvidenceKind(item.ledgerKind)
		if !ok {
			return ReceiptReferencePage{}, fmt.Errorf("unknown receipt evidence kind %q", item.ledgerKind)
		}
		page.References = append(page.References, ReceiptEvidence{Kind: kind, Reference: item.reference})
	}
	if more && len(items) > 0 {
		last := items[len(items)-1]
		page.NextCursor = encodeReceiptReferenceCursor(last.reference, last.ledgerKind)
	}
	return page, nil
}

type receiptReferenceCursor struct {
	Reference string `json:"reference"`
	Kind      string `json:"kind"`
}

func encodeReceiptReferenceCursor(reference, kind string) string {
	raw, err := json.Marshal(receiptReferenceCursor{Reference: reference, Kind: kind})
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeReceiptReferenceCursor(cursor string) (receiptReferenceCursor, error) {
	if cursor == "" {
		return receiptReferenceCursor{}, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return receiptReferenceCursor{}, ErrBalanceUnavailable
	}
	var decoded receiptReferenceCursor
	if json.Unmarshal(raw, &decoded) != nil || decoded.Reference == "" {
		return receiptReferenceCursor{}, ErrBalanceUnavailable
	}
	if _, ok := receiptEvidenceKind(decoded.Kind); !ok {
		return receiptReferenceCursor{}, ErrBalanceUnavailable
	}
	return decoded, nil
}

func receiptEvidenceKind(ledgerKind string) (string, bool) {
	switch ledgerKind {
	case paymentKind, NonTaxReceiptKind:
		return ReceiptEvidenceKindReceipt, true
	case paymentReversalKind, nonTaxReceiptReversalKind:
		return ReceiptEvidenceKindReversal, true
	default:
		return "", false
	}
}

func normalizeReceiptRange(query ReceiptRange) (ReceiptRange, error) {
	source, bankAccount, ok := cleanReceiptSubject(query.Source, query.BankAccount)
	if !ok {
		return ReceiptRange{}, ErrBalanceUnavailable
	}
	fromOn, err := normalizeValueDay(query.FromOn)
	if err != nil {
		return ReceiptRange{}, err
	}
	toOn, err := normalizeValueDay(query.ToOn)
	if err != nil {
		return ReceiptRange{}, err
	}
	if toOn < fromOn {
		return ReceiptRange{}, ErrBalanceUnavailable
	}
	return ReceiptRange{Source: source, BankAccount: bankAccount, FromOn: fromOn, ToOn: toOn}, nil
}

func normalizeReceiptDay(query ReceiptDay) (ReceiptDay, error) {
	source, bankAccount, ok := cleanReceiptSubject(query.Source, query.BankAccount)
	if !ok || query.Limit < 1 {
		return ReceiptDay{}, ErrBalanceUnavailable
	}
	day, err := normalizeValueDay(query.Day)
	if err != nil {
		return ReceiptDay{}, err
	}
	return ReceiptDay{Source: source, BankAccount: bankAccount, Day: day,
		Cursor: query.Cursor, Limit: query.Limit}, nil
}

func cleanReceiptSubject(source, bankAccount string) (string, string, bool) {
	source, bankAccount = strings.TrimSpace(source), strings.TrimSpace(bankAccount)
	return source, bankAccount, source != "" && bankAccount != ""
}

func normalizeValueDay(raw string) (string, error) {
	day := strings.TrimSpace(raw)
	parsed, err := time.Parse(time.DateOnly, day)
	if err != nil || parsed.Format(time.DateOnly) != day {
		return "", ErrBalanceUnavailable
	}
	return day, nil
}
