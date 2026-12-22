package registration

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func generatedAuthorityReference(prefix string) string {
	return prefix + strings.ToLower(rand.Text())
}

func otherActiveBankHolder(ctx context.Context, db store.DBTX, partyRef, bankReference string) (bool, error) {
	var found bool
	err := db.QueryRow(ctx,
		`SELECT EXISTS (
		   SELECT 1
		   FROM party p
		   JOIN taxpayer t ON t.party = p.reference
		   JOIN party_profile_version v ON v.party = p.reference AND v.revision = p.revision
		   WHERE p.reference <> $1 AND t.status = 'active'
		     AND upper(replace(replace(coalesce(v.profile->>'bank_reference', ''), ' ', ''), '-', '')) = $2
		 )`, partyRef, bankReference,
	).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("check active bank reference holder: %w", err)
	}
	return found, nil
}

const sharedBankSelect = `SELECT reference, application, application_revision, coalesce(party,''),
	taxpayer, bank_reference, shared, cleared, confirmation_reference,
	created_at, updated_at
	FROM shared_bank_request`

func scanSharedBankRequest(scanner rowScanner) (sharedBankRequest, error) {
	var r sharedBankRequest
	if err := scanner.Scan(&r.Reference, &r.Application, &r.ApplicationRevision,
		&r.Party, &r.Taxpayer, &r.BankReference, &r.Shared, &r.Cleared,
		&r.ConfirmationReference, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return sharedBankRequest{}, err
	}
	return r, nil
}

func loadSharedBankRequest(ctx context.Context, db store.DBTX, application string,
	revision int) (sharedBankRequest, bool, error) {
	r, err := scanSharedBankRequest(db.QueryRow(ctx,
		sharedBankSelect+` WHERE application = $1 AND application_revision = $2`, application, revision))
	if errors.Is(err, pgx.ErrNoRows) {
		return sharedBankRequest{}, false, nil
	}
	if err != nil {
		return sharedBankRequest{}, false, fmt.Errorf("load shared bank request: %w", err)
	}
	return r, true, nil
}

func insertSharedBankRequest(ctx context.Context, db store.DBTX, r sharedBankRequest) error {
	_, err := db.Exec(ctx,
		`INSERT INTO shared_bank_request
		 (reference, application, application_revision, party, taxpayer,
		  bank_reference, shared, cleared, confirmation_reference, created_at, updated_at)
		 VALUES ($1, $2, $3, nullif($4,''), $5, $6, $7, $8, $9, $10, $11)
		 ON CONFLICT (application, application_revision) DO NOTHING`,
		r.Reference, r.Application, r.ApplicationRevision, r.Party, r.Taxpayer,
		r.BankReference, r.Shared, r.Cleared, r.ConfirmationReference,
		r.CreatedAt, r.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("insert shared bank request: %w", err)
	}
	return nil
}

func ensureSharedBankRequest(ctx context.Context, tx pgx.Tx, app Application, taxpayer, bankReference string,
	now time.Time) (sharedBankRequest, error) {
	r := sharedBankRequest{
		Reference:           generatedAuthorityReference(sharedBankReferencePrefix),
		Application:         app.Reference,
		ApplicationRevision: app.Revision,
		Party:               app.Party,
		Taxpayer:            taxpayer,
		BankReference:       bankReference,
		Shared:              true,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	if err := insertSharedBankRequest(ctx, tx, r); err != nil {
		return sharedBankRequest{}, err
	}
	stored, found, err := loadSharedBankRequest(ctx, tx, app.Reference, app.Revision)
	if err != nil {
		return sharedBankRequest{}, err
	}
	if !found {
		return sharedBankRequest{}, fmt.Errorf("shared bank request missing for %s revision %d", app.Reference, app.Revision)
	}
	return stored, nil
}

func updateSharedBankCleared(ctx context.Context, tx pgx.Tx, r sharedBankRequest,
	confirmation string, now time.Time) error {
	_, err := tx.Exec(ctx,
		`UPDATE shared_bank_request
		 SET cleared = true, confirmation_reference = $2, updated_at = $3, party = $4, taxpayer = $5
		 WHERE reference = $1 AND cleared = false`,
		r.Reference, confirmation, now, r.Party, r.Taxpayer,
	)
	if err != nil {
		return fmt.Errorf("clear shared bank request: %w", err)
	}
	return nil
}

func insertRiskSignal(ctx context.Context, db store.DBTX, signal riskSignal) (bool, error) {
	tag, err := db.Exec(ctx,
		`INSERT INTO risk_signal
		 (reference, application, application_revision, party, taxpayer,
		  signal_type, severity, bank_reference, state, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		 ON CONFLICT (application, application_revision, signal_type) DO NOTHING`,
		signal.Reference, signal.Application, signal.ApplicationRevision,
		signal.Party, signal.Taxpayer, signal.SignalType, signal.Severity,
		signal.BankReference, signal.State, signal.CreatedAt, signal.UpdatedAt,
	)
	if err != nil {
		return false, fmt.Errorf("insert risk signal: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func ensureSharedBankRiskSignal(ctx context.Context, tx pgx.Tx, app Application, taxpayer,
	bankReference string, now time.Time) error {
	signal := riskSignal{
		Reference:           generatedAuthorityReference(riskSignalReferencePrefix),
		Application:         app.Reference,
		ApplicationRevision: app.Revision,
		Party:               app.Party,
		Taxpayer:            taxpayer,
		SignalType:          riskSignalSharedBankType,
		Severity:            riskSignalElevated,
		BankReference:       bankReference,
		State:               riskSignalQueued,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	_, err := insertRiskSignal(ctx, tx, signal)
	return err
}

func clearSharedBankRiskSignal(ctx context.Context, tx pgx.Tx, app Application, now time.Time) error {
	_, err := tx.Exec(ctx,
		`UPDATE risk_signal SET state = $3, updated_at = $4
		 WHERE application = $1 AND application_revision = $2 AND signal_type = $5`,
		app.Reference, app.Revision, riskSignalCleared, now, riskSignalSharedBankType,
	)
	if err != nil {
		return fmt.Errorf("clear shared bank risk signal: %w", err)
	}
	return nil
}

func (s *Service) evaluateSharedBankProposal(ctx context.Context, tx pgx.Tx, app Application,
	taxpayer, bankReference string, now time.Time) error {
	bankReference = duplicate.NormalizeBankReference(bankReference)
	if bankReference == "" {
		return nil
	}
	shared, err := otherActiveBankHolder(ctx, tx, app.Party, bankReference)
	if err != nil {
		return err
	}
	if !shared {
		return nil
	}
	if _, err := ensureSharedBankRequest(ctx, tx, app, taxpayer, bankReference, now); err != nil {
		return err
	}
	return ensureSharedBankRiskSignal(ctx, tx, app, taxpayer, bankReference, now)
}

func (s *Service) validateBankConfirmation(ctx context.Context, tx pgx.Tx, app Application, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", refuse(app.Reference, app.Office, ErrBankConfirmationRequired)
	}
	if !validEvidenceReference(trimmed, s.pack) {
		return "", refuse(app.Reference, app.Office, validationError(issueList{{
			Pointer: bankConfirmationPtr, Reason: reasonInvalidFormat,
			Detail: "bank confirmation reference must be 8 to 32 letters or digits",
		}}))
	}
	if err := s.checkAttachments(ctx, tx, app, []string{trimmed}, nil); err != nil {
		return "", refuse(app.Reference, app.Office, err)
	}
	return trimmed, nil
}

// Validation precedes identity allocation. Bind the proposal only once the
// approving transaction has the final party and taxpayer references.
func (s *Service) prepareSharedBankCommit(ctx context.Context, tx pgx.Tx, app Application, confirmation string) (*sharedBankRequest, error) {
	record, found, err := loadSharedBankRequest(ctx, tx, app.Reference, app.Revision)
	if err != nil || !found || record.Cleared {
		return nil, err
	}
	record.ConfirmationReference, err = s.validateBankConfirmation(ctx, tx, app, confirmation)
	if err != nil {
		return nil, err
	}
	return &record, nil
}

func finalizeLinkedSignals(ctx context.Context, tx pgx.Tx, app Application, record *sharedBankRequest, now time.Time) error {
	if app.Purpose != PurposeProfileAmendment {
		if err := bindRegistrationSignals(ctx, tx, app); err != nil {
			return err
		}
	}
	if record == nil {
		return nil
	}
	record.Party, record.Taxpayer = app.Party, app.TaxpayerRef
	if err := updateSharedBankCleared(ctx, tx, *record, record.ConfirmationReference, now); err != nil {
		return err
	}
	return clearSharedBankRiskSignal(ctx, tx, app, now)
}
