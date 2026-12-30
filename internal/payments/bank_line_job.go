package payments

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments/remittance"
)

// StatementReader returns one account's booked entries after a ledger line id.
type StatementReader interface {
	BookedLines(ctx context.Context, account string, after int64) ([]StatementLine, error)
}

// BankLineMatching runs the same cursor scan on delivery and daily catch-up.
type BankLineMatching struct {
	worker  *JobWorker
	service *PaymentService
	ledger  StatementReader
	matcher *remittance.Matcher
}

// ConfigureBankLines binds the statement query and compiles the pack patterns once.
func (s *JobService) ConfigureBankLines(pack *countrypack.Pack, ledger StatementReader) error {
	if s == nil || s.worker == nil || pack == nil || ledger == nil {
		return domain.ErrUnavailable
	}
	matcher, err := remittance.New(pack.Payments.Matching)
	if err != nil {
		return err
	}
	s.BankLines = &BankLineMatching{
		worker: s.worker, ledger: ledger, matcher: matcher,
		service: NewPaymentService(PaymentDeps{Store: s.worker.db, Pack: pack, Clock: s.worker.clock}),
	}
	return nil
}

// Name identifies the matching job in the daily scheduler.
func (*BankLineMatching) Name() string { return JobBankLineMatching }

// RunDaily picks up entries even when a statement event was missed.
func (j *BankLineMatching) RunDaily(ctx context.Context, _ string) error {
	return j.run(ctx, j.worker.clock.Now())
}

func (j *BankLineMatching) run(ctx context.Context, cutoff time.Time) error {
	run, err := j.worker.Start(ctx, j.Name(), cutoff)
	if err != nil {
		return err
	}
	scan := statementScan{job: j, accounts: j.service.pack.Accounting.BankAccounts}
	return j.worker.Run(ctx, j.Name(), run.ID, scan.next)
}

// Cache one read page per run. Each entry commits independently, so a new
// scan can resume from the last stored outcome even after a failed job.
type statementScan struct {
	job      *BankLineMatching
	accounts []countrypack.BankAccount
	page     []StatementLine
}

func (s *statementScan) next(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
	for len(s.accounts) > 0 {
		account := s.accounts[0].Code
		if len(s.page) == 0 {
			page, err := s.job.readPage(ctx, tx, account)
			if err != nil {
				return "", err
			}
			if len(page) == 0 {
				s.accounts = s.accounts[1:]
				continue
			}
			s.page = page
		}
		line := s.page[0]
		s.page = s.page[1:]
		return s.job.apply(ctx, tx, run, account, line)
	}
	return "", nil
}

func (j *BankLineMatching) readPage(ctx context.Context, tx pgx.Tx, account string) ([]StatementLine, error) {
	var after int64
	err := tx.QueryRow(ctx, `SELECT coalesce(max(ledger_line_id), 0)
		FROM payments.bank_line WHERE bank_account=$1`, account).Scan(&after)
	if err != nil {
		return nil, err
	}
	return j.ledger.BookedLines(ctx, account, after)
}

func (j *BankLineMatching) apply(ctx context.Context, tx pgx.Tx, run JobRun, account string, line StatementLine) (string, error) {
	key := strconv.FormatInt(line.ID, 10)
	now := j.worker.clock.Now().UTC().Truncate(time.Microsecond)
	ref, result := line.classify(j.matcher)
	if ref != "" {
		runID := strconv.FormatInt(run.ID, 10)
		cmd := paymentCommand{
			actor:     auth.Principal{ID: domain.PrincipalID(Source), Roles: []auth.Role{auth.RoleService}},
			requestID: "payments-job-" + runID, jobRun: runID, now: now, cleared: true,
		}
		var err error
		result, err = j.clearCredit(ctx, tx, cmd, account, line, ref)
		if err != nil {
			return "", err
		}
	}
	_, err := tx.Exec(ctx, `INSERT INTO payments.bank_line
		(bank_account, ledger_line_id, entry_reference, value_on, amount_minor, outcome,
		 reason, payment_reference, pack_version, job_run_id, recorded_at)
		VALUES ($1,$2,$3,$4::date,$5,$6,NULLIF($7,''),NULLIF($8,''),$9,$10,$11)`,
		account, line.ID, line.EntryReference, line.ValueOn, line.AmountMinor, result.outcome,
		result.reason, result.payment, j.service.pack.Edition, run.ID, now)
	return key, err
}

func (j *BankLineMatching) clearCredit(ctx context.Context, tx pgx.Tx, cmd paymentCommand,
	account string, line StatementLine, ref string,
) (bankLineResult, error) {
	order, found, err := lockPaymentOrderByReference(ctx, tx, ref)
	if err != nil {
		return bankLineResult{}, err
	}
	if !found {
		return unmatchedLine("order_not_found"), nil
	}
	pack := j.service.pack
	if reason := bankOrderRefusal(pack, order, line); reason != "" {
		return unmatchedLine(reason), nil
	}
	if issues := paymentValueDayIssues(line.ValueOn, countrypack.StatutoryDay(pack, cmd.now)); len(issues) > 0 {
		return unmatchedLine(issues[0].Reason), nil
	}
	cmd.value = paymentValue{
		Channel: countrypack.PaymentChannelBankTransfer, BankAccount: account, ValueOn: line.ValueOn,
		PaymentReference: ref, PayerReference: ref, Currency: pack.Currency, PackVersion: pack.Edition,
		AmountMinor: line.AmountMinor, FractionalDigits: pack.FractionalDigits,
		Identity: paymentIdentity{Kind: paymentIdentityBank, BankAccount: account, EntryReference: line.EntryReference},
	}
	var paid Payment
	err = j.service.recordPaymentTx(ctx, tx, cmd, &paid)
	if conflict, ok := errors.AsType[domain.ConflictError](err); ok {
		switch reason := conflict.Conflict().Reason; reason {
		case domain.ReasonPaymentReferenceConflict, domain.ReasonInvalidState:
			return unmatchedLine(string(reason)), nil
		}
	}
	return bankLineResult{outcome: "matched", payment: paid.Reference}, err
}
