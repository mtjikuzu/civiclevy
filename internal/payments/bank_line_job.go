package payments

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/payments/remittance"
)

// StatementReader returns one account's reported entries after a ledger line id.
type StatementReader interface {
	BookedLines(ctx context.Context, account string, after int64) ([]StatementLine, error)
}

// BankLineMatching runs the same cursor scan on delivery and daily catch-up.
type BankLineMatching struct {
	worker  *JobWorker
	service *PaymentService
	ledger  StatementReader
	matcher *remittance.Matcher
	reports map[string]countrypack.PaymentChannel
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
	reports := make(map[string]countrypack.PaymentChannel)
	for _, channel := range pack.Payments.Channels {
		if channel.SettlementDays > 0 {
			reports[channel.BankAccount] = channel
		}
	}
	s.BankLines = &BankLineMatching{
		reports: reports,
		worker:  s.worker, ledger: ledger, matcher: matcher,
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
	line.Kind = line.reportKind()
	result := line.classify()
	runID := strconv.FormatInt(run.ID, 10)
	cmd := paymentCommand{
		actor:     auth.Principal{ID: domain.PrincipalID(Source), Roles: []auth.Role{auth.RoleService}},
		requestID: "payments-job-" + runID, jobRun: runID, now: now,
		cleared: j.service.pack.Payments.Matching.Clears(line.Kind),
	}
	switch result.outcome {
	case bankReturnOutcome:
		var err error
		result, err = j.recallReturn(ctx, tx, cmd, account, line)
		if err != nil {
			return "", err
		}
	case "":
		var err error
		result, err = j.matchCredit(ctx, tx, cmd, account, line)
		if err != nil {
			return "", err
		}
	}
	_, err := tx.Exec(ctx, `INSERT INTO payments.bank_line
		(bank_account, ledger_line_id, entry_reference, value_on, amount_minor, outcome,
		 reason, payment_reference, pack_version, job_run_id, recorded_at, report_kind,
		 reference_text, creditor_reference, return_claim_reference)
		VALUES ($1,$2,$3,$4::date,$5,$6,NULLIF($7,''),NULLIF($8,''),$9,$10,$11,$12,$13,$14,NULLIF($15,''))`,
		account, line.ID, line.EntryReference, line.ValueOn, line.AmountMinor, result.outcome,
		result.reason, result.payment, j.service.pack.Edition, run.ID, now, line.Kind,
		line.ReferenceText, line.CreditorReference, result.returnClaim)
	return key, err
}

func (j *BankLineMatching) recallReturn(ctx context.Context, tx pgx.Tx,
	cmd paymentCommand, account string, line StatementLine,
) (bankLineResult, error) {
	result := bankLineResult{outcome: bankReturnOutcome}
	paying, _ := payoutRefundBankAccount(j.service.pack)
	if account != paying {
		return result, j.reportReturn(ctx, tx, cmd, account, line)
	}
	references := []string{
		strings.TrimSpace(line.OriginalEntryReference),
		strings.TrimSpace(line.OriginalEndToEndReference),
		strings.TrimSpace(line.CreditorReference),
		strings.TrimSpace(line.ReferenceText),
	}
	if structured, _ := line.reference(j.matcher, true); structured != "" {
		references = append(references, structured)
	}
	before, found, err := firstSettledRefundInstruction(ctx, tx, references)
	if err != nil {
		return result, err
	}
	if !found {
		return result, j.reportReturn(ctx, tx, cmd, account, line)
	}
	result.returnClaim = before.ClaimReference
	// Accounting mirrors the full disbursement. A partial or excess debit
	// must never reach that path or fall through to an inbound dishonour.
	if line.AmountMinor != -before.AmountMinor {
		result.outcome, result.reason = bankUnmatched, bankAmountDiffers
		return result, nil
	}
	batch, err := loadPayoutBatch(ctx, tx, before.BatchReference, false)
	if err != nil {
		return result, err
	}
	decision, err := normalizePayoutOutcome(PayoutOutcomeRecalled)
	if err != nil {
		return result, err
	}
	reason := strings.TrimSpace(line.ReturnReasonCode)
	if reason == "" {
		reason = PayoutOutcomeRecalled
	}
	_, err = applyPayoutInstructionDecision(ctx, payoutInstructionTransition{
		tx: tx, batch: batch, before: before, decision: decision, reason: reason,
		actor: cmd.actor, requestID: cmd.requestID, jobRun: cmd.jobRun, at: cmd.now,
		writer: j.service.writer, pack: j.service.pack,
	})
	return result, err
}

func (j *BankLineMatching) reportReturn(ctx context.Context, tx pgx.Tx,
	cmd paymentCommand, account string, line StatementLine,
) error {
	entry := strings.TrimSpace(line.OriginalEntryReference)
	if entry == "" {
		return nil
	}
	row, found, err := lockPaymentByBankEntry(ctx, tx, account, entry)
	if err != nil || !found {
		return err
	}
	command := problemReportCommand{
		actor: cmd.actor, requestID: cmd.requestID, jobRun: cmd.jobRun, now: cmd.now,
		problem: paymentcontract.Problem{
			Class: PaymentProblemClassDishonoured, SourceParty: PaymentProblemSourceTaxpayer,
		},
		statementLineReference: strconv.FormatInt(line.ID, 10),
	}
	return j.service.reportReturnedPayment(ctx, tx, command, row)
}

func lockPaymentByBankEntry(ctx context.Context, tx pgx.Tx,
	bankAccount, entryReference string,
) (storedPayment, bool, error) {
	row, err := scanStoredPayment(tx.QueryRow(ctx,
		paymentSelectFrom+` WHERE p.bank_account = $1 AND
			((pt.identity_kind = 'bank_account' AND pt.bank_account = $1
				AND pt.entry_reference = $2)
			OR (pt.identity_kind = 'provider' AND pt.provider_reference = $2))`+
			paymentPartOrder+` FOR UPDATE OF p`, bankAccount, entryReference))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedPayment{}, false, nil
	}
	if err != nil {
		return storedPayment{}, false, err
	}
	if err := attachPaymentOutcomes(ctx, tx, &row); err != nil {
		return storedPayment{}, false, err
	}
	return row, true, nil
}

func (j *BankLineMatching) matchCredit(ctx context.Context, tx pgx.Tx, cmd paymentCommand,
	account string, line StatementLine,
) (bankLineResult, error) {
	if channel, report := j.reports[account]; report {
		return j.matchSettlement(ctx, tx, cmd, channel, line)
	}
	identity := paymentIdentity{Kind: paymentIdentityBank, BankAccount: account, EntryReference: line.EntryReference}
	row, found, err := lockPaymentByIdentity(ctx, tx, identity)
	if err != nil {
		return bankLineResult{}, err
	}
	if found {
		if row.Part.PartNumber > 1 && row.AmountMinor != line.AmountMinor {
			return unmatchedLine(string(domain.ReasonPaymentReferenceConflict)), nil
		}
		result, shouldClear := line.confirm(row, cmd.cleared)
		if shouldClear {
			_, err = j.service.clearPaymentTx(ctx, tx, row, clearCommand{
				actor: cmd.actor, requestID: cmd.requestID, now: cmd.now, jobRun: cmd.jobRun,
			})
		}
		return result, err
	}

	return j.newBankCredit(ctx, tx, cmd, identity, line)
}

func (j *BankLineMatching) newBankCredit(ctx context.Context, tx pgx.Tx, cmd paymentCommand,
	identity paymentIdentity, line StatementLine,
) (bankLineResult, error) {
	account := identity.BankAccount
	ref, result := line.reference(j.matcher, false)
	transfer, err := lookupInitiation(ctx, tx, line.EntryReference)
	if err != nil {
		return bankLineResult{}, err
	}
	if transfer.order != "" {
		if !transfer.matches(account, ref, line.AmountMinor) {
			return unmatchedLine(string(domain.ReasonPaymentReferenceConflict)), nil
		}
		ref = transfer.order
	}
	if matched, found, err := j.matchChequeReference(ctx, tx, cmd, line, ref); err != nil || found {
		return matched, err
	}
	pack := j.service.pack
	channel := transfer.channel
	if channel == "" {
		channel = countrypack.PaymentChannelBankTransfer
	}
	if ref == "" {
		return j.unmatchedCredit(ctx, tx, cmd, unmatchedCreditInput{
			account: account, line: line, channel: channel, result: result,
		})
	}
	if !pack.PaymentChannelInEffect(channel, line.ValueOn) {
		return j.unmatchedCredit(ctx, tx, cmd, unmatchedCreditInput{
			account: account, line: line, ref: ref, channel: channel,
			result: unmatchedLine(bankChannelNotInEffect),
		})
	}
	reason, err := j.checkBankOrder(ctx, tx, line, ref)
	if err != nil {
		return bankLineResult{}, err
	}
	if reason != "" {
		return j.unmatchedCredit(ctx, tx, cmd, unmatchedCreditInput{
			account: account, line: line, ref: ref, channel: channel,
			result: unmatchedLine(reason),
		})
	}
	if issues := paymentValueDayIssues(line.ValueOn, countrypack.StatutoryDay(pack, cmd.now)); len(issues) > 0 {
		return j.unmatchedCredit(ctx, tx, cmd, unmatchedCreditInput{
			account: account, line: line, ref: ref, channel: channel,
			result: unmatchedLine(issues[0].Reason),
		})
	}
	cmd.value = paymentValue{
		Channel: channel, BankAccount: account, ValueOn: line.ValueOn,
		PaymentReference: ref, PayerReference: ref, Currency: pack.Currency, PackVersion: pack.Edition,
		AmountMinor: line.AmountMinor, FractionalDigits: pack.FractionalDigits,
		Identity: identity,
	}
	var paid Payment
	err = j.service.insertPayment(ctx, tx, cmd, &paid)
	return bankLineResult{outcome: bankMatched, payment: paid.Reference}, err
}

type unmatchedCreditInput struct {
	account string
	line    StatementLine
	ref     string
	channel string
	result  bankLineResult
}

// unmatchedCredit sends an unmatched statement credit on as a cleared payment
// with no target. Accounting holds the money in suspense until officers
// allocate it.
func (j *BankLineMatching) unmatchedCredit(ctx context.Context, tx pgx.Tx, cmd paymentCommand,
	in unmatchedCreditInput,
) (bankLineResult, error) {
	if !cmd.cleared {
		return in.result, nil
	}
	pack := j.service.pack
	cmd.value = paymentValue{
		Channel: in.channel, BankAccount: in.account, ValueOn: in.line.ValueOn,
		PayerReference: unmatchedPayerReference(in.ref, in.line.EntryReference),
		Currency:       pack.Currency, PackVersion: pack.Edition,
		AmountMinor: in.line.AmountMinor, FractionalDigits: pack.FractionalDigits,
		Identity: paymentIdentity{Kind: paymentIdentityBank, BankAccount: in.account,
			EntryReference: in.line.EntryReference},
	}
	var paid Payment
	if err := j.service.insertPayment(ctx, tx, cmd, &paid); err != nil {
		return bankLineResult{}, err
	}
	in.result.payment = paid.Reference
	return in.result, nil
}

func (j *BankLineMatching) matchChequeReference(ctx context.Context, tx pgx.Tx,
	cmd paymentCommand, line StatementLine, ref string,
) (bankLineResult, bool, error) {
	cheques, err := lockDepositedChequesByPaymentReference(ctx, tx, ref)
	if err != nil {
		return bankLineResult{}, false, err
	}
	switch len(cheques) {
	case 0:
		return bankLineResult{}, false, nil
	case 1:
		return j.clearLockedCheque(ctx, tx, cmd, line, cheques[0])
	default:
		return unmatchedLine("ambiguous_reference"), true, nil
	}
}

func (j *BankLineMatching) clearLockedCheque(ctx context.Context, tx pgx.Tx,
	cmd paymentCommand, line StatementLine, cheque storedCheque,
) (bankLineResult, bool, error) {
	row, found, err := lockPaymentByReference(ctx, tx, cheque.Payment)
	if err != nil || !found {
		if err == nil {
			err = domain.ErrNotFound
		}
		return bankLineResult{}, true, err
	}
	result, shouldClear := line.confirm(row, cmd.cleared)
	if !shouldClear {
		return result, true, nil
	}
	if err := clearChequeStateTx(ctx, tx, j.service.writer, cheque, clearCommand{
		actor: cmd.actor, requestID: cmd.requestID, jobRun: cmd.jobRun, now: cmd.now,
	}, j.service.pack.Edition); err != nil {
		return bankLineResult{}, true, err
	}
	_, err = j.service.clearPaymentTx(ctx, tx, row, clearCommand{
		actor: cmd.actor, requestID: cmd.requestID, jobRun: cmd.jobRun,
		now: cmd.now, valueOn: line.ValueOn,
	})
	return result, true, err
}

func (j *BankLineMatching) checkBankOrder(ctx context.Context, tx pgx.Tx, line StatementLine, ref string) (string, error) {
	order, found, err := lockPaymentOrderByReference(ctx, tx, ref)
	if err != nil {
		return "", err
	}
	if !found {
		return bankOrderNotFound, nil
	}
	return bankOrderRefusal(j.service.pack, order, line), nil
}

func (j *BankLineMatching) matchSettlement(ctx context.Context, tx pgx.Tx, cmd paymentCommand,
	channel countrypack.PaymentChannel, line StatementLine,
) (bankLineResult, error) {
	pack := j.service.pack
	ref, _ := line.reference(j.matcher, true)
	cmd.settlement = true
	cmd.value = settlementValue(pack, channel, line, ref)
	if issues := paymentValueDayIssues(line.ValueOn, countrypack.StatutoryDay(pack, cmd.now)); len(issues) > 0 {
		return unmatchedLine(issues[0].Reason), nil
	}
	var paid Payment
	var err error
	if channel.Kind == countrypack.PaymentChannelOpenBanking {
		err = j.service.recordOpenBanking(ctx, tx, cmd, line.EntryReference, "", &paid)
	} else {
		err = j.service.recordPaymentTx(ctx, tx, cmd, &paid)
	}
	if conflict, ok := errors.AsType[domain.ConflictError](err); ok {
		switch reason := conflict.Conflict().Reason; reason {
		case domain.ReasonPaymentReferenceConflict, domain.ReasonInvalidState, domain.ReasonChannelNotAllowed:
			return unmatchedLine(string(reason)), nil
		}
	}
	return bankLineResult{outcome: bankMatched, payment: paid.Reference}, err
}
