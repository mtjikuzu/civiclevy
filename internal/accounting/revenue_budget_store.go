package accounting

import (
	"context"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func revenueAccounts(ctx context.Context, tx pgx.Tx) (map[string]bool, error) {
	rows, err := tx.Query(ctx, `SELECT code FROM ledger_account WHERE class='revenue' AND active FOR SHARE`)
	if err != nil {
		return nil, err
	}
	codes := make(map[string]bool)
	var code string
	_, err = pgx.ForEachRow(rows, []any{&code}, func() error {
		codes[code] = true
		return nil
	})
	return codes, err
}

// Lock even an empty fiscal year. The separate SELECT sees the winner after
// waiting, both on submission and on the final vote.
func checkBudgetBase(ctx context.Context, tx pgx.Tx, id int64, b budgetDraft) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "accounting.revenue_budget:"+strconv.Itoa(b.Year)); err != nil {
		return err
	}
	var version int
	var inScope bool
	err := tx.QueryRow(ctx, `SELECT coalesce(b.version,0), prior.office IS NULL OR prior.office = proposal.office
        FROM request proposal
        LEFT JOIN revenue_budget b ON b.fiscal_year=$1 AND b.state='current'
        LEFT JOIN request prior ON prior.id=b.request_id
        WHERE proposal.id=$2`, b.Year, id).Scan(&version, &inScope)
	if err != nil {
		return err
	}
	if !inScope {
		return domain.ErrNotFound
	}
	if version != b.Replaces {
		return domain.NewConflict(domain.ReasonBudgetVersionStale, "/replaces_version", "Base the proposal on the current budget version.")
	}
	return nil
}

func saveBudget(ctx context.Context, tx pgx.Tx, id int64, b budgetDraft, amounts []int64) error {
	var batch pgx.Batch
	if b.Replaces != 0 {
		batch.Queue(`UPDATE revenue_budget SET state='superseded'
            WHERE fiscal_year=$1 AND version=$2 AND state='current'`, b.Year, b.Replaces)
	}
	batch.Queue(`INSERT INTO revenue_budget(request_id,fiscal_year,version,replaces_version)
        VALUES ($1,$2,$3,NULLIF($4::integer,0))`, id, b.Year, b.Replaces+1, b.Replaces)
	for i, line := range b.Lines {
		batch.Queue(`INSERT INTO revenue_budget_line(budget_id,line_no,month,tax_type,ledger_account,office,amount_minor)
            VALUES ($1,$2,$3,$4,$5,$6,$7)`, id, i+1, line.Month, line.TaxType, line.Account, line.Office, amounts[i])
	}
	return tx.SendBatch(ctx, &batch).Close()
}

type budgetVersion struct {
	budgetDraft
	Reference string             `json:"request_reference"`
	Version   int                `json:"version"`
	State     string             `json:"state"`
	Maker     domain.PrincipalID `json:"maker"`
	Voucher   string             `json:"voucher_number"`
	Approvals []budgetApproval   `json:"approvals"`
}

type budgetApproval struct {
	Actor domain.PrincipalID `json:"actor"`
	Level string             `json:"level"`
}

func readBudget(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, ref string, office auth.Office) (budgetVersion, error) {
	var b budgetVersion
	var id int64
	err := tx.QueryRow(ctx, `SELECT b.request_id,b.fiscal_year,b.version,coalesce(b.replaces_version,0),b.state,
            r.request_reference,r.maker,r.voucher_number
        FROM revenue_budget b JOIN request r ON r.id=b.request_id
        WHERE r.request_reference=$1 AND r.office=$2`, ref, office).
		Scan(&id, &b.Year, &b.Version, &b.Replaces, &b.State, &b.Reference, &b.Maker, &b.Voucher)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, domain.ErrNotFound
	}
	if err != nil {
		return b, err
	}
	rows, err := tx.Query(ctx, `SELECT month,tax_type,ledger_account,office,amount_minor
        FROM revenue_budget_line WHERE budget_id=$1 ORDER BY line_no`, id)
	if err != nil {
		return b, err
	}
	var line budgetLine
	var minor int64
	_, err = pgx.ForEachRow(rows, []any{&line.Month, &line.TaxType, &line.Account, &line.Office, &minor}, func() error {
		amount, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, minor)
		if err != nil {
			return err
		}
		line.Amount = amount.String()
		b.Lines = append(b.Lines, line)
		return nil
	})
	if err != nil {
		return b, err
	}
	votes, err := tx.Query(ctx, `SELECT actor,level FROM request_vote WHERE request_id=$1 AND decision='approve'
        AND id > coalesce((SELECT max(id) FROM request_vote WHERE request_id=$1 AND decision='send_back'),0)
        ORDER BY id`, id)
	if err != nil {
		return b, err
	}
	b.Approvals, err = pgx.CollectRows(votes, pgx.RowToStructByPos[budgetApproval])
	return b, err
}
