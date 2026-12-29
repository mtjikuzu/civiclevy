package accounting

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// RefundAgencyOffsetKind moves part of a refund payable to an agency's payable.
const RefundAgencyOffsetKind = "refund_agency_offset"

const (
	refundAgencyOffsetReversalKind = "refund_agency_offset_reversal"
	agencyUnknownRefusal           = "agency_unknown"
	offsetAbovePayableRefusal      = "offset_above_payable"
)

// RefundOffset is one agency offset taken from a refund payable.
type RefundOffset struct {
	AgencyCode           string `json:"agency_code"`
	AgencyClaimReference string `json:"agency_claim_reference"`
	Amount               string `json:"amount"`
}

// RefundOffsetApplied lists the offsets taken from a refund payable and the
// payable left after them.
type RefundOffsetApplied struct {
	PaymentReply
	RefundReference string         `json:"refund_reference"`
	Offsets         []RefundOffset `json:"offsets"`
	Payable         string         `json:"payable"`
}

type refundAgencyOffsetPosting struct {
	poster                                         journalPoster
	tx                                             pgx.Tx
	publish                                        func(context.Context, pgx.Tx, string, time.Time, RefundOffsetApplied) error
	root                                           refundRequest
	key                                            instructionKey
	reference, agencyCode, claimReference, eventID string
	at                                             time.Time
	amount                                         domain.Money
	minor, payableMinor                            int64
	payableRevision                                int
	digest                                         string
}

// OffsetAgency applies an agency claim against an approved, undisbursed refund.
func (s RefundReservations) OffsetAgency(ctx context.Context, service *Service, eventID string,
	in *paymentcontract.RefundAgencyOffset,
) error {
	if eventID == "" || in == nil || !paymentcontract.Valid(in) {
		return domain.ErrMalformedPayload
	}
	return s.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.applyAgencyOffset(ctx, tx, service, eventID, in)
	})
}

func (s RefundReservations) applyAgencyOffset(ctx context.Context, tx pgx.Tx, service *Service,
	eventID string, in *paymentcontract.RefundAgencyOffset,
) error {
	key := instructionKey{paymentcontract.Source, RefundAgencyOffsetKind, in.AgencyClaimReference}
	root, err := lockRefund(ctx, tx, in.RefundReference)
	if err != nil {
		return err
	}
	at := s.Clock.Now().UTC().Truncate(time.Microsecond)
	refuse := func(reason string) error {
		return key.refuse(ctx, tx, eventID, reason, refundKind, at, s.PublishRefusal)
	}
	amount, err := s.Pack.Money(in.Amount)
	if err != nil {
		return refuse("amount_scale_invalid")
	}
	digest := refundAgencyOffsetDigest(in, s.Pack.Currency, amount.MinorUnits())
	prior, err := key.lookup(ctx, tx)
	if err != nil || prior.digest == digest {
		return err
	}
	if prior.digest != "" {
		return refuse("instruction_reference_conflict")
	}
	if _, ok := s.Pack.AgencyPayableAccount(in.AgencyCode); !ok {
		return refuse(agencyUnknownRefusal)
	}
	minor, revision, err := lockRefundPayable(ctx, tx, in.RefundReference)
	if errors.Is(err, pgx.ErrNoRows) {
		return refuse("reservation_unknown")
	}
	if err != nil {
		return err
	}
	if root.state != approvedState {
		return refuse("reservation_unknown")
	}
	if amount.MinorUnits() > minor {
		return refuse(offsetAbovePayableRefusal)
	}
	publish := s.PublishOffset
	if publish == nil {
		publish = func(context.Context, pgx.Tx, string, time.Time, RefundOffsetApplied) error { return nil }
	}
	post := refundAgencyOffsetPosting{
		poster: journalPoster{service: service, pack: s.Pack, clock: clock.NewFixedClock(at)},
		tx:     tx, publish: publish, root: root, key: key,
		reference: in.RefundReference, agencyCode: in.AgencyCode, claimReference: in.AgencyClaimReference,
		eventID: eventID, at: at, amount: amount, minor: amount.MinorUnits(),
		payableMinor: minor, payableRevision: revision, digest: digest,
	}
	return service.DispatchMovement(ctx, MovementInstruction{
		Kind: RefundAgencyOffsetKind, Source: paymentcontract.Source, agencyOffset: &post,
	})
}

// lockRefundPayable reads the payable in the raised state under its row lock.
func lockRefundPayable(ctx context.Context, tx pgx.Tx, reference string) (int64, int, error) {
	var minor int64
	var revision int
	var state string
	err := tx.QueryRow(ctx, `SELECT amount_minor,revision,state FROM refund_payable
		WHERE refund_reference=$1 FOR UPDATE`, reference).Scan(&minor, &revision, &state)
	if err != nil {
		return 0, 0, err
	}
	if state != payableRaised {
		return 0, 0, pgx.ErrNoRows
	}
	return minor, revision, nil
}

func refundAgencyOffsetDigest(in *paymentcontract.RefundAgencyOffset, currency string, minor int64) string {
	content := fmt.Appendf(nil, "%q %q %q %q %d",
		in.RefundReference, in.AgencyCode, in.AgencyClaimReference, currency, minor)
	return fmt.Sprintf("%x", sha256.Sum256(content))
}

// RefundAgencyOffsetHandler posts one journal against a raised refund payable.
func RefundAgencyOffsetHandler() MovementHandler {
	return MovementHandler{Kind: RefundAgencyOffsetKind, Handle: func(ctx context.Context, in MovementInstruction) error {
		if in.agencyOffset == nil {
			return domain.ErrMalformedPayload
		}
		return in.agencyOffset.apply(ctx)
	}}
}

func (p journalPoster) refundAgencyOffsetRule(part postingPart, day string) (countrypack.PostingRule, error) {
	account, ok := p.pack.AgencyPayableAccount(part.AgencyCode)
	if !ok {
		return countrypack.PostingRule{}, countrypack.ErrMissingPolicy
	}
	refund, err := p.pack.ResolvePostingRule(countrypack.PostingKey{Kind: refundKind}, day)
	if err != nil {
		return countrypack.PostingRule{}, err
	}
	return countrypack.PostingRule{
		ID: RefundAgencyOffsetKind, PostingKey: countrypack.PostingKey{Kind: RefundAgencyOffsetKind},
		Debit: refund.Credit, Credit: account,
	}, nil
}

func (p *refundAgencyOffsetPosting) apply(ctx context.Context) error {
	day, err := p.poster.pack.LocalDay(p.at)
	if err != nil {
		return err
	}
	j, err := p.poster.postJournal(ctx, p.tx, journalRequest{
		Actor: paymentcontract.Source, Office: p.root.office, Correlation: p.eventID,
		Entries: []postingEntry{{
			MovementInstruction: MovementInstruction{Kind: RefundAgencyOffsetKind, Source: paymentcontract.Source},
			BusinessReference:   p.claimReference, EffectiveOn: day,
			Parts: []postingPart{{Amount: p.amount, AgencyCode: p.agencyCode}},
		}},
	})
	if err != nil {
		return err
	}
	remaining := p.payableMinor - p.minor
	if err := p.lowerPayable(ctx, remaining); err != nil {
		return err
	}
	if _, err := p.tx.Exec(ctx, `INSERT INTO refund_agency_offset
		(refund_reference,agency_claim_reference,agency_code,amount_minor,journal_id,applied_at)
		VALUES ($1,$2,$3,$4,$5,$6)`,
		p.reference, p.claimReference, p.agencyCode, p.minor, j.ID, p.at); err != nil {
		return err
	}
	if err := p.key.recordApplied(ctx, p.tx, p.digest, j.ID, j.RecordedAt); err != nil {
		return err
	}
	offsets, err := p.offsetsSoFar(ctx)
	if err != nil {
		return err
	}
	reply, err := p.reply(offsets, remaining)
	if err != nil {
		return err
	}
	if err := p.writeHistory(ctx, j, remaining); err != nil {
		return err
	}
	return p.publish(ctx, p.tx, p.eventID, p.at, reply)
}

func (p *refundAgencyOffsetPosting) lowerPayable(ctx context.Context, remaining int64) error {
	tag, err := p.tx.Exec(ctx, `UPDATE refund_payable SET amount_minor=$1,revision=revision+1
		WHERE refund_reference=$2 AND state=$3 AND revision=$4 AND amount_minor=$5`,
		remaining, p.reference, payableRaised, p.payableRevision, p.payableMinor)
	if err == nil && tag.RowsAffected() != 1 {
		return revisionConflict()
	}
	return err
}

func (p *refundAgencyOffsetPosting) offsetsSoFar(ctx context.Context) ([]RefundOffset, error) {
	rows, err := p.tx.Query(ctx, `SELECT agency_code,agency_claim_reference,amount_minor
		FROM refund_agency_offset WHERE refund_reference=$1 ORDER BY journal_id`, p.reference)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (RefundOffset, error) {
		var offset RefundOffset
		var minor int64
		if err := row.Scan(&offset.AgencyCode, &offset.AgencyClaimReference, &minor); err != nil {
			return offset, err
		}
		amount, err := packMoney(p.poster.pack, minor)
		if err != nil {
			return offset, err
		}
		offset.Amount = amount.String()
		return offset, nil
	})
}

func (p *refundAgencyOffsetPosting) reply(offsets []RefundOffset, remaining int64) (RefundOffsetApplied, error) {
	payable, err := packMoney(p.poster.pack, remaining)
	if err != nil {
		return RefundOffsetApplied{}, err
	}
	return RefundOffsetApplied{
		PaymentReply:    PaymentReply{domain.VersionOne("RefundOffsetApplied")},
		RefundReference: p.reference,
		Offsets:         offsets,
		Payable:         payable.String(),
	}, nil
}

func (p *refundAgencyOffsetPosting) writeHistory(ctx context.Context, j postedJournal, remaining int64) error {
	return audit.NewWriter(clock.NewFixedClock(p.at)).WriteLocalHistory(ctx, p.tx, audit.HistoryRecord{
		Target: p.reference, TargetKind: refundPayableTarget,
		TargetRevision: p.payableRevision + 1, PreviousRevision: p.payableRevision,
		ChangedFields: []string{amountMinorKey}, Action: RefundAgencyOffsetKind,
		Actor: paymentcontract.Source, Office: p.root.office, Channel: audit.ChannelService,
		Outcome: audit.OutcomeSuccess, CorrelationReference: p.eventID, BasisReference: j.Reference,
		Metadata: map[string]any{
			"agency_code": p.agencyCode, "agency_claim_reference": p.claimReference,
			amountMinorKey: p.minor, "payable_minor": remaining,
		},
	})
}
