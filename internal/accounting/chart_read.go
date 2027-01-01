package accounting

import (
	"context"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type ledgerAccount struct {
	Code          string `json:"code"`
	Name          string `json:"name"`
	Parent        string `json:"parent,omitempty"`
	Level         int    `json:"level"`
	Class         string `json:"class"`
	NormalSide    string `json:"normal_side"`
	Leaf          bool   `json:"leaf"`
	TaxpayerLevel bool   `json:"taxpayer_level"`
	Component     string `json:"component,omitempty"`
	ManualAllowed bool   `json:"manual_allowed"`
	GFSCode       string `json:"gfs_code"`
	Active        bool   `json:"active"`
}

type chartNode struct {
	ledgerAccount
	Path     []string     `json:"path"`
	Children []*chartNode `json:"children"`
}

// Read the pack-sized chart in one snapshot, parents before children.
// Retired codes remain available for historical lookup.
func chartAccounts(ctx context.Context, tx pgx.Tx) ([]ledgerAccount, error) {
	rows, err := tx.Query(ctx, `SELECT code, name, coalesce(parent, ''), level, class, normal_side,
		leaf, taxpayer_level, component, manual_allowed AND active AND leaf, gfs_code, active
		FROM ledger_account ORDER BY level, code COLLATE "C"`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[ledgerAccount])
}

func chartTree(accounts []ledgerAccount, code string) (*chartNode, error) {
	nodes := make(map[string]*chartNode, len(accounts))
	root := &chartNode{Children: []*chartNode{}}
	nodes[""] = root
	for _, a := range accounts {
		parent := nodes[a.Parent]
		if parent == nil || parent.Level+1 != a.Level {
			return nil, errors.New("inconsistent ledger account hierarchy")
		}
		node := &chartNode{
			ledgerAccount: a, Path: append(slices.Clip(parent.Path), a.Code),
			Children: []*chartNode{},
		}
		nodes[a.Code] = node
		parent.Children = append(parent.Children, node)
	}
	node := nodes[code]
	if node == nil {
		return nil, domain.ErrNotFound
	}
	return node, nil
}

type ledgerReader struct {
	office OfficeLookup
	kind   string
	store  *Store
	pack   *countrypack.Pack
	writer *audit.Writer
}

type ledgerRequest struct {
	actor      auth.Principal
	requestID  string
	key        string
	query      string
	after      string
	search     bool
	statement  string
	period     string
	subsidiary bool
	journals   bool
	voucher    string
	reference  string
	final      bool
}

var errShortQuery = errors.New("query_too_short")

func (s ledgerReader) check(r ledgerRequest) error {
	if r.actor.ID == "" || !hasAccountRole(r.actor, s.pack.Permissions[readAccount]) {
		return domain.NewForbidden(domain.ReasonRoleMissing, "/roles", "caller lacks an account read role")
	}
	if r.actor.Office == "" || !r.actor.OfficeScoped(r.actor.Office) {
		return domain.NewForbidden(domain.ReasonOfficeScope, "/office", "an assigned office is required")
	}
	if r.search && utf8.RuneCountInString(r.query) < 2 {
		return errShortQuery
	}
	return nil
}

// Commit the read or refusal before releasing any ledger data. Query text
// and unknown keys never enter the audit trail.
func (s ledgerReader) read(ctx context.Context, r ledgerRequest) (any, error) {
	if s.store == nil {
		return nil, domain.ErrUnavailable
	}
	r.query = strings.TrimSpace(r.query)
	var result any
	var denied error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		result, denied = s.lookup(ctx, tx, r)
		event := audit.Event{
			Actor: r.actor.ID, Office: string(r.actor.Office), Channel: audit.ChannelStaff,
			Correlation: r.requestID, TargetKind: s.kind, Target: s.kind,
			Purpose: readAccount, Reason: readAccount,
		}
		switch {
		case denied == nil:
			if r.key != "" {
				event.Target = r.key
			}
			return s.writer.RecordRead(ctx, tx, event)
		case errors.As(denied, new(requestIssues)), errors.Is(denied, errShortQuery),
			errors.Is(denied, errStatementKind), errors.Is(denied, errInvalidPeriod), errors.Is(denied, errUnknownBank):
			event.Reason = denied.Error()
		default:
			de, ok := errors.AsType[*domain.Error](denied)
			if !ok {
				return denied
			}
			event.Reason = string(de.Reason())
		}
		return s.writer.RecordReadDenied(ctx, tx, event)
	})
	if err != nil {
		return nil, err
	}
	return result, denied
}

func (s ledgerReader) lookup(ctx context.Context, tx pgx.Tx, r ledgerRequest) (any, error) {
	if err := s.check(r); err != nil {
		return nil, err
	}
	switch s.kind {
	case suspenseKind:
		return readSuspense(ctx, tx, s.pack, r.key, r.after)
	case problemKind:
		return readProblem(ctx, tx, r.key, r.actor.Office)
	case executionKind:
		return s.budgetExecution(ctx, tx, r)
	case budgetKind:
		return readBudget(ctx, tx, s.pack, r.key, r.actor.Office)
	case financialStatementKind:
		return s.financialStatement(ctx, tx, r)
	case yearCloseKind:
		return readYearClose(ctx, tx, r.key)
	case periodKind:
		return readPeriod(ctx, tx, r.key)
	case bankReconciliationKind:
		return s.readBankReconciliation(ctx, tx, r)
	case cashJournalKind:
		return readCashJournal(ctx, tx, s.pack, r.key)
	case chainKind:
		return s.verifyAccount(ctx, tx, r)
	case journalKind:
		return s.journal(ctx, tx, r)
	case inquiryKind:
		return s.inquiry(ctx, tx, r)
	case trialBalanceKind:
		return readTrialBalance(ctx, tx, s.pack, r.key, r.final)
	}
	return readChart(ctx, tx, r)
}

func readChart(ctx context.Context, tx pgx.Tx, r ledgerRequest) (any, error) {
	accounts, err := chartAccounts(ctx, tx)
	if err != nil {
		return nil, err
	}
	if r.search {
		return searchChart(accounts, r.query), nil
	}
	node, err := chartTree(accounts, r.key)
	if err != nil {
		return nil, err
	}
	if r.key == "" {
		return node.Children, nil
	}
	return node, nil
}
