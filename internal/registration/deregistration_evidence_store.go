package registration

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const groundEvidenceSelect = `SELECT case_reference, taxpayer, ground, kind, reference,
	       issuer, COALESCE(to_char(issue_date, 'YYYY-MM-DD'), ''), state,
	       verified, verified_by, verified_at, attached_at, updated_at
	FROM terminal_ground_evidence`

func scanGroundEvidence(scanner rowScanner) (GroundEvidence, error) {
	var e GroundEvidence
	var taxpayer string
	if err := scanner.Scan(
		&e.CaseReference, &taxpayer, &e.Ground, &e.Kind, &e.Reference,
		&e.Issuer, &e.IssueDate, &e.State, &e.Verified, &e.VerifiedBy,
		&e.VerifiedAt, &e.AttachedAt, &e.UpdatedAt,
	); err != nil {
		return GroundEvidence{}, err
	}
	return e, nil
}

func loadGroundEvidenceByCase(ctx context.Context, db store.DBTX, caseReference string) ([]GroundEvidence, error) {
	rows, err := db.Query(ctx,
		groundEvidenceSelect+` WHERE case_reference = $1 ORDER BY ground, kind, reference`, caseReference)
	if err != nil {
		return nil, fmt.Errorf("list terminal ground evidence: %w", err)
	}
	defer rows.Close()
	out := make([]GroundEvidence, 0)
	for rows.Next() {
		record, scanErr := scanGroundEvidence(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan terminal ground evidence: %w", scanErr)
		}
		out = append(out, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate terminal ground evidence: %w", err)
	}
	return out, nil
}

func evidenceIssueDate(value string) (any, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	parsed, err := parseDay(value)
	if err != nil {
		return nil, err
	}
	return parsed, nil
}

func saveGroundEvidenceInputs(ctx context.Context, db store.DBTX, statusReq TaxpayerStatusRequest,
	ground string, inputs []GroundEvidenceInput, actor domain.PrincipalID, now time.Time,
	today string) error {
	for _, input := range inputs {
		issueDate, err := evidenceIssueDate(input.IssueDate)
		if err != nil {
			return err
		}
		verified := evidenceInputVerified(input, today)
		state := EvidenceStateAttached
		verifiedBy := ""
		var verifiedAt any
		if verified {
			state = EvidenceStateVerified
			verifiedBy = string(actor)
			verifiedAt = now.UTC()
		}
		if _, err := db.Exec(ctx,
			`INSERT INTO terminal_ground_evidence
			 (case_reference, taxpayer, ground, kind, reference, issuer, issue_date,
			  state, verified, verified_by, verified_at, attached_at, updated_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
			 ON CONFLICT (case_reference, ground, kind, reference) DO UPDATE SET
			   issuer = CASE WHEN EXCLUDED.issuer <> '' THEN EXCLUDED.issuer
			                 ELSE terminal_ground_evidence.issuer END,
			   issue_date = COALESCE(EXCLUDED.issue_date, terminal_ground_evidence.issue_date),
			   state = CASE WHEN terminal_ground_evidence.state = 'verified'
			                  OR EXCLUDED.state = 'verified' THEN 'verified' ELSE 'attached' END,
			   verified = terminal_ground_evidence.verified OR EXCLUDED.verified,
			   verified_by = CASE WHEN terminal_ground_evidence.verified
			                    THEN terminal_ground_evidence.verified_by ELSE EXCLUDED.verified_by END,
			   verified_at = CASE WHEN terminal_ground_evidence.verified
			                    THEN terminal_ground_evidence.verified_at ELSE EXCLUDED.verified_at END,
			   updated_at = EXCLUDED.updated_at`,
			statusReq.Reference, statusReq.Taxpayer, ground, input.Kind, input.Reference,
			input.Issuer, issueDate, state, verified, verifiedBy, verifiedAt,
			now.UTC(), now.UTC(),
		); err != nil {
			return fmt.Errorf("save terminal ground evidence: %w", err)
		}
	}
	return nil
}

func normalizeOfficialRole(raw, ground string) string {
	role := strings.ToLower(strings.TrimSpace(raw))
	switch role {
	case LinkedPartyRoleExecutor, LinkedPartyRoleLiquidator, LinkedPartyRoleOfficer:
		return role
	}
	switch ground {
	case GroundDeath:
		return LinkedPartyRoleExecutor
	case GroundLiquidation:
		return LinkedPartyRoleLiquidator
	default:
		return LinkedPartyRoleOfficer
	}
}

func linkConfirmationOfficials(ctx context.Context, db store.DBTX, caseReference, ground string,
	confirmation GroundConfirmation, now time.Time) error {
	for _, official := range confirmation.Officials {
		name := strings.TrimSpace(official.Name)
		identifier := strings.TrimSpace(official.Identifier)
		if identifier == "" {
			identifier = name
		}
		if name == "" {
			name = identifier
		}
		if identifier == "" {
			continue
		}
		role := normalizeOfficialRole(official.Role, ground)
		if _, err := db.Exec(ctx,
			`INSERT INTO case_linked_party
			 (case_reference, role, identifier, name, contact, address, capacity,
			  source, confirmation_reference, created_at, updated_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
			 ON CONFLICT (case_reference, role, identifier) DO UPDATE SET
			   name = EXCLUDED.name,
			   contact = EXCLUDED.contact,
			   address = EXCLUDED.address,
			   capacity = EXCLUDED.capacity,
			   source = EXCLUDED.source,
			   confirmation_reference = EXCLUDED.confirmation_reference,
			   updated_at = EXCLUDED.updated_at`,
			caseReference, role, identifier, name,
			strings.TrimSpace(official.Contact), strings.TrimSpace(official.Address),
			strings.TrimSpace(official.Capacity), LinkedPartySourceConfirmation,
			confirmation.ExternalReference, now.UTC(), now.UTC(),
		); err != nil {
			return fmt.Errorf("link case official: %w", err)
		}
	}
	return nil
}

func loadCaseLinkedParties(ctx context.Context, db store.DBTX, caseReference string) ([]CasePartyLink, error) {
	rows, err := db.Query(ctx,
		`SELECT case_reference, role, identifier, name, contact, address, capacity,
		        source, confirmation_reference, created_at, updated_at
		 FROM case_linked_party
		 WHERE case_reference = $1
		 ORDER BY role, identifier`, caseReference)
	if err != nil {
		return nil, fmt.Errorf("list case linked parties: %w", err)
	}
	defer rows.Close()
	out := make([]CasePartyLink, 0)
	for rows.Next() {
		var link CasePartyLink
		if err := rows.Scan(
			&link.CaseReference, &link.Role, &link.Identifier, &link.Name,
			&link.Contact, &link.Address, &link.Capacity, &link.Source,
			&link.ConfirmationReference, &link.CreatedAt, &link.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan case linked party: %w", err)
		}
		out = append(out, link)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate case linked parties: %w", err)
	}
	return out, nil
}

func loadCaseLinkedPartyByRole(ctx context.Context, db store.DBTX, caseReference, role string) ([]CasePartyLink, error) {
	rows, err := db.Query(ctx,
		`SELECT case_reference, role, identifier, name, contact, address, capacity,
		        source, confirmation_reference, created_at, updated_at
		 FROM case_linked_party
		 WHERE case_reference = $1 AND role = $2
		 ORDER BY identifier`, caseReference, role)
	if err != nil {
		return nil, fmt.Errorf("list case linked parties by role: %w", err)
	}
	defer rows.Close()
	out := make([]CasePartyLink, 0)
	for rows.Next() {
		var link CasePartyLink
		if err := rows.Scan(
			&link.CaseReference, &link.Role, &link.Identifier, &link.Name,
			&link.Contact, &link.Address, &link.Capacity, &link.Source,
			&link.ConfirmationReference, &link.CreatedAt, &link.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan case linked party by role: %w", err)
		}
		out = append(out, link)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate case linked parties by role: %w", err)
	}
	return out, nil
}
