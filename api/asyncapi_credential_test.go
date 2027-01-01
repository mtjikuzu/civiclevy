package api

import (
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/credential"
)

func TestCredentialTransitionsUseRegistryEventSchema(t *testing.T) {
	t.Parallel()
	spec := outboundDocument(t)
	var actions []string
	for _, raw := range contractObject(t, spec, "#/channels/outbox/messages") {
		message := asMap(t, raw)
		if asMap(t, message["payload"])["$ref"] == "#/components/schemas/Event" {
			actions = append(actions, stringList(t, message["x-actions"])...)
		}
	}
	for _, action := range []string{credential.ActionIssued, credential.ActionExpired, credential.ActionRevoked} {
		if !slices.Contains(actions, action) {
			t.Errorf("registry.outbox lacks Event for %s", action)
		}
	}
}
