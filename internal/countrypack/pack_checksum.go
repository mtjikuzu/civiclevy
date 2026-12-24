package countrypack

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/mtjikuzu/civiclevy/internal/countrypack/celguard"
)

// Checksum returns the deterministic SHA-256 checksum of the pack's content,
// including each guard's name and expression source and the declared input
// schema. Guards and inputs are ordered by name before encoding so that the
// same logical pack always hashes identically.
func (p *Pack) Checksum() string {
	canonical := *p
	canonical.Inputs = append([]celguard.Input(nil), p.Inputs...)
	sort.Slice(canonical.Inputs, func(i, j int) bool {
		return canonical.Inputs[i].Name < canonical.Inputs[j].Name
	})
	canonical.Guards = append([]celguard.Guard(nil), p.Guards...)
	sort.Slice(canonical.Guards, func(i, j int) bool {
		return canonical.Guards[i].Name < canonical.Guards[j].Name
	})
	canonical.Filing.Definitions = append([]ReturnDefinition(nil), p.Filing.Definitions...)
	sort.Slice(canonical.Filing.Definitions, func(i, j int) bool {
		return compareDefinitions(canonical.Filing.Definitions[i], canonical.Filing.Definitions[j]) < 0
	})

	data, err := json.Marshal(canonical)
	if err != nil {
		panic(fmt.Sprintf("countrypack: checksum marshal: %v", err))
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
