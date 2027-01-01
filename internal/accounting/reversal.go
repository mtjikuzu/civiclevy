package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	reversalKind             = "reversal"
	businessReferencePointer = "/business_reference"
)

type reversal struct {
	Journal  string `json:"journal_reference"`
	Business string `json:"business_reference"`
	Account  string `json:"account_reference,omitempty"`
}

type reversalLine struct {
	ledgerAccount string
	side          string
	amountMinor   int64
	accountID     int64
	liabilityID   int64
	creditID      int64
	component     string
	bankAccount   string
	taxType       string
}

type reversalTarget struct {
	journalID   int64
	entryID     int64
	source      string
	kind        string
	effectiveOn string
	reversed    bool
	lines       []reversalLine
	account     journalAccount
	amountMinor int64
}

func entryUnknownIssue() requestIssues {
	return requestIssues{{Pointer: businessReferencePointer, Reason: "entry_unknown", Detail: "Choose an entry posted in this journal."}}
}

func kindNotReversibleIssue() requestIssues {
	return requestIssues{{Pointer: businessReferencePointer, Reason: "kind_not_reversible", Detail: "Only an Accounting entry with an officer reversal pair can be reversed here."}}
}

func entryAlreadyReversedConflict() error {
	return domain.NewConflict(domain.ReasonEntryAlreadyReversed, businessReferencePointer, "The entry has already been reversed.")
}

func (s *Requests) validateReversal(ctx context.Context, tx pgx.Tx, action RequestAction, r reversal) error {
	target, found, err := s.reversalTarget(ctx, tx, r.Journal, r.Business, action.Actor)
	if err != nil {
		return err
	}
	if !found {
		return entryUnknownIssue()
	}
	if _, ok := reversalPair(target.kind, target.source); !ok {
		return kindNotReversibleIssue()
	}
	if target.reversed {
		return entryAlreadyReversedConflict()
	}
	if action.Request.Taxpayer != "" && target.account.taxpayer != "" && target.account.taxpayer != action.Request.Taxpayer {
		return domain.ErrNotFound
	}
	return nil
}

func (s *Requests) submitReversal(ctx context.Context, tx pgx.Tx, action RequestAction, r reversal) error {
	target, found, err := s.reversalTarget(ctx, tx, r.Journal, r.Business, action.Actor)
	if err != nil || !found || target.account.taxpayer == "" {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE request SET taxpayer_reference=$2 WHERE id=$1`,
		action.Request.ID, target.account.taxpayer)
	return err
}

func (s *Requests) reversalDraft(ctx context.Context, tx pgx.Tx, c *requestChange) (Request, error) {
	journalID, accounts, err := s.reversalJournal(ctx, tx, c.journal, c.actor)
	if err != nil {
		return Request{}, err
	}
	if c.payload == nil {
		return Request{Kind: reversalKind}, nil
	}
	var r reversal
	if err := json.Unmarshal(c.payload, &r); err != nil {
		return Request{}, err
	}
	r.Journal = c.journal
	taxpayer, account, amount, err := s.reversalDraftTarget(ctx, tx, journalID, accounts, r.Business)
	if err != nil {
		return Request{}, err
	}
	r.Account = account
	c.amount = amount
	c.payload, err = json.Marshal(r)
	if err != nil {
		return Request{}, err
	}
	if c.reference == "" {
		return Request{Kind: reversalKind, Taxpayer: taxpayer}, nil
	}
	return s.existingReversalDraft(ctx, tx, c, taxpayer, r)
}

func (s *Requests) reversalDraftTarget(ctx context.Context, tx pgx.Tx, journalID int64,
	accounts []journalAccount, business string,
) (string, string, int64, error) {
	entry, found, err := loadReversalEntry(ctx, tx, journalID, business)
	if err != nil {
		return "", "", 0, err
	}
	if !found {
		taxpayer, account := fallbackJournalAccount(accounts)
		return taxpayer, account, 0, nil
	}
	acct, ok, err := entryReversalAccount(ctx, tx, entry.entryID)
	if err != nil {
		return "", "", 0, err
	}
	taxpayer, account := acct.taxpayer, acct.reference
	if !ok {
		taxpayer, account = fallbackJournalAccount(accounts)
	}
	return taxpayer, account, reversalDebitTotal(entry.lines), nil
}

func fallbackJournalAccount(accounts []journalAccount) (taxpayer, reference string) {
	if len(accounts) != 1 {
		return "", ""
	}
	return accounts[0].taxpayer, accounts[0].reference
}

func (s *Requests) existingReversalDraft(ctx context.Context, tx pgx.Tx, c *requestChange,
	taxpayer string, r reversal,
) (Request, error) {
	current, err := s.getRequest(ctx, tx, c.actor, c.reference, makeRequest)
	if err != nil {
		return Request{}, err
	}
	var saved reversal
	if current.Kind != reversalKind || json.Unmarshal(current.Payload, &saved) != nil || saved.Journal != r.Journal ||
		(current.Taxpayer != "" && taxpayer != "" && current.Taxpayer != taxpayer) {
		return Request{}, domain.ErrNotFound
	}
	return current, nil
}

func reversalDebitTotal(lines []reversalLine) int64 {
	var total int64
	for _, l := range lines {
		if l.side == debitSide {
			total += l.amountMinor
		}
	}
	return total
}

func reverseLedgerLines(lines []reversalLine) ([]postingLine, error) {
	var debits, credits []postingLine
	for _, l := range lines {
		var target postingTarget
		target.AccountID, target.LiabilityID, target.CreditID = l.accountID, l.liabilityID, l.creditID
		switch l.side {
		case creditSide:
			debits = append(debits, postingLine{postingTarget: target, code: l.ledgerAccount,
				side: debitSide, component: l.component, bank: l.bankAccount, taxType: l.taxType, minor: l.amountMinor})
		case debitSide:
			credits = append(credits, postingLine{postingTarget: target, code: l.ledgerAccount,
				side: creditSide, component: l.component, bank: l.bankAccount, taxType: l.taxType, minor: l.amountMinor})
		default:
			return nil, fmt.Errorf("invalid side %q", l.side)
		}
	}
	return append(debits, credits...), nil
}

type journalAccount struct {
	reference, taxpayer, taxType string
}

// reversalJournal resolves the journal and verifies the officer's office
// covers every taxpayer account the journal touches.
func (s *Requests) reversalJournal(ctx context.Context, tx pgx.Tx, ref string, actor auth.Principal) (int64, []journalAccount, error) {
	var id int64
	err := tx.QueryRow(ctx, `SELECT id FROM ledger_journal WHERE journal_reference=$1`, ref).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, domain.ErrNotFound
	}
	if err != nil {
		return 0, nil, err
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT a.account_reference,a.taxpayer_reference,a.tax_type
		FROM (
			SELECT l.account_id FROM ledger_entry e JOIN ledger_line l ON l.entry_id=e.id
			WHERE e.journal_id=$1 AND l.account_id IS NOT NULL
			UNION
			SELECT a.id FROM ledger_journal j
			JOIN request r ON r.voucher_number=j.voucher_number
			JOIN taxpayer_account a ON a.account_reference=r.payload->>'account_reference'
			WHERE j.id=$1
		) touched JOIN taxpayer_account a ON a.id=touched.account_id
		ORDER BY a.account_reference`, id)
	if err != nil {
		return 0, nil, err
	}
	accounts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (journalAccount, error) {
		var a journalAccount
		err := row.Scan(&a.reference, &a.taxpayer, &a.taxType)
		return a, err
	})
	if err != nil {
		return 0, nil, err
	}
	for _, a := range accounts {
		read := AccountRead{Actor: actor, Account: a.reference, Taxpayer: a.taxpayer, TaxType: a.taxType}
		denied, err := read.checkOffice(ctx, tx, projectedOffice)
		if err != nil {
			return 0, nil, err
		}
		if denied != nil {
			return 0, nil, denied
		}
	}
	return id, accounts, nil
}

func loadReversalEntry(ctx context.Context, tx pgx.Tx, journalID int64, business string) (reversalTarget, bool, error) {
	var t reversalTarget
	t.journalID = journalID
	err := tx.QueryRow(ctx, `SELECT e.id,e.source,e.kind,e.effective_on::text,
		EXISTS (SELECT FROM ledger_entry r WHERE r.reverses_entry_id=e.id)
		FROM ledger_entry e WHERE e.journal_id=$1 AND e.business_reference=$2
		ORDER BY e.id LIMIT 1`, journalID, business).
		Scan(&t.entryID, &t.source, &t.kind, &t.effectiveOn, &t.reversed)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, false, nil
	}
	if err != nil {
		return t, false, err
	}
	t.lines, err = loadReversalLines(ctx, tx, t.entryID)
	return t, true, err
}

func loadReversalLines(ctx context.Context, tx pgx.Tx, entryID int64) ([]reversalLine, error) {
	rows, err := tx.Query(ctx, `SELECT ledger_account,side,amount_minor,
		coalesce(account_id,0),coalesce(liability_id,0),coalesce(credit_id,0),
		component,bank_account,tax_type
		FROM ledger_line WHERE entry_id=$1 ORDER BY line_no`, entryID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (reversalLine, error) {
		var l reversalLine
		err := row.Scan(&l.ledgerAccount, &l.side, &l.amountMinor, &l.accountID, &l.liabilityID,
			&l.creditID, &l.component, &l.bankAccount, &l.taxType)
		return l, err
	})
}

func entryReversalAccount(ctx context.Context, tx pgx.Tx, entryID int64) (journalAccount, bool, error) {
	var a journalAccount
	err := tx.QueryRow(ctx, `SELECT a.account_reference,a.taxpayer_reference,a.tax_type
		FROM ledger_line l JOIN taxpayer_account a ON a.id=l.account_id
		WHERE l.entry_id=$1 ORDER BY a.account_reference LIMIT 1`, entryID).
		Scan(&a.reference, &a.taxpayer, &a.taxType)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, false, nil
	}
	return a, err == nil, err
}

func (s *Requests) reversalTarget(ctx context.Context, tx pgx.Tx, journalRef, business string, actor auth.Principal) (reversalTarget, bool, error) {
	journalID, accounts, err := s.reversalJournal(ctx, tx, journalRef, actor)
	if err != nil {
		return reversalTarget{}, false, err
	}
	target, found, err := loadReversalEntry(ctx, tx, journalID, business)
	if err != nil || !found {
		return target, found, err
	}
	acct, ok, err := entryReversalAccount(ctx, tx, target.entryID)
	if err != nil {
		return reversalTarget{}, false, err
	}
	if ok {
		target.account = acct
	} else if len(accounts) > 0 {
		target.account = accounts[0]
	}
	target.amountMinor = reversalDebitTotal(target.lines)
	return target, true, nil
}
