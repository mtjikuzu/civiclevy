package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// UnmatchedBankLinesPath lists unmatched credits held in suspense with clues.
const UnmatchedBankLinesPath = "/api/v1/unmatched-bank-lines"

const (
	unmatchedBankLinesReadPermission = permissionReadAccount
	unmatchedBankLinesPayPermission  = PermissionManagePayments
	unmatchedBankLinesOfficeScope    = "assigned"
	unmatchedBankLinesLimit          = 100
	unmatchedBankLinesGuardDetail    = "A ledger or payments officer with an assigned office reads the unmatched bank line queue."
)

// UnmatchedBankLine is one unmatched bank credit awaiting a suspense clearance.
type UnmatchedBankLine struct {
	BankAccount       string               `json:"bank_account"`
	LedgerLineID      int64                `json:"ledger_line_id"`
	EntryReference    string               `json:"entry_reference"`
	ValueOn           string               `json:"value_on"`
	Amount            string               `json:"amount"`
	Currency          string               `json:"currency"`
	Reason            string               `json:"reason"`
	PaymentReference  string               `json:"payment_reference"`
	SuspenseReference string               `json:"suspense_reference"`
	ReferenceText     string               `json:"reference_text"`
	CreditorReference string               `json:"creditor_reference"`
	Suggestions       []BankLineSuggestion `json:"suggestions"`
}

type unmatchedBankLineRow struct {
	bankAccount       string
	ledgerLineID      int64
	entryReference    string
	valueOn           string
	amountMinor       int64
	reason            string
	paymentReference  string
	suspenseReference string
	referenceText     string
	creditorReference string
}

type unmatchedBankLines struct {
	db       *Store
	pack     *countrypack.Pack
	clock    clock.Clock
	registry RegistryFacts
}

type orderFactsCache struct {
	registry RegistryFacts
	facts    map[string]RegistrationFacts
}

func (c *orderFactsCache) get(ctx context.Context, registration string) (RegistrationFacts, error) {
	if registration == "" {
		return RegistrationFacts{}, nil
	}
	if facts, ok := c.facts[registration]; ok {
		return facts, nil
	}
	facts, err := c.registry.Registration(ctx, registration)
	if errors.Is(err, domain.ErrNotFound) {
		return RegistrationFacts{}, nil
	}
	if err != nil {
		return RegistrationFacts{}, err
	}
	if c.facts == nil {
		c.facts = make(map[string]RegistrationFacts)
	}
	c.facts[registration] = facts
	return facts, nil
}

func unmatchedBankLinesAccess(pack *countrypack.Pack) httproute.Access {
	roles := []string(nil)
	if pack != nil {
		roles = append(roles, pack.Permissions[unmatchedBankLinesReadPermission]...)
		roles = append(roles, pack.Permissions[unmatchedBankLinesPayPermission]...)
	}
	return httproute.Access{
		Roles: roles, Ownership: accessNone, Office: unmatchedBankLinesOfficeScope,
		RequiresPrincipal: true,
		Description:       unmatchedBankLinesGuardDetail,
	}
}

// NewUnmatchedBankLinesHandler exposes the read-only queue of unmatched bank
// lines with their likely orders and taxpayers.
func NewUnmatchedBankLinesHandler(db *Store, pack *countrypack.Pack, c clock.Clock,
	registry RegistryFacts,
) http.Handler {
	s := &unmatchedBankLines{db: db, pack: pack, clock: c, registry: registry}
	access := unmatchedBankLinesAccess(pack)
	mux := httproute.NewMux()
	mux.Handle(UnmatchedBankLinesPath, s.serve(access), httproute.GET(access))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func (s *unmatchedBankLines) available() bool {
	return s != nil && s.db != nil && s.pack != nil && s.clock != nil && s.registry != nil
}

func (s *unmatchedBankLines) serve(access httproute.Access) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		actor, _ := auth.PrincipalFrom(r.Context())
		switch {
		case r.Method != http.MethodGet:
			w.Header().Set("Allow", http.MethodGet)
			api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		case actor.ID == "":
			api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		case !s.available():
			api.WriteErrorProblem(w, r, domain.ErrUnavailable)
		case !hasAnyRole(actor, access.Roles):
			api.WriteErrorProblem(w, r, domain.NewForbidden(domain.ReasonRoleMissing,
				"/roles", unmatchedBankLinesGuardDetail))
		case actor.Office == "" || !actor.OfficeScoped(actor.Office):
			api.WriteErrorProblem(w, r, domain.NewForbidden(domain.ReasonOfficeScope,
				"/office", "an assigned office is required"))
		default:
			s.write(w, r, actor)
		}
	}
}

func (s *unmatchedBankLines) write(w http.ResponseWriter, r *http.Request, actor auth.Principal) {
	lines, err := s.list(r.Context(), actor)
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(lines)
}

func (s *unmatchedBankLines) list(ctx context.Context, actor auth.Principal) ([]UnmatchedBankLine, error) {
	var rows []unmatchedBankLineRow
	var orders []bankOrderCandidate
	err := s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if rows, err = loadUnmatchedBankLineRows(ctx, tx); err != nil || len(rows) == 0 {
			return err
		}
		orders, err = loadBankOrderCandidates(ctx, tx)
		return err
	})
	if err != nil {
		return nil, err
	}
	out := make([]UnmatchedBankLine, 0, len(rows))
	facts := orderFactsCache{registry: s.registry}
	for _, row := range rows {
		line, visible, err := s.buildLine(ctx, row, orders, &facts, actor)
		if err != nil {
			return nil, err
		}
		if visible {
			out = append(out, line)
		}
	}
	return out, nil
}

func (s *unmatchedBankLines) buildLine(ctx context.Context, row unmatchedBankLineRow,
	orders []bankOrderCandidate, facts *orderFactsCache, actor auth.Principal,
) (UnmatchedBankLine, bool, error) {
	money, err := domain.NewMoney(s.pack.Currency, s.pack.FractionalDigits, row.amountMinor)
	if err != nil {
		return UnmatchedBankLine{}, false, err
	}
	suggestions, offices, err := s.suggestionsFor(ctx, row, orders, facts)
	if err != nil {
		return UnmatchedBankLine{}, false, err
	}
	if !officeVisible(offices, actor) {
		return UnmatchedBankLine{}, false, nil
	}
	return UnmatchedBankLine{
		BankAccount: row.bankAccount, LedgerLineID: row.ledgerLineID,
		EntryReference: row.entryReference, ValueOn: row.valueOn, Amount: money.String(),
		Currency: s.pack.Currency, Reason: row.reason, PaymentReference: row.paymentReference,
		SuspenseReference: row.suspenseReference, ReferenceText: row.referenceText,
		CreditorReference: row.creditorReference, Suggestions: suggestions,
	}, true, nil
}

func officeVisible(offices map[string]bool, actor auth.Principal) bool {
	if len(offices) == 0 {
		return true
	}
	for office := range offices {
		if office != "" && actor.InOffice(auth.Office(office)) &&
			actor.OfficeScoped(auth.Office(office)) {
			return true
		}
	}
	return false
}

func bankLineRemittanceText(row unmatchedBankLineRow) string {
	if strings.TrimSpace(row.creditorReference) != "" {
		return row.creditorReference
	}
	return row.referenceText
}

func (s *unmatchedBankLines) suggestionsFor(ctx context.Context, row unmatchedBankLineRow,
	orders []bankOrderCandidate, facts *orderFactsCache,
) ([]BankLineSuggestion, map[string]bool, error) {
	text := bankLineRemittanceText(row)
	out := make([]BankLineSuggestion, 0)
	offices := make(map[string]bool)
	seen := make(map[string]bool)
	for _, match := range rankReferenceOrders(text, orders) {
		suggestion, office, err := s.orderSuggestion(ctx, match.order,
			suggestionBasisReference, facts)
		if err != nil {
			return nil, nil, err
		}
		out, offices, seen = addOrderSuggestion(out, offices, seen, suggestion, office)
	}
	taxpayerSuggestions, taxpayerOffices, err := s.taxpayerSuggestions(ctx, text)
	if err != nil {
		return nil, nil, err
	}
	out = append(out, taxpayerSuggestions...)
	for office := range taxpayerOffices {
		offices[office] = true
	}
	for _, order := range openSameAmountOrders(orders, row.amountMinor, seen) {
		suggestion, office, err := s.orderSuggestion(ctx, order,
			suggestionBasisSameAmount, facts)
		if err != nil {
			return nil, nil, err
		}
		out, offices, seen = addOrderSuggestion(out, offices, seen, suggestion, office)
	}
	return out, offices, nil
}

func addOrderSuggestion(out []BankLineSuggestion, offices, seen map[string]bool,
	suggestion BankLineSuggestion, office string,
) ([]BankLineSuggestion, map[string]bool, map[string]bool) {
	out = append(out, suggestion)
	seen[suggestion.Reference] = true
	if office != "" {
		offices[office] = true
	}
	return out, offices, seen
}

func (s *unmatchedBankLines) orderSuggestion(ctx context.Context, order bankOrderCandidate,
	basis string, facts *orderFactsCache,
) (BankLineSuggestion, string, error) {
	money, err := domain.NewMoney(order.Currency, s.pack.FractionalDigits, order.AmountMinor)
	if err != nil {
		return BankLineSuggestion{}, "", err
	}
	registration, err := facts.get(ctx, order.RegistrationReference)
	if err != nil {
		return BankLineSuggestion{}, "", err
	}
	return BankLineSuggestion{
		Kind: suggestionKindOrder, Basis: basis, Reference: order.Reference,
		TaxpayerReference:     registration.TaxpayerReference,
		RegistrationReference: order.RegistrationReference,
		AccountReference:      order.AccountReference,
		Amount:                money.String(), State: order.State,
	}, registration.Office, nil
}

func (s *unmatchedBankLines) taxpayerSuggestions(ctx context.Context, text string,
) ([]BankLineSuggestion, map[string]bool, error) {
	lookup, ok := s.registry.(TaxpayerNumberFacts)
	if !ok || normalizeBankText(text) == "" {
		return nil, nil, nil
	}
	matches, err := lookup.TaxpayersByNumber(ctx, text)
	if err != nil {
		return nil, nil, err
	}
	out := make([]BankLineSuggestion, 0, len(matches))
	offices := make(map[string]bool)
	for _, match := range sortTaxpayerMatches(matches) {
		if match.TaxpayerReference == "" {
			continue
		}
		out = append(out, BankLineSuggestion{
			Kind: suggestionKindTaxpayer, Basis: suggestionBasisTaxpayerNumber,
			Reference: match.TaxpayerReference, TIN: match.TIN,
		})
		if match.Office != "" {
			offices[match.Office] = true
		}
	}
	return out, offices, nil
}

func loadUnmatchedBankLineRows(ctx context.Context, tx pgx.Tx) ([]unmatchedBankLineRow, error) {
	rows, err := tx.Query(ctx, `SELECT b.bank_account, b.ledger_line_id, b.entry_reference,
		to_char(b.value_on, 'YYYY-MM-DD'), b.amount_minor, coalesce(b.reason, ''),
		coalesce(b.payment_reference, ''), coalesce(o.suspense_reference, ''),
		b.reference_text, b.creditor_reference
		FROM payments.bank_line b
		JOIN payments.payment p ON p.reference = b.payment_reference
		JOIN payments.payment_part_outcome o ON o.payment_reference = p.reference
		WHERE b.outcome = 'unmatched' AND p.state = $1
		  AND o.state IN ('pending', 'held')
		ORDER BY b.value_on, b.bank_account, b.ledger_line_id
		LIMIT $2`, PaymentStateCleared, unmatchedBankLinesLimit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (unmatchedBankLineRow, error) {
		var item unmatchedBankLineRow
		err := row.Scan(&item.bankAccount, &item.ledgerLineID, &item.entryReference,
			&item.valueOn, &item.amountMinor, &item.reason, &item.paymentReference,
			&item.suspenseReference, &item.referenceText, &item.creditorReference)
		return item, err
	})
}

func loadBankOrderCandidates(ctx context.Context, tx pgx.Tx) ([]bankOrderCandidate, error) {
	rows, err := tx.Query(ctx, `SELECT reference, kind, state, currency, amount_minor,
		coalesce(registration_reference, ''), coalesce(account_reference, '')
		FROM payments.payment_order ORDER BY reference`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (bankOrderCandidate, error) {
		var item bankOrderCandidate
		err := row.Scan(&item.Reference, &item.Kind, &item.State, &item.Currency,
			&item.AmountMinor, &item.RegistrationReference, &item.AccountReference)
		return item, err
	})
}
