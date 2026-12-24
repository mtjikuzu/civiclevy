package filing

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// ViewQueryer is the read capability accepted by the registration view gate.
// Transactions and stores both satisfy it.
type ViewQueryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// LoadRegistrationView reads the stored view even when it is not ready, so a
// read of existing obligations can still report that the view is stale.
func LoadRegistrationView(ctx context.Context, q ViewQueryer, ref string) (RegistrationView, bool, error) {
	if q == nil {
		return RegistrationView{}, false, errors.New("filing view query unavailable")
	}
	view, err := scanRegistrationView(q.QueryRow(ctx,
		`SELECT `+registrationViewColumns+` FROM registration_view WHERE registration_reference = $1`, ref))
	if errors.Is(err, pgx.ErrNoRows) {
		return RegistrationView{}, false, nil
	}
	if err != nil {
		return RegistrationView{}, false, fmt.Errorf("load registration view %s: %w", ref, err)
	}
	if err := populateFrequencyStart(ctx, q, &view); err != nil {
		return RegistrationView{}, false, err
	}
	return view, true, nil
}

// RequireReadyView refuses a command or derivation that needs the registration
// view while it is missing or not ready. The refusal is the published 409
// conflict reason registration_view_not_ready.
func RequireReadyView(ctx context.Context, q ViewQueryer, ref string) (RegistrationView, error) {
	view, found, err := LoadRegistrationView(ctx, q, ref)
	if err != nil {
		return RegistrationView{}, err
	}
	if !found || view.ViewState != ViewReady {
		return view, domain.NewConflict(domain.ReasonRegistrationViewNotReady, "/registration_reference",
			"registration view is missing or stale; repair it from the registry snapshot before continuing")
	}
	return view, nil
}
