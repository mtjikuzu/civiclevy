package accounting

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

type paymentAccount struct {
	id      int64
	taxType string
}

// Use an explicit account first. A liability alone also identifies its owner,
// but never overrides an explicit registration. Neither status gates receipt.
func receiptAccount(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, target *PaymentTarget) (paymentAccount, error) {
	var account paymentAccount
	if target == nil {
		return account, nil
	}
	if target.RegistrationReference == "" {
		err := tx.QueryRow(ctx, `SELECT a.id, a.tax_type FROM taxpayer_account a
			JOIN liability l ON l.account_id=a.id WHERE l.liability_reference=$1 AND a.currency=$2`,
			target.LiabilityReference, pack.Currency).Scan(&account.id, &account.taxType)
		if errors.Is(err, pgx.ErrNoRows) {
			return account, nil
		}
		return account, err
	}
	account.taxType = target.TaxType
	err := tx.QueryRow(ctx, `SELECT id FROM taxpayer_account
		WHERE registration_reference=$1 AND tax_type=$2 AND currency=$3`,
		target.RegistrationReference, target.TaxType, pack.Currency).Scan(&account.id)
	if !errors.Is(err, pgx.ErrNoRows) {
		return account, err
	}
	// A registration can be known before its activation message opens the account.
	var taxpayer string
	err = tx.QueryRow(ctx, `SELECT taxpayer_reference FROM registration_view
		WHERE registration_reference=$1 AND tax_type=$2`, target.RegistrationReference, target.TaxType).Scan(&taxpayer)
	if errors.Is(err, pgx.ErrNoRows) {
		return account, nil
	}
	if err != nil {
		return account, err
	}
	key := AccountKey{Registration: target.RegistrationReference, TaxType: target.TaxType, Currency: pack.Currency}
	opened, err := FindOrOpenAccount(ctx, tx, pack, key, taxpayer)
	account.id = opened.ID
	return account, err
}

func (r PaymentCleared) isAdvance() bool {
	return r.Target != nil && r.Target.Purpose == paymentcontract.PurposeAdvance
}

func (r PaymentCleared) grantCredit(ctx context.Context, tx pgx.Tx, accountID int64) (int64, error) {
	origin, start, end, earmark := "payment", "", "", ""
	if r.isAdvance() {
		origin, start, end = "advance", r.Target.PeriodStart, r.Target.PeriodEnd
		earmark = periodEarmark(start, end)
	}
	var id int64
	err := tx.QueryRow(ctx, `INSERT INTO credit
		(account_id,origin,origin_reference,effective_on,period_start,period_end,earmark)
		VALUES ($1,$2,$3,$4::text::date,NULLIF($5,'')::text::date,NULLIF($6,'')::text::date,NULLIF($7,''))
		RETURNING id`, accountID, origin, r.PaymentReference, r.ValueDate, start, end, earmark).Scan(&id)
	return id, err
}

func periodEarmark(start, end string) string {
	return "period:" + start + "/" + end
}

func (r PaymentCleared) insertReceipt(ctx context.Context, tx pgx.Tx, entryID, creditID int64, v receiptValue, earmarkResult string) (string, error) {
	var ref string
	var t PaymentTarget
	if r.Target != nil {
		t = *r.Target
	}
	err := tx.QueryRow(ctx, `INSERT INTO receipt
		(source,payment_reference,entry_id,credit_id,amount_minor,value_on,channel,bank_account,
		 purpose,registration_reference,tax_type,liability_reference,plan_reference,
		 period_start,period_end,earmark_result,state,
		 original_currency,original_amount,fx_rate,settled_minor,payer_text)
		VALUES ($1,$2,$3,NULLIF($4::bigint,0),$5,$6::text::date,$7,$8,NULLIF($9,''),NULLIF($10,''),NULLIF($11,''),
		        NULLIF($12,''),NULLIF($13,''),NULLIF($14,'')::date,NULLIF($15,'')::date,NULLIF($16,''),$17,
		        NULLIF($18,''),NULLIF($19,''),NULLIF($20,''),NULLIF($21::bigint,0),NULLIF($22,''))
		RETURNING receipt_reference`,
		paymentcontract.Source, r.PaymentReference, entryID, creditID, v.amount.MinorUnits(), r.ValueDate, r.Channel, r.BankAccount,
		t.Purpose, t.RegistrationReference, t.TaxType, t.LiabilityReference, t.PlanReference,
		t.PeriodStart, t.PeriodEnd, earmarkResult, v.state(),
		v.originalCurrency, v.originalAmount, v.rate, v.settled.MinorUnits(), r.PayerText).Scan(&ref)
	return ref, err
}
