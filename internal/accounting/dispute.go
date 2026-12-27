package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/disputecontract"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const disputeKind = "dispute"

// ReceiveDispute accepts only versioned Audit instructions. A refusal and its
// reply commit together without reserving the hold reference.
func (h Holds) ReceiveDispute(ctx context.Context, source, eventID, action, subject string, raw []byte, publish publishRefusal) error {
	if source != disputecontract.Source {
		return ErrSourceNotAuthorised
	}
	change, err := readDispute(action, subject, raw)
	if err != nil {
		return err
	}
	_, minor, err := domain.ParseMoneyInput(change.Amount, h.Pack.FractionalDigits)
	if err != nil || minor <= 0 {
		return domain.ErrMalformedPayload
	}
	amount, err := packMoney(h.Pack, minor)
	if err != nil {
		return err
	}
	key := instructionKey{source, action, change.HoldReference}
	return h.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		at := h.Clock.Now()
		err := h.applyDispute(ctx, tx, action, change, amount, at)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return key.refuse(ctx, tx, eventID, "liability_unknown", holdTargetKind, at, publish)
		case errors.Is(err, domain.ErrConflict):
			return key.refuse(ctx, tx, eventID, "instruction_reference_conflict", holdTargetKind, at, publish)
		default:
			return err
		}
	})
}

func readDispute(action, subject string, raw []byte) (disputecontract.Change, error) {
	schema := disputecontract.Schema(action)
	if schema == "" {
		return disputecontract.Change{}, ErrKindUnknown
	}
	var change disputecontract.Payload
	if json.Unmarshal(raw, &change) != nil || change.SchemaID == "" {
		return disputecontract.Change{}, domain.ErrMalformedPayload
	}
	if err := change.CheckSchema(schema); err != nil {
		return disputecontract.Change{}, err
	}
	if strings.TrimSpace(change.HoldReference) == "" || strings.TrimSpace(subject) == "" || change.LiabilityReference != subject || change.EffectiveAt.IsZero() {
		return disputecontract.Change{}, domain.ErrMalformedPayload
	}
	return change.Change, nil
}

func (h Holds) applyDispute(ctx context.Context, tx pgx.Tx, action string, in disputecontract.Change, amount domain.Money, at time.Time) error {
	var account string
	var liability int64
	err := tx.QueryRow(ctx, `SELECT a.account_reference,l.id FROM taxpayer_account a
		JOIN liability l ON l.account_id=a.id WHERE l.liability_reference=$1 FOR NO KEY UPDATE OF a`, in.LiabilityReference).Scan(&account, &liability)
	if err != nil {
		return err
	}
	row, err := findHold(ctx, tx, h.Pack, disputecontract.Source, in.HoldReference)
	if errors.Is(err, domain.ErrNotFound) && action == disputecontract.Placed {
		_, err = placeHold(ctx, tx, h.Pack, HoldPlacement{Source: disputecontract.Source, Reference: in.HoldReference, Kind: disputeKind,
			Account: account, Liability: in.LiabilityReference, Amount: &amount, EffectiveFrom: in.EffectiveAt}, at)
		return err
	}
	if err != nil {
		return err
	}
	if row.Kind != disputeKind || !sameOptional(row.LiabilityID, &liability) || !sameOptional(row.Amount, &amount) {
		return domain.ErrConflict
	}
	if action == disputecontract.Lifted {
		_, err = row.lift(ctx, tx, h.Pack, in.EffectiveAt, row.Source, row.Reference, at)
		return err
	}
	// A delayed replay of the placement must never reopen a lifted dispute.
	if !row.EffectiveFrom.Equal(in.EffectiveAt.Truncate(time.Microsecond)) {
		return domain.ErrConflict
	}
	return nil
}
