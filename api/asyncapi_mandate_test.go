package api

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/registration"
)

func TestMandateActionsListedWithTheirSchema(t *testing.T) {
	t.Parallel()
	spec := outboundDocument(t)
	messages := asMap(t, contractObject(t, spec, "#/channels/outbox")["messages"])
	byAction := map[string]map[string]any{}
	for _, raw := range messages {
		message := asMap(t, raw)
		for _, action := range stringList(t, message["x-actions"]) {
			byAction[action] = message
		}
	}
	mandateActions := []string{
		registration.ActionMandateOffered, registration.ActionMandateAccepted,
		registration.ActionMandateDeclined, registration.ActionMandateWithdrawn,
		registration.ActionMandateRevoked, registration.ActionMandateRenounced,
		registration.ActionMandateExpired, registration.ActionMandateEnded,
		registration.ActionRepresentativeRegistered, registration.ActionRoleChangeProposed,
		registration.ActionRoleChangeRejected, registration.ActionRoleSuspended,
		registration.ActionRoleReinstated, registration.ActionRoleWithdrawn,
		registration.ActionRoleClosed,
	}
	mandateFields := []string{
		"actions", "client_reference", "mandate_reference", "representative_principal",
		"representative_reference", "state", "tax_types", "valid_from", "valid_until",
	}
	roleFields := []string{"representative_principal", "representative_reference", "state"}
	for _, action := range mandateActions {
		message, listed := byAction[action]
		if !listed {
			t.Errorf("mandate action %s is not listed in the outbox catalogue", action)
			continue
		}
		payloadRef := asString(t, asMap(t, message["payload"])["$ref"])
		payload := contractObject(t, spec, payloadRef)
		dataRef := asString(t, asMap(t, asMap(t, payload["properties"])["data"])["$ref"])
		properties := asMap(t, contractObject(t, spec, dataRef)["properties"])
		fields := mandateFields
		if action == registration.ActionRoleSuspended || action == registration.ActionRoleReinstated || action == registration.ActionRoleClosed {
			fields = roleFields
		}
		for _, field := range fields {
			if _, ok := properties[field]; !ok {
				t.Errorf("mandate action %s schema %s has no %s property", action, dataRef, field)
			}
		}
	}
}
