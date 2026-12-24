package registration

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// Screen the submitted revision and recheck it at final review. An existing
// account can become shared even when another high-risk field drove the edit.
func (s *Service) screenLinkedSignals(ctx context.Context, tx pgx.Tx, app Application, now time.Time) error {
	if err := s.screenSharedControl(ctx, tx, app, now); err != nil {
		return err
	}
	taxpayer := ""
	if app.Purpose == PurposeProfileAmendment {
		route, _, err := loadTierRoute(ctx, tx, app.Reference, app.Revision)
		if err != nil || (route.Tier != countrypack.ChangeTierHigh && !route.BankDetailsChanged) {
			return err
		}
		target, found, err := loadTaxpayerByParty(ctx, tx, app.Party)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("taxpayer missing for party %s", app.Party)
		}
		taxpayer = target.Reference
	}
	if err := s.evaluateSharedBankProposal(ctx, tx, app, taxpayer, stringValue(app.Profile.BankReference), now); err != nil {
		return err
	}
	return recordAddressReuse(ctx, tx, app, taxpayer, now, s.pack)
}
