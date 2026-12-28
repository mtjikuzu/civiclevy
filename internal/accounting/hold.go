package accounting

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	holdStateActive = "active"
	holdStateLifted = "lifted"
	holdTargetKind  = "hold"
	holdExpiryKind  = "hold_expiry"
)

// HoldPlacement asks Accounting to record a hold over a liability, or over
// every liability of an account when Liability is empty.
type HoldPlacement struct {
	Source        string
	Reference     string
	Kind          string
	Account       string
	Liability     string
	Amount        *domain.Money
	EffectiveFrom time.Time
	EffectiveTo   *time.Time
}

// HoldLift ends an active hold with an effective instant.
type HoldLift struct {
	Source      string
	Reference   string
	EffectiveTo time.Time
}

// Hold is the recorded state of one hold.
type Hold struct {
	ID            int64
	Source        string
	Reference     string
	Kind          string
	AccountID     int64
	LiabilityID   *int64
	CreditID      *int64
	Amount        *domain.Money
	Stops         HoldStops
	EffectiveFrom time.Time
	EffectiveTo   *time.Time
	State         string
	Revision      int
}

// Holds records and lifts accrual and collection holds.
type Holds struct {
	Store          *Store
	Pack           *countrypack.Pack
	Clock          clock.Clock
	PublishApplied publishInstructionApplied
}

// Place records a hold, or returns the existing recording for a repeated
// reference with identical content.
func (h Holds) Place(ctx context.Context, in HoldPlacement) (Hold, error) {
	if h.Store == nil || h.Pack == nil || h.Clock == nil {
		return Hold{}, domain.ErrUnavailable
	}
	var result Hold
	err := h.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = placeHold(ctx, tx, h.Pack, in, h.Clock.Now())
		return err
	})
	return result, err
}

// Lift ends an active hold. Repeating the same lift is idempotent.
func (h Holds) Lift(ctx context.Context, in HoldLift) (Hold, error) {
	if h.Store == nil || h.Pack == nil || h.Clock == nil {
		return Hold{}, domain.ErrUnavailable
	}
	var result Hold
	err := h.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, err := findHold(ctx, tx, h.Pack, in.Source, in.Reference)
		if err != nil {
			return err
		}
		if row.CreditID != nil {
			return ErrSourceNotAuthorised
		}
		at := h.Clock.Now()
		if in.EffectiveTo.IsZero() {
			in.EffectiveTo = at
		}
		result, err = row.lift(ctx, tx, h.Pack, in.EffectiveTo, in.Source, in.Reference, at)
		return err
	})
	return result, err
}

func (in HoldPlacement) validate(pack *countrypack.Pack) error {
	if strings.TrimSpace(in.Source) == "" || strings.TrimSpace(in.Reference) == "" ||
		strings.TrimSpace(in.Account) == "" || in.EffectiveFrom.IsZero() {
		return domain.ErrInvalid
	}
	if in.EffectiveTo != nil && in.EffectiveTo.Before(in.EffectiveFrom) {
		return invalidHoldEnd()
	}
	if in.Amount == nil {
		return nil
	}
	// A stated slice belongs to one liability. Applying it to every
	// liability in the account would suspend the same amount repeatedly.
	if in.Amount.MinorUnits() <= 0 || in.Liability == "" {
		return domain.ErrInvalid
	}
	amount, err := packMoney(pack, in.Amount.MinorUnits())
	if err != nil || amount != *in.Amount {
		return ErrCurrencyNotLedgerCurrency
	}
	return nil
}

func invalidHoldEnd() error {
	return domain.NewConflict(domain.ReasonInvalidState, "/effective_to", "The hold cannot end before it starts.")
}

func placeHold(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, in HoldPlacement, at time.Time) (Hold, error) {
	policy, ok := pack.HoldPolicy(in.Kind)
	if !ok {
		return Hold{}, domain.ErrInvalid
	}
	if err := in.validate(pack); err != nil {
		return Hold{}, err
	}
	var account int64
	var liability *int64
	err := tx.QueryRow(ctx, `SELECT a.id, l.id FROM taxpayer_account a
		LEFT JOIN liability l ON l.account_id=a.id AND l.liability_reference=$2
		WHERE a.account_reference=$1 AND ($2='' OR l.id IS NOT NULL)
		FOR NO KEY UPDATE OF a`, in.Account, in.Liability).Scan(&account, &liability)
	if errors.Is(err, pgx.ErrNoRows) {
		return Hold{}, domain.ErrNotFound
	}
	if err != nil {
		return Hold{}, err
	}
	var amount *int64
	if in.Amount != nil {
		amount = new(in.Amount.MinorUnits())
	}
	row, err := scanHold(pack, tx.QueryRow(ctx, `INSERT INTO accounting.hold
		(source, hold_reference, kind, account_id, liability_id, amount_minor,
		 stops_interest, stops_penalty, stops_collection, effective_from, effective_to, state)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,'active')
		ON CONFLICT (source, hold_reference) DO NOTHING RETURNING `+holdColumns,
		in.Source, in.Reference, in.Kind, account, liability, amount,
		policy.StopsInterest, policy.StopsPenalty, policy.StopsCollection, in.EffectiveFrom, in.EffectiveTo))
	if errors.Is(err, domain.ErrNotFound) {
		return in.replay(ctx, tx, pack, account, liability)
	}
	if err != nil {
		return Hold{}, err
	}
	return row, row.record(ctx, tx, pack, in.Source, in.Reference, at)
}

func (in HoldPlacement) replay(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, account int64, liability *int64) (Hold, error) {
	row, err := findHold(ctx, tx, pack, in.Source, in.Reference)
	if err != nil {
		return Hold{}, err
	}
	// Compare the supplied facts at PostgreSQL precision. Keep the recorded
	// policy snapshot even if the active pack has since changed.
	if row.CreditID != nil || row.Kind != in.Kind || row.AccountID != account || !sameOptional(row.LiabilityID, liability) ||
		!sameOptional(row.Amount, in.Amount) || !row.EffectiveFrom.Equal(in.EffectiveFrom.Truncate(time.Microsecond)) ||
		!sameHoldEnd(row.EffectiveTo, in.EffectiveTo) {
		return Hold{}, domain.NewConflict(domain.ReasonConflict, "/hold_reference",
			"The hold reference was already used with different content.")
	}
	return row, nil
}

func sameOptional[T comparable](a, b *T) bool {
	return a == b || (a != nil && b != nil && *a == *b)
}

func sameHoldEnd(stored, supplied *time.Time) bool {
	if stored == nil || supplied == nil {
		return stored == supplied
	}
	return stored.Equal(supplied.Truncate(time.Microsecond))
}

func (row Hold) lift(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	end time.Time, actor, correlation string, at time.Time) (Hold, error) {
	if row.State == holdStateLifted {
		if sameHoldEnd(row.EffectiveTo, &end) {
			return row, nil
		}
		return Hold{}, domain.NewConflict(domain.ReasonInvalidState, "/state", "The hold has already been lifted.")
	}
	if end.Before(row.EffectiveFrom) {
		return Hold{}, invalidHoldEnd()
	}
	err := tx.QueryRow(ctx, `UPDATE accounting.hold
		SET state='lifted', effective_to=$2, revision=revision+1
		WHERE id=$1 AND state='active' RETURNING state, effective_to, revision`,
		row.ID, end).Scan(&row.State, &row.EffectiveTo, &row.Revision)
	if err != nil {
		return Hold{}, err
	}
	return row, row.record(ctx, tx, pack, actor, correlation, at)
}

// Record the transition and queue every affected liability atomically.
// A fully suspended liability may have no previous charge row at all.
func (row Hold) record(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, actor, correlation string, at time.Time) error {
	previous, action, effective := "", "hold_placed", row.EffectiveFrom
	if row.State == holdStateLifted {
		previous, action, effective = holdStateActive, "hold_lifted", *row.EffectiveTo
	}
	err := audit.NewWriter(clock.NewFixedClock(at)).WriteLocalHistory(ctx, tx, audit.HistoryRecord{
		Target: row.Reference, TargetKind: holdTargetKind,
		PreviousRevision: row.Revision - 1, TargetRevision: row.Revision,
		PreviousState: previous, NextState: row.State, Action: action,
		Actor: domain.PrincipalID(actor), Channel: audit.ChannelService, CorrelationReference: correlation,
		Outcome: audit.OutcomeSuccess,
	})
	if err != nil || row.CreditID != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO recalculation (liability_id, from_day, cause, queued_at)
		SELECT id, $2::text::date, $3, $4 FROM liability
		WHERE account_id=$1 AND ($5::bigint IS NULL OR id=$5)`,
		row.AccountID, countrypack.StatutoryDay(pack, effective), action, at, row.LiabilityID)
	return err
}

const holdColumns = `id, source, hold_reference, kind, account_id, liability_id, credit_id,
	amount_minor, stops_interest, stops_penalty, stops_collection, effective_from,
	effective_to, state, revision`

func findHold(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, source, reference string) (Hold, error) {
	return scanHold(pack, tx.QueryRow(ctx, "SELECT "+holdColumns+` FROM accounting.hold
		WHERE source=$1 AND hold_reference=$2 FOR UPDATE`, source, reference))
}

func scanHold(pack *countrypack.Pack, row pgx.Row) (Hold, error) {
	var r Hold
	var minor *int64
	err := row.Scan(&r.ID, &r.Source, &r.Reference, &r.Kind, &r.AccountID, &r.LiabilityID, &r.CreditID,
		&minor, &r.Stops.StopsInterest, &r.Stops.StopsPenalty, &r.Stops.StopsCollection,
		&r.EffectiveFrom, &r.EffectiveTo, &r.State, &r.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return Hold{}, domain.ErrNotFound
	}
	if err != nil || minor == nil {
		return r, err
	}
	amount, err := packMoney(pack, *minor)
	r.Amount = &amount
	return r, err
}
