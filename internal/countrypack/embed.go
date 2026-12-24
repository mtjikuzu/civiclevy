package countrypack

import (
	"embed"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

//go:embed packs
var packsFS embed.FS

// Default loads the embedded reference pack, the fictional Republic of
// Example, and validates it against c.
func Default(c clock.Clock) (*Pack, error) {
	return LoadWithFS(packsFS, "packs/republic-of-example.json", c)
}
