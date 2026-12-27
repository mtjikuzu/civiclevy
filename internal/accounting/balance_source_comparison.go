package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting/calc"
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

const (
	// BalanceSourcesAgree marks a pushed snapshot equal to the ledger answer.
	BalanceSourcesAgree = "agree"
	// BalanceSourcesDiffer marks a pushed snapshot that disagrees with the ledger.
	BalanceSourcesDiffer = "differ"

	balanceKindNone = "none"
)

// BalanceSourceComparisonsPath compares the registry's pushed balance
// snapshots with the ledger's answer at the same cutoff.
const BalanceSourceComparisonsPath = "/api/v1/balance-source-comparisons"

// PushedSnapshot is the registry's latest dated balance snapshot for one
// registration, tax type and currency, in integer minor units.
type PushedSnapshot struct {
	Registration      string
	TaxType           string
	Currency          string
	Cutoff            time.Time
	SourceRevision    string
	DebitMinor        int64
	CreditMinor       int64
	ReservedMinor     int64
	NotYetDueMinor    int64
	ActivePlan        string
	Unpaid            bool
	PaymentNoticeDate string
	ReceivedAt        time.Time
}

// SnapshotArchive supplies the registry's latest pushed balance snapshots.
type SnapshotArchive interface {
	LatestPushedSnapshots(ctx context.Context) ([]PushedSnapshot, error)
}

// PushedBalance is one archived snapshot with derived totals at the pack scale.
type PushedBalance struct {
	Registration      string    `json:"registration_reference"`
	TaxType           string    `json:"tax_type"`
	Currency          string    `json:"currency"`
	Cutoff            time.Time `json:"cutoff"`
	SourceRevision    string    `json:"source_revision"`
	Debit             string    `json:"debit"`
	Credit            string    `json:"credit"`
	ReservedCredit    string    `json:"reserved_credit"`
	AvailableCredit   string    `json:"available_credit"`
	ActivePlan        string    `json:"active_plan,omitempty"`
	Amount            string    `json:"amount"`
	Kind              string    `json:"kind"`
	Unpaid            bool      `json:"unpaid"`
	PaymentNoticeDate string    `json:"payment_notice_date,omitempty"`
	NotYetDue         string    `json:"not_yet_due"`
	ReceivedAt        time.Time `json:"received_at"`
}

// BalanceSourceComparison places one pushed snapshot and the ledger's answer
// at the same cutoff side by side.
type BalanceSourceComparison struct {
	Registration string           `json:"registration_reference"`
	TaxType      string           `json:"tax_type"`
	Currency     string           `json:"currency"`
	Cutoff       time.Time        `json:"cutoff"`
	Result       string           `json:"result"`
	Pushed       PushedBalance    `json:"pushed"`
	Ledger       *BalanceSnapshot `json:"ledger,omitempty"`
	LedgerReason string           `json:"ledger_reason,omitempty"`
}

// BalanceSourceComparator compares each archived registry snapshot with the
// ledger balance query at the same cutoff.
type BalanceSourceComparator struct {
	Ledger  BalanceQuery
	Archive SnapshotArchive
}

// Compare lists every pushed snapshot beside the ledger's answer. A pair
// agrees only when amounts, the not yet due figure, active plan, unpaid flag and
// notice date match.
func (c BalanceSourceComparator) Compare(ctx context.Context) ([]BalanceSourceComparison, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.Ledger.Store == nil || c.Ledger.Pack == nil || c.Archive == nil {
		return nil, ErrBalanceUnavailable
	}
	snapshots, err := c.Archive.LatestPushedSnapshots(ctx)
	if err != nil {
		return nil, err
	}
	rows := make([]BalanceSourceComparison, 0, len(snapshots))
	for _, snapshot := range snapshots {
		row, err := c.compare(ctx, snapshot)
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func (c BalanceSourceComparator) compare(ctx context.Context, snapshot PushedSnapshot) (BalanceSourceComparison, error) {
	pushed, err := c.pushed(snapshot)
	if err != nil {
		return BalanceSourceComparison{}, err
	}
	row := BalanceSourceComparison{
		Registration: snapshot.Registration,
		TaxType:      snapshot.TaxType,
		Currency:     snapshot.Currency,
		Cutoff:       snapshot.Cutoff.UTC(),
		Result:       BalanceSourcesDiffer,
		Pushed:       pushed,
	}
	key := AccountKey{Registration: snapshot.Registration, TaxType: snapshot.TaxType, Currency: snapshot.Currency}
	ledger, err := c.Ledger.Balance(ctx, key, snapshot.Cutoff)
	switch {
	case err == nil:
		row.Ledger = &ledger
		if pushed.matches(ledger) {
			row.Result = BalanceSourcesAgree
		}
	case errors.Is(err, ErrBalanceIncomplete):
		row.LedgerReason = string(ErrBalanceIncomplete.Code())
	default:
		row.LedgerReason = ErrBalanceUnavailable.Error()
	}
	return row, nil
}

func (c BalanceSourceComparator) pushed(snapshot PushedSnapshot) (PushedBalance, error) {
	net := snapshot.DebitMinor - snapshot.CreditMinor
	kind := balanceKindNone
	switch {
	case net > 0:
		kind = calc.Debit
	case net < 0:
		kind = calc.Credit
	}
	funds := creditBalance(snapshot.DebitMinor, snapshot.CreditMinor, snapshot.ReservedMinor)
	abs := net
	if abs < 0 {
		abs = -abs
	}
	out := PushedBalance{
		Registration:      snapshot.Registration,
		TaxType:           snapshot.TaxType,
		Currency:          snapshot.Currency,
		Cutoff:            snapshot.Cutoff.UTC(),
		SourceRevision:    snapshot.SourceRevision,
		ActivePlan:        snapshot.ActivePlan,
		Kind:              kind,
		Unpaid:            snapshot.Unpaid,
		PaymentNoticeDate: snapshot.PaymentNoticeDate,
		ReceivedAt:        snapshot.ReceivedAt.UTC(),
	}
	err := formatLedgerAmounts(c.Ledger.Pack,
		ledgerAmount{snapshot.DebitMinor, &out.Debit},
		ledgerAmount{snapshot.CreditMinor, &out.Credit},
		ledgerAmount{snapshot.ReservedMinor, &out.ReservedCredit},
		ledgerAmount{funds.AvailableMinor, &out.AvailableCredit},
		ledgerAmount{abs, &out.Amount}, ledgerAmount{snapshot.NotYetDueMinor, &out.NotYetDue})
	return out, err
}

func (p PushedBalance) matches(ledger BalanceSnapshot) bool {
	return p.Debit == ledger.Debit && p.Credit == ledger.Credit &&
		p.ReservedCredit == ledger.ReservedCredit && p.AvailableCredit == ledger.AvailableCredit &&
		p.Amount == ledger.Amount && p.Kind == ledger.Kind &&
		p.ActivePlan == ledger.ActivePlan && p.Unpaid == ledger.Unpaid &&
		p.PaymentNoticeDate == ledger.PaymentNoticeDate && p.NotYetDue == ledger.NotYetDue
}

// NewBalanceSourceComparisonHandler serves the comparison of pushed registry
// snapshots with the ledger balance query.
func NewBalanceSourceComparisonHandler(st *Store, pack *countrypack.Pack, archive SnapshotArchive) http.Handler {
	comparator := BalanceSourceComparator{
		Ledger:  BalanceQuery{Store: st, Pack: pack},
		Archive: archive,
	}
	mux := httproute.NewMux()
	mux.Handle(BalanceSourceComparisonsPath, comparator.serve, httproute.GET(httproute.Access{
		Roles:             pack.Permissions[readAccount],
		Ownership:         noRouteScope,
		Office:            noRouteScope,
		RequiresPrincipal: true,
		Description:       "Officers with read_account permission may compare the registry's pushed balance snapshots with the ledger; no office or ownership match runs in the handler.",
	}))
	return mux
}

func (c BalanceSourceComparator) serve(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed, Instance: api.RequestID(ctx)})
		return
	}
	actor, _ := auth.PrincipalFrom(ctx)
	if actor.ID == "" || !hasAccountRole(actor, c.Ledger.Pack.Permissions[readAccount]) {
		api.WriteErrorProblem(w, r, domain.NewForbidden(domain.ReasonRoleMissing, "/roles", "caller lacks an accounting read role"))
		return
	}
	comparisons, err := c.Compare(ctx)
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(comparisons)
}
