package wiring

import (
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing/paper"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// newFilingPaperBatches wires the claimed paper batch assembly job over the
// Filing schema store.
func newFilingPaperBatches(st *store.Store, pack *countrypack.Pack, c clock.Clock) *paper.Service {
	if st == nil {
		return nil
	}
	return paper.NewService(st, pack, c)
}
