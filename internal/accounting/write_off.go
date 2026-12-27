package accounting

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/approval"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const writeOffKind = "write_off"

type writeOffForm struct {
	Tier string `json:"tier"`
}

type writeOff struct {
	writeOffForm
	Liability string `json:"liability_reference"`
	Account   string `json:"account_reference"`
	Open      string `json:"open_amount"`
}

func tierUnknown() error {
	return requestIssues{{Pointer: "/tier", Reason: "tier_unknown", Detail: "Choose a write-off tier from the pack."}}
}

func nothingToWriteOff() error {
	return requestIssues{{Pointer: "/liability", Reason: "nothing_to_write_off", Detail: "The liability has no open amount to write off."}}
}

func liabilityUnderHold() error {
	return domain.NewConflict(domain.ReasonLiabilityUnderHold, "/liability", "The liability is under an active hold.")
}

func (s *Requests) writeOffVoucherKey(w writeOff) (string, error) {
	if _, ok := s.pack.Accounting.WriteOffs.Tiers[w.Tier]; !ok {
		return "", tierUnknown()
	}
	return "write_off_" + strings.ToLower(w.Tier), nil
}

func (s *Requests) writeOffApproval(w writeOff) (approval.Review, error) {
	if _, ok := s.pack.Accounting.WriteOffs.Tiers[w.Tier]; !ok {
		return approval.Review{}, tierUnknown()
	}
	return s.pack.WriteOffApproval(w.Tier)
}

func (s *Requests) validateWriteOff(ctx context.Context, tx pgx.Tx, action RequestAction, w writeOff) error {
	_, err := s.writeOffPlan(ctx, tx, action, w, s.clock.Now())
	return err
}

type writeOffPlan struct {
	liabilityID  int64
	tier         string
	extinguishes bool
	parts        []postingPart
	total        int64
}

func (s *Requests) writeOffPlan(ctx context.Context, tx pgx.Tx, action RequestAction, w writeOff, at time.Time) (writeOffPlan, error) {
	tier, ok := s.pack.Accounting.WriteOffs.Tiers[w.Tier]
	if !ok {
		return writeOffPlan{}, tierUnknown()
	}
	t, err := s.writeOffTarget(ctx, tx, w.Liability, action.Actor.Office)
	if err != nil {
		return writeOffPlan{}, err
	}
	if t.account != w.Account || t.taxpayer != action.Request.Taxpayer {
		return writeOffPlan{}, domain.ErrNotFound
	}
	components, err := t.openComponents(ctx, tx)
	if err != nil {
		return writeOffPlan{}, err
	}
	var total int64
	for _, c := range components {
		total += c.minor
	}
	if total == 0 {
		return writeOffPlan{}, nothingToWriteOff()
	}
	held, err := liabilityUnderActiveHold(ctx, tx, t.AccountID, t.LiabilityID, at)
	if err != nil {
		return writeOffPlan{}, err
	}
	if held {
		return writeOffPlan{}, liabilityUnderHold()
	}
	plan := writeOffPlan{liabilityID: t.LiabilityID, tier: w.Tier, extinguishes: tier.Extinguishes, total: total}
	for _, c := range components {
		amount, err := domain.NewMoney(s.pack.Currency, s.pack.FractionalDigits, c.minor)
		if err != nil {
			return writeOffPlan{}, err
		}
		plan.parts = append(plan.parts, postingPart{Amount: amount, TaxType: t.taxType, Component: c.component,
			Credit: postingTarget{AccountID: t.AccountID, LiabilityID: t.LiabilityID}})
	}
	return plan, nil
}

type writeOffPosting struct {
	service *Service
	tx      pgx.Tx
	action  RequestAction
	payload writeOff
}

func (s *Service) postWriteOff(ctx context.Context, tx pgx.Tx, action RequestAction, w writeOff) error {
	return s.DispatchMovement(ctx, MovementInstruction{Kind: writeOffKind, Source: accountingSource,
		writeOff: &writeOffPosting{s, tx, action, w}})
}

func (s *Requests) applyWriteOff(ctx context.Context, in MovementInstruction) error {
	post := in.writeOff
	if post == nil {
		return domain.ErrMalformedPayload
	}
	action := post.action
	at := s.clock.Now()
	plan, err := s.writeOffPlan(ctx, post.tx, action, post.payload, at)
	if err != nil {
		return err
	}
	day, err := s.pack.LocalDay(at)
	if err != nil {
		return err
	}
	entry := postingEntry{MovementInstruction: in, BusinessReference: action.Request.Reference,
		EffectiveOn: day, Parts: plan.parts}
	p := journalPoster{service: post.service, pack: s.pack, clock: clock.NewFixedClock(at)}
	j, err := p.postJournal(ctx, post.tx, journalRequest{Actor: action.Actor.ID, Office: string(action.Actor.Office),
		Correlation: action.Correlation, Voucher: action.Request.VoucherNumber, Entries: []postingEntry{entry},
		WrittenOffLiability: plan.liabilityID})
	if err != nil {
		return err
	}
	_, err = post.tx.Exec(ctx, `INSERT INTO write_off (liability_id, tier, extinguishes, amount_minor, entry_id)
		VALUES ($1,$2,$3,$4,$5)`, plan.liabilityID, plan.tier, plan.extinguishes, plan.total, j.EntryIDs[0])
	return err
}

// settleWrittenOffLiability derives the settlement state from the new lines
// before settlement changes publish.
func (p journalPoster) settleWrittenOffLiability(ctx context.Context, tx pgx.Tx, j postedJournal, id int64, businessRef string) error {
	if id == 0 {
		return nil
	}
	var reference, previous string
	var revision int
	if err := tx.QueryRow(ctx, `SELECT liability_reference, settlement, revision
		FROM liability WHERE id=$1 FOR UPDATE`, id).Scan(&reference, &previous, &revision); err != nil {
		return err
	}
	var open bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM liability_balance
		WHERE liability_id=$1 AND debit_minor>credit_minor)`, id).Scan(&open); err != nil {
		return err
	}
	next := liabilitySettled
	if open {
		next = liabilityPartSettled
	}
	if next == previous {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE liability SET settlement=$2, revision=$3
		WHERE id=$1 AND revision=$4`, id, next, revision+1, revision); err != nil {
		return err
	}
	return audit.NewWriter(clock.NewFixedClock(j.RecordedAt)).WriteLocalHistory(ctx, tx, audit.HistoryRecord{
		Target: reference, TargetKind: liabilityTargetKind, TargetRevision: revision + 1, PreviousRevision: revision,
		PreviousState: previous, NextState: next, Action: writeOffKind,
		Actor: accountingSource, Channel: audit.ChannelService, Outcome: audit.OutcomeSuccess,
		CorrelationReference: businessRef, BasisReference: j.Reference,
	})
}
