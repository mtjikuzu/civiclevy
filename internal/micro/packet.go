package micro

import (
	"reflect"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// Packet is the exact versioned document signed by the field client.
type Packet struct {
	ID       string         `json:"id"`
	Officer  string         `json:"officer"`
	Office   string         `json:"office"`
	Edition  string         `json:"pack_version"`
	Captured time.Time      `json:"captured_at"`
	Draft    map[string]any `json:"draft"`
}

// MatchesForm rejects missing answers, undeclared fields and changed declaration facts.
func (p Packet) MatchesForm(pack *countrypack.Pack) bool {
	profile, ok := p.Draft["profile"].(map[string]any)
	if !ok {
		return false
	}
	rebuilt := NewDraft()
	target := rebuilt["profile"].(map[string]any)
	for _, f := range Fields(pack) {
		value := f.Target(profile)[f.Key]
		if value == nil || value == "" {
			return false
		}
		f.Target(target)[f.Key] = value
	}
	return reflect.DeepEqual(rebuilt, p.Draft)
}

// Envelope preserves the original signature and signed bytes during transport.
type Envelope struct {
	Signed []byte `json:"signed"`
}

// Receipt acknowledges one specific packet and its assisted application.
type Receipt struct {
	ID        string `json:"id"`
	Reference string `json:"reference"`
}
