package payments

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// PayoutAccountQuery answers clearance checks without exposing account details.
type PayoutAccountQuery struct {
	Store *store.Store
}

const eligiblePayoutAccounts = `SELECT a.reference FROM payments.payout_account a
		WHERE a.taxpayer = $1 AND a.state = $2
		  AND NOT EXISTS (
		    SELECT FROM payments.payout_account replacement
		    WHERE replacement.taxpayer = a.taxpayer AND replacement.replaces = a.reference
		      AND replacement.state = $3
		  )`

// HasVerifiedPayoutAccount excludes an account being replaced during cooling.
// The old account remains payable by explicit reference, but clearance has no
// selected destination and must wait for the change to resolve.
func (q PayoutAccountQuery) HasVerifiedPayoutAccount(ctx context.Context, taxpayer string) (bool, error) {
	if q.Store == nil {
		return false, domain.ErrUnavailable
	}
	var verified bool
	err := q.Store.QueryRow(ctx, `SELECT EXISTS (
		`+eligiblePayoutAccounts+`
	)`, taxpayer, PayoutAccountStateVerified, PayoutAccountStateCoolingOff).Scan(&verified)
	return verified, err
}

type storedPayoutAccount struct {
	Reference                 string
	Taxpayer                  string
	HolderName                string
	AccountIdentifierCipher   []byte
	AccountIdentifierIndex    string
	AccountIdentifierLastFour string
	AccountIdentifierLength   int
	State                     string
	Replaces                  string
	CoolingUntil              string
	StepUpReference           string
	PackVersion               string
	ThirdParty                bool
	ThirdPartyBasis           string
	ThirdPartyEvidenceSHA256  string
	ThirdPartyApprovalState   string
	ThirdPartyRecordedBy      string
	ThirdPartyRecordedOffice  string
	ThirdPartyRecordedAt      *time.Time
	Revision                  int
	CreatedAt                 time.Time
	UpdatedAt                 time.Time
}

const payoutAccountColumns = `reference, taxpayer, holder_name,
	account_identifier_cipher, account_identifier_index,
	account_identifier_last_four, account_identifier_length,
	state, step_up_reference, pack_version,
	third_party, third_party_basis, third_party_evidence_sha256,
	third_party_approval_state, third_party_recorded_by,
	third_party_recorded_office, third_party_recorded_at,
	revision, created_at, updated_at,
	COALESCE(replaces, ''), COALESCE(to_char(cooling_until, 'YYYY-MM-DD'), '')`

func scanPayoutAccount(row pgx.Row) (storedPayoutAccount, error) {
	var out storedPayoutAccount
	err := row.Scan(
		&out.Reference, &out.Taxpayer, &out.HolderName,
		&out.AccountIdentifierCipher, &out.AccountIdentifierIndex,
		&out.AccountIdentifierLastFour, &out.AccountIdentifierLength,
		&out.State, &out.StepUpReference, &out.PackVersion,
		&out.ThirdParty, &out.ThirdPartyBasis, &out.ThirdPartyEvidenceSHA256,
		&out.ThirdPartyApprovalState, &out.ThirdPartyRecordedBy,
		&out.ThirdPartyRecordedOffice, &out.ThirdPartyRecordedAt,
		&out.Revision, &out.CreatedAt, &out.UpdatedAt,
		&out.Replaces, &out.CoolingUntil,
	)
	return out, err
}

func insertPayoutAccount(ctx context.Context, db store.DBTX, row storedPayoutAccount) error {
	_, err := db.Exec(ctx, `INSERT INTO payments.payout_account
		(reference, taxpayer, holder_name, account_identifier_cipher,
		 account_identifier_index, account_identifier_last_four,
		 account_identifier_length, state, step_up_reference, pack_version,
		 third_party, third_party_basis, third_party_evidence_sha256,
		 third_party_approval_state, third_party_recorded_by,
		 third_party_recorded_office, third_party_recorded_at,
		 revision, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10,
		 $11, $12, $13, $14, $15, $16, $17, $18, $19, $20)`,
		row.Reference, row.Taxpayer, row.HolderName, row.AccountIdentifierCipher,
		row.AccountIdentifierIndex, row.AccountIdentifierLastFour,
		row.AccountIdentifierLength, row.State, row.StepUpReference,
		row.PackVersion, row.ThirdParty, row.ThirdPartyBasis,
		row.ThirdPartyEvidenceSHA256, row.ThirdPartyApprovalState,
		row.ThirdPartyRecordedBy, row.ThirdPartyRecordedOffice,
		row.ThirdPartyRecordedAt, row.Revision, row.CreatedAt, row.UpdatedAt)
	return err
}

func loadPayoutAccount(ctx context.Context, db store.DBTX, reference string) (storedPayoutAccount, bool, error) {
	row, err := scanPayoutAccount(db.QueryRow(ctx,
		`SELECT `+payoutAccountColumns+` FROM payments.payout_account WHERE reference = $1`,
		reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedPayoutAccount{}, false, nil
	}
	if err != nil {
		return storedPayoutAccount{}, false, err
	}
	return row, true, nil
}

func listPayoutAccounts(ctx context.Context, db store.DBTX, taxpayer string) ([]storedPayoutAccount, error) {
	rows, err := db.Query(ctx,
		`SELECT `+payoutAccountColumns+` FROM payments.payout_account
		 WHERE taxpayer = $1 ORDER BY created_at, reference`, taxpayer)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedPayoutAccount, error) {
		return scanPayoutAccount(row)
	})
}
