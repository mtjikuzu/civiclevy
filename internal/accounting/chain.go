package accounting

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Field names and order are part of the stored hash format. References are
// strings, including decimal liability and credit IDs when present.
type chainLine struct {
	Journal       string
	Entry         string
	LineNo        int
	LedgerAccount string
	Side          string
	AmountMinor   int64
	Account       string
	Liability     string
	Component     string
	Credit        string
	BankAccount   string
}

// canonicalChainContent prefixes the ordered JSON array with the previous 32 raw bytes.
// The first link starts with 32 zero bytes. A nil entry has an empty array.
func canonicalChainContent(previous [sha256.Size]byte, lines []chainLine) ([]byte, error) {
	if lines == nil {
		lines = []chainLine{}
	}
	content, err := json.Marshal(lines)
	if err != nil {
		return nil, err
	}
	return append(previous[:], content...), nil
}

const generalChainID int64 = 0

type chainGroup struct {
	accountID int64
	lines     []chainLine
}

// AppendAccountChains runs once after all journal lines have been inserted
// in the caller's transaction. It advances each affected account's revision
// under the posting lock. The caller must roll back on any error.
func AppendAccountChains(ctx context.Context, tx pgx.Tx, journalID int64) error {
	groups, err := journalChainGroups(ctx, tx, journalID)
	if err != nil {
		return fmt.Errorf("read journal %d for account chains: %w", journalID, err)
	}
	for _, group := range groups {
		if err := appendChainLink(ctx, tx, journalID, group); err != nil {
			return fmt.Errorf("append journal %d to account chain %d: %w", journalID, group.accountID, err)
		}
	}
	return nil
}

func journalChainGroups(ctx context.Context, tx pgx.Tx, journalID int64) ([]chainGroup, error) {
	rows, err := tx.Query(ctx, `
		SELECT coalesce(l.account_id, 0), j.journal_reference, e.business_reference,
		       l.line_no, l.ledger_account, l.side, l.amount_minor, coalesce(a.account_reference, ''),
		       coalesce(l.liability_id::text, ''), l.component, coalesce(l.credit_id::text, ''), l.bank_account
		  FROM ledger_journal j
		  JOIN ledger_entry e ON e.journal_id = j.id
		  JOIN ledger_line l ON l.entry_id = e.id
		  LEFT JOIN taxpayer_account a ON a.id = l.account_id
		 WHERE j.id = $1
		 ORDER BY a.account_reference COLLATE "C" NULLS LAST, e.id, l.line_no`, journalID)
	if err != nil {
		return nil, err
	}
	var groups []chainGroup
	var id int64
	var line chainLine
	_, err = pgx.ForEachRow(rows, []any{&id, &line.Journal, &line.Entry, &line.LineNo,
		&line.LedgerAccount, &line.Side, &line.AmountMinor, &line.Account,
		&line.Liability, &line.Component, &line.Credit, &line.BankAccount}, func() error {
		if len(groups) == 0 || groups[len(groups)-1].accountID != id {
			groups = append(groups, chainGroup{accountID: id})
		}
		group := &groups[len(groups)-1]
		group.lines = append(group.lines, line)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(groups) == 0 {
		return []chainGroup{{accountID: generalChainID}}, nil
	}
	// Chart-only lines sort last and participate only in a general journal.
	last := len(groups) - 1
	if last > 0 && groups[last].accountID == generalChainID {
		groups = groups[:last]
	}
	return groups, nil
}

func appendChainLink(ctx context.Context, tx pgx.Tx, journalID int64, group chainGroup) error {
	// Read the head in a fresh statement after waiting for a competing
	// posting. The general chain has no taxpayer row to lock.
	id := group.accountID
	if id == generalChainID {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('accounting.general', 0))`); err != nil {
			return err
		}
	} else if _, err := tx.Exec(ctx, `SELECT id FROM taxpayer_account WHERE id = $1 FOR NO KEY UPDATE`, id); err != nil {
		return err
	}
	var revision int
	previous := make([]byte, sha256.Size)
	err := tx.QueryRow(ctx, `SELECT revision, sha256 FROM account_chain
		WHERE account_id = $1 ORDER BY revision DESC LIMIT 1`, id).Scan(&revision, &previous)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if id != generalChainID {
		err := tx.QueryRow(ctx, `UPDATE taxpayer_account SET revision = revision + 1
			WHERE id = $1 AND revision = $2 RETURNING revision`, id, revision).Scan(&revision)
		if err != nil {
			return fmt.Errorf("advance taxpayer revision: %w", err)
		}
	} else {
		revision++
	}
	content, err := canonicalChainContent([sha256.Size]byte(previous), group.lines)
	if err != nil {
		return err
	}
	hash := sha256.Sum256(content)
	_, err = tx.Exec(ctx, `INSERT INTO account_chain (account_id, revision, journal_id, previous_sha256, sha256)
		VALUES ($1, $2, $3, $4, $5)`, id, revision, journalID, previous, hash[:])
	return err
}
