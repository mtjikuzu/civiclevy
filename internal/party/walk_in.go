package party

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// WalkInBankAction authorizes assisted capture only, never a delegated write.
const WalkInBankAction = "walk_in_bank_change"

// WalkInBank identifies the representative presenting a signed mandate.
type WalkInBank struct {
	Representative string `json:"representative"`
	Mandate        string `json:"digital_bank_authority_reference"`
}

// FieldPermissions are evaluated on each assisted amendment read.
type FieldPermissions struct {
	BankReferenceReadOnly bool `json:"bank_reference_read_only"`
}

// BankChanged includes additions and removal of the approved reference.
func BankChanged(base, proposed Profile) bool {
	a, b := base.BankReference, proposed.BankReference
	if a == nil || b == nil {
		return a != b
	}
	return *a != *b
}

// CapturedBank returns the original binding, never a substitute mandate.
func CapturedBank(ctx context.Context, tx pgx.Tx, application string) (WalkInBank, error) {
	var w WalkInBank
	err := tx.QueryRow(ctx, `SELECT representative, mandate FROM walk_in_bank_capture WHERE application=$1`, application).Scan(&w.Representative, &w.Mandate)
	if errors.Is(err, pgx.ErrNoRows) {
		return WalkInBank{}, nil
	}
	if err != nil {
		return WalkInBank{}, fmt.Errorf("load walk-in bank capture: %w", err)
	}
	return w, nil
}

// Authorized locks the grant and parties through commit so revocation and
// suspension serialize with the protected write.
func (w WalkInBank) Authorized(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, subject string, now time.Time) (bool, error) {
	if w.Mandate == "" || w.Representative == "" {
		return false, nil
	}
	var kind string
	err := tx.QueryRow(ctx, `SELECT m.kind FROM representative_mandate m
 JOIN taxpayer c ON c.reference=m.client
 JOIN party cp ON cp.reference=c.party
 JOIN taxpayer r ON r.reference=m.representative
 JOIN party rp ON rp.reference=r.party
 JOIN representative_agent a ON a.reference=m.representative_agent
 WHERE m.reference=$1 AND a.reference=$2 AND cp.reference=$3
 AND a.taxpayer=r.reference AND a.kind=m.kind AND a.state='verified'
 AND c.status='active' AND r.status='active'
 AND m.granted_by=cp.owner AND m.bank_signature_reference<>''
 AND m.accepted_by=rp.owner AND m.state='accepted' AND m.accepted_at<=$4
 AND m.valid_from<=$5 AND m.valid_until>$5 AND $6=ANY(m.actions)
 FOR UPDATE OF c,r,cp,rp,a,m`, w.Mandate, w.Representative, subject, now, now.UTC().Format(time.DateOnly), WalkInBankAction).Scan(&kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check walk-in bank mandate: %w", err)
	}
	policy, ok := pack.MandateKind(kind)
	return ok && slices.Contains(policy.Actions, WalkInBankAction), nil
}

func (d *Draft) checkWalkInBank(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, w WalkInBank, changed bool, now time.Time) error {
	if d.Source != sourceAssisted || d.Purpose != PurposeProfileAmendment {
		return nil
	}
	allowed, err := w.Authorized(ctx, tx, pack, d.SubjectParty, now)
	if err != nil {
		return err
	}
	d.FieldPermissions = &FieldPermissions{BankReferenceReadOnly: !allowed}
	if changed && !allowed {
		return domain.ErrForbidden
	}
	return nil
}

func (s *Service) refreshBankPermissions(ctx context.Context, tx pgx.Tx, d *Draft, changed bool) error {
	if d.Source != sourceAssisted || d.Purpose != PurposeProfileAmendment {
		return nil
	}
	w, err := CapturedBank(ctx, tx, d.Reference)
	if err != nil {
		return err
	}
	return d.checkWalkInBank(ctx, tx, s.pack, w, changed, s.clock.Now())
}

func saveBankCapture(ctx context.Context, tx pgx.Tx, d Draft, w WalkInBank) error {
	if d.FieldPermissions == nil || d.FieldPermissions.BankReferenceReadOnly {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO walk_in_bank_capture(application,mandate,representative) VALUES ($1,$2,$3)`, d.Reference, w.Mandate, w.Representative)
	if err != nil {
		return fmt.Errorf("save walk-in bank capture: %w", err)
	}
	return nil
}

// Assisted reads are masked. Apply only explicit replacements to the locked
// snapshot so neither placeholders nor hidden values round-trip through the form.
type assistedEdit struct {
	Email         *string `json:"email"`
	Phone         *string `json:"phone"`
	BankReference *string `json:"bank_reference"`
}

func (e assistedEdit) apply(d Draft, full *profileInput, out *issueList) Profile {
	p := d.Profile
	if d.Source != sourceAssisted || d.Purpose != PurposeProfileAmendment || full != nil {
		out.add("/assisted_edit", "not_allowed", "use only for assisted amendments without a full profile")
		return p
	}
	if e.Email == nil && e.Phone == nil && e.BankReference == nil {
		out.add("/assisted_edit", "missing", "provide a replacement value")
		return p
	}
	if e.BankReference != nil {
		p.BankReference = e.BankReference
	}
	if e.Email != nil || e.Phone != nil {
		var contact Contact
		if p.Contact != nil {
			contact = *p.Contact
		}
		if e.Email != nil {
			contact.Email = e.Email
		}
		if e.Phone != nil {
			contact.Phone = e.Phone
		}
		p.Contact = &contact
	}
	return p
}
