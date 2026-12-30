package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/payments/risk"
)

// Refund risk score path and identifiers.
const (
	RefundRiskScorePath       = RefundClaimPath + "/risk-score"
	RefundAuditReferredAction = "refund_audit_referred"
	RefundAuditReferredType   = paymentcontract.TypePrefix + RefundAuditReferredAction
	SchemaRefundAuditReferred = "RefundAuditReferred"

	refundAuditReferralPause = "audit_referral"
	refundRiskScoreRead      = "refund_claim_risk_score_read"
	refundApprovedBySystem   = "approved_by_system"
	refundRiskScoreField     = "risk_score"
	refundRiskLaneField      = "risk_lane"
	refundPauseReasonField   = "pause_reason"
)

// RefundAuditReferred announces a red-lane refund claim referred for audit.
type RefundAuditReferred struct {
	SchemaID        string `json:"schema_id"`
	SchemaVersion   int    `json:"schema_version"`
	RefundReference string `json:"refund_reference"`
	Score           int    `json:"score"`
	Lane            string `json:"lane"`
	PackVersion     string `json:"pack_version"`
}

// RefundRiskScore is the recorded score and rule explanation for one claim.
type RefundRiskScore struct {
	ClaimReference string            `json:"claim_reference"`
	Score          int               `json:"score"`
	Lane           string            `json:"lane"`
	Rules          []risk.RuleResult `json:"rules"`
	AssessedOn     string            `json:"assessed_on"`
	PackVersion    string            `json:"pack_version"`
}

type refundRiskRoute struct {
	State            string
	ApprovedBySystem bool
	PauseReason      string
	AuditReferred    bool
}

type refundRiskAssessment struct {
	claim       RefundClaim
	route       refundRiskRoute
	result      risk.Result
	correlation string
	at          time.Time
	extraFields []string
	metadata    map[string]any
}

type riskFactsUnavailableError struct {
	err error
}

func (e riskFactsUnavailableError) Error() string {
	return "refund risk facts unavailable: " + e.err.Error()
}

func (e riskFactsUnavailableError) Unwrap() error { return e.err }

func isRiskFactsUnavailable(err error) bool {
	var unavailable riskFactsUnavailableError
	return errors.As(err, &unavailable)
}

func routeRefundRisk(lane string, amountMinor, automaticBandMinor int64) refundRiskRoute {
	switch lane {
	case risk.LaneGreen:
		if automaticBandMinor > 0 && amountMinor <= automaticBandMinor {
			return refundRiskRoute{State: refundApproved, ApprovedBySystem: true}
		}
		return refundRiskRoute{State: refundPendingApproval}
	case risk.LaneRed:
		return refundRiskRoute{
			State: refundVerifying, PauseReason: refundAuditReferralPause, AuditReferred: true,
		}
	default:
		return refundRiskRoute{State: refundVerifying}
	}
}

func (s refundClaims) assessReserved(ctx context.Context, tx pgx.Tx, claim RefundClaim,
	correlation string, at time.Time,
) error {
	if s.pack == nil {
		return domain.ErrUnavailable
	}
	cfg, err := risk.FromPack(s.pack)
	if err != nil {
		return err
	}
	facts, amountMinor, err := s.refundRiskFacts(ctx, tx, claim, at)
	if err != nil {
		return err
	}
	result := risk.Score(cfg, facts)
	if err := storeRefundRiskScore(ctx, tx, claim.Reference, result, facts.AssessedOn, s.pack.Edition, at); err != nil {
		return err
	}
	if _, configured := s.pack.RefundEnrichment(claim.TaxType); result.Lane == risk.LaneGreen && configured {
		return s.startEnrichment(ctx, tx, claim, correlation, at)
	}
	effect, err := loadActiveBreakerEffect(ctx, tx, s.pack, claim.TaxType, result.Lane, cfg.AutomaticBandMinor)
	if err != nil {
		return err
	}
	route := routeRefundRiskWithBreakers(result.Lane, amountMinor, effect.bandMinor, effect.pause)
	return s.applyRefundRiskRoute(ctx, tx, refundRiskAssessment{
		claim: claim, route: route, result: result, correlation: correlation, at: at,
	})
}

func (s refundClaims) refundRiskFacts(ctx context.Context, tx pgx.Tx, claim RefundClaim,
	at time.Time,
) (risk.Facts, int64, error) {
	assessedOn := countrypack.StatutoryDay(s.pack, at)
	amountMinor, err := s.pack.MoneyMinor(claim.Amount)
	if err != nil {
		return risk.Facts{}, 0, fmt.Errorf("refund risk claims amount: %w", err)
	}
	earlier, err := loadEarlierRiskClaims(ctx, tx, s.pack, claim.TaxpayerReference, claim.Reference)
	if err != nil {
		return risk.Facts{}, 0, err
	}
	facts := risk.Facts{
		AssessedOn: assessedOn,
		FirstClaim: len(earlier) == 0,
		Claims:     append(earlier, risk.Claim{On: assessedOn, AmountMinor: amountMinor}),
	}
	if err := s.fillRegistryRiskFact(ctx, claim, &facts); err != nil {
		return risk.Facts{}, 0, err
	}
	account, ok, err := loadPayoutAccount(ctx, tx, claim.PayoutAccountReference)
	if err != nil {
		return risk.Facts{}, 0, err
	}
	if !ok {
		return risk.Facts{}, 0, domain.ErrUnavailable
	}
	facts.PayoutAccountChangedOn = countrypack.StatutoryDay(s.pack, account.CreatedAt)
	shared, err := sharedPayoutAccountIndex(ctx, tx, account)
	if err != nil {
		return risk.Facts{}, 0, err
	}
	facts.SharedPayoutAccount = shared
	if riskRuleConfigured(s.pack, risk.RuleRatioOutlier) {
		if err := s.fillReturnRiskFact(ctx, claim, amountMinor, &facts); err != nil {
			return risk.Facts{}, 0, err
		}
	}
	return facts, amountMinor, nil
}

func riskRuleConfigured(pack *countrypack.Pack, kind string) bool {
	if pack == nil {
		return false
	}
	_, configured := pack.Payments.Risk.Rules[kind]
	return configured
}

func (s refundClaims) fillReturnRiskFact(ctx context.Context, claim RefundClaim,
	amountMinor int64, facts *risk.Facts,
) error {
	facts.RefundMinor = amountMinor
	if s.filing == nil || s.ledger == nil {
		return riskFactsUnavailableError{err: domain.ErrUnavailable}
	}
	ledger, err := s.ledger.RefundLedger(ctx, claim.Reference)
	if err != nil {
		return riskFactsUnavailableError{err: fmt.Errorf("read refund credit returns: %w", err)}
	}
	result, err := s.filing.ReturnFacts(ctx, FilingReturnQuery{
		Taxpayer: claim.TaxpayerReference,
		TaxType:  claim.TaxType,
		Returns:  refundCreditReturnVersions(ledger.Reservation),
	})
	if err != nil {
		return riskFactsUnavailableError{err: fmt.Errorf("read filing return facts: %w", err)}
	}
	if !result.Found {
		return nil
	}
	returnFacts := risk.ReturnFacts{}
	if result.HasDeclaredTurnover {
		value := result.DeclaredTurnoverMinor
		returnFacts.DeclaredTurnoverMinor = &value
	}
	if result.HasInputVAT {
		value := result.InputVATMinor
		returnFacts.InputVATMinor = &value
	}
	if result.HasOutputVAT {
		value := result.OutputVATMinor
		returnFacts.OutputVATMinor = &value
	}
	facts.Return = &returnFacts
	return nil
}

func refundCreditReturnVersions(reservation *RefundLedgerReservation) []ReturnVersionRef {
	if reservation == nil {
		return nil
	}
	versions := make([]ReturnVersionRef, 0, len(reservation.Credits))
	seen := make(map[ReturnVersionRef]bool, len(reservation.Credits))
	for _, credit := range reservation.Credits {
		if credit.ReturnReference == "" || credit.Version < 1 {
			continue
		}
		ref := ReturnVersionRef{ReturnReference: credit.ReturnReference, Version: credit.Version}
		if seen[ref] {
			continue
		}
		seen[ref] = true
		versions = append(versions, ref)
	}
	return versions
}

func (s refundClaims) fillRegistryRiskFact(ctx context.Context, claim RefundClaim,
	facts *risk.Facts,
) error {
	if s.registry == nil {
		return nil
	}
	if dayFacts, ok := s.registry.(RegistrationDayFacts); ok {
		registeredOn, err := dayFacts.RegistrationDay(ctx, claim.TaxpayerReference)
		if err != nil {
			return err
		}
		facts.RegisteredOn = registeredOn
	}
	if tierFacts, ok := s.registry.(TrustedTraderFacts); ok {
		tier, err := tierFacts.TrustedTraderTier(ctx, claim.TaxpayerReference)
		if err != nil {
			return err
		}
		facts.TrustedTraderTier = tier
	}
	return nil
}

func loadEarlierRiskClaims(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	taxpayer, currentReference string,
) ([]risk.Claim, error) {
	rows, err := tx.Query(ctx, `SELECT amount_minor, created_at FROM payments.refund_claim
		WHERE taxpayer=$1 AND reference<>$2 ORDER BY created_at, reference`, taxpayer, currentReference)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var claims []risk.Claim
	for rows.Next() {
		var minor int64
		var createdAt time.Time
		if err := rows.Scan(&minor, &createdAt); err != nil {
			return nil, err
		}
		claims = append(claims, risk.Claim{
			On: countrypack.StatutoryDay(pack, createdAt), AmountMinor: minor,
		})
	}
	return claims, rows.Err()
}

func sharedPayoutAccountIndex(ctx context.Context, tx pgx.Tx, account storedPayoutAccount) (bool, error) {
	var shared bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM payments.payout_account
		WHERE account_identifier_index=$1 AND taxpayer<>$2 AND reference<>$3
	)`, account.AccountIdentifierIndex, account.Taxpayer, account.Reference).Scan(&shared)
	return shared, err
}

func storeRefundRiskScore(ctx context.Context, tx pgx.Tx, claimReference string,
	result risk.Result, assessedOn, packVersion string, at time.Time,
) error {
	rules, err := json.Marshal(result.Rules)
	if err != nil {
		return fmt.Errorf("encode refund risk rules: %w", err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO payments.risk_score
		(claim_reference, score, lane, rules, assessed_on, pack_version, created_at)
		VALUES ($1, $2, $3, $4::jsonb, $5::date, $6, $7)`,
		claimReference, result.Score, result.Lane, rules, assessedOn, packVersion,
		at.UTC().Truncate(time.Microsecond))
	return err
}

func (s refundClaims) applyRefundRiskRoute(ctx context.Context, tx pgx.Tx,
	in refundRiskAssessment,
) error {
	next := in.claim
	next.State = in.route.State
	next.ApprovedBySystem = in.route.ApprovedBySystem
	next.Revision = in.claim.Revision + 1
	if err := updateRefundClaim(ctx, tx, next); err != nil {
		return err
	}
	if in.route.ApprovedBySystem {
		if err := appendRefundApprovedInstruction(ctx, tx, next, in.at); err != nil {
			return err
		}
	}
	if in.route.PauseReason != "" {
		if err := recordRefundClockPause(ctx, tx, next.Reference, in.route.PauseReason, in.at); err != nil {
			return err
		}
	}
	if in.route.AuditReferred {
		if err := publishRefundAuditReferred(ctx, tx, next, in.result, s.pack.Edition, in.at); err != nil {
			return err
		}
	}
	return s.writeRefundRiskRouteHistory(ctx, tx, in.claim, next, in)
}

func recordRefundClockPause(ctx context.Context, tx pgx.Tx, claimReference, reason string, at time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO payments.refund_clock_pause
		(claim_reference, reason, opened_at)
		VALUES ($1, $2, $3)
		ON CONFLICT (claim_reference, reason) WHERE closed_at IS NULL DO NOTHING`,
		claimReference, reason, at.UTC().Truncate(time.Microsecond))
	return err
}

func publishRefundAuditReferred(ctx context.Context, tx pgx.Tx, claim RefundClaim,
	result risk.Result, packVersion string, at time.Time,
) error {
	payload := RefundAuditReferred{
		SchemaID: SchemaRefundAuditReferred, SchemaVersion: 1,
		RefundReference: claim.Reference, Score: result.Score, Lane: result.Lane,
		PackVersion: packVersion,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode refund audit referral: %w", err)
	}
	return appendPaymentEvent(ctx, tx, Event{
		ID: RefundAuditReferredAction + ":" + claim.Reference, Type: RefundAuditReferredType,
		Subject: claim.Reference, Time: at.UTC(), Data: data,
	}, claim.Revision)
}

func (s refundClaims) writeRefundRiskRouteHistory(ctx context.Context, tx pgx.Tx,
	before, after RefundClaim, in refundRiskAssessment,
) error {
	fields := []string{instructionStateField, refundRiskScoreField, refundRiskLaneField}
	fields = append(fields, in.extraFields...)
	if before.ApprovedBySystem != after.ApprovedBySystem {
		fields = append(fields, refundApprovedBySystem)
	}
	if in.route.PauseReason != "" {
		fields = append(fields, refundPauseReasonField)
	}
	reason := in.result.Lane
	if in.route.PauseReason != "" {
		reason = in.route.PauseReason
	}
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: after.Reference, TargetKind: refundClaimKind,
			TargetRevision: after.Revision, PreviousRevision: before.Revision,
			PreviousState: before.State, NextState: after.State,
			TaxpayerReference: after.TaxpayerReference,
			Action:            refundClaimKind + "_" + after.State,
			Actor:             domain.PrincipalID(Source), Channel: audit.ChannelService,
			CorrelationReference: in.correlation, BasisReference: s.pack.Edition,
			ChangedFields: fields, Reason: reason, Metadata: in.metadata,
		},
		Before: before, After: after,
	})
}

func loadRefundRiskScore(ctx context.Context, tx pgx.Tx, claimReference string) (RefundRiskScore, error) {
	var out RefundRiskScore
	var rules []byte
	err := tx.QueryRow(ctx, `SELECT claim_reference, score, lane, rules,
		to_char(assessed_on, 'YYYY-MM-DD'), pack_version
		FROM payments.risk_score WHERE claim_reference=$1`, claimReference).
		Scan(&out.ClaimReference, &out.Score, &out.Lane, &rules, &out.AssessedOn, &out.PackVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		return RefundRiskScore{}, domain.ErrNotFound
	}
	if err != nil {
		return RefundRiskScore{}, err
	}
	if err := json.Unmarshal(rules, &out.Rules); err != nil {
		return RefundRiskScore{}, fmt.Errorf("decode refund risk rules: %w", err)
	}
	return out, nil
}

func (s refundClaims) readRiskScore(ctx context.Context, actor auth.Principal,
	reference string,
) (RefundRiskScore, error) {
	var out RefundRiskScore
	err := s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		score, err := loadRefundRiskScore(ctx, tx, reference)
		if err != nil {
			return err
		}
		event := refundEvent(ctx, actor)
		event.Target, event.Reason = reference, refundRiskScoreRead
		if err := s.writer.RecordRead(ctx, tx, event); err != nil {
			return err
		}
		out = score
		return nil
	})
	return out, err
}

func refundRiskReader(actor auth.Principal) bool {
	for _, role := range refundRiskScoreAccess.Roles {
		if actor.HasRole(auth.Role(role)) {
			return true
		}
	}
	return false
}

func (s refundClaims) riskScoreAvailable() bool {
	return s.db != nil && s.pack != nil && s.clock != nil && s.writer != nil
}

func (s refundClaims) getRiskScore(w http.ResponseWriter, r *http.Request, actor auth.Principal) {
	score, err := s.readRiskScore(r.Context(), actor, r.PathValue("claim"))
	if err != nil {
		api.WriteErrorProblem(w, r, s.refuse(r.Context(), actor, true, err))
		return
	}
	writePayoutJSON(w, http.StatusOK, score)
}
