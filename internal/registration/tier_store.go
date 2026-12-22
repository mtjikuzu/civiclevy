package registration

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

func tierRouteReference() string {
	return "tier-" + strings.ToLower(rand.Text())
}

func alertReference() string {
	return "alert-" + strings.ToLower(rand.Text())
}

func insertTierRoute(ctx context.Context, db store.DBTX, app Application, route TierRouting) error {
	fieldTiers, err := json.Marshal(route.FieldTiers)
	if err != nil {
		return fmt.Errorf("encode amendment tier map: %w", err)
	}
	if route.DriverFields == nil {
		route.DriverFields = []string{}
	}
	if route.EvidenceReferences == nil {
		route.EvidenceReferences = []string{}
	}
	if route.ReviewEvidence == nil {
		route.ReviewEvidence = []string{}
	}
	_, err = db.Exec(ctx,
		`INSERT INTO amendment_tier_route
		 (reference, application, application_revision, party, tier, rule,
		  driver_fields, field_tiers, pack_version, one_time_verified,
		  registry_check_outcome, step_up_reference, evidence_references,
		  bank_details_changed, refunds_held, routed_at,
		  clearance_source, cleared_at, cleared_by, reviewer, review_evidence_references)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21)`,
		route.Reference, app.Reference, app.Revision, app.Party, route.Tier, route.Rule,
		route.DriverFields, fieldTiers, route.PackVersion, route.OneTimeVerified,
		route.RegistryCheckOutcome, route.StepUpReference, route.EvidenceReferences,
		route.BankDetailsChanged, route.RefundsHeld, route.RoutedAt,
		route.ClearanceSource, route.ClearedAt, route.ClearedBy, route.Reviewer, route.ReviewEvidence,
	)
	if err != nil {
		return fmt.Errorf("insert amendment tier route: %w", err)
	}
	return nil
}

func loadTierRoute(ctx context.Context, db store.DBTX, application string, revision int) (TierRouting, bool, error) {
	var route TierRouting
	var encoded []byte
	err := db.QueryRow(ctx,
		`SELECT reference, tier, rule, driver_fields, field_tiers, pack_version,
		        one_time_verified, registry_check_outcome, step_up_reference,
		        evidence_references, bank_details_changed, refunds_held, routed_at,
		        clearance_source, cleared_at, cleared_by, reviewer, review_evidence_references
		 FROM amendment_tier_route
		 WHERE application = $1 AND application_revision = $2`,
		application, revision,
	).Scan(
		&route.Reference, &route.Tier, &route.Rule, &route.DriverFields, &encoded,
		&route.PackVersion, &route.OneTimeVerified, &route.RegistryCheckOutcome,
		&route.StepUpReference, &route.EvidenceReferences, &route.BankDetailsChanged,
		&route.RefundsHeld, &route.RoutedAt,
		&route.ClearanceSource, &route.ClearedAt, &route.ClearedBy, &route.Reviewer, &route.ReviewEvidence,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return TierRouting{}, false, nil
	}
	if err != nil {
		return TierRouting{}, false, fmt.Errorf("load amendment tier route: %w", err)
	}
	if err := json.Unmarshal(encoded, &route.FieldTiers); err != nil {
		return TierRouting{}, false, fmt.Errorf("decode amendment tier map: %w", err)
	}
	if route.DriverFields == nil {
		route.DriverFields = []string{}
	}
	if route.EvidenceReferences == nil {
		route.EvidenceReferences = []string{}
	}
	if route.FieldTiers == nil {
		route.FieldTiers = map[string]int{}
	}
	if route.ReviewEvidence == nil {
		route.ReviewEvidence = []string{}
	}
	return route, true, nil
}

type tierRouteClearInput struct {
	app      Application
	source   string
	actor    string
	reviewer string
	evidence []string
	now      time.Time
}

func markTierRouteCleared(ctx context.Context, db store.DBTX, in tierRouteClearInput) (bool, error) {
	app, source, actor, reviewer := in.app, in.source, in.actor, in.reviewer
	evidence, now := in.evidence, in.now
	if evidence == nil {
		evidence = []string{}
	}
	tag, err := db.Exec(ctx,
		`UPDATE amendment_tier_route
		 SET clearance_source = $3, cleared_at = $4, cleared_by = $5,
		     reviewer = $6, review_evidence_references = $7,
		     evidence_references = CASE WHEN $3 = 'independent_review' THEN $7 ELSE evidence_references END
		 WHERE application = $1 AND application_revision = $2
		   AND clearance_source = '' AND cleared_at IS NULL`,
		app.Reference, app.Revision, source, now, actor, reviewer, evidence,
	)
	if err != nil {
		return false, fmt.Errorf("mark amendment tier route cleared: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func insertContactAlert(ctx context.Context, db store.DBTX, alert ContactAlert) error {
	_, err := db.Exec(ctx,
		`INSERT INTO contact_alert
		 (reference, application, application_revision, party, field_path,
		  channel, recipient, side, state, dispatched_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		 ON CONFLICT (application, application_revision, field_path, side, recipient)
		 DO NOTHING`,
		alert.Reference, alert.Application, alert.ApplicationRevision, alert.Party,
		alert.FieldPath, alert.Channel, alert.Recipient, alert.Side, alert.State,
		alert.DispatchedAt,
	)
	if err != nil {
		return fmt.Errorf("insert contact alert: %w", err)
	}
	return nil
}

func hasActiveRefundType(ctx context.Context, db store.DBTX, partyRef string, codes []string) (bool, error) {
	var active bool
	err := db.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM taxpayer t JOIN type_registration r ON r.taxpayer = t.reference
		WHERE t.party = $1 AND r.state = 'active' AND r.type = ANY($2)
	)`, partyRef, codes).Scan(&active)
	if err != nil {
		return false, fmt.Errorf("check active refund types: %w", err)
	}
	return active, nil
}

func flagPendingRefundsForHold(ctx context.Context, db store.DBTX, taxpayer string, now time.Time) (int, error) {
	tag, err := db.Exec(ctx,
		`UPDATE refund_payout
		 SET state = 'held', hold_reason = $2, held_at = $3, updated_at = $3
		 WHERE taxpayer = $1 AND state = $4`,
		taxpayer, refundHoldReason, now, refundStatePending,
	)
	if err != nil {
		return 0, fmt.Errorf("flag pending refunds for hold: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

func latestVerificationOutcome(ctx context.Context, db store.DBTX, application string, revision int, provider string) (string, bool, error) {
	var outcome string
	err := db.QueryRow(ctx,
		`SELECT outcome FROM verification_check
		 WHERE application = $1 AND revision = $2 AND provider = $3
		 ORDER BY cycle DESC, attempt DESC, id DESC LIMIT 1`,
		application, revision, provider,
	).Scan(&outcome)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("load latest verification outcome: %w", err)
	}
	return outcome, true, nil
}
