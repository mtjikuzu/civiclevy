package registration

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func lightIdentityStatus(ctx context.Context, db store.DBTX, key duplicate.Key) (full, issued bool, err error) {
	err = db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM taxpayer WHERE party = i.party),
		EXISTS (SELECT 1 FROM trading_pass WHERE party = i.party)
		FROM identity_record i
		WHERE i.kind=$1 AND i.issuer=$2 AND i.document_kind=$3 AND i.number=$4
		  AND i.state IN ('active','archived')`, key.Kind, key.Issuer, key.DocumentKind, key.Number).Scan(&full, &issued)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	return full, issued, err
}

func nextPassSerial(ctx context.Context, db store.DBTX) (int64, error) {
	var serial int64
	err := db.QueryRow(ctx, `UPDATE pass_sequence SET next_serial=next_serial+1 WHERE id=1 RETURNING next_serial-1`).Scan(&serial)
	if err != nil {
		return 0, fmt.Errorf("allocate pass serial: %w", err)
	}
	return serial, nil
}

func insertPass(ctx context.Context, db store.DBTX, p TradingPass, actor domain.PrincipalID, now time.Time) error {
	_, err := db.Exec(ctx, `INSERT INTO trading_pass(party,identifier,reason,starts,ends,state,revision,decided_by,created_at)
 VALUES ($1,$2,$3,$4::text::date,$5::text::date,$6,$7,$8,$9)`, p.Party, p.Identifier, p.Reason, p.Starts, p.Ends, p.State, p.Revision, actor, now)
	if err != nil {
		return fmt.Errorf("insert trading pass: %w", err)
	}
	return nil
}

func loadPass(ctx context.Context, db store.DBTX, partyRef string) (TradingPass, error) {
	return scanPass(db.QueryRow(ctx, passSelect+` WHERE party=$1`, partyRef))
}

const passSelect = `SELECT party,identifier,reason,to_char(starts,'YYYY-MM-DD'),to_char(ends,'YYYY-MM-DD'),state,revision,coalesce(successor,'') FROM trading_pass`

func lockPass(ctx context.Context, tx pgx.Tx, partyRef string) (TradingPass, error) {
	return scanPass(tx.QueryRow(ctx, passSelect+` WHERE party=$1 FOR UPDATE`, partyRef))
}

func scanPass(row rowScanner) (TradingPass, error) {
	var p TradingPass
	err := row.Scan(&p.Party, &p.Identifier, &p.Reason, &p.Starts, &p.Ends, &p.State, &p.Revision, &p.Successor)
	if err != nil {
		return TradingPass{}, fmt.Errorf("load trading pass: %w", err)
	}
	return p, nil
}

type duePass struct{ Party, Office string }

func duePasses(ctx context.Context, tx pgx.Tx, day string) ([]duePass, error) {
	rows, err := tx.Query(ctx, `SELECT t.party,p.office FROM trading_pass t JOIN party p ON p.reference=t.party
 WHERE t.state='live' AND t.ends <= $1::text::date ORDER BY t.identifier`, day)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[duePass])
}

func transitionPass(ctx context.Context, tx pgx.Tx, p TradingPass, next string) error {
	tag, err := tx.Exec(ctx, `UPDATE trading_pass SET state=$3, revision=revision+1, successor=nullif($4,'')
 WHERE identifier=$1 AND revision=$2 AND (state='live' OR (state='expired' AND $3='converted'))`, p.Identifier, p.Revision, next, p.Successor)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonTradingPermitStateRefused, "/pass", "pass state changed concurrently")
	}
	return nil
}

func requestRevocation(ctx context.Context, tx pgx.Tx, p TradingPass, maker domain.PrincipalID, reason string, now time.Time) error {
	tag, err := tx.Exec(ctx, `INSERT INTO pass_revocation_request(identifier,target_revision,maker,reason,requested_at)
 VALUES ($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`, p.Identifier, p.Revision, maker, reason, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonTradingPermitStateRefused, "/pass", "pass revocation is already pending")
	}
	return nil
}

func revocationMaker(ctx context.Context, tx pgx.Tx, p TradingPass) (domain.PrincipalID, error) {
	var maker domain.PrincipalID
	err := tx.QueryRow(ctx, `SELECT maker FROM pass_revocation_request WHERE identifier=$1 AND target_revision=$2`, p.Identifier, p.Revision).Scan(&maker)
	return maker, err
}

func recordRevocation(ctx context.Context, tx pgx.Tx, p TradingPass, maker, checker domain.PrincipalID, reason string, now time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO pass_revocation(identifier,target_revision,maker,checker,reason,revoked_at)
 VALUES ($1,$2,$3,$4,$5,$6)`, p.Identifier, p.Revision, maker, checker, reason, now)
	return err
}
