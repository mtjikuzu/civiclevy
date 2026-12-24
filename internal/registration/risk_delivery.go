package registration

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/external"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	riskRecipient = "risk"
	riskPurpose   = "registration review"

	riskDeliveryPending      = "pending"
	riskDeliveryAcknowledged = "acknowledged"
	riskDeliveryWithheld     = "withheld"

	riskDeliveryFailed   = "failed"
	riskDeliveryFaultAck = "ack_lost"

	defaultRiskRetryDelay = time.Minute
)

// RiskDelivery is one stable logical review event persisted with its
// registration. Retries reuse the same event reference.
type RiskDelivery struct {
	EventReference      string     `json:"event_reference"`
	Application         string     `json:"application"`
	ApplicationRevision int        `json:"application_revision"`
	Subject             string     `json:"subject"`
	Revision            int        `json:"revision"`
	TraderID            string     `json:"trader_id"`
	Recipient           string     `json:"recipient"`
	Purpose             string     `json:"purpose"`
	Reasons             []string   `json:"review_reasons"`
	AssessmentTime      time.Time  `json:"assessment_time"`
	PackVersion         string     `json:"pack_version"`
	Office              string     `json:"office,omitempty"`
	State               string     `json:"state"`
	Attempts            int        `json:"attempts"`
	NextRetry           *time.Time `json:"next_retry,omitempty"`
	WithholdingReason   string     `json:"withholding_reason,omitempty"`
	WithheldAt          *time.Time `json:"withheld_at,omitempty"`
	AcknowledgedAt      *time.Time `json:"acknowledged_at,omitempty"`
	ReceiptReference    string     `json:"receipt_reference,omitempty"`
	CreatedAt           time.Time  `json:"created_at"`
	UpdatedAt           time.Time  `json:"updated_at"`
}

// RiskDeliveryAttempt records one delivery attempt or retry.
type RiskDeliveryAttempt struct {
	ID               int64      `json:"id"`
	EventReference   string     `json:"event_reference"`
	AttemptNumber    int        `json:"attempt"`
	Outcome          string     `json:"outcome"`
	Reason           string     `json:"reason,omitempty"`
	BasisReference   string     `json:"basis_reference,omitempty"`
	ReceiptReference string     `json:"receipt_reference,omitempty"`
	AttemptedAt      time.Time  `json:"attempted_at"`
	NextRetry        *time.Time `json:"next_retry,omitempty"`
}

// RiskDeliveryReceipt records the acknowledgement receipt for one logical event.
type RiskDeliveryReceipt struct {
	EventReference   string    `json:"event_reference"`
	ReceiptReference string    `json:"receipt_reference"`
	AcknowledgedAt   time.Time `json:"acknowledged_at"`
}

// RiskDeliveryProcessingResult reports due delivery retries that were attempted.
type RiskDeliveryProcessingResult struct {
	Processed  int            `json:"processed"`
	Deliveries []RiskDelivery `json:"deliveries,omitempty"`
}

// ErrRiskAcknowledgementLost models a receiver that persisted the event but
// whose acknowledgement was lost before the sender recorded it.
var ErrRiskAcknowledgementLost = errors.New("risk receiver acknowledgement lost")

type riskReceiverFaults struct {
	mu    sync.Mutex
	fault string
}

func (r *riskReceiverFaults) set(fault string) {
	r.mu.Lock()
	r.fault = fault
	r.mu.Unlock()
}

func (r *riskReceiverFaults) get() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fault
}

type riskAttemptResult struct {
	outcome   string
	reason    string
	basis     string
	receipt   string
	nextRetry *time.Time
}

type jointRiskReceiver struct {
	db    store.DBTX
	clock interface{ Now() time.Time }
	fault string
}

func (r *jointRiskReceiver) Receive(ctx context.Context, correlation string, fields map[string]string) error {
	if r.fault == CheckOutcomeUnavailable {
		return ErrProviderUnavailable
	}
	if correlation == "" || fields["event_reference"] != correlation {
		return fmt.Errorf("risk receiver event reference mismatch")
	}
	reasons := splitReviewReasons(fields["review_reasons"])
	assessedAt, err := time.Parse(time.RFC3339Nano, fields["assessment_time"])
	if err != nil {
		return fmt.Errorf("parse risk assessment time: %w", err)
	}
	revision, err := strconv.Atoi(fields["revision"])
	if err != nil || revision < 1 {
		return fmt.Errorf("parse risk delivery revision")
	}
	_, err = r.db.Exec(ctx,
		`INSERT INTO joint_risk_receiver_event
		 (event_reference, recipient, trader_id, review_reasons, assessment_time,
		  revision, receipt_reference, received_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		 ON CONFLICT (event_reference) DO NOTHING`,
		correlation, riskRecipient, fields["trader_id"], reasons, assessedAt,
		revision, riskReceiptReference(correlation), r.clock.Now().UTC(),
	)
	if err != nil {
		return fmt.Errorf("persist receiver event: %w", err)
	}
	if r.fault == riskDeliveryFaultAck {
		return ErrRiskAcknowledgementLost
	}
	return nil
}

func splitReviewReasons(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func riskReceiptReference(eventReference string) string {
	return "receipt-" + eventReference
}

func reviewDeliveryReference() string {
	return "review-" + strings.ToLower(rand.Text())
}

func (s *Service) ensureReviewDelivery(ctx context.Context, tx pgx.Tx, app Application,
	subject string, revision int, assessment RiskAssessment, now time.Time) error {
	if !assessment.IsReview() {
		return nil
	}
	traderID, err := resolveReviewTraderID(ctx, tx, app)
	if err != nil {
		return err
	}
	next := now
	delivery := RiskDelivery{
		EventReference:      reviewDeliveryReference(),
		Application:         app.Reference,
		ApplicationRevision: app.Revision,
		Subject:             subject,
		Revision:            revision,
		TraderID:            traderID,
		Recipient:           riskRecipient,
		Purpose:             riskPurpose,
		Reasons:             append([]string(nil), assessment.Reasons...),
		AssessmentTime:      assessment.AssessedAt,
		PackVersion:         assessment.PackVersion,
		Office:              app.Office,
		State:               riskDeliveryPending,
		NextRetry:           &next,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	_, err = insertReviewDelivery(ctx, tx, delivery)
	return err
}

func resolveReviewTraderID(ctx context.Context, db store.DBTX, app Application) (string, error) {
	if app.TaxpayerRef != "" {
		var tin string
		err := db.QueryRow(ctx, `SELECT tin FROM taxpayer WHERE reference = $1`, app.TaxpayerRef).Scan(&tin)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", fmt.Errorf("taxpayer %s missing for review delivery", app.TaxpayerRef)
		}
		if err != nil {
			return "", fmt.Errorf("load review delivery trader: %w", err)
		}
		return tin, nil
	}
	var identifier string
	err := db.QueryRow(ctx, `SELECT identifier FROM trading_pass WHERE party = $1`, app.Party).Scan(&identifier)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("trading pass missing for party %s", app.Party)
	}
	if err != nil {
		return "", fmt.Errorf("load review delivery pass: %w", err)
	}
	return identifier, nil
}

func (s *Service) reviewDeliveryRefsForRisk(ctx context.Context, tx pgx.Tx, risk *RiskAssessment) ([]string, error) {
	if risk == nil || !risk.IsReview() {
		return nil, nil
	}
	delivery, found, err := loadRiskDeliveryBySubject(ctx, tx, risk.Subject, risk.Revision)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("review delivery missing for %s revision %d", risk.Subject, risk.Revision)
	}
	return []string{delivery.EventReference}, nil
}

func (s *Service) attemptCommittedRiskDeliveries(ctx context.Context, eventReferences []string,
	actor domain.PrincipalID) error {
	for _, eventReference := range eventReferences {
		if _, _, err := s.attemptRiskDelivery(ctx, eventReference, actor); err != nil {
			return err
		}
	}
	return nil
}

// ProcessDueRiskDeliveries retries pending or withheld deliveries whose retry
// instant is due, rechecking current sharing authority before each attempt.
func (s *Service) ProcessDueRiskDeliveries(ctx context.Context, actor auth.Principal, requestID string) (RiskDeliveryProcessingResult, error) {
	if err := s.authorizeDueWork(actor); err != nil {
		return RiskDeliveryProcessingResult{}, s.recordDueWorkFailed(ctx, actor, requestID, "risk_delivery", err)
	}
	now := s.clock.Now().UTC()
	ctx = audit.WithOrigin(api.WithRequestID(auth.WithPrincipal(ctx, actor), requestID), "risk_delivery")
	refs, err := loadDueRiskDeliveryRefs(ctx, s.store, now)
	if err != nil {
		return RiskDeliveryProcessingResult{}, err
	}
	result := RiskDeliveryProcessingResult{Deliveries: make([]RiskDelivery, 0)}
	for _, eventReference := range refs {
		delivery, processed, err := s.attemptRiskDelivery(ctx, eventReference, actor.ID)
		if err != nil {
			return RiskDeliveryProcessingResult{}, err
		}
		if processed {
			result.Processed++
			result.Deliveries = append(result.Deliveries, delivery)
		}
	}
	return result, nil
}

func (s *Service) attemptRiskDelivery(ctx context.Context, eventReference string,
	actor domain.PrincipalID) (RiskDelivery, bool, error) {
	var updated RiskDelivery
	processed := false
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		delivery, found, err := loadRiskDelivery(ctx, tx, eventReference, true)
		if err != nil || !found {
			return err
		}
		if delivery.State == riskDeliveryAcknowledged {
			updated = delivery
			return nil
		}
		now := s.clock.Now().UTC()
		if delivery.Attempts > 0 && delivery.NextRetry != nil && now.Before(*delivery.NextRetry) {
			updated = delivery
			return nil
		}
		result := s.dispatchRiskDelivery(ctx, tx, delivery, actor, now)
		if err := s.recordRiskAttempt(ctx, tx, delivery, result, now); err != nil {
			return err
		}
		updated, found, err = loadRiskDelivery(ctx, tx, eventReference, false)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("review delivery %s missing after attempt", eventReference)
		}
		processed = true
		return audit.WriteState(ctx, tx, audit.StateChange{Target: eventReference, Kind: "risk_delivery", Action: "risk_delivery_attempted", Before: delivery.State, After: updated.State, Reason: result.reason, At: now})
	})
	return updated, processed, err
}

func (s *Service) dispatchRiskDelivery(ctx context.Context, tx pgx.Tx, delivery RiskDelivery,
	actor domain.PrincipalID, now time.Time) riskAttemptResult {
	instrument := s.riskInstrument()
	receiver := &jointRiskReceiver{db: tx, clock: s.clock, fault: s.riskReceiver.get()}
	dispatcher := external.NewDispatcher(s.store, s.clock,
		func() *countrypack.Pack { return s.pack },
		map[string]external.Receiver{riskRecipient: receiver})
	req := external.Request{
		Actor: actor, Office: delivery.Office, Correlation: delivery.EventReference,
		Instrument: instrument, Recipient: riskRecipient, Purpose: riskPurpose,
		Fields: riskDeliveryFields(delivery),
	}
	err := dispatcher.Dispatch(ctx, req)
	attempt := delivery.Attempts + 1
	if err == nil {
		return riskAttemptResult{
			outcome: riskDeliveryAcknowledged,
			basis:   s.riskBasis(instrument, true),
			receipt: riskReceiptReference(delivery.EventReference),
		}
	}
	var denied *external.Denied
	if errors.As(err, &denied) {
		next := now.Add(s.riskRetryDelay(attempt))
		return riskAttemptResult{
			outcome: riskDeliveryWithheld, reason: denied.Reason,
			basis: s.riskBasis(instrument, false), nextRetry: &next,
		}
	}
	next := now.Add(s.riskRetryDelay(attempt))
	return riskAttemptResult{
		outcome: riskDeliveryFailed, reason: riskFailureReason(err),
		basis: s.riskBasis(instrument, false), nextRetry: &next,
	}
}

func riskFailureReason(err error) string {
	if errors.Is(err, ErrRiskAcknowledgementLost) {
		return "acknowledgement_lost"
	}
	return CheckOutcomeUnavailable
}

func riskDeliveryFields(delivery RiskDelivery) map[string]string {
	return map[string]string{
		"event_reference": delivery.EventReference,
		"trader_id":       delivery.TraderID,
		"review_reasons":  strings.Join(delivery.Reasons, ","),
		"assessment_time": delivery.AssessmentTime.In(time.UTC).Format(time.RFC3339Nano),
		"revision":        strconv.Itoa(delivery.Revision),
	}
}

func (s *Service) recordRiskAttempt(ctx context.Context, tx pgx.Tx, delivery RiskDelivery,
	result riskAttemptResult, now time.Time) error {
	attempt := delivery.Attempts + 1
	if result.outcome == riskDeliveryAcknowledged {
		return updateRiskDeliveryAcknowledged(ctx, tx, delivery.EventReference, attempt,
			now, result.receipt, result.basis)
	}
	if result.nextRetry == nil {
		return fmt.Errorf("review delivery retry schedule missing")
	}
	return updateRiskDeliveryScheduled(ctx, tx, riskDeliveryAttemptInput{
		eventReference: delivery.EventReference, attempt: attempt, outcome: result.outcome,
		reason: result.reason, basis: result.basis, attemptedAt: now, nextRetry: result.nextRetry,
	})
}

func loadRiskDeliveryForRisk(ctx context.Context, db store.DBTX, risk *RiskAssessment) (*RiskDelivery, error) {
	if risk == nil {
		return nil, nil
	}
	delivery, found, err := loadRiskDeliveryBySubject(ctx, db, risk.Subject, risk.Revision)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	return &delivery, nil
}

func (s *Service) riskInstrument() string {
	if s.pack == nil {
		return ""
	}
	for i := range s.pack.Grants {
		grant := &s.pack.Grants[i]
		if grant.Recipient == riskRecipient && grant.Purpose == riskPurpose {
			return grant.Instrument
		}
	}
	return ""
}

func (s *Service) riskBasis(instrument string, allowed bool) string {
	if instrument == "" {
		return ""
	}
	if allowed && s.pack != nil {
		return s.pack.Edition + "/" + instrument
	}
	return instrument
}

func (s *Service) riskRetryDelay(failedAttempt int) time.Duration {
	if s.pack != nil {
		index := failedAttempt - 1
		delays := s.pack.Delivery.RetryDelaySeconds
		if index >= 0 && index < len(delays) && delays[index] > 0 {
			return time.Duration(delays[index]) * time.Second
		}
		if s.pack.Delivery.RepeatDelaySeconds > 0 {
			return time.Duration(s.pack.Delivery.RepeatDelaySeconds) * time.Second
		}
	}
	return defaultRiskRetryDelay
}
