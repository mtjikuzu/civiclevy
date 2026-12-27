package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/allocation"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const creditSweepKind = "credit_sweep"

// CreditSweepRequest starts a sweep for one taxpayer or for every taxpayer.
type CreditSweepRequest struct {
	TaxpayerReference string `json:"taxpayer_reference,omitempty"`
	Preview           bool   `json:"preview"`
}

// SweepAllocation is one allocation a sweep made or would make.
type SweepAllocation struct {
	AccountReference       string `json:"account_reference"`
	SourceAccountReference string `json:"source_account_reference,omitempty"`
	LiabilityReference     string `json:"liability_reference"`
	Component              string `json:"component"`
	Amount                 string `json:"amount"`
	Kind                   string `json:"kind"`
}

// CreditSweepResult is the committed report of one credit sweep run.
type CreditSweepResult struct {
	Allocations        []SweepAllocation `json:"allocations"`
	GeneratedLeftOut   int64             `json:"generated_left_out"`
	JournalLockSkipped int64             `json:"journal_lock_skipped"`
}

// CreditSweepRun is one credit sweep run and its report.
type CreditSweepRun struct {
	JobRun
	TaxpayerReference  string            `json:"taxpayer_reference,omitempty"`
	Preview            bool              `json:"preview"`
	Allocations        []SweepAllocation `json:"allocations"`
	GeneratedLeftOut   int64             `json:"generated_left_out"`
	JournalLockSkipped int64             `json:"journal_lock_skipped"`
}

type sweepParams struct {
	TaxpayerReference string `json:"taxpayer_reference,omitempty"`
	Preview           bool   `json:"preview"`
}

type sweepAccountInfo struct {
	ID        int64
	Reference string
	Taxpayer  string
	TaxType   string
}

type sweepCredit struct {
	ID        int64
	Available domain.Money
	Effective string
	Swept     bool
}

// StartCreditSweep claims a credit sweep run before any work starts. A second
// start while one of kind credit_sweep is claimed or running is a conflict.
func StartCreditSweep(ctx context.Context, db *Store, c clock.Clock, pack *countrypack.Pack,
	req CreditSweepRequest) (JobRun, error) {
	if db == nil || c == nil || pack == nil {
		return JobRun{}, domain.ErrUnavailable
	}
	day, err := pack.LocalDay(c.Now())
	if err != nil {
		return JobRun{}, err
	}
	params, err := json.Marshal(sweepParams{
		TaxpayerReference: strings.TrimSpace(req.TaxpayerReference), Preview: req.Preview,
	})
	if err != nil {
		return JobRun{}, err
	}
	var run JobRun
	err = db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		now := c.Now()
		if err := stopExpired(ctx, tx, creditSweepKind, now); err != nil {
			return err
		}
		var err error
		run, err = insertJobWithParams(ctx, tx, jobStart{
			Kind: creditSweepKind, Day: day, Version: pack.Edition, At: now, Params: params,
		})
		return err
	})
	return run, err
}

// ProcessCreditSweep runs or resumes one claimed credit sweep run to completion.
func ProcessCreditSweep(ctx context.Context, db *Store, c clock.Clock, pack *countrypack.Pack,
	runID int64) (JobRun, error) {
	if db == nil || c == nil || pack == nil {
		return JobRun{}, domain.ErrUnavailable
	}
	worker, err := NewJobWorker(ctx, db, c)
	if err != nil {
		return JobRun{}, err
	}
	return worker.RunCreditSweep(ctx, pack, runID)
}

// RunCreditSweep resumes an unfinished run or returns the finished one.
func (w *JobWorker) RunCreditSweep(ctx context.Context, pack *countrypack.Pack, runID int64) (JobRun, error) {
	run, err := loadJob(ctx, w.db, runID)
	if err != nil {
		return JobRun{}, err
	}
	if run.Kind != creditSweepKind {
		return JobRun{}, domain.ErrNotFound
	}
	if run.State == finished {
		return run, nil
	}
	service, err := creditSweepService(pack)
	if err != nil {
		return JobRun{}, err
	}
	if err := w.Run(ctx, creditSweepKind, runID, creditSweepItem(pack, w.clock, service)); err != nil {
		return JobRun{}, err
	}
	return loadJob(ctx, w.db, runID)
}

func creditSweepService(pack *countrypack.Pack) (*Service, error) {
	hasRule := func(kind string) bool {
		for _, rule := range pack.Accounting.PostingRules {
			if rule.Kind == kind {
				return true
			}
		}
		return false
	}
	return NewService(hasRule, AllocationHandler(), ReallocationHandler())
}

func creditSweepItem(pack *countrypack.Pack, c clock.Clock, service *Service) JobItem {
	return func(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
		after, err := sweepCheckpoint(run.Checkpoint)
		if err != nil {
			return "", err
		}
		params, err := loadSweepParams(ctx, tx, run.ID)
		if err != nil {
			return "", err
		}
		account, found, err := nextSweepAccount(ctx, tx, after, params.TaxpayerReference,
			pack.Accounting.Allocation.Sweep.CrossTax, pack.Currency)
		if err != nil || !found {
			return "", err
		}
		poster := journalPoster{service: service, pack: pack, clock: c}
		return sweepOneAccount(ctx, tx, poster, run, params, account)
	}
}

// A cross-tax sweep must restate target accounts before it reads their
// open components. Take all account locks in the normal posting order.
func lockSweepAccounts(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, account sweepAccountInfo) ([]int64, error) {
	ids := []int64{account.ID}
	if pack.Accounting.Allocation.Sweep.CrossTax {
		rows, err := tx.Query(ctx, `SELECT id FROM taxpayer_account WHERE taxpayer_reference=$1 AND currency=$2`, account.Taxpayer, pack.Currency)
		if err != nil {
			return nil, err
		}
		ids, err = pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return nil, err
		}
	}
	return ids, lockPostingAccounts(ctx, tx, ids, pack.Currency)
}

func sweepOneAccount(ctx context.Context, tx pgx.Tx, poster journalPoster,
	run JobRun, params sweepParams, account sweepAccountInfo) (string, error) {
	pack := poster.pack
	ids, err := lockSweepAccounts(ctx, tx, pack, account)
	if err != nil {
		return "", err
	}
	openRef, err := openJournalRequest(ctx, tx, account.Taxpayer, 0)
	if err != nil {
		return "", err
	}
	if openRef != "" {
		skipped := CreditSweepResult{Allocations: []SweepAllocation{}, JournalLockSkipped: 1}
		if err := appendSweepResult(ctx, tx, run.ID, skipped); err != nil {
			return "", err
		}
		return strconv.FormatInt(account.ID, 10), nil
	}
	at := poster.clock.Now().UTC().Truncate(time.Microsecond)
	if !params.Preview {
		if err := bringQueuedRecalculations(ctx, tx, pack, at, ids, false); err != nil {
			return "", err
		}
	}
	sweeper := accountSweeper{
		pack: pack, tx: tx, run: run, params: params, account: account,
		poster:           poster,
		crossTax:         pack.Accounting.Allocation.Sweep.CrossTax,
		excludeGenerated: pack.Accounting.Allocation.Sweep.ExcludeGenerated,
		result:           CreditSweepResult{Allocations: []SweepAllocation{}},
		at:               at,
	}
	sweeper.policy = allocation.Policy{ComponentOrder: pack.Accounting.Allocation.ComponentOrder}
	for _, tier := range pack.Accounting.Allocation.Tiers {
		sweeper.policy.Tiers = append(sweeper.policy.Tiers, allocation.Tier(tier))
	}
	if err := sweeper.process(ctx); err != nil {
		return "", err
	}
	if len(sweeper.result.Allocations) > 0 || sweeper.result.GeneratedLeftOut > 0 || sweeper.result.JournalLockSkipped > 0 {
		if err := appendSweepResult(ctx, tx, run.ID, sweeper.result); err != nil {
			return "", err
		}
	}
	return strconv.FormatInt(account.ID, 10), nil
}

// accountSweeper applies one account's spendable credit to its own open
// components, then, when the pack allows it, to other accounts of the taxpayer.
type accountSweeper struct {
	pack             *countrypack.Pack
	poster           journalPoster
	tx               pgx.Tx
	run              JobRun
	params           sweepParams
	account          sweepAccountInfo
	policy           allocation.Policy
	crossTax         bool
	excludeGenerated bool
	at               time.Time
	day              string
	journal          postedJournal
	journalCreated   bool
	rules            []string
	result           CreditSweepResult
}

func (s *accountSweeper) process(ctx context.Context) error {
	spendable, err := s.spendableCredits(ctx)
	if err != nil || len(spendable) == 0 {
		return err
	}
	ownOpen, err := sweepOpenComponents(ctx, s.tx, s.account, s.at, s.pack)
	if err != nil {
		return err
	}
	var crossOpen []allocation.Component
	var targets map[string]sweepAccountInfo
	if s.crossTax {
		if crossOpen, targets, err = sweepTaxpayerComponents(ctx, s.tx, s.account, s.at, s.pack); err != nil {
			return err
		}
	}
	for _, credit := range spendable {
		if ownOpen, crossOpen, err = s.applyCredit(ctx, credit, ownOpen, crossOpen, targets); err != nil {
			return err
		}
		if len(ownOpen) == 0 && (!s.crossTax || len(crossOpen) == 0) {
			break
		}
	}
	return s.finishJournal(ctx)
}

func (s *accountSweeper) spendableCredits(ctx context.Context) ([]sweepCredit, error) {
	credits, err := sweepCredits(ctx, s.tx, s.pack, s.account.ID)
	if err != nil {
		return nil, err
	}
	spendable := make([]sweepCredit, 0, len(credits))
	for _, credit := range credits {
		if credit.Swept && s.excludeGenerated {
			s.result.GeneratedLeftOut++
			continue
		}
		spendable = append(spendable, credit)
	}
	return spendable, nil
}

func (s *accountSweeper) applyCredit(ctx context.Context, credit sweepCredit,
	ownOpen, crossOpen []allocation.Component,
	targets map[string]sweepAccountInfo) ([]allocation.Component, []allocation.Component, error) {
	ownResult, err := allocation.Allocate(ownOpen, credit.Available, s.policy)
	if err != nil {
		return ownOpen, crossOpen, err
	}
	if err := s.applyOwn(ctx, credit, ownResult); err != nil {
		return ownOpen, crossOpen, err
	}
	ownOpen, remaining := ownResult.Open, ownResult.Remainder
	if !s.crossTax || remaining.MinorUnits() == 0 || len(crossOpen) == 0 {
		return ownOpen, crossOpen, nil
	}
	crossResult, err := allocation.Allocate(crossOpen, remaining, s.policy)
	if err != nil {
		return ownOpen, crossOpen, err
	}
	if err := s.applyCross(ctx, credit, crossResult, targets); err != nil {
		return ownOpen, crossOpen, err
	}
	return ownOpen, crossResult.Open, nil
}

func (s *accountSweeper) applyOwn(ctx context.Context, credit sweepCredit, result allocation.Result) error {
	if len(result.Allocations) == 0 {
		return nil
	}
	for _, item := range result.Allocations {
		s.result.Allocations = append(s.result.Allocations, SweepAllocation{
			AccountReference: s.account.Reference, LiabilityReference: item.LiabilityReference,
			Component: item.Component, Amount: item.Amount.String(), Kind: allocationKind,
		})
	}
	if s.params.Preview {
		return nil
	}
	journal, err := s.ensureJournal(ctx)
	if err != nil {
		return err
	}
	post := allocationPosting{
		poster: s.poster, tx: s.tx, journal: journal, day: s.day, effective: credit.Effective,
		grant: postingPart{
			Amount: credit.Available, TaxType: s.account.TaxType,
			Credit: postingTarget{AccountID: s.account.ID, CreditID: credit.ID},
		},
		businessReference: fmt.Sprintf("sweep/%d/allocation/CR-%d", s.run.ID, credit.ID),
	}
	if err := s.poster.service.DispatchMovement(ctx, MovementInstruction{
		Kind: allocationKind, Source: accountingSource, allocation: &post,
	}); err != nil {
		return err
	}
	s.rules = append(s.rules, post.rules...)
	return nil
}

func (s *accountSweeper) applyCross(ctx context.Context, credit sweepCredit,
	result allocation.Result, accounts map[string]sweepAccountInfo) error {
	if len(result.Allocations) == 0 {
		return nil
	}
	for _, item := range result.Allocations {
		s.result.Allocations = append(s.result.Allocations, SweepAllocation{
			AccountReference: item.AccountReference, SourceAccountReference: s.account.Reference,
			LiabilityReference: item.LiabilityReference, Component: item.Component,
			Amount: item.Amount.String(), Kind: reallocationMovementKind,
		})
	}
	if s.params.Preview {
		return nil
	}
	targets, err := groupReallocationTargets(result.Allocations, accounts)
	if err != nil {
		return err
	}
	post := &reallocationPosting{
		poster: s.poster, tx: s.tx, givingAccountID: s.account.ID, givingCreditID: credit.ID,
		givingEffectiveOn: credit.Effective,
		businessReference: fmt.Sprintf("sweep/%d/reallocation/CR-%d", s.run.ID, credit.ID),
		targets:           targets,
	}
	return s.poster.service.DispatchMovement(ctx, MovementInstruction{
		Kind: reallocationMovementKind, Source: accountingSource, reallocation: post,
	})
}

func (s *accountSweeper) ensureJournal(ctx context.Context) (postedJournal, error) {
	if s.journalCreated {
		return s.journal, nil
	}
	day, err := s.pack.LocalDay(s.at)
	if err != nil {
		return postedJournal{}, err
	}
	s.day = day
	journal, err := startJournal(ctx, s.tx, s.pack, journalRequest{
		Actor: accountingSource, Correlation: sweepCorrelation(s.run.ID),
	}, s.at, day)
	if err != nil {
		return postedJournal{}, err
	}
	s.journal = journal
	s.journalCreated = true
	return journal, nil
}

func (s *accountSweeper) finishJournal(ctx context.Context) error {
	if !s.journalCreated {
		return nil
	}
	if err := queueJournalRecalculation(ctx, s.tx, s.journal, ""); err != nil {
		return err
	}
	if err := AppendAccountChains(ctx, s.tx, s.journal.ID); err != nil {
		return err
	}
	writer := audit.NewWriter(clock.NewFixedClock(s.journal.RecordedAt))
	err := writer.WriteHistory(ctx, s.tx, audit.HistoryRecord{
		Target: s.journal.Reference, TargetKind: journalKind, Action: "journal_posted",
		Actor: accountingSource, Channel: audit.ChannelService, Outcome: audit.OutcomeSuccess,
		CorrelationReference: sweepCorrelation(s.run.ID),
		Metadata:             map[string]any{"posting_rules": s.rules, packVersionKey: s.pack.Edition},
	})
	if err != nil {
		return err
	}
	if err := publishBalanceChanges(ctx, s.tx, s.journal, s.pack.FractionalDigits); err != nil {
		return err
	}
	return publishSettlementChanges(ctx, s.tx, s.journal, nil, s.pack.FractionalDigits)
}

func sweepCorrelation(runID int64) string {
	return "credit-sweep-" + strconv.FormatInt(runID, 10)
}

func groupReallocationTargets(items []allocation.Allocation,
	accounts map[string]sweepAccountInfo) ([]reallocationTarget, error) {
	order := make([]string, 0, len(items))
	totals := make(map[string]domain.Money, len(items))
	for _, item := range items {
		current, ok := totals[item.AccountReference]
		if !ok {
			order = append(order, item.AccountReference)
			current = item.Amount
		} else {
			var err error
			current, err = current.Add(item.Amount)
			if err != nil {
				return nil, err
			}
		}
		totals[item.AccountReference] = current
	}
	targets := make([]reallocationTarget, 0, len(order))
	for _, reference := range order {
		info := accounts[reference]
		targets = append(targets, reallocationTarget{
			accountID: info.ID, accountReference: reference, taxType: info.TaxType,
			amount: totals[reference],
		})
	}
	return targets, nil
}

func nextSweepAccount(ctx context.Context, tx pgx.Tx, after int64, taxpayer string,
	crossTax bool, currency string) (sweepAccountInfo, bool, error) {
	row := tx.QueryRow(ctx, `
		SELECT a.id, a.account_reference, a.taxpayer_reference, a.tax_type
		FROM taxpayer_account a
		WHERE a.id > $1
		  AND a.currency = $4
		  AND ($2 = '' OR a.taxpayer_reference = $2)
		  AND EXISTS (
		      SELECT FROM credit c JOIN credit_balance b ON b.credit_id = c.id
		      WHERE c.account_id = a.id AND c.earmark IS NULL AND b.available_minor > 0)
		  AND (
		      EXISTS (
		          SELECT FROM liability l JOIN liability_balance lb ON lb.liability_id = l.id
		          WHERE l.account_id = a.id AND lb.debit_minor > lb.credit_minor)
		      OR ($3 AND EXISTS (
		          SELECT FROM taxpayer_account t
		          JOIN liability l ON l.account_id = t.id
		          JOIN liability_balance lb ON lb.liability_id = l.id
		          WHERE t.taxpayer_reference = a.taxpayer_reference AND t.id <> a.id
		            AND t.currency = a.currency AND lb.debit_minor > lb.credit_minor)))
		ORDER BY a.id LIMIT 1`, after, taxpayer, crossTax, currency)
	var account sweepAccountInfo
	err := row.Scan(&account.ID, &account.Reference, &account.Taxpayer, &account.TaxType)
	if errors.Is(err, pgx.ErrNoRows) {
		return sweepAccountInfo{}, false, nil
	}
	return account, err == nil, err
}

func sweepCredits(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	accountID int64) ([]sweepCredit, error) {
	rows, err := tx.Query(ctx, `SELECT c.id, b.available_minor, to_char(c.effective_on,'YYYY-MM-DD'), c.swept
		FROM credit c JOIN credit_balance b ON b.credit_id=c.id
		WHERE c.account_id=$1 AND c.earmark IS NULL AND b.available_minor > 0
		ORDER BY c.effective_on, c.id`, accountID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (sweepCredit, error) {
		var credit sweepCredit
		var minor int64
		if err := row.Scan(&credit.ID, &minor, &credit.Effective, &credit.Swept); err != nil {
			return credit, err
		}
		money, err := packMoney(pack, minor)
		credit.Available = money
		return credit, err
	})
}

func sweepOpenComponents(ctx context.Context, tx pgx.Tx, account sweepAccountInfo,
	at time.Time, pack *countrypack.Pack) ([]allocation.Component, error) {
	rows, err := tx.Query(ctx, `SELECT l.liability_reference, l.origin, l.period_start::text, l.period_end::text,
		(SELECT due_on::text FROM liability_due_date WHERE liability_id=l.id ORDER BY recorded_at DESC, id DESC LIMIT 1),
		b.component, b.debit_minor - b.credit_minor, a.account_reference, a.tax_type
		FROM liability l JOIN liability_balance b ON b.liability_id=l.id
		JOIN taxpayer_account a ON a.id=l.account_id
		WHERE l.account_id=$1 AND b.debit_minor > b.credit_minor
		  AND NOT EXISTS (SELECT FROM accounting.hold h
		      WHERE h.account_id=$1 AND h.state='active' AND h.stops_collection
		        AND h.effective_from <= $2 AND (h.effective_to IS NULL OR h.effective_to > $2)
		        AND (h.liability_id IS NULL OR h.liability_id=l.id))
		ORDER BY l.id, b.component`, account.ID, at)
	if err != nil {
		return nil, err
	}
	return collectSweepComponents(rows, pack)
}

func sweepTaxpayerComponents(ctx context.Context, tx pgx.Tx, account sweepAccountInfo,
	at time.Time, pack *countrypack.Pack) ([]allocation.Component, map[string]sweepAccountInfo, error) {
	rows, err := tx.Query(ctx, `SELECT a.id, a.account_reference, a.tax_type,
		l.liability_reference, l.origin, l.period_start::text, l.period_end::text,
		(SELECT due_on::text FROM liability_due_date WHERE liability_id=l.id ORDER BY recorded_at DESC, id DESC LIMIT 1),
		b.component, b.debit_minor - b.credit_minor
		FROM liability l JOIN liability_balance b ON b.liability_id=l.id
		JOIN taxpayer_account a ON a.id=l.account_id
		WHERE a.taxpayer_reference=$1 AND a.id<>$2 AND a.currency=$3
		  AND b.debit_minor > b.credit_minor
		  AND NOT EXISTS (SELECT FROM accounting.hold h
		      WHERE h.account_id=a.id AND h.state='active' AND h.stops_collection
		        AND h.effective_from <= $4 AND (h.effective_to IS NULL OR h.effective_to > $4)
		        AND (h.liability_id IS NULL OR h.liability_id=l.id))
		ORDER BY a.id, l.id, b.component`, account.Taxpayer, account.ID, pack.Currency, at)
	if err != nil {
		return nil, nil, err
	}
	accounts := make(map[string]sweepAccountInfo)
	var components []allocation.Component
	var info sweepAccountInfo
	var component allocation.Component
	var minor int64
	_, err = pgx.ForEachRow(rows, []any{&info.ID, &info.Reference, &info.TaxType,
		&component.LiabilityReference, &component.LiabilityType, &component.PeriodStart, &component.PeriodEnd,
		&component.DueDate, &component.Code, &minor}, func() error {
		accounts[info.Reference] = info
		component.AccountReference, component.TaxType = info.Reference, info.TaxType
		money, err := packMoney(pack, minor)
		if err != nil {
			return err
		}
		component.Open = money
		components = append(components, component)
		component = allocation.Component{}
		return nil
	})
	return components, accounts, err
}

func collectSweepComponents(rows pgx.Rows, pack *countrypack.Pack) ([]allocation.Component, error) {
	var components []allocation.Component
	var component allocation.Component
	var minor int64
	_, err := pgx.ForEachRow(rows, []any{&component.LiabilityReference, &component.LiabilityType,
		&component.PeriodStart, &component.PeriodEnd, &component.DueDate, &component.Code, &minor,
		&component.AccountReference, &component.TaxType}, func() error {
		money, err := packMoney(pack, minor)
		if err != nil {
			return err
		}
		component.Open = money
		components = append(components, component)
		component = allocation.Component{}
		return nil
	})
	return components, err
}

func packMoney(pack *countrypack.Pack, minor int64) (domain.Money, error) {
	return domain.NewMoney(pack.Currency, pack.FractionalDigits, minor)
}

func sweepCheckpoint(raw string) (int64, error) {
	if raw == "" {
		return 0, nil
	}
	after, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || after < 0 {
		return 0, domain.ErrInvalid
	}
	return after, nil
}

func loadSweepParams(ctx context.Context, tx pgx.Tx, runID int64) (sweepParams, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT params FROM accounting.job_run WHERE id=$1 AND kind=$2`,
		runID, creditSweepKind).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return sweepParams{}, domain.ErrNotFound
	}
	var params sweepParams
	if err != nil {
		return params, jobError(err)
	}
	err = json.Unmarshal(raw, &params)
	return params, err
}

func appendSweepResult(ctx context.Context, tx pgx.Tx, runID int64, result CreditSweepResult) error {
	allocations, err := json.Marshal(result.Allocations)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE accounting.job_run AS jr SET result = jsonb_build_object(
		'allocations', coalesce(jr.result->'allocations','[]'::jsonb) || $2::jsonb,
		'generated_left_out', coalesce((jr.result->>'generated_left_out')::bigint,0) + $3,
		'journal_lock_skipped', coalesce((jr.result->>'journal_lock_skipped')::bigint,0) + $4)
		WHERE jr.id=$1`, runID, allocations, result.GeneratedLeftOut, result.JournalLockSkipped)
	return err
}

func loadCreditSweepRun(ctx context.Context, db store.DBTX, id int64) (CreditSweepRun, error) {
	var run CreditSweepRun
	var paramsRaw, resultRaw []byte
	err := db.QueryRow(ctx, `SELECT `+jobColumns+`, params, result
		FROM accounting.job_run WHERE id=$1 AND kind=$2`, id, creditSweepKind).Scan(
		&run.ID, &run.Kind, &run.AsOf, &run.Cutoff, &run.PackVersion, &run.State,
		&run.Processed, &run.Failed, &run.Checkpoint, &run.StartedAt, &run.FinishedAt, &run.Revision,
		&paramsRaw, &resultRaw)
	if errors.Is(err, pgx.ErrNoRows) {
		return run, domain.ErrNotFound
	}
	if err != nil {
		return run, jobError(err)
	}
	var params sweepParams
	if err := json.Unmarshal(paramsRaw, &params); err != nil {
		return run, err
	}
	var result CreditSweepResult
	if err := json.Unmarshal(resultRaw, &result); err != nil {
		return run, err
	}
	run.TaxpayerReference = params.TaxpayerReference
	run.Preview = params.Preview
	run.Allocations = result.Allocations
	if run.Allocations == nil {
		run.Allocations = []SweepAllocation{}
	}
	run.GeneratedLeftOut = result.GeneratedLeftOut
	run.JournalLockSkipped = result.JournalLockSkipped
	return run, nil
}
