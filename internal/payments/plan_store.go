package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	planTable           = "payments.plan"
	planCoverTable      = "payments.plan_cover"
	planInstalmentTable = "payments.plan_instalment"
	planColumns         = `reference, account_reference, registration_reference, taxpayer_reference, tax_type,
		currency, fractional_digits, track, term_months, method, arrears_minor, down_payment_minor,
		not_yet_due_minor, accepted_terms, terms_sha256, state, maker, approved_by_system,
		decided_by, rejection_reason, refusal_reason, instalment_liability_references, approval_id,
		pack_version, revision, created_at, updated_at, acceptance_evidence_sha256,
		accelerated_amount_minor`
	planCoverColumns = `plan_reference, ordinal, liability_reference, due_date::text,
		amount_minor, down_payment_minor, open_by_component`
	planInstalmentColumns  = `plan_reference, number, due_date::text, capital_minor, interest_minor`
	planCoverInsertColumns = `plan_reference, ordinal, liability_reference, due_date,
		amount_minor, down_payment_minor, open_by_component`
	planInstalmentInsertColumns = `plan_reference, number, due_date, capital_minor, interest_minor`
)

type storedPlan struct {
	Reference                     string
	AccountReference              string
	RegistrationReference         string
	TaxpayerReference             string
	TaxType                       string
	Currency                      string
	FractionalDigits              int
	Track                         string
	TermMonths                    int
	Method                        string
	ArrearsMinor                  int64
	DownPaymentMinor              int64
	NotYetDueMinor                int64
	AcceptedTerms                 bool
	AcceptanceEvidenceSHA256      string
	TermsSHA256                   string
	State                         string
	Maker                         domain.PrincipalID
	ApprovedBySystem              bool
	DecidedBy                     domain.PrincipalID
	RejectionReason               string
	RefusalReason                 string
	InstalmentLiabilityReferences []string
	ApprovalID                    int64
	PackVersion                   string
	Revision                      int
	CreatedAt                     time.Time
	UpdatedAt                     time.Time
	AcceleratedAmountMinor        *int64
}

type storedPlanCover struct {
	PlanReference      string
	Ordinal            int
	LiabilityReference string
	DueDate            string
	AmountMinor        int64
	DownPaymentMinor   int64
	OpenByComponent    []byte
}

type storedPlanInstalment struct {
	PlanReference string
	Number        int
	DueDate       string
	CapitalMinor  int64
	InterestMinor int64
}

func scanPlan(scanner rowScanner) (storedPlan, error) {
	var row storedPlan
	var refusal *string
	err := scanner.Scan(
		&row.Reference, &row.AccountReference, &row.RegistrationReference,
		&row.TaxpayerReference, &row.TaxType, &row.Currency, &row.FractionalDigits,
		&row.Track, &row.TermMonths, &row.Method, &row.ArrearsMinor,
		&row.DownPaymentMinor, &row.NotYetDueMinor, &row.AcceptedTerms,
		&row.TermsSHA256, &row.State, &row.Maker, &row.ApprovedBySystem,
		&row.DecidedBy, &row.RejectionReason, &refusal, &row.InstalmentLiabilityReferences,
		&row.ApprovalID, &row.PackVersion, &row.Revision, &row.CreatedAt, &row.UpdatedAt,
		&row.AcceptanceEvidenceSHA256, &row.AcceleratedAmountMinor,
	)
	if err != nil {
		return row, err
	}
	if refusal != nil {
		row.RefusalReason = *refusal
	}
	if row.InstalmentLiabilityReferences == nil {
		row.InstalmentLiabilityReferences = []string{}
	}
	return row, nil
}

func nullablePlanText(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func planReferencesValue(references []string) []string {
	if references == nil {
		return []string{}
	}
	return references
}

func insertPlan(ctx context.Context, tx pgx.Tx, row storedPlan) error {
	_, err := tx.Exec(ctx, `INSERT INTO `+planTable+` (`+planColumns+`)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,$29)`,
		row.Reference, row.AccountReference, row.RegistrationReference,
		row.TaxpayerReference, row.TaxType, row.Currency, row.FractionalDigits,
		row.Track, row.TermMonths, row.Method, row.ArrearsMinor,
		row.DownPaymentMinor, row.NotYetDueMinor, row.AcceptedTerms,
		row.TermsSHA256, row.State, row.Maker, row.ApprovedBySystem,
		row.DecidedBy, row.RejectionReason, nullablePlanText(row.RefusalReason),
		planReferencesValue(row.InstalmentLiabilityReferences), row.ApprovalID, row.PackVersion,
		row.Revision, row.CreatedAt, row.UpdatedAt, row.AcceptanceEvidenceSHA256,
		row.AcceleratedAmountMinor)
	if err != nil {
		return fmt.Errorf("insert plan %s: %w", row.Reference, err)
	}
	return nil
}

func updatePlanRow(ctx context.Context, tx pgx.Tx, row storedPlan, previousRevision int) error {
	tag, err := tx.Exec(ctx, `UPDATE `+planTable+`
		SET state = $2, approved_by_system = $3, decided_by = $4, rejection_reason = $5,
		    refusal_reason = $6, instalment_liability_references = $7, approval_id = $8,
		    revision = $9, updated_at = $10, accelerated_amount_minor = $11
		WHERE reference = $1 AND revision = $12`,
		row.Reference, row.State, row.ApprovedBySystem, row.DecidedBy,
		row.RejectionReason, nullablePlanText(row.RefusalReason),
		planReferencesValue(row.InstalmentLiabilityReferences), row.ApprovalID,
		row.Revision, row.UpdatedAt, row.AcceleratedAmountMinor, previousRevision)
	if err != nil {
		return fmt.Errorf("update plan %s: %w", row.Reference, err)
	}
	if tag.RowsAffected() != 1 {
		return planRevisionConflict()
	}
	return nil
}

func loadPlanByReference(ctx context.Context, db store.DBTX, reference string) (storedPlan, bool, error) {
	row, err := scanPlan(db.QueryRow(ctx,
		`SELECT `+planColumns+` FROM `+planTable+` WHERE reference = $1`, reference))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return storedPlan{}, false, nil
		}
		return storedPlan{}, false, err
	}
	return row, true, nil
}

func listPlansByTaxpayer(ctx context.Context, db store.DBTX, taxpayer string) ([]storedPlan, error) {
	rows, err := db.Query(ctx, `SELECT `+planColumns+` FROM `+planTable+`
		WHERE taxpayer_reference = $1 ORDER BY created_at, reference`, taxpayer)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedPlan, error) {
		return scanPlan(row)
	})
}

func loadPlanRecord(ctx context.Context, db store.DBTX, row storedPlan) (planRecord, error) {
	covers, err := loadPlanCovers(ctx, db, row.Reference)
	if err != nil {
		return planRecord{}, err
	}
	instalments, err := loadPlanInstalments(ctx, db, row.Reference)
	if err != nil {
		return planRecord{}, err
	}
	return planRecord{row: row, covers: covers, instalments: instalments}, nil
}

func lockPlanByReference(ctx context.Context, tx pgx.Tx, reference string) (storedPlan, bool, error) {
	row, err := scanPlan(tx.QueryRow(ctx,
		`SELECT `+planColumns+` FROM `+planTable+` WHERE reference = $1 FOR UPDATE`, reference))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return storedPlan{}, false, nil
		}
		return storedPlan{}, false, err
	}
	return row, true, nil
}

func insertPlanCovers(ctx context.Context, tx pgx.Tx, covers []storedPlanCover) error {
	for _, cover := range covers {
		_, err := tx.Exec(ctx, `INSERT INTO `+planCoverTable+` (`+planCoverInsertColumns+`)
			VALUES ($1,$2,$3,$4::date,$5,$6,$7::jsonb)`,
			cover.PlanReference, cover.Ordinal, cover.LiabilityReference,
			cover.DueDate, cover.AmountMinor, cover.DownPaymentMinor,
			string(cover.OpenByComponent))
		if err != nil {
			return fmt.Errorf("insert plan cover %s/%d: %w", cover.PlanReference, cover.Ordinal, err)
		}
	}
	return nil
}

func insertPlanInstalments(ctx context.Context, tx pgx.Tx, instalments []storedPlanInstalment) error {
	for _, item := range instalments {
		_, err := tx.Exec(ctx, `INSERT INTO `+planInstalmentTable+` (`+planInstalmentInsertColumns+`)
			VALUES ($1,$2,$3::date,$4,$5)`,
			item.PlanReference, item.Number, item.DueDate, item.CapitalMinor, item.InterestMinor)
		if err != nil {
			return fmt.Errorf("insert plan instalment %s/%d: %w", item.PlanReference, item.Number, err)
		}
	}
	return nil
}

func loadPlanCovers(ctx context.Context, db store.DBTX, reference string) ([]storedPlanCover, error) {
	rows, err := db.Query(ctx, `SELECT `+planCoverColumns+` FROM `+planCoverTable+`
		WHERE plan_reference = $1 ORDER BY ordinal`, reference)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedPlanCover, error) {
		var item storedPlanCover
		err := row.Scan(&item.PlanReference, &item.Ordinal, &item.LiabilityReference,
			&item.DueDate, &item.AmountMinor, &item.DownPaymentMinor, &item.OpenByComponent)
		return item, err
	})
}

func loadPlanInstalments(ctx context.Context, db store.DBTX,
	reference string,
) ([]storedPlanInstalment, error) {
	rows, err := db.Query(ctx, `SELECT `+planInstalmentColumns+` FROM `+planInstalmentTable+`
		WHERE plan_reference = $1 ORDER BY number`, reference)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedPlanInstalment, error) {
		var item storedPlanInstalment
		err := row.Scan(&item.PlanReference, &item.Number, &item.DueDate,
			&item.CapitalMinor, &item.InterestMinor)
		return item, err
	})
}

func planCoversView(row storedPlan, covers []storedPlanCover) ([]PlanCover, error) {
	out := make([]PlanCover, 0, len(covers))
	for _, cover := range covers {
		amount, err := domain.NewMoney(row.Currency, row.FractionalDigits, cover.AmountMinor)
		if err != nil {
			return nil, err
		}
		down, err := domain.NewMoney(row.Currency, row.FractionalDigits, cover.DownPaymentMinor)
		if err != nil {
			return nil, err
		}
		var open map[string]string
		if err := json.Unmarshal(cover.OpenByComponent, &open); err != nil {
			return nil, fmt.Errorf("decode plan cover components %s: %w", row.Reference, err)
		}
		if open == nil {
			open = map[string]string{}
		}
		out = append(out, PlanCover{
			LiabilityReference: cover.LiabilityReference, DueDate: cover.DueDate,
			Amount: amount.String(), DownPayment: down.String(), OpenByComponent: open,
		})
	}
	return out, nil
}

func planInstalmentsView(row storedPlan,
	instalments []storedPlanInstalment,
) ([]PlanInstalment, error) {
	out := make([]PlanInstalment, 0, len(instalments))
	for _, item := range instalments {
		capital, err := domain.NewMoney(row.Currency, row.FractionalDigits, item.CapitalMinor)
		if err != nil {
			return nil, err
		}
		interest, err := domain.NewMoney(row.Currency, row.FractionalDigits, item.InterestMinor)
		if err != nil {
			return nil, err
		}
		out = append(out, PlanInstalment{
			Number: item.Number, DueDate: item.DueDate,
			Capital: capital.String(), Interest: interest.String(),
		})
	}
	return out, nil
}

func planView(row storedPlan, covers []storedPlanCover,
	instalments []storedPlanInstalment,
) (Plan, error) {
	arrears, err := domain.NewMoney(row.Currency, row.FractionalDigits, row.ArrearsMinor)
	if err != nil {
		return Plan{}, err
	}
	down, err := domain.NewMoney(row.Currency, row.FractionalDigits, row.DownPaymentMinor)
	if err != nil {
		return Plan{}, err
	}
	notYetDue, err := domain.NewMoney(row.Currency, row.FractionalDigits, row.NotYetDueMinor)
	if err != nil {
		return Plan{}, err
	}
	accelerated := ""
	if row.AcceleratedAmountMinor != nil {
		acceleratedMoney, moneyErr := domain.NewMoney(row.Currency, row.FractionalDigits, *row.AcceleratedAmountMinor)
		if moneyErr != nil {
			return Plan{}, moneyErr
		}
		accelerated = acceleratedMoney.String()
	}
	coverViews, err := planCoversView(row, covers)
	if err != nil {
		return Plan{}, err
	}
	scheduleViews, err := planInstalmentsView(row, instalments)
	if err != nil {
		return Plan{}, err
	}
	return Plan{
		Reference: row.Reference, AccountReference: row.AccountReference,
		RegistrationReference: row.RegistrationReference,
		TaxpayerReference:     row.TaxpayerReference, TaxType: row.TaxType,
		Currency: row.Currency, Track: row.Track, Instalments: row.TermMonths,
		Method: row.Method, Arrears: arrears.String(), DownPayment: down.String(),
		NotYetDue: notYetDue.String(), AcceptedTerms: row.AcceptedTerms,
		AcceptanceEvidenceSHA256: row.AcceptanceEvidenceSHA256,
		TermsSHA256:              row.TermsSHA256, State: row.State, Maker: row.Maker,
		ApprovedBySystem: row.ApprovedBySystem, DecidedBy: row.DecidedBy,
		RejectionReason: row.RejectionReason, RefusalReason: row.RefusalReason,
		AcceleratedAmount:  accelerated,
		CoveredLiabilities: coverViews, Schedule: scheduleViews,
		InstalmentLiabilityReferences: append([]string(nil), row.InstalmentLiabilityReferences...),
		Revision:                      row.Revision, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}, nil
}
