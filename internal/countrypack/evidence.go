package countrypack

import (
	"fmt"
	"math"
	"time"
)

// EvidenceRules governs dated attachments and the permitted file signatures.
type EvidenceRules struct {
	LinkMinutes int                 `json:"linkMinutes"`
	Catalogues  []EvidenceCatalogue `json:"catalogues"`
	Types       []string            `json:"types"`
	MaxMB       int                 `json:"maxMB"`
	MaxAgeDays  int                 `json:"maxAgeDays"`
	ExpiryDays  int                 `json:"expiryDays"`
}

func (p *Pack) checkEvidence() error {
	r := p.Evidence
	if r.LinkMinutes <= 0 || int64(r.LinkMinutes) > math.MaxInt64/int64(time.Minute) {
		return fmt.Errorf("evidence linkMinutes must be a positive duration in minutes")
	}
	if len(r.Types) == 0 || r.MaxMB <= 0 || r.MaxMB >= 1024 || r.MaxAgeDays <= 0 || r.ExpiryDays <= 0 {
		return fmt.Errorf("evidence requires media types, a size below PostgreSQL's bytea limit and positive age and expiry days")
	}
	seen := map[string]bool{}
	for _, v := range r.Types {
		if seen[v] || (v != "application/pdf" && v != "image/png" && v != "image/jpeg") {
			return fmt.Errorf("duplicate or unsupported evidence type %q", v)
		}
		seen[v] = true
	}
	_, err := p.CurrentEvidenceCatalogue()
	return err
}
