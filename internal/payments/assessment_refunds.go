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

// Item returns the ordered scan callback for one job run. A fresh callback
// resumes from the run checkpoint, and one retained callback keeps its page.
func (j AssessmentRefunds) Item() (JobItem, error) {
	if j.Store == nil || j.Pack == nil || j.Clock == nil || j.Ledger == nil {
		return nil, domain.ErrUnavailable
	}
	if !j.Pack.HasAssessmentRefunds() {
		return nil, nil
	}
	scan := assessmentScan{ledger: j.Ledger, claims: refundClaims{
		pack: j.Pack, ledger: j.Ledger, writer: audit.NewWriter(j.Clock),
	}}
	return scan.next, nil
}

// RunDaily shares one ordered scan across all automatically refunded tax types.
func (j AssessmentRefunds) RunDaily(ctx context.Context, _ string) error {
	item, err := j.Item()
	if err != nil || item == nil {
		return err
	}
	return runDailyItems(ctx, j.Store, j.Clock, j.Name(), item)
}

// Keep only one page in memory. Each account commits with its own checkpoint.
type assessmentScan struct {
	ledger    AssessmentLedger
	claims    refundClaims
	page      ReservableAccountPage
	started   bool
	after     string
	exhausted bool
}

func (s *assessmentScan) next(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
	if len(s.page.Accounts) == 0 {
		if s.exhausted {
			return "", nil
		}
		if err := s.loadPage(ctx, run.Checkpoint); err != nil {
			return "", err
		}
		if len(s.page.Accounts) == 0 {
			s.exhausted = true
			return "", nil
		}
	}
	a := s.page.Accounts[0]
	s.page.Accounts = s.page.Accounts[1:]
	if len(s.page.Accounts) == 0 && s.page.NextCursor == "" {
		s.exhausted = true
	}
	if a.Credit.AccountReference <= run.Checkpoint || a.TaxpayerReference == "" || a.Credit.Currency != s.claims.pack.Currency {
		return "", domain.ErrUnavailable
	}
	return a.Credit.AccountReference, s.claims.assess(ctx, tx, run, a)
}

// loadPage advances through the opaque cursor until it passes the checkpoint
// of a fresh scan, then pages normally from the cached cursor.
func (s *assessmentScan) loadPage(ctx context.Context, checkpoint string) error {
	cursor := s.page.NextCursor
	if !s.started {
		s.started = true
		s.after = checkpoint
		cursor = ""
	}
	for {
		page, err := s.ledger.ReservableAccounts(ctx, cursor, 50)
		if err != nil {
			return err
		}
		var ready bool
		page, ready = s.filterPage(page)
		if ready {
			s.page = page
			return nil
		}
		cursor = page.NextCursor
	}
}

// filterPage drops accounts at or before the checkpoint. It reports false
// while more cursor pages may still hold an account after that checkpoint.
func (s *assessmentScan) filterPage(page ReservableAccountPage) (ReservableAccountPage, bool) {
	if s.after == "" {
		return page, true
	}
	start := 0
	for start < len(page.Accounts) && page.Accounts[start].Credit.AccountReference <= s.after {
		start++
	}
	if start == len(page.Accounts) {
		if page.NextCursor != "" {
			return page, false
		}
		page.Accounts = nil
		return page, true
	}
	page.Accounts = page.Accounts[start:]
	s.after = ""
	return page, true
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
