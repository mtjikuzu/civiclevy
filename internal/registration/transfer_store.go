package registration

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

const transferCaseSelect = `SELECT reference, taxpayer, party, from_office, to_office,
       from_segment, to_segment, trigger_source, state, district_verified,
       company_verified, source_key, destination_country, destination_region,
       reason, requested_by, approved_by, approved_at, evidence_references,
       handover_warnings, revision, created_at, updated_at, destination_address
FROM transfer_case`

func scanTransferCase(scanner rowScanner) (TransferCase, error) {
	var c TransferCase
	err := scanner.Scan(&c.Reference, &c.Taxpayer, &c.Party, &c.FromOffice, &c.ToOffice,
		&c.FromSegment, &c.ToSegment, &c.TriggerSource, &c.State, &c.DistrictVerified,
		&c.CompanyVerified, &c.SourceKey, &c.DestinationCountry, &c.DestinationRegion,
		&c.Reason, &c.RequestedBy, &c.ApprovedBy, &c.ApprovedAt, &c.EvidenceReferences,
		&c.Warnings, &c.Revision, &c.CreatedAt, &c.UpdatedAt, &c.destinationAddress)
	if err != nil {
		return TransferCase{}, err
	}
	if c.EvidenceReferences == nil {
		c.EvidenceReferences = []string{}
	}
	c.CreatedAt = c.CreatedAt.UTC()
	c.UpdatedAt = c.UpdatedAt.UTC()
	if c.ApprovedAt != nil {
		at := c.ApprovedAt.UTC()
		c.ApprovedAt = &at
	}
	return c, nil
}

func insertTransferCase(ctx context.Context, db store.DBTX, c TransferCase) error {
	if c.EvidenceReferences == nil {
		c.EvidenceReferences = []string{}
	}
	_, err := db.Exec(ctx,
		`INSERT INTO transfer_case
		 (reference, taxpayer, party, from_office, to_office, from_segment, to_segment,
		  trigger_source, state, district_verified, company_verified, source_key,
		  destination_country, destination_region, reason, requested_by, approved_by,
		  approved_at, evidence_references, revision, created_at, updated_at, destination_address)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16,
		         $17, $18, $19, $20, $21, $22, $23)`,
		c.Reference, c.Taxpayer, c.Party, c.FromOffice, c.ToOffice, c.FromSegment,
		c.ToSegment, c.TriggerSource, c.State, c.DistrictVerified, c.CompanyVerified,
		c.SourceKey, c.DestinationCountry, c.DestinationRegion, c.Reason, c.RequestedBy,
		c.ApprovedBy, c.ApprovedAt, c.EvidenceReferences, c.Revision, c.CreatedAt, c.UpdatedAt, c.destinationAddress,
	)
	if err != nil {
		return fmt.Errorf("insert transfer case: %w", err)
	}
	return nil
}

func loadTransferCase(ctx context.Context, db store.DBTX, reference string, forUpdate bool) (TransferCase, bool, error) {
	query := transferCaseSelect + ` WHERE reference = $1`
	if forUpdate {
		query += forUpdateClause
	}
	c, err := scanTransferCase(db.QueryRow(ctx, query, reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return TransferCase{}, false, nil
	}
	if err != nil {
		return TransferCase{}, false, fmt.Errorf("load transfer case: %w", err)
	}
	return c, true, nil
}

func updateTransferCaseHandedOver(ctx context.Context, db store.DBTX, c TransferCase, approver string,
	evidence []string, now time.Time) (bool, error) {
	if c.Warnings == nil {
		c.Warnings = []TransferWarning{}
	}
	if evidence == nil {
		evidence = []string{}
	}
	tag, err := db.Exec(ctx,
		`UPDATE transfer_case
		 SET state = 'transferred', approved_by = $3, approved_at = $4,
		     evidence_references = $5, handover_warnings = $6, revision = revision + 1, updated_at = $4
		 WHERE reference = $1 AND revision = $2 AND state = 'pending'`,
		c.Reference, c.Revision, approver, now.UTC(), evidence, c.Warnings,
	)
	if err != nil {
		return false, fmt.Errorf("hand over transfer case: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func insertTransferDossierGrant(ctx context.Context, db store.DBTX, transfer, taxpayer, office string,
	now time.Time) error {
	_, err := db.Exec(ctx,
		`INSERT INTO transfer_dossier_grant (transfer, taxpayer, office, granted_at)
		 VALUES ($1, $2, $3, $4)
		 ON CONFLICT (transfer, office) DO NOTHING`,
		transfer, taxpayer, office, now.UTC(),
	)
	if err != nil {
		return fmt.Errorf("grant transfer dossier access: %w", err)
	}
	return nil
}

func hasTransferredDossierAccess(ctx context.Context, db store.DBTX, taxpayer, office string) (bool, error) {
	var ok bool
	err := db.QueryRow(ctx,
		`SELECT EXISTS (
		     SELECT 1 FROM transfer_dossier_grant g
		     JOIN transfer_case c ON c.reference = g.transfer
		     WHERE g.taxpayer = $1 AND g.office = $2 AND c.state = 'transferred'
		 )`, taxpayer, office,
	).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("check transferred dossier access: %w", err)
	}
	return ok, nil
}

func insertTransferAcceptanceTask(ctx context.Context, db store.DBTX, task TransferAcceptanceTask) error {
	if task.EvidenceReferences == nil {
		task.EvidenceReferences = []string{}
	}
	_, err := db.Exec(ctx,
		`INSERT INTO transfer_acceptance_task
		 (reference, transfer, taxpayer, office, state, evidence_references, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		 ON CONFLICT (transfer) DO NOTHING`,
		task.Reference, task.Transfer, task.Taxpayer, task.Office, task.State,
		task.EvidenceReferences, task.CreatedAt.UTC(), task.UpdatedAt.UTC(),
	)
	if err != nil {
		return fmt.Errorf("insert transfer acceptance task: %w", err)
	}
	return nil
}

func loadTransferAcceptanceTasks(ctx context.Context, db store.DBTX, office string) ([]TransferAcceptanceTask, error) {
	rows, err := db.Query(ctx,
		`SELECT t.reference, t.transfer, t.taxpayer, t.office, t.state, t.evidence_references,
                c.handover_warnings, t.created_at, t.updated_at
         FROM transfer_acceptance_task t JOIN transfer_case c ON c.reference = t.transfer
         WHERE t.office = $1 AND t.state <> 'rejected'
         ORDER BY t.created_at, t.reference`, office,
	)
	if err != nil {
		return nil, fmt.Errorf("list transfer acceptance tasks: %w", err)
	}
	defer rows.Close()
	out := make([]TransferAcceptanceTask, 0)
	for rows.Next() {
		var t TransferAcceptanceTask
		if scanErr := rows.Scan(&t.Reference, &t.Transfer, &t.Taxpayer, &t.Office, &t.State,
			&t.EvidenceReferences, &t.Warnings, &t.CreatedAt, &t.UpdatedAt); scanErr != nil {
			return nil, fmt.Errorf("scan transfer acceptance task: %w", scanErr)
		}
		if t.EvidenceReferences == nil {
			t.EvidenceReferences = []string{}
		}
		t.CreatedAt = t.CreatedAt.UTC()
		t.UpdatedAt = t.UpdatedAt.UTC()
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate transfer acceptance tasks: %w", err)
	}
	return out, nil
}

func loadTransferCaseBySourceKey(ctx context.Context, db store.DBTX, key string) (TransferCase, bool, error) {
	if key == "" {
		return TransferCase{}, false, nil
	}
	c, err := scanTransferCase(db.QueryRow(ctx,
		transferCaseSelect+` WHERE source_key = $1`, key))
	if errors.Is(err, pgx.ErrNoRows) {
		return TransferCase{}, false, nil
	}
	if err != nil {
		return TransferCase{}, false, fmt.Errorf("load transfer case by source key: %w", err)
	}
	return c, true, nil
}

func listPendingTransferCasesByFromOffice(ctx context.Context, db store.DBTX, office string) ([]TransferCase, error) {
	rows, err := db.Query(ctx,
		transferCaseSelect+` WHERE from_office = $1 AND state = 'pending' ORDER BY created_at, reference`, office)
	if err != nil {
		return nil, fmt.Errorf("list supervisor transfer cases: %w", err)
	}
	defer rows.Close()
	out := make([]TransferCase, 0)
	for rows.Next() {
		c, scanErr := scanTransferCase(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan supervisor transfer case: %w", scanErr)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate supervisor transfer cases: %w", err)
	}
	return out, nil
}

func listTransferCases(ctx context.Context, db store.DBTX, taxpayer string) ([]TransferCase, error) {
	query := transferCaseSelect
	var args []any
	if taxpayer != "" {
		query += ` WHERE taxpayer = $1`
		args = append(args, taxpayer)
	}
	query += ` ORDER BY created_at, reference`
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list transfer cases: %w", err)
	}
	defer rows.Close()
	out := make([]TransferCase, 0)
	for rows.Next() {
		c, scanErr := scanTransferCase(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan transfer case: %w", scanErr)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate transfer cases: %w", err)
	}
	return out, nil
}

func taxpayerReservationHolder(ctx context.Context, db store.DBTX, taxpayer string) (string, error) {
	active, found, err := ActiveReservation(ctx, db, taxpayer, "")
	if err != nil {
		return "", err
	}
	if !found {
		return "", nil
	}
	return active.HolderID, nil
}

func reserveTaxpayer(ctx context.Context, db store.DBTX, taxpayer, holder string, now time.Time) error {
	return Reserve(ctx, db, Reservation{
		Taxpayer: taxpayer, HolderKind: ReservationHolderTransfer, HolderID: holder,
	}, now)
}

func persistTransferClosure(ctx context.Context, tx pgx.Tx, c TransferCase, next string, now time.Time) error {
	tag, err := tx.Exec(ctx, `UPDATE transfer_case SET state=$4, revision=revision+1, updated_at=$5
 WHERE reference=$1 AND revision=$2 AND state=$3`, c.Reference, c.Revision, c.State, next, now)
	if err != nil {
		return fmt.Errorf("close transfer: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return refuse(transferTarget, c.FromOffice, ErrStaleRevision)
	}
	if c.State == TransferStateTransferred {
		if err := finishTransferTask(ctx, tx, c.Reference, TransferAcceptanceStateRejected, now); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM transfer_dossier_grant WHERE transfer=$1`, c.Reference); err != nil {
		return fmt.Errorf("revoke transfer grant: %w", err)
	}
	return releaseTaxpayerReservation(ctx, tx, c.Taxpayer, c.Reference)
}

// Use the address verified for this replacement even if delivery is delayed
// until after another move. Coordinates stay off the credential.
func replacementAddress(ctx context.Context, db store.DBTX, key, taxpayer string) (string, error) {
	var address string
	err := db.QueryRow(ctx, `SELECT concat_ws(', ', destination_address->>'first_line',
 destination_address->>'second_line', destination_address->>'locality',
 destination_address->>'region', destination_address->>'postal_code', destination_address->>'country')
 FROM outbound_request r JOIN transfer_case c ON c.reference=r.transfer
 WHERE r.request_key=$1 AND c.taxpayer=$2 AND c.destination_address IS NOT NULL`, key, taxpayer).Scan(&address)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("load replacement address: %w", err)
	}
	return address, nil
}
