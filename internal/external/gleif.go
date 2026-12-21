package external

import (
	"encoding/json"
	"io/fs"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// EntityMetadata holds Level 1 identity and Level 2 accounting consolidation
// relationships. Directory data is advisory and never supplies reviewed links.
type EntityMetadata struct {
	LEI               string `json:"lei"`
	LegalName         string `json:"legal_name"`
	DirectParentLEI   string `json:"direct_parent_lei"`
	UltimateParentLEI string `json:"ultimate_parent_lei"`
}

// LocalGLEIF reads one local record per identifier. A missing or inconsistent
// record is unavailable as a whole, so no partial refresh can be persisted.
type LocalGLEIF struct{ Files fs.FS }

// Lookup returns a validated snapshot only when the record matches the requested LEI.
func (d LocalGLEIF) Lookup(lei string) (EntityMetadata, bool) {
	if d.Files == nil || !countrypack.ValidLEI(lei) {
		return EntityMetadata{}, false
	}
	data, err := fs.ReadFile(d.Files, lei+".json")
	if err != nil {
		return EntityMetadata{}, false
	}
	var m EntityMetadata
	if json.Unmarshal(data, &m) != nil || m.LEI != lei || strings.TrimSpace(m.LegalName) == "" || strings.ContainsRune(m.LegalName, 0) {
		return EntityMetadata{}, false
	}
	for _, parent := range []string{m.DirectParentLEI, m.UltimateParentLEI} {
		if parent != "" && (parent == lei || !countrypack.ValidLEI(parent)) {
			return EntityMetadata{}, false
		}
	}
	return m, true
}
