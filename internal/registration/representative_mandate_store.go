package registration

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

const mandateSelect = `SELECT m.reference, m.client, m.representative, m.representative_agent,
       m.kind, m.licence_reference, m.actions, m.tax_types,
       to_char(m.valid_from, 'YYYY-MM-DD'), to_char(m.valid_until, 'YYYY-MM-DD'),
       m.state, m.granted_by, m.granted_at, m.accepted_by, m.accepted_at,
       m.ended_by, m.ended_at, m.end_reason, m.pack_version, m.revision, m.created_at,
       ct.reference, ct.tin, rt.reference, rt.tin, ra.state,
       (SELECT principal_party.owner FROM party principal_party WHERE principal_party.reference = rt.party)
FROM representative_mandate m
JOIN taxpayer ct ON ct.reference = m.client
JOIN taxpayer rt ON rt.reference = m.representative
JOIN representative_agent ra ON ra.reference = m.representative_agent`

func scanMandate(scanner rowScanner) (RepresentativeMandate, error) {
	var m RepresentativeMandate
	err := scanner.Scan(
		&m.Reference, &m.Client, &m.Representative, &m.RepresentativeAgent,
		&m.Kind, &m.LicenceReference, &m.Actions, &m.TaxTypes,
		&m.ValidFrom, &m.ValidUntil,
		&m.State, &m.GrantedBy, &m.GrantedAt, &m.AcceptedBy, &m.AcceptedAt,
		&m.EndedBy, &m.EndedAt, &m.EndReason, &m.PackVersion, &m.Revision, &m.CreatedAt,
		&m.Client, &m.ClientTIN, &m.Representative, &m.RepresentativeTIN, &m.RepresentativeRoleState,
		&m.representativePrincipal,
	)
	return m, err
}

func insertMandate(ctx context.Context, db store.DBTX, m RepresentativeMandate, signature string) error {
	validFrom, err := parseDay(m.ValidFrom)
	if err != nil {
		return err
	}
	validUntil, err := parseDay(m.ValidUntil)
	if err != nil {
		return err
	}
	if m.Actions == nil {
		m.Actions = []string{}
	}
	if m.TaxTypes == nil {
		m.TaxTypes = []string{}
	}
	_, err = db.Exec(ctx,
		`INSERT INTO representative_mandate
		 (reference, client, representative, representative_agent, kind, licence_reference,
		  actions, tax_types, valid_from, valid_until, state, granted_by, granted_at,
		  accepted_by, accepted_at, ended_by, ended_at, end_reason,
		  pack_version, revision, created_at, updated_at, bank_signature_reference)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13,
		         $14, $15, $16, $17, $18, $19, $20, $21, $21, $22)`,
		m.Reference, m.Client, m.Representative, m.RepresentativeAgent, m.Kind, m.LicenceReference,
		m.Actions, m.TaxTypes, validFrom, validUntil, m.State, m.GrantedBy, m.GrantedAt,
		m.AcceptedBy, m.AcceptedAt, m.EndedBy, m.EndedAt, m.EndReason,
		m.PackVersion, m.Revision, m.CreatedAt, signature,
	)
	if err != nil {
		return fmt.Errorf("insert representative mandate: %w", err)
	}
	return nil
}

func loadMandateByReference(ctx context.Context, db store.DBTX, reference string, forUpdate bool) (RepresentativeMandate, bool, error) {
	query := mandateSelect + ` WHERE m.reference = $1`
	if forUpdate {
		query += rowLockOf + "m"
	}
	m, err := scanMandate(db.QueryRow(ctx, query, reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return RepresentativeMandate{}, false, nil
	}
	if err != nil {
		return RepresentativeMandate{}, false, fmt.Errorf("load representative mandate: %w", err)
	}
	return m, true, nil
}

func loadMandatesForClient(ctx context.Context, db store.DBTX, client string) ([]RepresentativeMandate, error) {
	rows, err := db.Query(ctx, mandateSelect+` WHERE m.client = $1 ORDER BY m.created_at, m.reference`, client)
	if err != nil {
		return nil, fmt.Errorf("load representative mandates: %w", err)
	}
	defer rows.Close()
	out := make([]RepresentativeMandate, 0)
	for rows.Next() {
		m, scanErr := scanMandate(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan representative mandate: %w", scanErr)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate representative mandates: %w", err)
	}
	return out, nil
}

func countOpenMandatesForRepresentative(ctx context.Context, db store.DBTX, representative string) (int, error) {
	var n int
	err := db.QueryRow(ctx,
		`SELECT count(*) FROM representative_mandate
		 WHERE representative = $1 AND state IN ('offered', 'accepted')`, representative,
	).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count open representative mandates: %w", err)
	}
	return n, nil
}

func mandatePairActive(ctx context.Context, db store.DBTX, client, representative string) (bool, error) {
	var found string
	err := db.QueryRow(ctx,
		`SELECT reference FROM representative_mandate
		 WHERE client = $1 AND representative = $2 AND state IN ('offered', 'accepted')`,
		client, representative,
	).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check active representative mandate: %w", err)
	}
	return true, nil
}

func updateMandateState(ctx context.Context, db store.DBTX, m RepresentativeMandate, expectedRevision int, expected string, now time.Time) (bool, error) {
	tag, err := db.Exec(ctx,
		`UPDATE representative_mandate
		 SET state = $3, accepted_by = $4, accepted_at = $5, ended_by = $6, ended_at = $7,
		     end_reason = $8, revision = revision + 1, updated_at = $9
		 WHERE reference = $1 AND revision = $2 AND state = $10`,
		m.Reference, expectedRevision, m.State, m.AcceptedBy, m.AcceptedAt,
		m.EndedBy, m.EndedAt, m.EndReason, now, expected,
	)
	if err != nil {
		return false, fmt.Errorf("update representative mandate: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func loadAgentByReference(ctx context.Context, db store.DBTX, reference string) (RepresentativeAgent, bool, error) {
	var a RepresentativeAgent
	err := db.QueryRow(ctx,
		`SELECT a.reference, a.taxpayer, a.kind, a.practice_number, a.state, a.pack_version, a.revision, a.created_at,
		 (SELECT tin FROM taxpayer WHERE reference = a.taxpayer),
		 (SELECT p.owner FROM taxpayer t JOIN party p ON p.reference = t.party WHERE t.reference = a.taxpayer)
		 FROM representative_agent a WHERE a.reference = $1 FOR SHARE`, reference,
	).Scan(&a.Reference, &a.Taxpayer, &a.Kind, &a.PracticeNumber, &a.State, &a.PackVersion, &a.Revision, &a.CreatedAt, &a.TIN, &a.principal)
	if errors.Is(err, pgx.ErrNoRows) {
		return RepresentativeAgent{}, false, nil
	}
	if err != nil {
		return RepresentativeAgent{}, false, fmt.Errorf("load representative agent: %w", err)
	}
	return a, true, nil
}

func loadOpenMandatesDue(ctx context.Context, db store.DBTX, day string) ([]RepresentativeMandate, error) {
	rows, err := db.Query(ctx, mandateSelect+
		` WHERE m.state IN ('offered', 'accepted') AND m.valid_until <= $1::date
		 ORDER BY m.reference`, day)
	if err != nil {
		return nil, fmt.Errorf("load due representative mandates: %w", err)
	}
	defer rows.Close()
	out := make([]RepresentativeMandate, 0)
	for rows.Next() {
		m, scanErr := scanMandate(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan due representative mandate: %w", scanErr)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate due representative mandates: %w", err)
	}
	return out, nil
}

func trimmedUnique(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, raw := range values {
		value := strings.TrimSpace(raw)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}
