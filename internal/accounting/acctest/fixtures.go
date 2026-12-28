package acctest

import (
	"context"
	"crypto/sha256"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

// Database opens a template clone for direct journal tests. Pass
// storetest.MigratedURL from the test so the kit stays independent of
// other modules' migrations. Cleanup closes the connection before drop.
func Database(t *testing.T, clone func(*testing.T) string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), clone(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := conn.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return conn
}

// Payload is a fresh, editable JSON object for each call. Tests can omit or
// replace individual fields before sending a message or request.
type Payload map[string]any

// Fixtures shares a taxpayer and registration across related test inputs.
type Fixtures struct {
	Clock        clock.FixedClock
	Pack         *countrypack.Pack
	Taxpayer     string
	Registration string
	vat          countrypack.ReturnType
	adjustment   countrypack.PostingRule
}

// New uses the first monthly VAT period of the Example edition.
func New(t *testing.T) Fixtures {
	t.Helper()
	c := clock.NewFixedClock(time.Date(2026, 2, 16, 12, 0, 0, 0, time.UTC))
	p, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	vat, ok := p.ReturnType("vat_monthly")
	if !ok {
		t.Fatal("missing monthly VAT return type")
	}
	key := countrypack.PostingKey{Kind: "adjustment", TaxType: vat.TaxType}
	rule, err := p.ResolvePostingRule(key, countrypack.StatutoryDay(p, c.Now()))
	if err != nil {
		t.Fatal(err)
	}
	return Fixtures{
		Clock: c, Pack: p, Taxpayer: "TP-000001", Registration: "CLREG-0000000000000001",
		vat: vat, adjustment: rule,
	}
}

const amountField = "amount"

func (f Fixtures) amount(minor int64) string {
	m, err := domain.NewMoney(f.Pack.Currency, f.Pack.FractionalDigits, minor)
	if err != nil {
		panic(err)
	}
	return m.String()
}

// Handoff builds a first posting for the January 2026 return.
func (f Fixtures) Handoff(returnRef string, minor int64) Payload {
	filed := countrypack.StatutoryDay(f.Pack, f.Clock.Now())
	due := fmt.Sprintf("2026-02-%02d", f.vat.DueRule.Day)
	return Payload{
		"schema_id": "LiabilityHandoffRequested", "schema_version": 1,
		"handoff_reference": "HO-" + returnRef, "registration_reference": f.Registration,
		"taxpayer_reference": f.Taxpayer, "tax_type": f.vat.TaxType,
		"return_reference": returnRef, "return_type": f.vat.Code,
		"period_start": "2026-01-01", "period_end": "2026-02-01", "cause": "first_posting",
		"due_date": due, "statutory_due_date": due,
		"filed_at": f.Clock.Now(), "filed_on": filed, "first_filed_on": filed,
		"lateness":           Payload{"days_late": 0, "nil": minor == 0, "deemed": false, "late_filings_in_lookback": 0},
		"refund_verify_hold": false,
		"entries": []Payload{{
			"kind": "post", "business_reference": returnRef + "/v1/post/1", "version_no": 1,
			amountField: f.amount(minor), "currency": f.Pack.Currency,
		}},
	}
}

// ClearedPayment is evidence from the simulated Payments sender.
func (f Fixtures) ClearedPayment(paymentRef string, minor int64) Payload {
	return Payload{
		"schema_id": "PaymentCleared", "schema_version": 1,
		"payment_reference": paymentRef, amountField: f.amount(minor), "currency": f.Pack.Currency,
		"value_date": countrypack.StatutoryDay(f.Pack, f.Clock.Now()),
		"channel":    "bank_transfer", "bank_account": "collections",
		"target": Payload{"registration_reference": f.Registration, "tax_type": f.vat.TaxType},
	}
}

// OfficerRequest builds the body of an adjustment on the supplied liability.
func (f Fixtures) OfficerRequest(liabilityRef string, minor int64) Payload {
	amount := f.amount(minor)
	return Payload{
		"reason_code":     "correction",
		"evidence_sha256": fmt.Sprintf("%x", sha256.Sum256([]byte("Example adjustment evidence"))),
		"lines": []Payload{
			{"ledger_account": f.adjustment.Debit, "side": Debit, amountField: amount, "liability_reference": liabilityRef},
			{"ledger_account": f.adjustment.Credit, "side": Credit, amountField: amount},
		},
	}
}

// InsertLiability gives direct journal fixtures a known liability on an existing account.
const InsertLiability = `WITH created AS (INSERT INTO liability
	(id,account_id,origin,origin_reference,period_start,period_end,settlement)
	OVERRIDING SYSTEM VALUE VALUES ($1,$2,'return','vat_monthly','2026-01-01','2026-02-01','open')
	RETURNING id)
	INSERT INTO liability_due_date (liability_id,due_on,statutory_due_on,cause,recorded_at)
	SELECT id,'2026-01-25','2026-01-25','first_posting','2026-01-01T00:00:00Z' FROM created`

// InsertCredit gives direct journal fixtures a known credit on an existing account.
const InsertCredit = `INSERT INTO credit
	(id,account_id,origin,origin_reference,effective_on)
	OVERRIDING SYSTEM VALUE VALUES ($1,$2,'payment','payment-1','2026-02-16')`
