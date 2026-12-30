package payments

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/payments/risk"
)

// Refund audit sampling identifiers.
const (
	RefundAuditSampledAction = "refund_audit_sampled"
	RefundAuditSampledType   = paymentcontract.TypePrefix + RefundAuditSampledAction
	SchemaRefundAuditSampled = "RefundAuditSampled"
	RefundSettledAction      = "refund_settled"

	refundAuditSampledEventPrefix = RefundAuditSampledAction + ":"
	refundAuditSampleScale        = 9
	refundSettledSchema           = "RefundSettled"
)

// RefundAuditSampled announces a paid green refund claim selected for audit
// sampling.
type RefundAuditSampled struct {
	SchemaID        string `json:"schema_id"`
	SchemaVersion   int    `json:"schema_version"`
	RefundReference string `json:"refund_reference"`
	Score           int    `json:"score"`
	Lane            string `json:"lane"`
	PackVersion     string `json:"pack_version"`
}

// PaidRefundAudit samples released green claims for audit once the ledger
// confirms the refund is paid.
type PaidRefundAudit struct {
	db    *Store
	pack  *countrypack.Pack
	clock clock.Clock
}

// NewPaidRefundAudit builds the paid refund audit sampler.
func NewPaidRefundAudit(db *Store, pack *countrypack.Pack, c clock.Clock) *PaidRefundAudit {
	if c == nil {
		c = clock.RealClock{}
	}
	return &PaidRefundAudit{db: db, pack: pack, clock: c}
}

func (a *PaidRefundAudit) ready() error {
	if a == nil || a.db == nil || a.pack == nil || a.clock == nil {
		return domain.ErrUnavailable
	}
	return nil
}

// Consume handles Accounting's settlement of a paid refund. The claim
// reference determines whether the claim is sampled, so repeated deliveries
// select the same claims and publish at most one event.
func (a *PaidRefundAudit) Consume(ctx context.Context, event delivery.Event) error {
	if err := a.ready(); err != nil {
		return err
	}
	reference, err := decodeRefundSettledEvent(event)
	if err != nil {
		return err
	}
	sampled, err := refundAuditSample(reference, a.pack.Payments.Risk.AuditSampleRate)
	if err != nil || !sampled {
		return err
	}
	at := a.clock.Now().UTC().Truncate(time.Microsecond)
	return a.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return publishRefundAuditSampled(ctx, tx, reference, at)
	})
}

func decodeRefundSettledEvent(event delivery.Event) (string, error) {
	if event.Source != accountingcontract.Source {
		return "", fmt.Errorf("%w: unsupported refund settlement source %q",
			domain.ErrMalformedPayload, event.Source)
	}
	action := event.Action
	if action == "" {
		action, _ = strings.CutPrefix(event.Type, accountingcontract.EventType(""))
	}
	if action != RefundSettledAction {
		return "", fmt.Errorf("%w: unsupported refund settlement action %q",
			domain.ErrMalformedPayload, event.Type)
	}
	var payload struct {
		SchemaID         string `json:"schema_id"`
		SchemaVersion    int    `json:"schema_version"`
		RefundReference  string `json:"refund_reference"`
		JournalReference string `json:"journal_reference"`
	}
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return "", fmt.Errorf("%w: decode refund settlement: %w", domain.ErrMalformedPayload, err)
	}
	if err := checkAnswerSchema(payload.SchemaID, payload.SchemaVersion, refundSettledSchema); err != nil {
		return "", err
	}
	if strings.TrimSpace(payload.RefundReference) == "" ||
		payload.RefundReference != event.Subject || strings.TrimSpace(payload.JournalReference) == "" {
		return "", domain.ErrMalformedPayload
	}
	return payload.RefundReference, nil
}

func refundAuditSample(claimReference, rate string) (bool, error) {
	if rate == "" {
		return false, nil
	}
	if _, err := domain.ParseDecimal(rate, refundAuditSampleScale); err != nil {
		return false, fmt.Errorf("refund audit sample rate: %w", err)
	}
	ratio, ok := new(big.Rat).SetString(rate)
	if !ok || ratio.Sign() < 0 || ratio.Cmp(big.NewRat(1, 1)) > 0 {
		return false, errors.New("refund audit sample rate is outside zero to one")
	}
	if ratio.Sign() == 0 {
		return false, nil
	}
	if ratio.Cmp(big.NewRat(1, 1)) == 0 {
		return true, nil
	}
	sum := sha256.Sum256([]byte(claimReference))
	point := new(big.Int).SetBytes(sum[:8])
	threshold := new(big.Int).Mul(ratio.Num(), new(big.Int).Lsh(big.NewInt(1), 64))
	threshold.Quo(threshold, ratio.Denom())
	return point.Cmp(threshold) < 0, nil
}

func publishRefundAuditSampled(ctx context.Context, tx pgx.Tx, reference string, at time.Time) error {
	var score, revision int
	var lane, packVersion, state string
	err := tx.QueryRow(ctx, `SELECT rs.score, rs.lane, rs.pack_version, rc.state, rc.revision
		FROM payments.refund_claim rc
		JOIN payments.risk_score rs ON rs.claim_reference = rc.reference
		WHERE rc.reference = $1`, reference).Scan(
		&score, &lane, &packVersion, &state, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if lane != risk.LaneGreen || !refundReleasedForAudit(state) {
		return nil
	}
	eventID := refundAuditSampledEventPrefix + reference
	var exists bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM payments.outbox WHERE event_id = $1)`, eventID).
		Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	payload := RefundAuditSampled{
		SchemaID: SchemaRefundAuditSampled, SchemaVersion: 1,
		RefundReference: reference, Score: score, Lane: lane, PackVersion: packVersion,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode refund audit sample: %w", err)
	}
	return appendPaymentEvent(ctx, tx, Event{
		ID: eventID, Type: RefundAuditSampledType, Subject: reference,
		Time: at.UTC(), Data: data,
	}, revision)
}

func refundReleasedForAudit(state string) bool {
	switch state {
	case "", refundSubmitted, refundVerifying, refundReserved, refundRefused,
		refundPendingApproval, RefundClaimStateWithdrawn, RefundClaimStateRejected:
		return false
	default:
		return true
	}
}
