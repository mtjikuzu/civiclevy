package registration

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// rowLockOf locks only the rows of the named table alias in a joined query, so
// the joined taxpayer and role rows stay free for other flows.
const rowLockOf = " FOR UPDATE OF "

const roleRequestSelect = `SELECT r.reference, r.agent, a.taxpayer, t.tin, a.kind, r.previous_state, r.proposed_state,
       a.state, r.reason, r.proposed_by, r.proposed_at, r.decision_state, r.decided_by, r.decided_at,
       r.decision_reason, r.ended_mandates, r.revision, r.created_at
FROM representative_role_request r
JOIN representative_agent a ON a.reference = r.agent
JOIN taxpayer t ON t.reference = a.taxpayer`

func scanRoleRequest(scanner rowScanner) (RepresentativeRoleChange, error) {
	var c RepresentativeRoleChange
	err := scanner.Scan(&c.Reference, &c.Agent, &c.Taxpayer, &c.TIN, &c.Kind, &c.PreviousState,
		&c.ProposedState, &c.AgentState, &c.Reason, &c.ProposedBy, &c.ProposedAt, &c.DecisionState,
		&c.DecidedBy, &c.DecidedAt, &c.DecisionReason, &c.EndedMandates, &c.Revision, &c.CreatedAt)
	return c, err
}

func loadRoleRequest(ctx context.Context, db store.DBTX, reference string, forUpdate bool) (RepresentativeRoleChange, bool, error) {
	query := roleRequestSelect + ` WHERE r.reference = $1`
	if forUpdate {
		query += rowLockOf + "r"
	}
	c, err := scanRoleRequest(db.QueryRow(ctx, query, reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return RepresentativeRoleChange{}, false, nil
	}
	if err != nil {
		return RepresentativeRoleChange{}, false, fmt.Errorf("load representative role request: %w", err)
	}
	return c, true, nil
}

func insertRoleRequest(ctx context.Context, db store.DBTX, c RepresentativeRoleChange) error {
	_, err := db.Exec(ctx,
		`INSERT INTO representative_role_request
		 (reference, agent, previous_state, proposed_state, reason, proposed_by, proposed_at,
		  decision_state, revision, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $10)`,
		c.Reference, c.Agent, c.PreviousState, c.ProposedState, c.Reason, c.ProposedBy, c.ProposedAt,
		c.DecisionState, c.Revision, c.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("insert representative role request: %w", err)
	}
	return audit.WriteState(ctx, db, audit.StateChange{
		Target: c.Reference, Kind: "representative_role_request", Action: ActionRoleChangeProposed, After: c.DecisionState, Reason: c.Reason, At: c.CreatedAt,
	})
}

type roleRequestDecision struct {
	reference     string
	revision      int
	decisionState string
	decidedBy     string
	reason        string
	endedMandates int
	now           time.Time
}

func decideRoleRequest(ctx context.Context, db store.DBTX, d roleRequestDecision) (bool, error) {
	tag, err := db.Exec(ctx,
		`UPDATE representative_role_request
		 SET decision_state = $3, decided_by = $4, decided_at = $5, decision_reason = $6,
		     ended_mandates = $7, revision = revision + 1, updated_at = $5
		 WHERE reference = $1 AND revision = $2 AND decision_state = 'pending'`,
		d.reference, d.revision, d.decisionState, d.decidedBy, d.now, d.reason, d.endedMandates,
	)
	if err != nil {
		return false, fmt.Errorf("decide representative role request: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return false, nil
	}
	return true, audit.WriteState(ctx, db, audit.StateChange{
		Target: d.reference, Kind: "representative_role_request", Action: "role_request_" + d.decisionState, Before: RoleRequestPending, After: d.decisionState, Reason: d.reason, At: d.now,
	})
}

func loadRolePendingRequest(ctx context.Context, db store.DBTX, agent string) (bool, error) {
	var found string
	err := db.QueryRow(ctx,
		`SELECT reference FROM representative_role_request
		 WHERE agent = $1 AND decision_state = 'pending'`, agent,
	).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check pending representative role request: %w", err)
	}
	return true, nil
}

// loadAgentForUpdate reads a role and locks its row, so a state change and the
// mandate work that follows it are serialised against other role changes and
// against offers and acceptances that share-lock the same row.
func loadAgentForUpdate(ctx context.Context, db store.DBTX, reference string) (RepresentativeAgent, bool, error) {
	var a RepresentativeAgent
	err := db.QueryRow(ctx,
		`SELECT reference, taxpayer, kind, practice_number, state, pack_version, revision, created_at
		 FROM representative_agent WHERE reference = $1 FOR UPDATE`, reference,
	).Scan(&a.Reference, &a.Taxpayer, &a.Kind, &a.PracticeNumber, &a.State, &a.PackVersion, &a.Revision, &a.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return RepresentativeAgent{}, false, nil
	}
	if err != nil {
		return RepresentativeAgent{}, false, fmt.Errorf("lock representative agent: %w", err)
	}
	return a, true, nil
}

func updateAgentState(ctx context.Context, db store.DBTX, agent RepresentativeAgent, to string) (bool, error) {
	tag, err := db.Exec(ctx,
		`UPDATE representative_agent SET state = $3, revision = revision + 1
		 WHERE reference = $1 AND revision = $2`,
		agent.Reference, agent.Revision, to,
	)
	if err != nil {
		return false, fmt.Errorf("update representative agent state: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// lockRepresentativePractice serialises registrations of one practice number
// within a kind until the transaction ends, so the check that follows sees every
// committed role. The partial unique index stays as the backstop.
func lockRepresentativePractice(ctx context.Context, db store.DBTX, kind, practice string) error {
	if practice == "" {
		return nil
	}
	if _, err := db.Exec(ctx,
		`SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "practice|"+kind+"|"+practice,
	); err != nil {
		return fmt.Errorf("lock representative practice number: %w", err)
	}
	return nil
}

// representativePracticeInUse reports whether another role of the same kind that
// is still active (verified or suspended) already holds the practice number.
func representativePracticeInUse(ctx context.Context, db store.DBTX, kind, practice string) (bool, error) {
	if practice == "" {
		return false, nil
	}
	var found string
	err := db.QueryRow(ctx,
		`SELECT reference FROM representative_agent
		 WHERE kind = $1 AND practice_number = $2 AND state IN ('verified', 'suspended')
		 LIMIT 1`, kind, practice,
	).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check representative practice number: %w", err)
	}
	return true, nil
}

// loadOpenMandatesForAgent locks every offered or accepted mandate that names
// the role.
func loadOpenMandatesForAgent(ctx context.Context, db store.DBTX, agent string) ([]RepresentativeMandate, error) {
	return loadLockedMandates(ctx, db, `m.representative_agent = $1`, agent)
}

// loadOpenMandatesForTaxpayer locks every offered or accepted mandate in which
// the taxpayer is the client or the representative.
func loadOpenMandatesForTaxpayer(ctx context.Context, db store.DBTX, taxpayer string) ([]RepresentativeMandate, error) {
	return loadLockedMandates(ctx, db, `(m.client = $1 OR m.representative = $1)`, taxpayer)
}

func loadLockedMandates(ctx context.Context, db store.DBTX, condition, arg string) ([]RepresentativeMandate, error) {
	rows, err := db.Query(ctx, mandateSelect+
		` WHERE `+condition+` AND m.state IN ('offered', 'accepted')
		 ORDER BY m.reference`+rowLockOf+`m`, arg)
	if err != nil {
		return nil, fmt.Errorf("load open representative mandates: %w", err)
	}
	defer rows.Close()
	out := make([]RepresentativeMandate, 0)
	for rows.Next() {
		m, scanErr := scanMandate(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan open representative mandate: %w", scanErr)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate open representative mandates: %w", err)
	}
	return out, nil
}

// loadActiveAgentsForTaxpayer locks the taxpayer's roles that are still active.
func loadActiveAgentsForTaxpayer(ctx context.Context, db store.DBTX, taxpayer string) ([]RepresentativeAgent, error) {
	rows, err := db.Query(ctx,
		`SELECT reference, taxpayer, kind, practice_number, state, pack_version, revision, created_at
		 FROM representative_agent
		 WHERE taxpayer = $1 AND state IN ('verified', 'suspended')
		 ORDER BY reference FOR UPDATE`, taxpayer)
	if err != nil {
		return nil, fmt.Errorf("load active representative agents: %w", err)
	}
	defer rows.Close()
	out := make([]RepresentativeAgent, 0)
	for rows.Next() {
		var a RepresentativeAgent
		if scanErr := rows.Scan(&a.Reference, &a.Taxpayer, &a.Kind, &a.PracticeNumber, &a.State,
			&a.PackVersion, &a.Revision, &a.CreatedAt); scanErr != nil {
			return nil, fmt.Errorf("scan active representative agent: %w", scanErr)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate active representative agents: %w", err)
	}
	return out, nil
}
