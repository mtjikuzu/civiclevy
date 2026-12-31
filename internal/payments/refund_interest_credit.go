package payments

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	refundInterestCreditedAction = "refund_interest_credited"
	refundInterestNoticeKey      = "notice_reference"
)

type refundInterestCreditedPayload struct {
	domain.PayloadSchema
	RefundReference  string `json:"refund_reference"`
	DaysOfDelay      int    `json:"days_of_delay"`
	InterestCredited string `json:"interest_credited"`
	Payable          string `json:"payable"`
}

type refundInterestAnswerRecord struct {
	RefundReference  string `json:"refund_reference"`
	DaysOfDelay      int    `json:"days_of_delay"`
	InterestCredited string `json:"interest_credited"`
	Payable          string `json:"payable"`
}

func decodeRefundInterestCredited(event delivery.Event) (InstructionAnswer, bool, error) {
	var payload refundInterestCreditedPayload
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return InstructionAnswer{}, false, domain.ErrMalformedPayload
	}
	if err := checkAnswerSchema(payload.SchemaID, payload.SchemaVersion,
		accountingcontract.SchemaRefundInterestCredited); err != nil {
		return InstructionAnswer{}, false, err
	}
	if strings.TrimSpace(payload.RefundReference) == "" || event.Subject != payload.RefundReference ||
		payload.DaysOfDelay <= 0 || strings.TrimSpace(payload.InterestCredited) == "" ||
		strings.TrimSpace(payload.Payable) == "" {
		return InstructionAnswer{}, false, domain.ErrMalformedPayload
	}
	return InstructionAnswer{
		EventID: event.ID, Outcome: InstructionStateAnswered, Source: Source,
		Message: paymentcontract.RefundInterestAction, Reference: payload.RefundReference,
		InstructionReference: refundInterestInstructionReference(event.ID, payload.RefundReference),
		DaysOfDelay:          payload.DaysOfDelay,
		InterestCredited:     payload.InterestCredited,
		Payable:              payload.Payable,
	}, true, nil
}

func refundInterestInstructionReference(eventID, claim string) string {
	marker := "instruction:" + paymentcontract.RefundInterestAction + ":"
	index := strings.LastIndex(eventID, marker)
	if index < 0 {
		return ""
	}
	reference := eventID[index+len(marker):]
	if reference != claim && !strings.HasPrefix(reference, claim+":") {
		return ""
	}
	return reference
}

func (s refundClaims) answerInterest(ctx context.Context, tx pgx.Tx, a InstructionAnswer) error {
	if a.Outcome != InstructionStateAnswered {
		return nil
	}
	if s.pack == nil || s.writer == nil {
		return domain.ErrUnavailable
	}
	payable, err := s.pack.Money(a.Payable)
	if err != nil {
		return domain.ErrMalformedPayload
	}
	interest, err := s.pack.Money(a.InterestCredited)
	if err != nil {
		return domain.ErrMalformedPayload
	}
	if payable.MinorUnits() <= 0 || interest.MinorUnits() < 0 ||
		interest.MinorUnits() > payable.MinorUnits() || a.DaysOfDelay <= 0 {
		return domain.ErrMalformedPayload
	}
	var taxpayer string
	var revision int
	err = tx.QueryRow(ctx, `SELECT taxpayer,revision FROM payments.refund_claim WHERE reference=$1`,
		a.Reference).Scan(&taxpayer, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	record := audit.HistoryRecord{
		Target: a.Reference, TargetKind: refundClaimKind, TargetRevision: revision,
		Action: refundInterestCreditedAction, Actor: accountingActor,
		Channel: audit.ChannelService, Outcome: audit.OutcomeSuccess,
		ChangedFields:        []string{"days_of_delay", "interest_credited", "payable"},
		CorrelationReference: a.EventID, TaxpayerReference: taxpayer,
		Metadata: map[string]any{
			"payable_minor": payable.MinorUnits(), "interest_minor": interest.MinorUnits(),
			"days_of_delay": a.DaysOfDelay, refundInterestNoticeKey: a.InstructionReference,
		},
	}
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: record,
		After: refundInterestAnswerRecord{
			RefundReference: a.Reference, DaysOfDelay: a.DaysOfDelay,
			InterestCredited: interest.String(), Payable: payable.String(),
		},
	})
}

func refundInterestAnswerOutstanding(ctx context.Context, db store.DBTX, claim string) (bool, error) {
	var outstanding bool
	err := db.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM `+instructionTable+`
		WHERE source=$1 AND message=$2 AND state=$3
		  AND (reference = $4 OR reference LIKE $4 || ':%'))`,
		Source, paymentcontract.RefundInterestAction, InstructionStateSent, claim).Scan(&outstanding)
	return outstanding, err
}

func refundInterestAnswerPayable(ctx context.Context, db store.DBTX, claim, noticeRef string) (int64, bool, error) {
	var minor int64
	err := db.QueryRow(ctx, `SELECT (metadata->>'payable_minor')::bigint
		FROM core.history_record
		WHERE target=$1 AND target_kind=$2 AND action=$3
		  AND metadata->>$4 = $5
		ORDER BY id DESC LIMIT 1`,
		claim, refundClaimKind, refundInterestCreditedAction,
		refundInterestNoticeKey, noticeRef).Scan(&minor)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return minor, true, nil
}

func latestRefundInterestCredit(ctx context.Context, db store.DBTX, claim string) (int64, bool, error) {
	var minor int64
	err := db.QueryRow(ctx, `SELECT (metadata->>'interest_minor')::bigint
		FROM core.history_record
		WHERE target=$1 AND target_kind=$2 AND action=$3
		ORDER BY id DESC LIMIT 1`,
		claim, refundClaimKind, refundInterestCreditedAction).Scan(&minor)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return minor, true, nil
}
