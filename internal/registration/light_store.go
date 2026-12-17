package registration

import (
	"context"
	"fmt"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func fullIdentityExists(ctx context.Context, db store.DBTX, key duplicate.Key) (bool, error) {
	var found bool
	err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM identity_record i JOIN taxpayer t ON t.party=i.party
 WHERE i.kind=$1 AND i.issuer=$2 AND i.document_kind=$3 AND i.number=$4 AND i.state IN ('active','archived'))`, key.Kind, key.Issuer, key.DocumentKind, key.Number).Scan(&found)
	return found, err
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
	var p TradingPass
	err := db.QueryRow(ctx, `SELECT party,identifier,reason,to_char(starts,'YYYY-MM-DD'),to_char(ends,'YYYY-MM-DD'),state,revision FROM trading_pass WHERE party=$1`, partyRef).Scan(&p.Party, &p.Identifier, &p.Reason, &p.Starts, &p.Ends, &p.State, &p.Revision)
	if err != nil {
		return TradingPass{}, fmt.Errorf("load trading pass: %w", err)
	}
	return p, nil
}
