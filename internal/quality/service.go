package quality

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Service profiles the register under the active country pack.
type Service struct {
	db     *store.Store
	pack   *countrypack.Pack
	writer *audit.Writer
}

// NewService binds the pack and protected read audit writer to the register.
func NewService(db *store.Store, pack *countrypack.Pack, writer *audit.Writer) *Service {
	return &Service{db, pack, writer}
}

// Export returns identifier-free counts across all offices.
func (s *Service) Export(ctx context.Context) (Report, error) {
	return scan(ctx, s.db, s.pack, "")
}

// Details audits access and restricts findings to the assigned active office.
func (s *Service) Details(ctx context.Context, p auth.Principal, requestID string) (Report, error) {
	const target = "register_quality"
	office := string(p.Office)
	event := audit.Event{Actor: p.ID, Office: office, Channel: "staff", Purpose: "profile register data quality", Correlation: requestID, Target: target, TargetKind: target}
	allowed := office != "" && p.OfficeAssigned() && p.HasAnyRole(auth.RoleMaker, auth.RoleChecker, auth.RoleSupervisor, auth.RoleAuditor)
	var report Report
	err := s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if !allowed {
			event.Reason = "scoped staff required"
			return s.writer.RecordReadDenied(ctx, tx, event)
		}
		var err error
		report, err = scan(ctx, tx, s.pack, office)
		if err != nil {
			return err
		}
		event.Reason = "active office findings"
		return s.writer.RecordRead(ctx, tx, event)
	})
	if err != nil {
		return Report{}, err
	}
	if !allowed {
		return Report{}, domain.ErrForbidden
	}
	return report, nil
}
