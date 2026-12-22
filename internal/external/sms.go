package external

import (
	"crypto/rand"
	"encoding/json"
	"os"
)

// LocalSMS hands messages to a private local SMS spool. Only the delivery
// agent should have access to this directory alongside the service.
type LocalSMS struct{ Directory string }

// Send publishes a complete, owner-readable message for pickup.
func (s LocalSMS) Send(phone, code string) bool {
	root, err := os.OpenRoot(s.Directory)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	data, err := json.Marshal(map[string]string{"phone": phone, "code": code})
	if err != nil {
		return false
	}
	name := rand.Text()
	defer func() { _ = root.Remove(name) }()
	if err = root.WriteFile(name, data, 0600); err != nil {
		return false
	}
	return root.Rename(name, name+".json") == nil
}
