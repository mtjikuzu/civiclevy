package countrypack

import (
	"embed"
	"fmt"
	"sync"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack/celguard"
)

//go:embed packs
var packsFS embed.FS

const defaultPackPath = "packs/republic-of-example.json"

// defaultPack holds the parsed, validated and compiled embedded pack. Parsing,
// validation and guard compilation cost most of a fresh load, while the pack
// content never changes. Each caller gets its own deep copy because some
// callers mutate a loaded pack, and the clock-dependent gates still run for
// the supplied clock.
var defaultPack = sync.OnceValues(func() (*Pack, error) {
	data, err := packsFS.ReadFile(defaultPackPath)
	if err != nil {
		return nil, fmt.Errorf("pack: read settings: %w", err)
	}
	p, err := parsePack(data, packsFS, "packs")
	if err != nil {
		return nil, err
	}
	if err := p.validateStatic(); err != nil {
		return nil, err
	}
	guards, err := celguard.Compile(p.Inputs, p.Guards)
	if err != nil {
		return nil, fmt.Errorf("pack %s: %w", p.Name, err)
	}
	p.Guards = guards
	return p, nil
})

// Default loads the embedded reference pack, the fictional Republic of
// Example, and validates it against c.
func Default(c clock.Clock) (*Pack, error) {
	template, err := defaultPack()
	if err != nil {
		return nil, err
	}
	if c == nil {
		c = clock.RealClock{}
	}
	p := template.clone()
	now := c.Now()
	if err := p.checkEditionActive(now); err != nil {
		return nil, err
	}
	if err := p.checkNotices(now); err != nil {
		return nil, err
	}
	return p, nil
}
