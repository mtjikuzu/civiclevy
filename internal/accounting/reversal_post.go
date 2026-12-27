package accounting

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	allocationReversed  = "allocation_reversed" // Local liability history only.
	liabilityTargetKind = "liability"
)

type reversalPosting struct {
	tx      pgx.Tx
	action  RequestAction
	payload reversal
}

func (s *Service) postReversal(ctx context.Context, tx pgx.Tx, action RequestAction, r reversal) error {
	var kind, source string
	err := tx.QueryRow(ctx, `SELECT e.kind,e.source FROM ledger_entry e
		JOIN ledger_journal j ON j.id=e.journal_id
		WHERE j.journal_reference=$1 AND e.business_reference=$2
		ORDER BY e.id LIMIT 1`, r.Journal, r.Business).Scan(&kind, &source)
	if errors.Is(err, pgx.ErrNoRows) {
		return entryUnknownIssue()
	}
	if err != nil {
		return err
	}
	pair, ok := s.OfficerReversal(kind, source)
	if !ok {
		return kindNotReversibleIssue()
	}
	return s.DispatchMovement(ctx, MovementInstruction{Kind: pair, Source: accountingSource,
		reverse: &reversalPosting{tx: tx, action: action, payload: r}})
}

type allocationRelease struct {
	allocationID, creditID, liabilityID, accountID int64
	amountMinor                                    int64
	component, policy, effectiveOn, taxType        string
}

type reversalAllocationRow struct {
	entryIndex                          int
	allocationID, creditID, liabilityID int64
	amountMinor                         int64
	component, policy                   string
}

func (s *Requests) applyReversal(ctx context.Context, in MovementInstruction) error {
	post := in.reverse
	if post == nil {
		return domain.ErrMalformedPayload
	}
	tx, action, payload := post.tx, post.action, post.payload
	target, err := s.prepareReversalTarget(ctx, tx, in.Kind, payload, action.Actor)
	if err != nil {
		return err
	}
	releases, err := reversalAllocationReleases(ctx, tx, target)
	if err != nil {
		return err
	}
	resolved, allocationRows, err := s.buildReversalJournal(ctx, tx, in, action, target, releases)
	if err != nil {
		return err
	}
	postings := make([]postingEntry, len(resolved.entries))
	for i := range resolved.entries {
		postings[i] = resolved.entries[i].postingEntry
	}
	poster := journalPoster{pack: s.pack, clock: s.clock}
	j, err := poster.recordJournal(ctx, tx, journalRequest{
		Actor: action.Actor.ID, Office: string(action.Actor.Office),
		Correlation: action.Correlation, Voucher: action.Request.VoucherNumber,
		Entries: postings, RecalculationCause: reversalKind,
	}, resolved)
	if err != nil {
		return reversalPostingError(err)
	}
	return s.recordReversalAllocations(ctx, tx, j, allocationRows)
}

func (s *Requests) prepareReversalTarget(ctx context.Context, tx pgx.Tx, kind string,
	payload reversal, actor auth.Principal,
) (reversalTarget, error) {
	target, found, err := s.reversalTarget(ctx, tx, payload.Journal, payload.Business, actor)
	if err != nil {
		return reversalTarget{}, err
	}
	if !found {
		return reversalTarget{}, entryUnknownIssue()
	}
	if err := checkReversalTarget(target, kind); err != nil {
		return reversalTarget{}, err
	}
	if err := lockReversalTarget(ctx, tx, target, s.pack.Currency); err != nil {
		return reversalTarget{}, err
	}
	return target, nil
}

func checkReversalTarget(target reversalTarget, kind string) error {
	pair, ok := reversalPair(target.kind, target.source)
	if !ok || pair != kind {
		return kindNotReversibleIssue()
	}
	if target.reversed {
		return entryAlreadyReversedConflict()
	}
	return nil
}

func lockReversalTarget(ctx context.Context, tx pgx.Tx, target reversalTarget, currency string) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`,
		fmt.Sprintf("accounting.reverse-entry:%d", target.entryID)); err != nil {
		return err
	}
	var reversed bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM ledger_entry WHERE reverses_entry_id=$1)`,
		target.entryID).Scan(&reversed); err != nil {
		return err
	}
	if reversed {
		return entryAlreadyReversedConflict()
	}
	seen := make(map[int64]bool)
	var ids []int64
	for _, l := range target.lines {
		if l.accountID != 0 && !seen[l.accountID] {
			seen[l.accountID] = true
			ids = append(ids, l.accountID)
		}
	}
	slices.Sort(ids)
	return lockPostingAccounts(ctx, tx, ids, currency)
}

func (s *Requests) buildReversalJournal(ctx context.Context, tx pgx.Tx, in MovementInstruction,
	action RequestAction, target reversalTarget, releases []allocationRelease,
) (resolvedJournal, []reversalAllocationRow, error) {
	at := s.clock.Now().UTC().Truncate(time.Microsecond)
	day, err := s.pack.LocalDay(at)
	if err != nil {
		return resolvedJournal{}, nil, err
	}
	poster := journalPoster{pack: s.pack, clock: s.clock}
	resolved := resolvedJournal{at: at, day: day}
	var rows []reversalAllocationRow
	for _, rel := range releases {
		row, err := s.appendReleaseReversal(&resolved, poster, rel, day)
		if err != nil {
			return resolvedJournal{}, nil, err
		}
		rows = append(rows, row)
	}
	mainIndex, err := appendMainReversal(&resolved, s.pack, in, action, target, day)
	if err != nil {
		return resolvedJournal{}, nil, err
	}
	origAllocs, err := originalAllocationRows(ctx, tx, target.entryID)
	if err != nil {
		return resolvedJournal{}, nil, err
	}
	for _, row := range origAllocs {
		rows = append(rows, reversalAllocationRow{
			entryIndex: mainIndex, allocationID: row.id,
			creditID: row.creditID, liabilityID: row.liabilityID,
			amountMinor: row.amountMinor, component: row.component, policy: row.policy,
		})
	}
	if err := reverseTargetRecognition(&resolved, poster, target, origAllocs, day); err != nil {
		return resolvedJournal{}, nil, err
	}
	return resolved, rows, nil
}

// appendReleaseReversal reverses one released allocation, and the plan
// interest that it recognised, ahead of the reversal itself.
func (s *Requests) appendReleaseReversal(resolved *resolvedJournal, poster journalPoster, rel allocationRelease,
	day string,
) (reversalAllocationRow, error) {
	entry, err := allocationReversalEntry(s.pack, rel)
	if err != nil {
		return reversalAllocationRow{}, err
	}
	if err := appendResolvedReversal(resolved, poster, entry, day); err != nil {
		return reversalAllocationRow{}, err
	}
	row := reversalAllocationRow{
		entryIndex: len(resolved.entries) - 1, allocationID: rel.allocationID,
		creditID: rel.creditID, liabilityID: rel.liabilityID,
		amountMinor: rel.amountMinor, component: rel.component, policy: rel.policy,
	}
	recognised, err := recognitionReversal(s.pack, rel)
	if err != nil {
		return row, err
	}
	return row, appendResolvedReversals(resolved, poster, recognised, day)
}

// An allocation reversed on its own takes back the interest it recognised.
func reverseTargetRecognition(resolved *resolvedJournal, poster journalPoster, target reversalTarget,
	allocations []originalAllocation, day string,
) error {
	if target.kind != allocationKind {
		return nil
	}
	taxType := ""
	if len(target.lines) > 0 {
		taxType = target.lines[0].taxType
	}
	for _, row := range allocations {
		recognised, err := recognitionReversal(poster.pack, allocationRelease{allocationID: row.id,
			amountMinor: row.amountMinor, component: row.component, effectiveOn: target.effectiveOn, taxType: taxType})
		if err != nil {
			return err
		}
		if err := appendResolvedReversals(resolved, poster, recognised, day); err != nil {
			return err
		}
	}
	return nil
}

func appendResolvedReversals(resolved *resolvedJournal, poster journalPoster, entries []postingEntry, day string) error {
	for _, entry := range entries {
		if err := appendResolvedReversal(resolved, poster, entry, day); err != nil {
			return err
		}
	}
	return nil
}

func appendResolvedReversal(resolved *resolvedJournal, poster journalPoster, entry postingEntry, day string) error {
	digests, err := poster.postingDigests([]postingEntry{entry})
	if err != nil {
		return err
	}
	entries, rules, err := poster.resolveEntries([]postingEntry{entry}, day)
	if err != nil {
		return err
	}
	resolved.entries = append(resolved.entries, entries[0])
	resolved.digests = append(resolved.digests, digests[0])
	resolved.rules = append(resolved.rules, rules...)
	return nil
}

func appendMainReversal(resolved *resolvedJournal, pack *countrypack.Pack, in MovementInstruction,
	action RequestAction, target reversalTarget, day string,
) (int, error) {
	lines, err := reverseLedgerLines(target.lines)
	if err != nil {
		return 0, err
	}
	effective, err := time.Parse(time.DateOnly, target.effectiveOn)
	if err != nil {
		return 0, err
	}
	rule, err := pack.ResolvePostingRule(countrypack.PostingKey{Kind: in.Kind}, day)
	if err != nil {
		return 0, err
	}
	entry := postingEntry{
		MovementInstruction: in,
		BusinessReference:   action.Request.Reference,
		EffectiveOn:         target.effectiveOn,
		ReversesEntryID:     &target.entryID,
	}
	resolved.entries = append(resolved.entries, resolvedEntry{postingEntry: entry, effective: effective, lines: lines})
	resolved.digests = append(resolved.digests, fmt.Sprintf("%x", sha256.Sum256(action.Request.Payload)))
	resolved.rules = append(resolved.rules, rule.ID)
	return len(resolved.entries) - 1, nil
}

func allocationReversalEntry(pack *countrypack.Pack, rel allocationRelease) (postingEntry, error) {
	amount, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, rel.amountMinor)
	if err != nil {
		return postingEntry{}, err
	}
	return postingEntry{
		MovementInstruction: MovementInstruction{Kind: allocationReversalKind, Source: accountingSource},
		BusinessReference:   fmt.Sprintf("allocation/reversal/%d", rel.allocationID),
		EffectiveOn:         rel.effectiveOn,
		Parts: []postingPart{{
			Amount: amount, TaxType: rel.taxType, Component: rel.component,
			Debit:  postingTarget{AccountID: rel.accountID, LiabilityID: rel.liabilityID},
			Credit: postingTarget{AccountID: rel.accountID, CreditID: rel.creditID},
		}},
	}, nil
}

type creditDelta struct{ spent, granted int64 }

func reversalAllocationReleases(ctx context.Context, tx pgx.Tx, target reversalTarget) ([]allocationRelease, error) {
	deltas := creditReversalDeltas(target.lines)
	ids := make([]int64, 0, len(deltas))
	for id := range deltas {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var releases []allocationRelease
	for _, creditID := range ids {
		selected, err := releasesForCredit(ctx, tx, creditID, deltas[creditID])
		if err != nil {
			return nil, err
		}
		releases = append(releases, selected...)
	}
	return releases, nil
}

func creditReversalDeltas(lines []reversalLine) map[int64]creditDelta {
	deltas := make(map[int64]creditDelta)
	for _, l := range lines {
		if l.creditID == 0 {
			continue
		}
		d := deltas[l.creditID]
		if l.side == creditSide {
			d.spent += l.amountMinor
		} else {
			d.granted += l.amountMinor
		}
		deltas[l.creditID] = d
	}
	return deltas
}

func releasesForCredit(ctx context.Context, tx pgx.Tx, creditID int64, delta creditDelta) ([]allocationRelease, error) {
	needed, err := creditReleaseNeeded(ctx, tx, creditID, delta)
	if err != nil || needed <= 0 {
		return nil, err
	}
	candidates, err := liveAllocationRowsForCredit(ctx, tx, creditID)
	if err != nil {
		return nil, err
	}
	return selectReleases(candidates, needed), nil
}

func creditReleaseNeeded(ctx context.Context, tx pgx.Tx, creditID int64, delta creditDelta) (int64, error) {
	var spent, granted int64
	err := tx.QueryRow(ctx, `SELECT spent_minor,granted_minor FROM credit_balance WHERE credit_id=$1`, creditID).
		Scan(&spent, &granted)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return spent + delta.spent - granted - delta.granted, nil
}

func liveAllocationRowsForCredit(ctx context.Context, tx pgx.Tx, creditID int64) ([]allocationRelease, error) {
	rows, err := tx.Query(ctx, `SELECT a.id,a.credit_id,a.liability_id,a.component,a.amount_minor,
		a.policy::text,e.effective_on::text,c.account_id,ta.tax_type
		FROM allocation a JOIN ledger_entry e ON e.id=a.entry_id
		JOIN credit c ON c.id=a.credit_id JOIN taxpayer_account ta ON ta.id=c.account_id
		WHERE a.credit_id=$1 AND a.reverses_allocation_id IS NULL
		  AND NOT EXISTS (SELECT 1 FROM allocation r WHERE r.reverses_allocation_id=a.id)
		ORDER BY a.id DESC`, creditID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (allocationRelease, error) {
		var rel allocationRelease
		err := row.Scan(&rel.allocationID, &rel.creditID, &rel.liabilityID, &rel.component,
			&rel.amountMinor, &rel.policy, &rel.effectiveOn, &rel.accountID, &rel.taxType)
		return rel, err
	})
}

func selectReleases(candidates []allocationRelease, needed int64) []allocationRelease {
	var releases []allocationRelease
	var released int64
	for _, candidate := range candidates {
		if released >= needed {
			break
		}
		releases = append(releases, candidate)
		released += candidate.amountMinor
	}
	return releases
}

type originalAllocation struct {
	id, creditID, liabilityID, amountMinor int64
	component, policy                      string
}

func originalAllocationRows(ctx context.Context, tx pgx.Tx, entryID int64) ([]originalAllocation, error) {
	rows, err := tx.Query(ctx, `SELECT id,credit_id,liability_id,component,amount_minor,policy::text
		FROM allocation WHERE entry_id=$1 ORDER BY id`, entryID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (originalAllocation, error) {
		var a originalAllocation
		err := row.Scan(&a.id, &a.creditID, &a.liabilityID, &a.component, &a.amountMinor, &a.policy)
		return a, err
	})
}

func (s *Requests) recordReversalAllocations(ctx context.Context, tx pgx.Tx, j postedJournal, rows []reversalAllocationRow) error {
	touched := make(map[int]bool)
	for _, row := range rows {
		entryID := j.EntryIDs[row.entryIndex]
		_, err := tx.Exec(ctx, `INSERT INTO allocation
			(entry_id,credit_id,liability_id,component,amount_minor,policy,reverses_allocation_id)
			VALUES ($1,$2,$3,$4,$5,$6::jsonb,$7)`,
			entryID, row.creditID, row.liabilityID, row.component, row.amountMinor, row.policy, row.allocationID)
		if err != nil {
			return reversalPostingError(err)
		}
		touched[row.entryIndex] = true
	}
	for index := range len(j.EntryIDs) {
		if !touched[index] {
			continue
		}
		if err := recordReversedSettlement(ctx, tx, j, j.EntryIDs[index]); err != nil {
			return err
		}
	}
	return nil
}

func recordReversedSettlement(ctx context.Context, tx pgx.Tx, j postedJournal, entryID int64) error {
	changes, err := updateSettlements(ctx, tx, entryID)
	if err != nil {
		return err
	}
	return recordReleaseHistory(ctx, tx, j, changes)
}

func recordReleaseHistory(ctx context.Context, tx pgx.Tx, j postedJournal, changes []settlementChange) error {
	writer := audit.NewWriter(clock.NewFixedClock(j.RecordedAt))
	for _, change := range changes {
		err := writer.WriteLocalHistory(ctx, tx, audit.HistoryRecord{
			Target: change.reference, TargetKind: liabilityTargetKind, TargetRevision: change.revision,
			PreviousRevision: change.revision - 1, PreviousState: change.previous, NextState: change.next,
			Action: allocationReversed, Actor: accountingSource, Channel: audit.ChannelService,
			CorrelationReference: j.Reference, BasisReference: j.Reference, Outcome: audit.OutcomeSuccess,
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func reversalPostingError(err error) error {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		return err
	}
	switch pgErr.ConstraintName {
	case "ledger_reversed_once":
		return entryAlreadyReversedConflict()
	case "ledger_movement_key", "allocation_reversed_once":
		return domain.NewConflict(domain.ReasonInvalidState, businessReferencePointer, "The reversal conflicts with an existing entry.")
	}
	return err
}
