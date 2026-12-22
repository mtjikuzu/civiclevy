package registration

import (
	"context"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	customsAvailable   = "available"
	customsUnavailable = "unavailable"
)

// CustomsReadiness is advisory. An unavailable source has no warning list.
type CustomsReadiness struct {
	Status   string   `json:"status"`
	Warnings []string `json:"warnings"`
}

type customsFacts struct {
	available, declarations, imports, registeredImport, registeredVAT bool
}

func (s *Service) customsReadiness(ctx context.Context, db store.DBTX, taxpayer, today string) (*CustomsReadiness, error) {
	facts, err := loadCustomsFacts(ctx, db, taxpayer, today, s.pack.Taxes)
	if err != nil {
		return nil, err
	}
	if !facts.available {
		return &CustomsReadiness{Status: customsUnavailable}, nil
	}
	result := &CustomsReadiness{Status: customsAvailable, Warnings: []string{}}
	if facts.imports && !facts.registeredImport {
		result.Warnings = append(result.Warnings, "missing_import_registration")
	}
	if facts.declarations && !facts.registeredVAT {
		result.Warnings = append(result.Warnings, "vat_review")
	}
	return result, nil
}
