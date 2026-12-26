package filing

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// CorrectionItemView is one corrected line of an auto-corrected return
// version. Money values are decimal strings at the pack scale and difference
// is the submitted value minus the corrected value.
type CorrectionItemView struct {
	Pointer     string `json:"pointer"`
	ScheduleRef string `json:"schedule_ref,omitempty"`
	Original    string `json:"original"`
	Corrected   string `json:"corrected"`
	Difference  string `json:"difference"`
}

type correctionItemRecord struct {
	pointer, scheduleRef            string
	original, corrected, difference int64
}

// GetCorrections returns the correction items of one return version in pointer
// order under the same read access as the return version. A version with no
// corrections returns an empty list.
func (s *ReturnService) GetCorrections(ctx context.Context, actor auth.Principal,
	ref string, version int,
) ([]CorrectionItemView, error) {
	if err := s.requireAvailable(); err != nil {
		return nil, err
	}
	record, err := loadReturnAccessRecord(ctx, s.store, ref)
	if err != nil {
		return nil, err
	}
	if err := s.access(s.store).authorizeReturnRead(ctx, actor, record); err != nil {
		return nil, err
	}
	if record.viewState == ViewBootstrapping {
		return nil, registrationViewNotReady()
	}
	if err := requireReturnVersion(ctx, s.store, ref, version); err != nil {
		return nil, err
	}
	items, err := loadCorrectionItemRecords(ctx, s.store, ref, version)
	if err != nil {
		return nil, err
	}
	views := make([]CorrectionItemView, 0, len(items))
	for _, item := range items {
		view, err := correctionItemView(s.pack, s.pack.Currency, item)
		if err != nil {
			return nil, err
		}
		views = append(views, view)
	}
	return views, nil
}

func requireReturnVersion(ctx context.Context, q returnVersionQueryer, ref string,
	version int,
) error {
	if q == nil {
		return errors.New("filing return query unavailable")
	}
	var found int
	err := q.QueryRow(ctx,
		`SELECT 1 FROM return_version WHERE "return" = $1 AND version_no = $2`,
		ref, version).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("find return version %s/v%d: %w", ref, version, err)
	}
	return nil
}

func loadCorrectionItemRecords(ctx context.Context, q returnVersionQueryer,
	returnRef string, versionNo int,
) ([]correctionItemRecord, error) {
	if q == nil {
		return nil, errors.New("filing correction query unavailable")
	}
	rows, err := q.Query(ctx,
		`SELECT pointer, schedule_ref, original, corrected, difference
		 FROM correction_item
		 WHERE "return" = $1 AND version_no = $2
		 ORDER BY pointer`, returnRef, versionNo)
	if err != nil {
		return nil, fmt.Errorf("load correction items %s/v%d: %w",
			returnRef, versionNo, err)
	}
	defer rows.Close()
	items := make([]correctionItemRecord, 0)
	for rows.Next() {
		var item correctionItemRecord
		if err := rows.Scan(&item.pointer, &item.scheduleRef, &item.original,
			&item.corrected, &item.difference); err != nil {
			return nil, fmt.Errorf("scan correction item %s/v%d: %w",
				returnRef, versionNo, err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate correction items %s/v%d: %w",
			returnRef, versionNo, err)
	}
	return items, nil
}

func correctionItemView(pack *countrypack.Pack, currency string,
	item correctionItemRecord,
) (CorrectionItemView, error) {
	original, err := correctionMoney(pack, currency, item.original,
		item.pointer, "original")
	if err != nil {
		return CorrectionItemView{}, err
	}
	corrected, err := correctionMoney(pack, currency, item.corrected,
		item.pointer, "corrected")
	if err != nil {
		return CorrectionItemView{}, err
	}
	difference, err := correctionMoney(pack, currency, item.difference,
		item.pointer, "difference")
	if err != nil {
		return CorrectionItemView{}, err
	}
	return CorrectionItemView{
		Pointer: item.pointer, ScheduleRef: item.scheduleRef,
		Original: original, Corrected: corrected, Difference: difference,
	}, nil
}

func correctionMoney(pack *countrypack.Pack, currency string, minor int64,
	pointer, field string,
) (string, error) {
	if pack == nil {
		return "", errors.New("filing correction pack unavailable")
	}
	money, err := domain.NewMoney(currency, pack.FractionalDigits, minor)
	if err != nil {
		return "", fmt.Errorf("format %s for correction %s: %w", field, pointer, err)
	}
	return money.String(), nil
}

func formatCorrectionLine(pack *countrypack.Pack, currency string,
	item correctionItemRecord,
) (string, error) {
	view, err := correctionItemView(pack, currency, item)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s: original %s, corrected %s, difference %s",
		view.Pointer, view.Original, view.Corrected, view.Difference), nil
}
