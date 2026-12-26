package wiring

import (
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing/paper"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// newFilingPaperBatches wires the claimed paper batch assembly job over the
// Filing schema store.
func newFilingPaperBatches(st *store.Store, pack *countrypack.Pack, c clock.Clock,
	officers []auth.Principal,
) *paper.Service {
	if st == nil {
		return nil
	}
	var opts []paper.ServiceOption
	if len(officers) > 0 {
		opts = append(opts, paper.WithCaptureOfficers(officers))
	}
	return paper.NewService(st, pack, c, opts...)
}

// filingPaperCaptureOfficers returns the synthetic capture officers when the
// synthetic principal table is enabled.
func filingPaperCaptureOfficers(getenv func(string) string) []auth.Principal {
	if !SyntheticPrincipalsEnabled(getenv) {
		return nil
	}
	return captureOfficers(DemoPrincipals())
}

// captureOfficers lists the synthetic principals holding the capture officer
// role, in whatever order the identity table yields; allocation itself breaks
// ties by officer id.
func captureOfficers(principals map[string]auth.Principal) []auth.Principal {
	officers := make([]auth.Principal, 0)
	for _, principal := range principals {
		if principal.HasRole(auth.Role(paper.RoleCaptureOfficer)) {
			officers = append(officers, principal)
		}
	}
	return officers
}
