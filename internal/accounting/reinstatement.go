package accounting

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	reinstatementKind     = "reinstatement"
	reinstatementMovement = "write_off_reinstatement"
)

// The original decision fixes the amount, tier and legal effect. In particular,
// a later change to the pack cannot revive extinguished debt.
type reinstatementTarget struct {
	payload                      writeOff
	taxpayer                     string
	liabilityID, entryID, amount int64
	extinguished, reinstated     bool
}

func (s *Requests) lockWriteOff(ctx context.Context, tx pgx.Tx, reference string, office auth.Office) (reinstatementTarget, error) {
	var t reinstatementTarget
	err := tx.QueryRow(ctx, `SELECT w.write_off_reference, w.tier, w.liability_id, w.entry_id, w.amount_minor,
		w.extinguishes, w.reinstated_by_entry_id IS NOT NULL OR EXISTS
		    (SELECT FROM ledger_entry r WHERE r.reverses_entry_id=w.entry_id),
		l.liability_reference, a.account_reference, a.taxpayer_reference
		FROM write_off w JOIN liability l ON l.id=w.liability_id
		JOIN taxpayer_account a ON a.id=l.account_id
		JOIN registration_view v USING(registration_reference,taxpayer_reference,tax_type)
		WHERE w.write_off_reference=$1 AND v.office=$2 AND a.currency=$3
		FOR SHARE OF v FOR NO KEY UPDATE OF a,w`, reference, office, s.pack.Currency).
		Scan(&t.payload.Reference, &t.payload.Tier, &t.liabilityID, &t.entryID, &t.amount,
			&t.extinguished, &t.reinstated, &t.payload.Liability, &t.payload.Account, &t.taxpayer)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, domain.ErrNotFound
	}
	return t, err
}

func (s *Requests) reinstatementTarget(ctx context.Context, tx pgx.Tx, action RequestAction, w writeOff) (reinstatementTarget, error) {
	t, err := s.lockWriteOff(ctx, tx, w.Reference, action.Actor.Office)
	if err != nil {
		return t, err
	}
	switch {
	case t.payload != w || t.taxpayer != action.Request.Taxpayer:
		return t, domain.ErrNotFound
	case t.extinguished:
		return t, domain.NewConflict(domain.ReasonWriteOffExtinguished, "/write_off", "The write-off extinguished this debt.")
	case t.reinstated:
		return t, domain.NewConflict(domain.ReasonWriteOffAlreadyReinstated, "/write_off", "This write-off has already been reinstated.")
	}
	return t, nil
}

func (s *Requests) validateReinstatement(ctx context.Context, tx pgx.Tx, action RequestAction, w writeOff) error {
	_, err := s.reinstatementTarget(ctx, tx, action, w)
	return err
}

func (s *Service) postReinstatement(ctx context.Context, tx pgx.Tx, action RequestAction, w writeOff) error {
	return s.DispatchMovement(ctx, MovementInstruction{Kind: reinstatementMovement, Source: accountingSource,
		writeOff: &writeOffPosting{s, tx, action, w}})
}

func (s *Requests) applyReinstatement(ctx context.Context, in MovementInstruction) error {
	post := in.writeOff
	if post == nil {
		return domain.ErrMalformedPayload
	}
	tx, action := post.tx, post.action
	t, err := s.reinstatementTarget(ctx, tx, action, post.payload)
	if err != nil {
		return err
	}
	lines, err := loadReversalLines(ctx, tx, t.entryID)
	if err != nil {
		return err
	}
	// Mirror the original accounts and components on the approval day. The
	// liability and its due-date history stay in place.
	at := s.clock.Now().UTC().Truncate(time.Microsecond)
	day, err := s.pack.LocalDay(at)
	if err != nil {
		return err
	}
	resolved := resolvedJournal{at: at, day: day}
	target := reversalTarget{entryID: t.entryID, lines: lines, effectiveOn: day}
	if _, err := appendMainReversal(&resolved, s.pack, in, action, target, day); err != nil {
		return err
	}
	p := journalPoster{service: post.service, pack: s.pack, clock: s.clock}
	j, err := p.recordJournal(ctx, tx, journalRequest{
		Actor: action.Actor.ID, Office: string(action.Actor.Office), Correlation: action.Correlation,
		Voucher: action.Request.VoucherNumber, Entries: []postingEntry{resolved.entries[0].postingEntry},
		WrittenOffLiability: t.liabilityID,
	}, resolved)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE write_off SET reinstated_by_entry_id=$2 WHERE entry_id=$1`, t.entryID, j.EntryIDs[0])
	return err
}
