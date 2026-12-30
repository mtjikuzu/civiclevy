package payments

import (
	"context"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// AssessmentLedger adds the ordered credit scan to the claim balance queries.
type AssessmentLedger interface {
	LedgerFacts
	ReservableAccounts(ctx context.Context, cursor string, limit int) (ReservableAccountPage, error)
}

// ReservableAccount pairs an account's credit lots with their owner.
type ReservableAccount struct {
	TaxpayerReference string
	Credit            ReservableCredit
}

// ReservableAccountPage carries the opaque cursor for the next batch.
type ReservableAccountPage struct {
	Accounts   []ReservableAccount
	NextCursor string
}

// AssessmentRefunds opens claims for tax types with automatic intake.
type AssessmentRefunds struct {
	Store  *Store
	Pack   *countrypack.Pack
	Clock  clock.Clock
	Ledger AssessmentLedger
}

// Name identifies the daily job.
func (AssessmentRefunds) Name() string { return JobAssessmentRefunds }

// RunDaily shares one ordered scan across all automatically refunded tax types.
func (j AssessmentRefunds) RunDaily(ctx context.Context, _ string) error {
	if j.Store == nil || j.Pack == nil || j.Clock == nil || j.Ledger == nil {
		return domain.ErrUnavailable
	}
	if !j.Pack.HasAssessmentRefunds() {
		return nil
	}
	scan := assessmentScan{ledger: j.Ledger, claims: refundClaims{
		pack: j.Pack, ledger: j.Ledger, writer: audit.NewWriter(j.Clock),
	}}
	return runDailyItems(ctx, j.Store, j.Clock, j.Name(), scan.next)
}

// Keep only one page in memory. Each account commits with its own checkpoint.
type assessmentScan struct {
	ledger AssessmentLedger
	claims refundClaims
	page   ReservableAccountPage
}

func (s *assessmentScan) next(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
	if len(s.page.Accounts) == 0 {
		cursor := s.page.NextCursor
		if run.Checkpoint != "" && cursor == "" {
			return "", nil
		}
		page, err := s.ledger.ReservableAccounts(ctx, cursor, 50)
		if err != nil || len(page.Accounts) == 0 {
			return "", err
		}
		s.page = page
	}
	a := s.page.Accounts[0]
	s.page.Accounts = s.page.Accounts[1:]
	if a.Credit.AccountReference <= run.Checkpoint || a.TaxpayerReference == "" || a.Credit.Currency != s.claims.pack.Currency {
		return "", domain.ErrUnavailable
	}
	return a.Credit.AccountReference, s.claims.assess(ctx, tx, run, a)
}

func (s refundClaims) assess(ctx context.Context, tx pgx.Tx, run JobRun, a ReservableAccount) error {
	c := RefundClaim{
		TaxpayerReference: a.TaxpayerReference, AccountReference: a.Credit.AccountReference,
		Currency: a.Credit.Currency, CreatedAt: run.Cutoff, Revision: 1,
	}
	if err := s.balance(ctx, &c, run.Cutoff); err != nil {
		return err
	}
	policy, ok, err := RefundPolicyFor(s.pack, c.TaxType)
	if err != nil || !ok || policy.IntakeMode != RefundIntakeAssessment {
		return err
	}
	if err := s.applyPendingHolds(ctx, tx, &a.Credit); err != nil {
		return err
	}
	minor, err := c.assessmentAmount(s.pack, a.Credit, policy.PayoutFloorMinor)
	if err != nil || minor == 0 {
		return err
	}
	open, err := assessmentDestination(ctx, tx, &c)
	if err != nil || open {
		return err
	}
	if c.PayoutAccountReference == "" {
		return requestPayoutAccount(ctx, tx, c)
	}
	return s.save(ctx, tx, auth.Principal{ID: Source}, &c, minor, strconv.FormatInt(run.ID, 10))
}

func (c *RefundClaim) assessmentAmount(pack *countrypack.Pack, credit ReservableCredit, floor int64) (int64, error) {
	limits, err := c.limits(pack, credit)
	if err != nil {
		return 0, err
	}
	minor := min(limits.reservable, limits.net)
	if minor == 0 {
		return 0, nil
	}
	amount, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, minor)
	if err != nil {
		return 0, err
	}
	c.Amount = amount.String()
	if minor < floor {
		c.State = refundCarriedForward
		return minor, nil
	}
	return minor, c.submitOrWait(credit, minor, limits.free)
}
