package registration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

type ownershipDeclarationInput struct {
	decl          OwnershipDeclaration
	partyRef      string
	submittedBy   string
	office        string
	payloadCipher []byte
	submittedAt   time.Time
}

func insertOwnershipDeclaration(ctx context.Context, db store.DBTX, in ownershipDeclarationInput) error {
	decl, partyRef, submittedBy := in.decl, in.partyRef, in.submittedBy
	office, payloadCipher, submittedAt := in.office, in.payloadCipher, in.submittedAt
	_, err := db.Exec(ctx,
		`INSERT INTO ownership_declaration
		 (reference, taxpayer, party, entity_kind, state, version, pack_version,
		  threshold_percent, payload_ciphertext, submitted_by, office, submitted_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		decl.Reference, decl.Taxpayer, partyRef, decl.EntityKind, decl.State,
		decl.Version, decl.PackVersion, decl.ThresholdPercent, payloadCipher,
		submittedBy, office, submittedAt,
	)
	if err != nil {
		return fmt.Errorf("insert ownership declaration: %w", err)
	}
	return nil
}

type ownershipDeclarationRow struct {
	Decl        OwnershipDeclaration
	Party       string
	SubmittedBy string
	Payload     []byte
}

func loadOwnershipDeclaration(ctx context.Context, db store.DBTX, reference string, forUpdate bool) (ownershipDeclarationRow, bool, error) {
	query := `SELECT reference, taxpayer, entity_kind, state, version, pack_version,
	                 threshold_percent, party, submitted_by, payload_ciphertext
	          FROM ownership_declaration WHERE reference = $1`
	if forUpdate {
		query += forUpdateClause
	}
	var row ownershipDeclarationRow
	err := db.QueryRow(ctx, query, reference).Scan(
		&row.Decl.Reference, &row.Decl.Taxpayer, &row.Decl.EntityKind, &row.Decl.State,
		&row.Decl.Version, &row.Decl.PackVersion, &row.Decl.ThresholdPercent,
		&row.Party, &row.SubmittedBy, &row.Payload,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return ownershipDeclarationRow{}, false, nil
	}
	if err != nil {
		return ownershipDeclarationRow{}, false, fmt.Errorf("load ownership declaration: %w", err)
	}
	return row, true, nil
}

func currentOwnershipVersion(ctx context.Context, db store.DBTX, taxpayer string) (int, error) {
	var version int
	err := db.QueryRow(ctx,
		`SELECT COALESCE(MAX(version), 0) FROM ownership_version WHERE taxpayer = $1`,
		taxpayer,
	).Scan(&version)
	if err != nil {
		return 0, fmt.Errorf("load current ownership version: %w", err)
	}
	return version, nil
}

func approveOwnershipDeclaration(ctx context.Context, db store.DBTX, reference, decidedBy string, decidedAt time.Time) (bool, error) {
	tag, err := db.Exec(ctx,
		`UPDATE ownership_declaration SET state = 'approved', decided_by = $2, decided_at = $3
		 WHERE reference = $1 AND state = 'submitted'`,
		reference, decidedBy, decidedAt,
	)
	if err != nil {
		return false, fmt.Errorf("approve ownership declaration: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

type ownershipVersionInput struct {
	personKeys    []string
	version       OwnershipVersion
	declaration   string
	partyRef      string
	approvedBy    string
	payloadCipher []byte
	approvedAt    time.Time
}

func insertOwnershipVersion(ctx context.Context, db store.DBTX, in ownershipVersionInput) error {
	version, declaration, partyRef := in.version, in.declaration, in.partyRef
	approvedBy, payloadCipher, approvedAt := in.approvedBy, in.payloadCipher, in.approvedAt
	_, err := db.Exec(ctx,
		`INSERT INTO ownership_version
		 (taxpayer, version, declaration, party, entity_kind, pack_version,
		  threshold_percent, payload_ciphertext, approved_by, approved_at, person_keys)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		version.Taxpayer, version.Version, declaration, partyRef, version.EntityKind,
		version.PackVersion, version.ThresholdPercent, payloadCipher, approvedBy, approvedAt, in.personKeys,
	)
	if err != nil {
		return fmt.Errorf("insert ownership version: %w", err)
	}
	return nil
}

func loadLatestOwnershipVersion(ctx context.Context, db store.DBTX, taxpayer string) (OwnershipVersion, []byte, bool, error) {
	var version OwnershipVersion
	var payload []byte
	err := db.QueryRow(ctx,
		`SELECT taxpayer, version, declaration, entity_kind, pack_version, threshold_percent, payload_ciphertext
		 FROM ownership_version WHERE taxpayer = $1 ORDER BY version DESC LIMIT 1`,
		taxpayer,
	).Scan(&version.Taxpayer, &version.Version, &version.Declaration, &version.EntityKind,
		&version.PackVersion, &version.ThresholdPercent, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return OwnershipVersion{}, nil, false, nil
	}
	if err != nil {
		return OwnershipVersion{}, nil, false, fmt.Errorf("load ownership version: %w", err)
	}
	return version, payload, true, nil
}

func decodeOwnershipParties(payload []byte) ([]OwnershipParty, error) {
	var parties []OwnershipParty
	if err := json.Unmarshal(payload, &parties); err != nil {
		return nil, fmt.Errorf("decode ownership parties: %w", err)
	}
	return parties, nil
}

func hasOwnershipAuthority(ctx context.Context, db store.DBTX, actor, taxpayer string, now time.Time) (bool, error) {
	var allowed bool
	err := db.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM ownership_authority WHERE actor = $1 AND taxpayer = $2
		AND valid_from <= $3 AND $3 < valid_until)`, actor, taxpayer, now).Scan(&allowed)
	if err != nil {
		return false, fmt.Errorf("check ownership authority: %w", err)
	}
	return allowed, nil
}
