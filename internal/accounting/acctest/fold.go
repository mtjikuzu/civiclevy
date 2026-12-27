// Package acctest supplies independent ledger expectations and synthetic
// Republic of Example inputs for Accounting tests and journeys.
package acctest

import (
	"crypto/sha256"
	"encoding/json"
	"math"
)

// Debit and Credit are the two journal line sides.
const (
	Debit  = "debit"
	Credit = "credit"

	// GeneralChain uses the empty account reference reserved for chart-only lines.
	GeneralChain = ""
)

// Line carries references rather than database IDs. Account is the taxpayer
// account, LedgerAccount the chart leaf. AmountMinor is in the pack currency.
// NilEntry marks a journal entry with no lines when a loader reads the journal.
type Line struct {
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
	NilEntry      bool `json:"-"`
}

// Balance keeps both sides so a reversal remains visible even at net zero.
// For a credit, the debit side is spent and the credit side is granted.
type Balance struct {
	Debit  int64
	Credit int64
}

// Net is positive for debt and negative for credit on a taxpayer account.
func (b Balance) Net() int64 { return b.Debit - b.Credit }

func (b Balance) add(line Line) Balance {
	var side *int64
	switch line.Side {
	case Debit:
		side = &b.Debit
	case Credit:
		side = &b.Credit
	default:
		panic("acctest: unknown side " + line.Side)
	}
	if line.AmountMinor <= 0 || line.AmountMinor > math.MaxInt64-*side {
		panic("acctest: invalid amount or balance overflow")
	}
	*side += line.AmountMinor
	return b
}

// LiabilityComponent identifies one independently tracked part of a liability.
type LiabilityComponent struct {
	Liability string
	Component string
}

// Link is one journal revision in an account chain.
type Link struct {
	Journal  string
	Revision int
	Previous [sha256.Size]byte
	Hash     [sha256.Size]byte
}

// Ledger includes the entire chart and, separately, the totals contributed
// to each control account by taxpayer lines alone.
type Ledger struct {
	Accounts    map[string]Balance
	Liabilities map[LiabilityComponent]Balance
	Credits     map[string]Balance
	Chart       map[string]Balance
	Controls    map[string]Balance
	Total       Balance
	Chains      map[string][]Link
}

// Fold rebuilds the ledger from lines in journal, entry and line order.
// Supply a prefix ending at a journal boundary for an earlier cutoff.
func Fold(lines []Line) Ledger {
	ledger := Ledger{
		Accounts:    make(map[string]Balance),
		Liabilities: make(map[LiabilityComponent]Balance),
		Credits:     make(map[string]Balance),
		Chart:       make(map[string]Balance),
		Controls:    make(map[string]Balance),
		Chains:      make(map[string][]Link),
	}
	for len(lines) > 0 {
		end := 1
		for end < len(lines) && lines[end].Journal == lines[0].Journal {
			end++
		}
		journal := lines[0].Journal
		journalLines := make([]Line, 0, end)
		for _, line := range lines[:end] {
			if !line.NilEntry {
				journalLines = append(journalLines, line)
			}
		}
		if len(journalLines) == 0 {
			ledger.nilJournal(journal)
		} else {
			ledger.journal(journalLines)
		}
		lines = lines[end:]
	}
	return ledger
}

// A journal whose entries have no lines advances only the general chain.
func (l *Ledger) nilJournal(journal string) {
	chain := l.Chains[GeneralChain]
	l.Chains[GeneralChain] = append(chain, nextLink(chain, journal, nil))
}

func (l *Ledger) journal(lines []Line) {
	byAccount := make(map[string][]Line)
	for _, line := range lines {
		l.Total = l.Total.add(line)
		code := line.LedgerAccount
		l.Chart[code] = l.Chart[code].add(line)
		if line.Account != "" {
			l.Accounts[line.Account] = l.Accounts[line.Account].add(line)
			l.Controls[code] = l.Controls[code].add(line)
			byAccount[line.Account] = append(byAccount[line.Account], line)
		}
		if line.Liability != "" {
			key := LiabilityComponent{line.Liability, line.Component}
			l.Liabilities[key] = l.Liabilities[key].add(line)
		}
		if line.Credit != "" {
			l.Credits[line.Credit] = l.Credits[line.Credit].add(line)
		}
	}
	if len(byAccount) == 0 {
		byAccount[GeneralChain] = lines
	}
	for account, group := range byAccount {
		chain := l.Chains[account]
		l.Chains[account] = append(chain, nextLink(chain, lines[0].Journal, group))
	}
}

// The test encoding is the previous 32 bytes (initially zero) followed by
// the ordered JSON array of this journal's lines on just this account.
func nextLink(chain []Link, journal string, lines []Line) Link {
	if lines == nil {
		lines = []Line{}
	}
	link := Link{Journal: journal, Revision: len(chain) + 1}
	if len(chain) > 0 {
		link.Previous = chain[len(chain)-1].Hash
	}
	content, err := json.Marshal(lines)
	if err != nil {
		panic(err)
	}
	link.Hash = sha256.Sum256(append(link.Previous[:], content...))
	return link
}
