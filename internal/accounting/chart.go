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
		codes := make([]string, len(chart))
		names := make([]string, len(chart))
		parents := make([]string, len(chart))
		levels := make([]int, len(chart))
		classes := make([]string, len(chart))
		normalSides := make([]string, len(chart))
		leafs := make([]bool, len(chart))
		taxpayerLevels := make([]bool, len(chart))
		components := make([]string, len(chart))
		manualAlloweds := make([]bool, len(chart))
		gfsCodes := make([]string, len(chart))
		actives := make([]bool, len(chart))
		for i, a := range chart {
			codes[i] = a.Code
			names[i] = a.Name
			parents[i] = a.Parent
			levels[i] = a.Level
			classes[i] = a.Class
			normalSides[i] = a.NormalSide
			leafs[i] = a.Leaf
			taxpayerLevels[i] = a.TaxpayerLevel
			components[i] = a.Component
			manualAlloweds[i] = a.ManualAllowed
			gfsCodes[i] = a.GFSCode
			actives[i] = a.Active
		}
		var batch pgx.Batch
		if len(chart) > 0 {
			batch.Queue(upsertLedgerAccounts, codes, names, parents, levels, classes, normalSides,
				leafs, taxpayerLevels, components, manualAlloweds, gfsCodes, actives)
		}
		batch.Queue("UPDATE ledger_account SET active = false WHERE active AND code <> ALL($1)", codes)
		return tx.SendBatch(ctx, &batch).Close()
	})
}

const upsertLedgerAccounts = `INSERT INTO ledger_account AS current_account
	(code, name, parent, level, class, normal_side, leaf, taxpayer_level, component, manual_allowed, gfs_code, active)
	SELECT account.code, account.name, NULLIF(account.parent, ''), account.level, account.class,
	       account.normal_side, account.leaf, account.taxpayer_level, account.component,
	       account.manual_allowed, account.gfs_code, account.active
	FROM unnest(
		$1::text[], $2::text[], $3::text[], $4::int[], $5::text[], $6::text[],
		$7::boolean[], $8::boolean[], $9::text[], $10::boolean[], $11::text[], $12::boolean[]
	) AS account(code, name, parent, level, class, normal_side, leaf, taxpayer_level,
	             component, manual_allowed, gfs_code, active)
	ON CONFLICT (code) DO UPDATE SET
		name = excluded.name, parent = excluded.parent, level = excluded.level,
		class = excluded.class, normal_side = excluded.normal_side, leaf = excluded.leaf,
		taxpayer_level = excluded.taxpayer_level, component = excluded.component,
		manual_allowed = excluded.manual_allowed, gfs_code = excluded.gfs_code, active = excluded.active
	WHERE current_account.* IS DISTINCT FROM excluded.*`
