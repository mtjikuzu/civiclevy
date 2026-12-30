package wiring

import paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"

// localEnrichment returns the in-process enrichment provider used until a real
// provider is configured. It records every check sent to it.
func localEnrichment() paymentsmodule.Enrichment {
	return paymentsmodule.NewLocalEnrichment()
}
