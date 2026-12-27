package accounting

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
)

// CashLineBankReferencePath adds a late bank reference to one cash line.
const CashLineBankReferencePath = "/api/v1/cash-lines/{line}/bank-reference"

const (
	bankReconciliationKind   = "bank_reconciliation"
	bankReferencePresent     = "bank_reference_present"
	reconciliationLocked     = "reconciliation_locked"
	bankReferenceField       = "/bank_reference"
	cashLineField            = "/line"
	reconcileBankDescription = "Treasury officers with reconcile_bank permission add a late bank reference to a cash line in their assigned office."
)

// BankReferenceRequest carries the bank reference a treasury officer adds to a
// cash line.
type BankReferenceRequest struct {
	BankReference string `json:"bank_reference"`
}

// CashReference is the reference stored separately from the posted cash line.
type CashReference struct {
	LineReference string `json:"line_reference"`
	BankReference string `json:"bank_reference"`
	AddedBy       string `json:"added_by"`
}

type cashReferenceHandler struct {
	store *Store
	pack  *countrypack.Pack
}

func (h cashReferenceHandler) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed, Instance: api.RequestID(r.Context())})
		return
	}
	p, ok := auth.PrincipalFrom(r.Context())
	if !ok || p.ID == "" {
		api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		return
	}
	if h.store == nil {
		api.WriteErrorProblem(w, r, domain.ErrUnavailable)
		return
	}
	idempotency.New(h.store).Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.write(w, r, p)
	})).ServeHTTP(w, r)
}

func (h cashReferenceHandler) write(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if err := authorizeBankReference(p, h.pack); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	var body BankReferenceRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	reference := strings.TrimSpace(body.BankReference)
	if reference == "" {
		api.WriteProblem(w, r, api.Problem{Status: http.StatusUnprocessableEntity, Instance: api.RequestID(r.Context()),
			Errors: []api.FieldError{{Pointer: bankReferenceField, Reason: string(domain.CodeInvalid), Detail: "Supply a non-blank bank reference."}}})
		return
	}
	line, err := strconv.ParseInt(r.PathValue("line"), 10, 64)
	if err != nil || line < 1 {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
		return
	}
	var result CashReference
	err = h.store.WithTx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var addErr error
		result, addErr = addCashReference(ctx, tx, h.pack, p, line, reference)
		return addErr
	})
	writeRequestResult(w, r, result, err)
}

func authorizeBankReference(p auth.Principal, pack *countrypack.Pack) error {
	if p.ID == "" || !hasAccountRole(p, pack.Permissions[reconcileBank]) {
		return domain.NewForbidden(domain.ReasonRoleMissing, "/roles", "A treasury officer role is required.")
	}
	if p.Office == "" || !p.OfficeScoped(p.Office) {
		return domain.ErrNotFound
	}
	return nil
}

func addCashReference(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, p auth.Principal, line int64, reference string) (CashReference, error) {
	var result CashReference
	var ledgerAccount string
	var effective time.Time
	err := tx.QueryRow(ctx, `SELECT l.ledger_account, e.effective_on
		FROM ledger_line l JOIN ledger_entry e ON e.id = l.entry_id
		WHERE l.id = $1`, line).Scan(&ledgerAccount, &effective)
	if errors.Is(err, pgx.ErrNoRows) {
		return result, domain.ErrNotFound
	}
	if err != nil {
		return result, err
	}
	bank, ok := cashBankAccount(pack, ledgerAccount)
	if !ok {
		return result, domain.ErrNotFound
	}
	locked, err := reconciliationCoversDate(ctx, tx, bank, effective.Format(time.DateOnly))
	if err != nil {
		return result, err
	}
	if locked {
		return result, domain.NewConflict(reconciliationLocked, cashLineField, "An approved reconciliation locks references in its range.")
	}
	tag, err := tx.Exec(ctx, `INSERT INTO cash_reference (line_id, bank_reference, added_by)
		VALUES ($1, $2, $3) ON CONFLICT (line_id) DO NOTHING`, line, reference, string(p.ID))
	if err != nil {
		return result, err
	}
	if tag.RowsAffected() == 0 {
		return result, domain.NewConflict(bankReferencePresent, cashLineField, "The cash line already has a bank reference.")
	}
	if err := matchBankAccount(ctx, tx, pack, bank, string(p.ID)); err != nil {
		return result, err
	}
	return CashReference{LineReference: strconv.FormatInt(line, 10), BankReference: reference, AddedBy: string(p.ID)}, nil
}

func cashBankAccount(pack *countrypack.Pack, ledgerAccount string) (string, bool) {
	for _, bank := range pack.Accounting.BankAccounts {
		if bank.ChartAccount == ledgerAccount {
			return bank.Code, true
		}
	}
	return "", false
}

// A reconciliation is approved through the shared request model. Until the
// bank_reconciliation table exists, an approved bank_reconciliation request is
// the recorded approval and its payload names the bank account and date range.
func reconciliationCoversDate(ctx context.Context, tx pgx.Tx, bank, day string) (bool, error) {
	var covered bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(
		SELECT 1 FROM request
		WHERE kind = $1
		  AND state IN ('approved', 'completed')
		  AND payload->>'bank_account' = $2
		  AND payload->>'from_on' <= $3
		  AND payload->>'to_on' >= $3)`, bankReconciliationKind, bank, day).Scan(&covered)
	return covered, err
}
