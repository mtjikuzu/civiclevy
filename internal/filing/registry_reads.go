package filing

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

// RegistryReads answers clearance checks against committed Filing data. Each
// call uses one snapshot for readiness and results. A missing match means no
// known activity. An existing, incomplete view cannot give clearance.
type RegistryReads struct {
	Store *store.Store
}

type readScope struct {
	taxpayer, taxType, registration string
}

func (s readScope) check(ctx context.Context, tx pgx.Tx) error {
	var unready bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM registration_view WHERE view_state <> $1 AND
		CASE WHEN $2::text <> '' THEN registration_reference = $2
		ELSE taxpayer_reference = $3 AND tax_type = $4 END)`,
		ViewReady, s.registration, s.taxpayer, s.taxType).Scan(&unready)
	if err != nil {
		return fmt.Errorf("check Filing registration view: %w", err)
	}
	if unready {
		return preparationViewNotReady()
	}
	return nil
}

func readSnapshot[T any](ctx context.Context, st *store.Store, scope readScope, read func(pgx.Tx) (T, error)) (T, error) {
	var result T
	if st == nil || scope.registration == "" && (strings.TrimSpace(scope.taxpayer) == "" || strings.TrimSpace(scope.taxType) == "") {
		return result, fmt.Errorf("filing read requires a store and a registration or taxpayer and tax type")
	}
	err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ ONLY"); err != nil {
			return err
		}
		if err := scope.check(ctx, tx); err != nil {
			return err
		}
		var err error
		result, err = read(tx)
		return err
	})
	if err != nil {
		var zero T
		return zero, err
	}
	return result, nil
}

// UnpostedReturn identifies a pending version or an overdue obligation with
// no accepted return. Only an accepted version has a filing instant.
type UnpostedReturn struct {
	Obligation string
	TaxType    string
	UnpostedAt time.Time
}

// UnpostedReturns includes every currently pending version. The local day
// applies only to overdue obligations, excluding those due today.
func (q RegistryReads) UnpostedReturns(ctx context.Context, taxpayer, taxType, day string) ([]UnpostedReturn, error) {
	local, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return nil, fmt.Errorf("filing overdue cutoff: %w", err)
	}
	return readSnapshot(ctx, q.Store, readScope{taxpayer: taxpayer, taxType: taxType}, func(tx pgx.Tx) ([]UnpostedReturn, error) {
		rows, err := tx.Query(ctx, `SELECT tr.obligation,rv.tax_type,v.filed_at
			FROM return_version v JOIN tax_return tr ON tr.reference=v."return"
			JOIN registration_view rv ON rv.registration_reference=tr.registration_reference
			WHERE rv.taxpayer_reference=$1 AND rv.tax_type=$2
			AND v.state IN ('submitted','awaiting_prior','awaiting_approval','assessed','handed_over')
			ORDER BY v.filed_at,tr.reference,v.version_no`, taxpayer, taxType)
		if err != nil {
			return nil, err
		}
		items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[UnpostedReturn])
		if err != nil {
			return nil, err
		}
		unfiled, err := outstandingThrough(ctx, tx, taxpayer, taxType, local.AddDate(0, 0, -1).Format(time.DateOnly))
		if err != nil {
			return nil, err
		}
		for _, o := range unfiled {
			items = append(items, UnpostedReturn{Obligation: o.Obligation, TaxType: taxType})
		}
		return items, nil
	})
}

// DraftReturns lists currently editable drafts. Drafts are mutable and have
// no historical cutoff or due-date filter.
func (q RegistryReads) DraftReturns(ctx context.Context, taxpayer, taxType string) ([]string, error) {
	return readSnapshot(ctx, q.Store, readScope{taxpayer: taxpayer, taxType: taxType}, func(tx pgx.Tx) ([]string, error) {
		rows, err := tx.Query(ctx, `SELECT tr.reference
			FROM return_draft d JOIN tax_return tr ON tr.reference=d."return"
			JOIN registration_view rv ON rv.registration_reference=tr.registration_reference
			WHERE rv.taxpayer_reference=$1 AND rv.tax_type=$2 ORDER BY tr.reference`, taxpayer, taxType)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	})
}

// OpenedThrough returns the latest non-cancelled period open by the local
// day, or the zero time when no period has opened.
func (q RegistryReads) OpenedThrough(ctx context.Context, registration, day string) (time.Time, error) {
	if !validDay(day) || strings.TrimSpace(registration) == "" {
		return time.Time{}, fmt.Errorf("invalid opened period registration or cutoff")
	}
	return readSnapshot(ctx, q.Store, readScope{registration: registration}, func(tx pgx.Tx) (time.Time, error) {
		var start *string
		err := tx.QueryRow(ctx, `SELECT max(period_start) FROM obligation
			WHERE registration_reference=$1 AND opens_on <= $2 AND state <> $3`, registration, day, ObligationCancelled).Scan(&start)
		if err != nil || start == nil {
			return time.Time{}, err
		}
		return time.Parse(time.DateOnly, *start)
	})
}
