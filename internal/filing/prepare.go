package filing

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const prepareObligationsActor = "registry"

// PrepareRequest names the taxpayer registrations and day for which Filing
// must make sure obligations exist.
type PrepareRequest struct {
	TaxpayerReference string
	TaxType           string
	Through           string
}

// PrepareObligations makes sure every ready registration view for the taxpayer
// and tax type has its missing obligations derived through the requested day.
// It uses the same reconciliation as the daily run, is idempotent, and returns
// the obligations it created. A view that is not ready refuses the whole call
// with registration_view_not_ready and changes nothing.
func PrepareObligations(ctx context.Context, st *store.Store, pack *countrypack.Pack,
	c clock.Clock, request PrepareRequest,
) ([]Obligation, error) {
	if err := validatePrepareObligations(st, pack, request); err != nil {
		return nil, err
	}
	if c == nil {
		c = clock.RealClock{}
	}
	now := c.Now().UTC()
	day, err := pack.LocalDay(now)
	if err != nil {
		return nil, fmt.Errorf("prepare obligations local day: %w", err)
	}
	through, err := prepareThrough(day, request.Through, pack.Filing.ObligationHorizonMonths)
	if err != nil {
		return nil, err
	}
	prepared := make([]Obligation, 0)
	err = st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		views, err := prepareRegistrationViews(ctx, tx, request.TaxpayerReference, request.TaxType)
		if err != nil {
			return err
		}
		if err := requireReadyPreparationViews(views); err != nil {
			return err
		}
		for _, view := range views {
			created, err := reconcileObligations(ctx, tx, ReconcileInput{
				View: view, Pack: pack, AsOf: day, Through: through,
				Actor: prepareObligationsActor, Now: now,
			})
			if err != nil && !isRegistrationNotEligible(err) {
				return err
			}
			prepared = append(prepared, created...)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return prepared, nil
}

func validatePrepareObligations(st *store.Store, pack *countrypack.Pack,
	request PrepareRequest,
) error {
	if st == nil {
		return fmt.Errorf("prepare obligations: store unavailable")
	}
	if pack == nil {
		return fmt.Errorf("prepare obligations: pack unavailable")
	}
	if strings.TrimSpace(request.TaxpayerReference) == "" || strings.TrimSpace(request.TaxType) == "" {
		return fmt.Errorf("prepare obligations: taxpayer and tax type are required")
	}
	if !validDay(request.Through) {
		return fmt.Errorf("prepare obligations: through day %q is invalid", request.Through)
	}
	if pack.Filing.ObligationHorizonMonths <= 0 {
		return fmt.Errorf("prepare obligations: pack obligation horizon is invalid")
	}
	return nil
}

func prepareThrough(day, requested string, months int) (string, error) {
	horizon, err := horizonThrough(day, months)
	if err != nil {
		return "", err
	}
	if requested > horizon {
		return requested, nil
	}
	return horizon, nil
}

func prepareRegistrationViews(ctx context.Context, tx pgx.Tx,
	taxpayer, taxType string,
) ([]RegistrationView, error) {
	rows, err := tx.Query(ctx,
		`SELECT `+registrationViewColumns+` FROM registration_view
		 WHERE taxpayer_reference = $1 AND tax_type = $2
		 ORDER BY registration_reference FOR UPDATE`, taxpayer, taxType)
	if err != nil {
		return nil, fmt.Errorf("load registration views for %s/%s: %w", taxpayer, taxType, err)
	}
	defer rows.Close()
	var views []RegistrationView
	for rows.Next() {
		view, scanErr := scanRegistrationView(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan registration view for %s/%s: %w", taxpayer, taxType, scanErr)
		}
		views = append(views, view)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate registration views for %s/%s: %w", taxpayer, taxType, err)
	}
	rows.Close()
	if err := populateFrequencyStarts(ctx, tx, views); err != nil {
		return nil, err
	}
	return views, nil
}

func requireReadyPreparationViews(views []RegistrationView) error {
	if len(views) == 0 {
		return preparationViewNotReady()
	}
	for _, view := range views {
		if view.ViewState != ViewReady {
			return preparationViewNotReady()
		}
	}
	return nil
}

func preparationViewNotReady() error {
	return domain.NewConflict(domain.ReasonRegistrationViewNotReady, "/registration_reference",
		"registration view is not ready; repair it from the registry snapshot before preparing returns")
}
