package accounting

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// LoadChart applies the validated pack in one transaction. Keep retired codes
// for historical references, but disable them when absent from the pack.
func LoadChart(ctx context.Context, st *Store, chart []countrypack.ChartAccount) error {
	return st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var batch pgx.Batch
		codes := make([]string, 0, len(chart))
		for _, a := range chart {
			codes = append(codes, a.Code)
			batch.Queue(upsertLedgerAccount, a.Code, a.Name, a.Parent, a.Level, a.Class,
				a.NormalSide, a.Leaf, a.TaxpayerLevel, a.Component, a.ManualAllowed, a.GFSCode, a.Active)
		}
		batch.Queue("UPDATE ledger_account SET active = false WHERE active AND code <> ALL($1)", codes)
		return tx.SendBatch(ctx, &batch).Close()
	})
}

const upsertLedgerAccount = `INSERT INTO ledger_account AS current_account
	(code, name, parent, level, class, normal_side, leaf, taxpayer_level, component, manual_allowed, gfs_code, active)
	VALUES ($1, $2, NULLIF($3, ''), $4, $5, $6, $7, $8, $9, $10, $11, $12)
	ON CONFLICT (code) DO UPDATE SET
		name = excluded.name, parent = excluded.parent, level = excluded.level,
		class = excluded.class, normal_side = excluded.normal_side, leaf = excluded.leaf,
		taxpayer_level = excluded.taxpayer_level, component = excluded.component,
		manual_allowed = excluded.manual_allowed, gfs_code = excluded.gfs_code, active = excluded.active
	WHERE current_account.* IS DISTINCT FROM excluded.*`
