package accounting

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const chainKind = "account_chain"

type chainResult struct {
	Intact  bool   `json:"intact"`
	Checked int    `json:"links_checked"`
	Broken  int    `json:"first_broken_link,omitempty"`
	Journal string `json:"journal_reference,omitempty"`
}

func (s ledgerReader) verifyAccount(ctx context.Context, tx pgx.Tx, r ledgerRequest) (chainResult, error) {
	if _, err := tx.Exec(ctx, balanceIsolation); err != nil {
		return chainResult{}, err
	}
	a := AccountRead{Account: r.key, Actor: r.actor}
	var id int64
	var revision int
	err := tx.QueryRow(ctx, `SELECT id,revision,taxpayer_reference,tax_type FROM taxpayer_account
		WHERE account_reference=$1`, r.key).Scan(&id, &revision, &a.Taxpayer, &a.TaxType)
	if errors.Is(err, pgx.ErrNoRows) {
		return chainResult{}, domain.ErrNotFound
	}
	if err != nil {
		return chainResult{}, err
	}
	denied, err := a.checkOffice(ctx, tx, s.office)
	if err != nil {
		return chainResult{}, err
	}
	if denied != nil {
		return chainResult{}, denied
	}
	if err := s.auditAccount(ctx, tx, r, r.key); err != nil {
		return chainResult{}, err
	}
	return verifyChain(ctx, tx, id, revision)
}

// A left join keeps nil journals and links whose lines went missing.
// As in journalChainGroups, chart-only lines belong only to the general chain.
// Ignore later postings beyond a frozen head, but never hide a link beyond
// the taxpayer account's current revision.
const chainRows = `SELECT c.revision,c.previous_sha256,c.sha256,j.journal_reference,
	coalesce(e.business_reference,''),coalesce(l.line_no,0),coalesce(l.ledger_account,''),
	coalesce(l.side,''),coalesce(l.amount_minor,0),coalesce(a.account_reference,''),
	coalesce(l.liability_id::text,''),coalesce(l.component,''),coalesce(l.credit_id::text,''),coalesce(l.bank_account,'')
	FROM account_chain c JOIN ledger_journal j ON j.id=c.journal_id
	LEFT JOIN taxpayer_account a ON a.id=c.account_id
	LEFT JOIN ledger_entry e ON e.journal_id=j.id
	LEFT JOIN ledger_line l ON l.entry_id=e.id AND coalesce(l.account_id,0)=c.account_id
	WHERE c.account_id=$1 AND (c.revision <= $2 OR c.revision > a.revision)
	ORDER BY c.revision,e.id,l.line_no`

type chainRow struct {
	Revision         int
	Previous, Digest []byte
	chainLine
}

type chainCheck struct {
	chainResult
	previous [sha256.Size]byte
	link     chainRow
	lines    []chainLine
}

func (c *chainCheck) compare() error {
	if c.link.Revision == 0 {
		return nil
	}
	content, err := canonicalChainContent(c.previous, c.lines)
	if err != nil {
		return err
	}
	c.Checked++
	digest := sha256.Sum256(content)
	if !bytes.Equal(c.previous[:], c.link.Previous) || !bytes.Equal(digest[:], c.link.Digest) {
		c.Broken, c.Journal = c.Checked, c.link.Journal
	}
	c.previous = digest
	c.lines = c.lines[:0]
	return nil
}

func (c *chainCheck) accept(row chainRow, head int) error {
	if row.Revision != c.link.Revision {
		if err := c.compare(); err != nil || c.Broken != 0 {
			return err
		}
		if row.Revision != c.Checked+1 {
			c.Broken = c.Checked + 1
			return nil
		}
		if row.Revision > head {
			c.Checked++
			c.Broken, c.Journal = row.Revision, row.Journal
			return nil
		}
		c.link = row
	}
	if row.LineNo != 0 {
		c.lines = append(c.lines, row.chainLine)
	}
	return nil
}

// Stream one journal at a time, checking the contiguous revision sequence
// as well as both digests. A truncated tail must fail even without a next link.
func verifyChain(ctx context.Context, tx pgx.Tx, id int64, revision int) (chainResult, error) {
	rows, err := tx.Query(ctx, chainRows, id, revision)
	if err != nil {
		return chainResult{}, err
	}
	defer rows.Close()
	var c chainCheck
	for rows.Next() {
		row, err := pgx.RowToStructByPos[chainRow](rows)
		if err != nil {
			return chainResult{}, err
		}
		if err := c.accept(row, revision); err != nil || c.Broken != 0 {
			return c.chainResult, err
		}
	}
	if err := rows.Err(); err != nil {
		return chainResult{}, err
	}
	if err := c.compare(); err != nil || c.Broken != 0 {
		return c.chainResult, err
	}
	c.Intact = c.Checked == revision
	if !c.Intact {
		c.Broken = c.Checked + 1
	}
	return c.chainResult, nil
}
