package registration

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

const replacementForUpdate = " FOR UPDATE OF r"

const documentReplacementSelect = `SELECT r.reference, r.party, r.taxpayer, t.tin,
       r.statutory_event, e.event_type, e.reason,
       COALESCE(to_char(e.event_date, 'YYYY-MM-DD'), ''),
       e.evidence_references, e.authenticated_by, e.recorded_at,
       r.previous_identity, r.previous_kind, r.previous_issuer,
       r.previous_document_kind, r.previous_number, '' AS previous_expiry,
       r.candidate_kind, r.candidate_issuer, r.candidate_document_kind,
       r.candidate_number, r.candidate_expiry,
       r.official_name, r.birth_date, r.locality, r.revision,
       r.target_party_revision, r.reason, r.requester, r.office,
       r.decision_state, r.decided_by, r.decided_at, r.decision_reason,
       r.screening_outcome, r.screening_candidates, r.identity_outcome,
       r.identity_reason, r.identity_basis, r.swapped_identity,
       r.archived_identity, r.created_at, r.updated_at
FROM document_replacement_request r
JOIN statutory_event e ON e.reference = r.statutory_event
JOIN taxpayer t ON t.reference = r.taxpayer`

func scanDocumentReplacement(scanner rowScanner) (DocumentReplacementRequest, error) {
	var r DocumentReplacementRequest
	if err := scanner.Scan(
		&r.Reference, &r.Party, &r.Taxpayer, &r.TIN,
		&r.StatutoryEvent.Reference, &r.StatutoryEvent.Type, &r.StatutoryEvent.Reason,
		&r.StatutoryEvent.EventDate, &r.StatutoryEvent.EvidenceReferences,
		&r.StatutoryEvent.AuthenticatedBy, &r.StatutoryEvent.RecordedAt,
		&r.PreviousIdentity, &r.PreviousDocument.Kind, &r.PreviousDocument.Issuer,
		&r.PreviousDocument.DocumentKind, &r.PreviousDocument.Number,
		&r.PreviousDocument.DocumentExpiry,
		&r.CandidateDocument.Kind, &r.CandidateDocument.Issuer,
		&r.CandidateDocument.DocumentKind, &r.CandidateDocument.Number,
		&r.CandidateDocument.DocumentExpiry,
		&r.OfficialName, &r.BirthDate, &r.Locality, &r.Revision,
		&r.TargetPartyRevision, &r.Reason, &r.Requester, &r.Office,
		&r.DecisionState, &r.DecidedBy, &r.DecidedAt, &r.DecisionReason,
		&r.Screening.Outcome, &r.Screening.Candidates, &r.IdentityCheck.Outcome,
		&r.IdentityCheck.Reason, &r.IdentityCheck.BasisReference,
		&r.SwappedIdentity, &r.ArchivedIdentity, &r.CreatedAt, &r.UpdatedAt,
	); err != nil {
		return DocumentReplacementRequest{}, err
	}
	r.StatutoryEvent.Party = r.Party
	if r.StatutoryEvent.EvidenceReferences == nil {
		r.StatutoryEvent.EvidenceReferences = []string{}
	}
	return r, nil
}

func loadDocumentReplacement(ctx context.Context, db store.DBTX, reference string,
	forUpdate bool) (DocumentReplacementRequest, bool, error) {
	query := documentReplacementSelect + ` WHERE r.reference = $1`
	if forUpdate {
		query += replacementForUpdate
	}
	req, err := scanDocumentReplacement(db.QueryRow(ctx, query, reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return DocumentReplacementRequest{}, false, nil
	}
	if err != nil {
		return DocumentReplacementRequest{}, false, fmt.Errorf("load document replacement: %w", err)
	}
	return req, true, nil
}

func listDocumentReplacements(ctx context.Context, db store.DBTX, party string) ([]DocumentReplacementRequest, error) {
	rows, err := db.Query(ctx, documentReplacementSelect+`
		WHERE r.party = $1 ORDER BY r.created_at, r.reference`, party)
	if err != nil {
		return nil, fmt.Errorf("list document replacements: %w", err)
	}
	defer rows.Close()
	out := make([]DocumentReplacementRequest, 0)
	for rows.Next() {
		req, scanErr := scanDocumentReplacement(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan document replacement: %w", scanErr)
		}
		out = append(out, req)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate document replacements: %w", err)
	}
	return out, nil
}

func pendingDocumentReplacement(ctx context.Context, db store.DBTX, party string) (bool, error) {
	var pending bool
	err := db.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM document_replacement_request
		 WHERE party = $1 AND decision_state = 'pending')`, party,
	).Scan(&pending)
	if err != nil {
		return false, fmt.Errorf("check pending document replacement: %w", err)
	}
	return pending, nil
}

func insertStatutoryEvent(ctx context.Context, db store.DBTX, event StatutoryEvent, taxpayer, office,
	packVersion string) error {
	_, err := db.Exec(ctx,
		`INSERT INTO statutory_event
		 (reference, party, taxpayer, event_type, reason, event_date,
		  evidence_references, authenticated_by, office, pack_version, recorded_at)
		 VALUES ($1, $2, $3, $4, $5, NULLIF($6, '')::date, $7, $8, $9, $10, $11)`,
		event.Reference, event.Party, taxpayer, event.Type, event.Reason, event.EventDate,
		event.EvidenceReferences, event.AuthenticatedBy, office, packVersion, event.RecordedAt,
	)
	if err != nil {
		return fmt.Errorf("insert statutory event: %w", err)
	}
	return nil
}

func insertDocumentReplacement(ctx context.Context, db store.DBTX, req DocumentReplacementRequest) error {
	_, err := db.Exec(ctx,
		`INSERT INTO document_replacement_request
		 (reference, party, taxpayer, statutory_event, previous_identity,
		  previous_kind, previous_issuer, previous_document_kind, previous_number,
		  candidate_kind, candidate_issuer, candidate_document_kind, candidate_number,
		  candidate_expiry, official_name, birth_date, locality, revision,
		  target_party_revision, reason, requester, office, decision_state,
		  decided_by, decided_at, decision_reason, screening_outcome,
		  screening_candidates, identity_outcome, identity_reason, identity_basis,
		  swapped_identity, archived_identity, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13,
		         $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25,
		         $26, $27, $28, $29, $30, $31, $32, $33, $34, $35)`,
		req.Reference, req.Party, req.Taxpayer, req.StatutoryEvent.Reference,
		req.PreviousIdentity, req.PreviousDocument.Kind, req.PreviousDocument.Issuer,
		req.PreviousDocument.DocumentKind, req.PreviousDocument.Number,
		req.CandidateDocument.Kind, req.CandidateDocument.Issuer,
		req.CandidateDocument.DocumentKind, req.CandidateDocument.Number,
		req.CandidateDocument.DocumentExpiry, req.OfficialName, req.BirthDate, req.Locality,
		req.Revision, req.TargetPartyRevision, req.Reason, req.Requester, req.Office,
		req.DecisionState, req.DecidedBy, req.DecidedAt, req.DecisionReason,
		req.Screening.Outcome, req.Screening.Candidates, req.IdentityCheck.Outcome,
		req.IdentityCheck.Reason, req.IdentityCheck.BasisReference,
		req.SwappedIdentity, req.ArchivedIdentity, req.CreatedAt, req.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("insert document replacement: %w", err)
	}
	return nil
}

func saveDocumentReplacement(ctx context.Context, db store.DBTX, req DocumentReplacementRequest, now time.Time) (bool, error) {
	req.UpdatedAt = now
	tag, err := db.Exec(ctx,
		`UPDATE document_replacement_request
		 SET decision_state = $2, decided_by = $3, decided_at = $4,
		     decision_reason = $5, screening_outcome = $6, screening_candidates = $7,
		     identity_outcome = $8, identity_reason = $9, identity_basis = $10,
		     swapped_identity = $11, archived_identity = $12, updated_at = $13
		 WHERE reference = $1 AND decision_state = 'pending'`,
		req.Reference, req.DecisionState, req.DecidedBy, req.DecidedAt,
		req.DecisionReason, req.Screening.Outcome, req.Screening.Candidates,
		req.IdentityCheck.Outcome, req.IdentityCheck.Reason, req.IdentityCheck.BasisReference,
		req.SwappedIdentity, req.ArchivedIdentity, now,
	)
	if err != nil {
		return false, fmt.Errorf("save document replacement: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}
