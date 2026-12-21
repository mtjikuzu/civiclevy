package registration

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// OutstandingRequest identifies one unresolved local application, type request
// or pending type status request that blocks a deregistration closure.
type OutstandingRequest struct {
	Kind      string `json:"kind"`
	Reference string `json:"reference"`
	State     string `json:"state"`
}

// isTerminalTaxpayerStatus reports whether status is a terminal parent state.
func isTerminalTaxpayerStatus(status string) bool {
	return status == TaxpayerStatusDeregistered || status == TaxpayerStatusDeceased || status == TaxpayerStatusMerged
}

func outstandingRequestSummary(requests []OutstandingRequest) string {
	parts := make([]string, 0, len(requests))
	for _, request := range requests {
		parts = append(parts, request.Kind+":"+request.Reference+":"+request.State)
	}
	return strings.Join(parts, ", ")
}

// loadOutstandingLocalRequests returns every unresolved local request linked to
// the taxpayer in deterministic order. Applications include draft, submitted,
// held, returned and approved profile work; type requests include pending and
// approved reservations; pending type status requests are also unresolved.
func loadOutstandingLocalRequests(ctx context.Context, db store.DBTX, taxpayerRef, partyRef string) ([]OutstandingRequest, error) {
	out := make([]OutstandingRequest, 0)
	rows, err := db.Query(ctx,
		`SELECT reference, state FROM party_application
		 WHERE party_ref = $1
		   AND state IN ('draft', 'submitted', 'held', 'returned', 'approved')
		 ORDER BY created_at, reference`, partyRef,
	)
	if err != nil {
		return nil, fmt.Errorf("load outstanding applications: %w", err)
	}
	for rows.Next() {
		var request OutstandingRequest
		request.Kind = "application"
		if err := rows.Scan(&request.Reference, &request.State); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan outstanding application: %w", err)
		}
		out = append(out, request)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("iterate outstanding applications: %w", err)
	}
	rows.Close()

	rows, err = db.Query(ctx,
		`SELECT reference, state FROM type_registration
		 WHERE taxpayer = $1 AND state IN ('pending', 'approved')
		 ORDER BY requested_at, reference`, taxpayerRef,
	)
	if err != nil {
		return nil, fmt.Errorf("load outstanding type requests: %w", err)
	}
	for rows.Next() {
		var request OutstandingRequest
		request.Kind = "type_registration"
		if err := rows.Scan(&request.Reference, &request.State); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan outstanding type request: %w", err)
		}
		out = append(out, request)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("iterate outstanding type requests: %w", err)
	}
	rows.Close()

	rows, err = db.Query(ctx,
		`SELECT r.reference, r.decision_state
		 FROM type_registration_status_request r
		 JOIN type_registration t ON t.reference = r.registration
		 WHERE t.taxpayer = $1 AND r.decision_state = 'pending'
		 ORDER BY r.created_at, r.reference`, taxpayerRef,
	)
	if err != nil {
		return nil, fmt.Errorf("load outstanding type status requests: %w", err)
	}
	for rows.Next() {
		var request OutstandingRequest
		request.Kind = "type_status_request"
		if err := rows.Scan(&request.Reference, &request.State); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan outstanding type status request: %w", err)
		}
		out = append(out, request)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("iterate outstanding type status requests: %w", err)
	}
	rows.Close()
	return out, nil
}

func requireActiveTaxpayerForAmendment(ctx context.Context, db store.DBTX, partyRef string) error {
	var status string
	err := db.QueryRow(ctx, `SELECT status FROM taxpayer WHERE party = $1`, partyRef).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load taxpayer status for amendment: %w", err)
	}
	if status != TaxpayerStatusActive {
		return domain.NewError(domain.CodeConflict, "taxpayer is not active")
	}
	return nil
}

// validateTerminalProposalForParty enforces terminal guards at proposal time
// that depend on party attributes rather than evidence syntax.
func validateTerminalProposalForParty(ctx context.Context, db store.DBTX, partyInfo partyRecord,
	proposed, eventDate string) error {
	if proposed != TaxpayerStatusDeregistered && proposed != TaxpayerStatusDeceased {
		return nil
	}
	issues := issueList{}
	if proposed == TaxpayerStatusDeceased {
		if err := validateDeceasedProposalIssues(ctx, db, partyInfo, eventDate, &issues); err != nil {
			return err
		}
	}
	if len(issues) > 0 {
		return validationError(issues)
	}
	return nil
}

func validateDeceasedProposalIssues(ctx context.Context, db store.DBTX, partyInfo partyRecord,
	eventDate string, issues *issueList,
) error {
	if partyInfo.Kind != "individual" {
		issues.add(proposedStatePointer, reasonNotAllowed, "deceased applies only to individuals")
	}
	if eventDate == "" {
		return nil
	}
	profile, found, err := loadPartyProfile(ctx, db, partyInfo.Reference, partyInfo.Revision)
	if err != nil {
		return err
	}
	if !found || profile.BirthDate == nil {
		return nil
	}
	birth := strings.TrimSpace(*profile.BirthDate)
	if birth != "" && eventDate < birth {
		issues.add(eventDatePointer, "before_birth", "event date cannot be before birth date")
	}
	return nil
}

func terminalEvidenceIssues(statusReq TaxpayerStatusRequest, today string) issueList {
	issues := issueList{}
	if strings.TrimSpace(statusReq.SupportingReference) == "" {
		issues.add(supportingReferencePointer, reasonMissing, "supporting reference is required")
	}
	switch {
	case statusReq.EventDate == "":
		issues.add(eventDatePointer, reasonMissing, "event date is required")
	case !validDay(statusReq.EventDate):
		issues.add(eventDatePointer, reasonInvalidFormat, detailInvalidDate)
	case statusReq.EventDate > today:
		issues.add(eventDatePointer, "future_date", "event date cannot be in the future")
	}
	return issues
}

func addDeceasedPartyIssues(ctx context.Context, db store.DBTX, partyInfo partyRecord,
	eventDate string, issues *issueList) error {
	if partyInfo.Kind != "individual" {
		issues.add(proposedStatePointer, reasonNotAllowed, "deceased applies only to individuals")
	}
	if eventDate == "" || !validDay(eventDate) {
		return nil
	}
	profile, found, err := loadPartyProfile(ctx, db, partyInfo.Reference, partyInfo.Revision)
	if err != nil {
		return err
	}
	if found && profile.BirthDate != nil {
		birth := strings.TrimSpace(*profile.BirthDate)
		if birth != "" && eventDate < birth {
			issues.add(eventDatePointer, "before_birth", "event date cannot be before birth date")
		}
	}
	return nil
}

// verifyParentTerminalRequest rechecks death/cessation evidence and party
// guards at decision time. It mirrors verifyParentReactivation.
func (s *Service) verifyParentTerminalRequest(ctx context.Context, db store.DBTX, partyInfo partyRecord,
	statusReq TaxpayerStatusRequest, today string) error {
	issues := terminalEvidenceIssues(statusReq, today)
	if statusReq.ProposedState == TaxpayerStatusDeceased {
		if err := addDeceasedPartyIssues(ctx, db, partyInfo, statusReq.EventDate, &issues); err != nil {
			return err
		}
	}
	if len(issues) > 0 {
		return validationError(issues)
	}
	if today < s.pack.ValidFrom || today > s.pack.ValidUntil {
		return domain.NewError(domain.CodeConflict, "pack edition is outside its validity")
	}
	return nil
}

func loadTaxpayerArchive(ctx context.Context, db store.DBTX, reference string) (archivedAt, terminalEventDate, closureReason, closureEvidence, closureRequest string, archived bool, err error) {
	err = db.QueryRow(ctx,
		`SELECT COALESCE(to_char(archived_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), ''),
		        COALESCE(to_char(terminal_event_date, 'YYYY-MM-DD'), ''),
		        closure_reason, closure_evidence, closure_request, archived_at IS NOT NULL
		 FROM taxpayer WHERE reference = $1`, reference,
	).Scan(&archivedAt, &terminalEventDate, &closureReason, &closureEvidence, &closureRequest, &archived)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", "", "", "", false, nil
	}
	if err != nil {
		return "", "", "", "", "", false, fmt.Errorf("load taxpayer archive: %w", err)
	}
	return archivedAt, terminalEventDate, closureReason, closureEvidence, closureRequest, archived, nil
}

// archiveTaxpayerTerminalRow moves a non-terminal taxpayer into a terminal
// state and records the preserved proof alongside it.
type taxpayerTerminalArchiveInput struct {
	reference      string
	fromStatus     string
	toStatus       string
	eventDate      string
	reason         string
	evidence       string
	requestRef     string
	retentionYears int
	retentionUntil string
	now            time.Time
}

func archiveTaxpayerTerminalRow(ctx context.Context, db store.DBTX, in taxpayerTerminalArchiveInput) (bool, error) {
	return archiveTaxpayerTerminalRowWithRetention(ctx, db, in)
}

// archiveTaxpayerTerminalRowWithRetention records the retention period in the
// same terminal update so the row becomes read-only atomically.
func archiveTaxpayerTerminalRowWithRetention(ctx context.Context, db store.DBTX, in taxpayerTerminalArchiveInput) (bool, error) {
	reference, fromStatus, toStatus := in.reference, in.fromStatus, in.toStatus
	eventDate, reason, evidence, requestRef := in.eventDate, in.reason, in.evidence, in.requestRef
	retentionYears, retentionUntil, now := in.retentionYears, in.retentionUntil, in.now
	var eventDay any
	if eventDate != "" {
		parsed, err := parseDay(eventDate)
		if err != nil {
			return false, err
		}
		eventDay = parsed
	}
	var retentionDay any
	if retentionUntil != "" {
		parsed, err := parseDay(retentionUntil)
		if err != nil {
			return false, err
		}
		retentionDay = parsed
	}
	tag, err := db.Exec(ctx,
		`UPDATE taxpayer
		 SET status = $3, archived_at = $4, terminal_event_date = $5,
		     closure_reason = $6, closure_evidence = $7, closure_request = $8,
		     retention_years = $9, retention_until = $10
		 WHERE reference = $1 AND status = $2`,
		reference, fromStatus, toStatus, now, eventDay, reason, evidence, requestRef,
		retentionYears, retentionDay,
	)
	if err != nil {
		return false, fmt.Errorf("archive taxpayer: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// loadTaxpayerRetention returns the stored retention metadata of an archived
// taxpayer. Missing rows return zero values.
func loadTaxpayerRetention(ctx context.Context, db store.DBTX, reference string) (retentionYears int, retentionUntil string, err error) {
	err = db.QueryRow(ctx,
		`SELECT retention_years, COALESCE(to_char(retention_until, 'YYYY-MM-DD'), '')
		 FROM taxpayer WHERE reference = $1`, reference,
	).Scan(&retentionYears, &retentionUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", nil
	}
	if err != nil {
		return 0, "", fmt.Errorf("load taxpayer retention: %w", err)
	}
	return retentionYears, retentionUntil, nil
}
