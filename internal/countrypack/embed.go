package countrypack

import (
	"embed"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

//go:embed packs/*.json
var packsFS embed.FS

// Default loads the embedded reference pack, the fictional Republic of
// Example, and validates it against c.
func Default(c clock.Clock) (*Pack, error) {
	data, err := packsFS.ReadFile("packs/republic-of-example.json")
	if err != nil {
		return nil, err
	}
	return Load(data, c)
}
