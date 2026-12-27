package accounting

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/allocation"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	allocationKind  = "allocation"
	creditAllocated = "credit_allocated" // Local liability history only.
)

type allocationPosting struct {
	poster            journalPoster
	tx                pgx.Tx
	journal           postedJournal
	day, effective    string
	grant             postingPart
	rules             []string
	liabilityID       int64
	businessReference string
	result            allocation.Result
}

// AllocationHandler spends only a new grant in its originating journal.
func AllocationHandler() MovementHandler {
	return MovementHandler{Kind: allocationKind, Handle: func(ctx context.Context, in MovementInstruction) error {
		if in.allocation == nil {
			return domain.ErrMalformedPayload
		}
		return in.allocation.post(ctx)
	}}
}

// The source entries have passed replay checks and taken the account lock.
// Append derived entries before hashing the journal. Keep EntryIDs aligned
// with the source instruction, including on a business-reference replay.
func (p journalPoster) allocateCredits(ctx context.Context, tx pgx.Tx, j postedJournal, resolved *resolvedJournal) error {
	for _, entry := range resolved.entries {
		for _, part := range entry.Parts {
			if part.Credit.CreditID == 0 {
				continue
			}
			post := allocationPosting{poster: p, tx: tx, journal: j, day: resolved.day, effective: entry.EffectiveOn, grant: part}
			err := p.service.DispatchMovement(ctx, MovementInstruction{Kind: allocationKind, Source: accountingSource, allocation: &post})
			if err != nil {
				return err
			}
			resolved.rules = append(resolved.rules, post.rules...)
		}
	}
	return nil
}

// applyAdvances spends advance credits earmarked for the assessment's period
// against that liability, oldest credit first.
func (p journalPoster) applyAdvances(ctx context.Context, tx pgx.Tx, j postedJournal, resolved *resolvedJournal, a advanceApplication) error {
	credits, err := advanceCredits(ctx, tx, p.pack, a)
	if err != nil {
		return err
	}
	for _, credit := range credits {
		post := allocationPosting{
			poster: p, tx: tx, journal: j, day: resolved.day, effective: credit.effectiveOn,
			grant: postingPart{Amount: credit.available, TaxType: a.taxType,
				Credit: postingTarget{AccountID: a.accountID, CreditID: credit.id}},
			liabilityID: a.liabilityID,
		}
		err := p.service.DispatchMovement(ctx, MovementInstruction{Kind: allocationKind, Source: accountingSource, allocation: &post})
		if err != nil {
			return err
		}
		resolved.rules = append(resolved.rules, post.rules...)
	}
	return nil
}

func (a *allocationPosting) post(ctx context.Context) error {
	open, ids, err := a.openComponents(ctx)
	if err != nil || len(open) == 0 {
		return err
	}
	policy := a.poster.pack.Accounting.Allocation
	order := allocation.Policy{ComponentOrder: policy.ComponentOrder}
	for _, tier := range policy.Tiers {
		order.Tiers = append(order.Tiers, allocation.Tier(tier))
	}
	var result allocation.Result
	if a.grant.Earmark != nil {
		result, err = allocation.AllocateEarmarked(open, a.grant.Amount, order, *a.grant.Earmark)
	} else {
		result, err = allocation.Allocate(open, a.grant.Amount, order)
	}
	if err != nil || len(result.Allocations) == 0 {
		a.result = result
		return err
	}
	a.result = result
	reference := a.businessReference
	if reference == "" {
		reference = fmt.Sprintf("allocation/CR-%d/%d", a.grant.Credit.CreditID, a.journal.ID)
	}
	entry := postingEntry{
		MovementInstruction: MovementInstruction{Kind: allocationKind, Source: accountingSource},
		BusinessReference:   reference, EffectiveOn: a.effective,
	}
	for _, item := range result.Allocations {
		entry.Parts = append(entry.Parts, postingPart{
			Amount: item.Amount, TaxType: a.grant.TaxType, Component: item.Component,
			Debit: a.grant.Credit, Credit: postingTarget{AccountID: a.grant.Credit.AccountID, LiabilityID: ids[item.LiabilityReference]},
		})
	}
	id, err := a.appendEntry(ctx, entry)
	if err != nil {
		return err
	}
	if err := a.record(ctx, id, entry.Parts); err != nil {
		return err
	}
	changes, err := updateSettlements(ctx, a.tx, id)
	if err != nil {
		return err
	}
	writer := audit.NewWriter(clock.NewFixedClock(a.journal.RecordedAt))
	for _, change := range changes {
		err := writer.WriteLocalHistory(ctx, a.tx, audit.HistoryRecord{
			Target: change.reference, TargetKind: "liability", TargetRevision: change.revision, PreviousRevision: change.revision - 1,
			PreviousState: change.previous, NextState: change.next, Action: creditAllocated,
			Actor: accountingSource, Channel: audit.ChannelService, Outcome: audit.OutcomeSuccess,
			CorrelationReference: entry.BusinessReference, BasisReference: a.journal.Reference,
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (a *allocationPosting) appendEntry(ctx context.Context, entry postingEntry) (int64, error) {
	entries := []postingEntry{entry}
	digests, err := a.poster.postingDigests(entries)
	if err != nil {
		return 0, err
	}
	resolved, rules, err := a.poster.resolveEntries(entries, a.day)
	if err != nil {
		return 0, err
	}
	a.rules = rules
	return insertPostingEntry(ctx, a.tx, a.journal.ID, resolved[0], a.poster.pack.Currency, digests[0])
}
