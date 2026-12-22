package registration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const deregistrationClearanceSelect = `SELECT case_ref, taxpayer, state, closure_blocked,
	       blocking_reasons, revision, last_evaluated_at, cleared_at, created_at, updated_at
	FROM deregistration_clearance`

const deregistrationRefundSelect = `SELECT reference, case_ref, taxpayer, tax_type,
	       amount, currency, state, confirmed_at, created_at, updated_at
	FROM deregistration_refund_request`

const deregistrationGateSelect = `SELECT gate_kind, outcome, reason, detail, evaluated_at
	FROM deregistration_clearance_gate`

func scanDeregistrationClearance(scanner rowScanner) (DeregistrationClearance, error) {
	var c DeregistrationClearance
	if err := scanner.Scan(
		&c.CaseReference, &c.Taxpayer, &c.State, &c.ClosureBlocked,
		&c.BlockingReasons, &c.Revision, &c.LastEvaluatedAt, &c.ClearedAt,
		&c.CreatedAt, &c.UpdatedAt,
	); err != nil {
		return DeregistrationClearance{}, err
	}
	if c.BlockingReasons == nil {
		c.BlockingReasons = []string{}
	}
	return c, nil
}

func upsertDeregistrationClearance(ctx context.Context, db store.DBTX,
	c DeregistrationClearance) (DeregistrationClearance, error) {
	reasons := c.BlockingReasons
	if reasons == nil {
		reasons = []string{}
	}
	err := db.QueryRow(ctx,
		`INSERT INTO deregistration_clearance
		 (case_ref, taxpayer, state, closure_blocked, blocking_reasons, revision,
		  last_evaluated_at, cleared_at, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, 1, $6, $7, $8, $8)
		 ON CONFLICT (case_ref) DO UPDATE
		 SET state = EXCLUDED.state, closure_blocked = EXCLUDED.closure_blocked,
		     blocking_reasons = EXCLUDED.blocking_reasons,
		     revision = deregistration_clearance.revision + 1,
		     last_evaluated_at = EXCLUDED.last_evaluated_at,
		     cleared_at = EXCLUDED.cleared_at,
		     updated_at = EXCLUDED.updated_at
		 WHERE deregistration_clearance.revision = $9
		 RETURNING revision, created_at, updated_at`,
		c.CaseReference, c.Taxpayer, c.State, c.ClosureBlocked, reasons,
		c.LastEvaluatedAt.UTC(), clearedAtValue(c.ClearedAt), c.UpdatedAt.UTC(), c.Revision,
	).Scan(&c.Revision, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return DeregistrationClearance{}, ErrStaleRevision
	}
	if err != nil {
		return DeregistrationClearance{}, fmt.Errorf("upsert deregistration clearance: %w", err)
	}
	if c.BlockingReasons == nil {
		c.BlockingReasons = []string{}
	}
	return c, nil
}

func clearedAtValue(value *time.Time) any {
	if value == nil {
		return nil
	}
	return value.UTC()
}

func loadDeregistrationClearance(ctx context.Context, db store.DBTX,
	caseReference string) (DeregistrationClearance, bool, error) {
	clearance, err := scanDeregistrationClearance(db.QueryRow(ctx,
		deregistrationClearanceSelect+` WHERE case_ref = $1`, caseReference))
	if errors.Is(err, pgx.ErrNoRows) {
		return DeregistrationClearance{}, false, nil
	}
	if err != nil {
		return DeregistrationClearance{}, false, fmt.Errorf("load deregistration clearance: %w", err)
	}
	return clearance, true, nil
}

func upsertDeregistrationGate(ctx context.Context, db store.DBTX, caseReference string,
	gate DeregistrationGate, evaluatedAt time.Time) error {
	detail := gate.Detail
	if detail == nil {
		detail = map[string]any{}
	}
	encoded, err := json.Marshal(detail)
	if err != nil {
		return fmt.Errorf("encode deregistration gate detail: %w", err)
	}
	var before string
	if err := db.QueryRow(ctx,
		`INSERT INTO deregistration_clearance_gate
		 (case_ref, gate_kind, outcome, reason, detail, evaluated_at)
		 VALUES ($1, $2, $3, $4, $5, $6)
		 ON CONFLICT (case_ref, gate_kind) DO UPDATE
		 SET outcome = EXCLUDED.outcome, reason = EXCLUDED.reason,
		     detail = EXCLUDED.detail, evaluated_at = EXCLUDED.evaluated_at
		 RETURNING COALESCE(old.outcome, '')`,
		caseReference, gate.Kind, gate.Outcome, gate.Reason, encoded, evaluatedAt.UTC(),
	).Scan(&before); err != nil {
		return fmt.Errorf("upsert deregistration gate: %w", err)
	}
	return audit.WriteState(ctx, db, audit.StateChange{Target: caseReference, Kind: "deregistration_gate", Action: "gate_" + gate.Kind, Before: before, After: gate.Outcome, Reason: gate.Reason, At: evaluatedAt})
}

func loadDeregistrationGates(ctx context.Context, db store.DBTX,
	caseReference string) ([]DeregistrationGate, error) {
	rows, err := db.Query(ctx,
		deregistrationGateSelect+`
		 WHERE case_ref = $1
		 ORDER BY CASE gate_kind
		   WHEN 'open_cases' THEN 1
		   WHEN 'unposted_returns' THEN 2
		   WHEN 'balances' THEN 3
		   ELSE 4 END`, caseReference)
	if err != nil {
		return nil, fmt.Errorf("load deregistration gates: %w", err)
	}
	defer rows.Close()
	out := make([]DeregistrationGate, 0, 3)
	for rows.Next() {
		var gate DeregistrationGate
		var detail []byte
		var evaluatedAt *time.Time
		if err := rows.Scan(&gate.Kind, &gate.Outcome, &gate.Reason, &detail, &evaluatedAt); err != nil {
			return nil, fmt.Errorf("scan deregistration gate: %w", err)
		}
		if len(detail) > 0 {
			if err := json.Unmarshal(detail, &gate.Detail); err != nil {
				return nil, fmt.Errorf("decode deregistration gate detail: %w", err)
			}
		}
		if gate.Detail == nil {
			gate.Detail = map[string]any{}
		}
		gate.EvaluatedAt = evaluatedAt
		out = append(out, gate)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate deregistration gates: %w", err)
	}
	return out, nil
}

func scanDeregistrationRefund(scanner rowScanner) (DeregistrationRefundRequest, error) {
	var r DeregistrationRefundRequest
	err := scanner.Scan(
		&r.Reference, &r.CaseReference, &r.Taxpayer, &r.TaxType,
		&r.Amount, &r.Currency, &r.State, &r.ConfirmedAt, &r.CreatedAt, &r.UpdatedAt,
	)
	return r, err
}

func loadDeregistrationRefundByType(ctx context.Context, db store.DBTX,
	caseReference, taxType string) (DeregistrationRefundRequest, bool, error) {
	request, err := scanDeregistrationRefund(db.QueryRow(ctx,
		deregistrationRefundSelect+` WHERE case_ref = $1 AND tax_type = $2`,
		caseReference, taxType))
	if errors.Is(err, pgx.ErrNoRows) {
		return DeregistrationRefundRequest{}, false, nil
	}
	if err != nil {
		return DeregistrationRefundRequest{}, false, fmt.Errorf("load deregistration refund request: %w", err)
	}
	return request, true, nil
}

func loadDeregistrationRefundByReference(ctx context.Context, db store.DBTX,
	reference string, forUpdate bool) (DeregistrationRefundRequest, bool, error) {
	query := deregistrationRefundSelect + ` WHERE reference = $1`
	if forUpdate {
		query += forUpdateClause
	}
	request, err := scanDeregistrationRefund(db.QueryRow(ctx, query, reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return DeregistrationRefundRequest{}, false, nil
	}
	if err != nil {
		return DeregistrationRefundRequest{}, false, fmt.Errorf("load deregistration refund request: %w", err)
	}
	return request, true, nil
}

func insertDeregistrationRefund(ctx context.Context, tx pgx.Tx,
	request DeregistrationRefundRequest) (DeregistrationRefundRequest, bool, error) {
	inserted, err := scanDeregistrationRefund(tx.QueryRow(ctx,
		`INSERT INTO deregistration_refund_request
		 (reference, case_ref, taxpayer, tax_type, amount, currency, state,
		  created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8)
		 ON CONFLICT (case_ref, tax_type) DO NOTHING
		 RETURNING `+`reference, case_ref, taxpayer, tax_type,
		     amount, currency, state, confirmed_at, created_at, updated_at`,
		request.Reference, request.CaseReference, request.Taxpayer, request.TaxType,
		request.Amount, request.Currency, request.State,
		request.UpdatedAt.UTC(),
	))
	if err == nil {
		return inserted, true, audit.WriteState(ctx, tx, audit.StateChange{
			Target: inserted.Reference, Kind: "deregistration_refund", Action: "refund_requested", After: inserted.State, At: inserted.CreatedAt,
		})
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return DeregistrationRefundRequest{}, false, fmt.Errorf("insert deregistration refund request: %w", err)
	}
	existing, found, err := loadDeregistrationRefundByType(ctx, tx, request.CaseReference, request.TaxType)
	if err != nil {
		return DeregistrationRefundRequest{}, false, err
	}
	if !found {
		return DeregistrationRefundRequest{}, false, fmt.Errorf("insert deregistration refund request: missing row")
	}
	return existing, false, nil
}

func confirmDeregistrationRefund(ctx context.Context, tx pgx.Tx, reference string,
	now time.Time) (DeregistrationRefundRequest, error) {
	return confirmDeregistrationRefundScoped(ctx, tx, "", reference, now)
}

func confirmDeregistrationRefundScoped(ctx context.Context, tx pgx.Tx, caseReference, reference string,
	now time.Time) (DeregistrationRefundRequest, error) {
	existing, found, err := loadDeregistrationRefundByReference(ctx, tx, reference, true)
	if err != nil {
		return DeregistrationRefundRequest{}, err
	}
	if !found || (caseReference != "" && existing.CaseReference != caseReference) {
		return DeregistrationRefundRequest{}, ErrDeregistrationRefundNotFound
	}
	switch existing.State {
	case DeregistrationRefundStateConfirmed:
		return existing, nil
	case DeregistrationRefundStateRequested:
		confirmed, err := scanDeregistrationRefund(tx.QueryRow(ctx,
			`UPDATE deregistration_refund_request
			 SET state = 'confirmed', confirmed_at = $2, updated_at = $2
			 WHERE reference = $1 AND state = 'requested'
			 RETURNING `+`reference, case_ref, taxpayer, tax_type,
			     amount, currency, state, confirmed_at, created_at, updated_at`,
			reference, now.UTC(),
		))
		if errors.Is(err, pgx.ErrNoRows) {
			return DeregistrationRefundRequest{}, ErrDeregistrationRefundNotFound
		}
		if err != nil {
			return DeregistrationRefundRequest{}, fmt.Errorf("confirm deregistration refund request: %w", err)
		}
		return confirmed, audit.WriteState(ctx, tx, audit.StateChange{
			Target: reference, Kind: "deregistration_refund", Action: "refund_confirmed", Before: existing.State, After: confirmed.State, At: now,
		})
	default:
		return DeregistrationRefundRequest{}, ErrDeregistrationRefundRejected
	}
}

func loadPendingDeregistrationCases(ctx context.Context, db store.DBTX) ([]TaxpayerStatusRequest, error) {
	rows, err := db.Query(ctx,
		taxpayerStatusRequestSelect+`
		 WHERE decision_state = 'pending' AND proposed_state = 'deregistered' AND review_state = 'pending'
		 ORDER BY created_at, reference
		 FOR UPDATE SKIP LOCKED`)
	if err != nil {
		return nil, fmt.Errorf("load pending deregistration cases: %w", err)
	}
	defer rows.Close()
	return collectRows(rows, scanTaxpayerStatusRequest,
		"scan pending deregistration case", "iterate pending deregistration cases")
}

// Match ownership evidence to the current account, including replacements
// approved by amendment. A passed check on a different token cannot qualify.
func hasVerifiedPayoutAccount(ctx context.Context, tx pgx.Tx, taxpayer string) (bool, error) {
	var verified bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (
  SELECT 1
  FROM taxpayer t
  JOIN party p ON p.reference = t.party
  JOIN party_profile_version v ON v.party = p.reference AND v.revision = p.revision
  JOIN party_application a ON a.party_ref = p.reference AND a.state = 'completed'
  JOIN party_application_version av ON av.application = a.reference AND av.revision = a.revision
  WHERE t.reference = $1 AND btrim(v.profile->>'bank_reference') <> ''
    AND av.profile->>'bank_reference' = v.profile->>'bank_reference'
    AND (SELECT c.outcome FROM verification_check c
         WHERE c.application = a.reference AND c.revision = a.revision AND c.provider = $2
         ORDER BY c.cycle DESC, c.attempt DESC, c.id DESC LIMIT 1) = $3
  FOR SHARE OF p
 )`, taxpayer, bank, CheckOutcomePassed).Scan(&verified)
	if err != nil {
		return false, fmt.Errorf("check verified payout account: %w", err)
	}
	return verified, nil
}
