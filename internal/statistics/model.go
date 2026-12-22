// Package statistics exports anonymous register totals and POA 1 diagnostics.
package statistics

import "time"

// Counts maps each observed taxpayer status to its population.
type Counts map[string]int64

// Breakdown groups status counts by a single anonymous category.
type Breakdown map[string]Counts

// Report is the shared HTTP and command-line export.
type Report struct {
	Cutoff time.Time `json:"cutoff"`
	Totals
}

// Totals holds all anonymous dimensions from one aggregate statement.
type Totals struct {
	Status      Counts      `json:"status"`
	Quarantined int64       `json:"quarantined"`
	Segment     Breakdown   `json:"by_segment"`
	Activity    Breakdown   `json:"by_activity"`
	TaxType     Breakdown   `json:"by_tax_type"`
	Residence   Breakdown   `json:"by_residence"`
	Gender      Breakdown   `json:"by_gender"`
	AgeBand     Breakdown   `json:"by_age_band"`
	Diagnostics Diagnostics `json:"tadat_poa_1"`
}

// Diagnostics summarises register health for TADAT POA 1.
type Diagnostics struct {
	ActiveShare         Rate  `json:"active_share"`
	DuplicatesCleared   Rate  `json:"duplicates_cleared"`
	DuplicatesConfirmed int64 `json:"duplicates_confirmed"`
	DuplicatesOpen      int64 `json:"duplicates_open"`
	ThirdPartyMatched   Rate  `json:"third_party_matched"`
}

// Rate retains exact counts and omits a numeric percentage when the denominator is zero.
type Rate struct {
	Count   int64    `json:"count"`
	Total   int64    `json:"total"`
	Percent *float64 `json:"percent"`
}

func rate(count, total int64) Rate {
	r := Rate{Count: count, Total: total}
	if total > 0 {
		percent := 100 * float64(count) / float64(total)
		r.Percent = &percent
	}
	return r
}
