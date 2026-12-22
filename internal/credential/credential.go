// Package credential stores issued registry credentials and records their
// immediate invalidation when a taxpayer reaches a terminal state.
package credential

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

// Credential lifecycle states.
const (
	StatusValid   = "valid"
	StatusInvalid = "invalid"

	KindDeregistration = "deregistration_certificate"
	KindNotice         = "deregistration_notice"
	KindRegistration   = "registration"
	KindTaxType        = "tax_type"
)

// Credential is one issued registry credential. Terminal deregistration marks
// every valid registration credential invalid with the closure effective date.
type Credential struct {
	Reference                 string     `json:"reference"`
	Taxpayer                  string     `json:"taxpayer"`
	TaxType                   string     `json:"tax_type,omitempty"`
	Kind                      string     `json:"kind"`
	Serial                    string     `json:"serial"`
	Status                    string     `json:"status"`
	IssuedAt                  time.Time  `json:"issued_at"`
	InvalidatedAt             *time.Time `json:"invalidated_at,omitempty"`
	InvalidationEffectiveDate string     `json:"invalidation_effective_date,omitempty"`
	CreatedAt                 time.Time  `json:"created_at"`
	UpdatedAt                 time.Time  `json:"updated_at"`
}

// ErrDuplicateCredential reports that a credential reference already exists.
var ErrDuplicateCredential = domain.NewError(domain.CodeConflict, "credential already exists")

// IssueRequest asks to store one valid issued credential.
type IssueRequest struct {
	Reference string
	Taxpayer  string
	TaxType   string
	Kind      string
	Serial    string
	IssuedAt  time.Time
}

const credentialSelect = `SELECT reference, taxpayer, tax_type, kind, serial, status,
       issued_at, invalidated_at,
       COALESCE(to_char(invalidation_effective_date, 'YYYY-MM-DD'), ''),
       created_at, updated_at
	FROM issued_credential`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanCredential(scanner rowScanner) (Credential, error) {
	var c Credential
	if err := scanner.Scan(
		&c.Reference, &c.Taxpayer, &c.TaxType, &c.Kind, &c.Serial, &c.Status,
		&c.IssuedAt, &c.InvalidatedAt, &c.InvalidationEffectiveDate,
		&c.CreatedAt, &c.UpdatedAt,
	); err != nil {
		return Credential{}, err
	}
	return c, nil
}

func normalizeIssue(r IssueRequest, now time.Time) (IssueRequest, error) {
	r.Reference = strings.TrimSpace(r.Reference)
	r.Taxpayer = strings.TrimSpace(r.Taxpayer)
	r.TaxType = strings.TrimSpace(r.TaxType)
	r.Kind = strings.TrimSpace(r.Kind)
	r.Serial = strings.TrimSpace(r.Serial)
	if r.Kind == "" {
		r.Kind = KindRegistration
	}
	if r.Serial == "" {
		r.Serial = r.Reference
	}
	if r.Reference == "" || r.Taxpayer == "" {
		return IssueRequest{}, fmt.Errorf("credential reference and taxpayer are required")
	}
	if r.IssuedAt.IsZero() {
		r.IssuedAt = now
	}
	return r, nil
}

// Issue stores one valid credential through db, which may be a pool or a
// transaction. Its reference is unique.
func Issue(ctx context.Context, db store.DBTX, req IssueRequest, now time.Time) (Credential, error) {
	if db == nil {
		return Credential{}, fmt.Errorf("issue credential: database unavailable")
	}
	normalized, err := normalizeIssue(req, now)
	if err != nil {
		return Credential{}, err
	}
	return issueAtomic(ctx, db, func(tx pgx.Tx) (Credential, error) {
		credential, err := scanCredential(tx.QueryRow(ctx,
			`INSERT INTO issued_credential
		 (reference, taxpayer, tax_type, kind, serial, status, issued_at,
		  created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, 'valid', $6, $7, $7)
		 RETURNING `+`reference, taxpayer, tax_type, kind, serial, status,
		     issued_at, invalidated_at,
		     COALESCE(to_char(invalidation_effective_date, 'YYYY-MM-DD'), ''),
		     created_at, updated_at`,
			normalized.Reference, normalized.Taxpayer, normalized.TaxType,
			normalized.Kind, normalized.Serial, normalized.IssuedAt.UTC(), now.UTC(),
		))
		if err != nil {
			if isDuplicate(err) {
				return Credential{}, ErrDuplicateCredential
			}
			return Credential{}, fmt.Errorf("insert issued credential: %w", err)
		}
		return credential, recordIssue(ctx, tx, credential.Reference, now)
	})
}

// ListByTaxpayer returns every credential for a taxpayer in reference order.
func ListByTaxpayer(ctx context.Context, db store.DBTX, taxpayer string) ([]Credential, error) {
	if db == nil {
		return nil, fmt.Errorf("list credentials: database unavailable")
	}
	rows, err := db.Query(ctx,
		credentialSelect+` WHERE taxpayer = $1 ORDER BY reference`, strings.TrimSpace(taxpayer))
	if err != nil {
		return nil, fmt.Errorf("query credentials: %w", err)
	}
	defer rows.Close()
	out := make([]Credential, 0)
	for rows.Next() {
		credential, scanErr := scanCredential(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan credential: %w", scanErr)
		}
		out = append(out, credential)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate credentials: %w", err)
	}
	return out, nil
}

// InvalidateForTaxpayerTx marks every valid credential for taxpayer invalid
// with the closure effective date inside tx. Replays are no-ops and keep the
// original invalidation timestamp and date.
func InvalidateForTaxpayerTx(ctx context.Context, tx pgx.Tx, taxpayer, effectiveDate string,
	now time.Time) ([]Credential, error) {
	if tx == nil {
		return nil, fmt.Errorf("invalidate credentials: transaction unavailable")
	}
	taxpayer = strings.TrimSpace(taxpayer)
	if taxpayer == "" {
		return nil, fmt.Errorf("invalidate credentials: taxpayer is required")
	}
	if _, err := time.Parse("2006-01-02", effectiveDate); err != nil {
		return nil, fmt.Errorf("invalidate credentials: invalid effective date %q", effectiveDate)
	}
	rows, err := tx.Query(ctx,
		`UPDATE issued_credential
		 SET status = 'invalid', invalidated_at = $2,
		     invalidation_effective_date = $3::date, updated_at = $2
		 WHERE taxpayer = $1 AND status = 'valid' AND kind NOT IN ('deregistration_notice','deregistration_certificate')
		 RETURNING `+`reference, taxpayer, tax_type, kind, serial, status,
		     issued_at, invalidated_at,
		     COALESCE(to_char(invalidation_effective_date, 'YYYY-MM-DD'), ''),
		     created_at, updated_at`,
		taxpayer, now.UTC(), effectiveDate,
	)
	if err != nil {
		return nil, fmt.Errorf("invalidate issued credentials: %w", err)
	}
	defer rows.Close()
	updated := make([]Credential, 0)
	for rows.Next() {
		credential, scanErr := scanCredential(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan invalidated credential: %w", scanErr)
		}
		updated = append(updated, credential)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate invalidated credentials: %w", err)
	}
	for _, c := range updated {
		if err := recordInvalidation(ctx, tx, c.Reference, "taxpayer_closure", now); err != nil {
			return nil, err
		}
	}
	return updated, nil
}

// InvalidateForTaxTypeTx marks every valid credential for one taxpayer tax
// type account invalid with the closure effective date inside tx. Credentials
// of sibling tax types and the master registration stay untouched. Replays
// are no-ops and keep the original invalidation timestamp and date.
func InvalidateForTaxTypeTx(ctx context.Context, tx pgx.Tx, taxpayer, taxType, effectiveDate string,
	now time.Time) ([]Credential, error) {
	if tx == nil {
		return nil, fmt.Errorf("invalidate tax type credentials: transaction unavailable")
	}
	taxpayer = strings.TrimSpace(taxpayer)
	taxType = strings.TrimSpace(taxType)
	if taxpayer == "" || taxType == "" {
		return nil, fmt.Errorf("invalidate tax type credentials: taxpayer and tax type are required")
	}
	if _, err := time.Parse("2006-01-02", effectiveDate); err != nil {
		return nil, fmt.Errorf("invalidate tax type credentials: invalid effective date %q", effectiveDate)
	}
	rows, err := tx.Query(ctx,
		`UPDATE issued_credential
		 SET status = 'invalid', invalidated_at = $3,
		     invalidation_effective_date = $4::date, updated_at = $3
		 WHERE taxpayer = $1 AND tax_type = $2 AND status = 'valid' AND kind NOT IN ('deregistration_notice','deregistration_certificate')
		 RETURNING `+`reference, taxpayer, tax_type, kind, serial, status,
		     issued_at, invalidated_at,
		     COALESCE(to_char(invalidation_effective_date, 'YYYY-MM-DD'), ''),
		     created_at, updated_at`,
		taxpayer, taxType, now.UTC(), effectiveDate,
	)
	if err != nil {
		return nil, fmt.Errorf("invalidate tax type issued credentials: %w", err)
	}
	defer rows.Close()
	updated := make([]Credential, 0)
	for rows.Next() {
		credential, scanErr := scanCredential(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan invalidated tax type credential: %w", scanErr)
		}
		updated = append(updated, credential)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate invalidated tax type credentials: %w", err)
	}
	for _, c := range updated {
		if err := recordInvalidation(ctx, tx, c.Reference, "tax_type_closure", now); err != nil {
			return nil, err
		}
	}
	return updated, nil
}

func isDuplicate(err error) bool {
	var pgErr interface{ SQLState() string }
	return errors.As(err, &pgErr) && pgErr.SQLState() == "23505"
}
