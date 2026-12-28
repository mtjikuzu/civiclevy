package domain

import (
	"errors"
	"testing"
)

func TestPayloadSchemaCheckSchemaNamedVersions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		schema   PayloadSchema
		id       string
		versions []int
		want     error
	}{
		{"legacy unmarked", PayloadSchema{}, "Anything", nil, nil},
		{"default version one", VersionOne("Message"), "Message", nil, nil},
		{"named version one", VersionOne("Message"), "Message", []int{1, 2}, nil},
		{"named version two", PayloadSchema{SchemaID: "Message", SchemaVersion: 2}, "Message", []int{1, 2}, nil},
		{"named versions unsorted", PayloadSchema{SchemaID: "Message", SchemaVersion: 2}, "Message", []int{2, 1}, nil},
		{"unknown version", PayloadSchema{SchemaID: "Message", SchemaVersion: 2}, "Message", nil, ErrUnknownVersion},
		{"version not named", PayloadSchema{SchemaID: "Message", SchemaVersion: 3}, "Message", []int{1, 2}, ErrUnknownVersion},
		{"wrong schema id", PayloadSchema{SchemaID: "Other", SchemaVersion: 1}, "Message", []int{1, 2}, ErrMalformedPayload},
		{"wrong schema id named version", PayloadSchema{SchemaID: "Other", SchemaVersion: 2}, "Message", []int{1, 2}, ErrMalformedPayload},
		{"missing version", PayloadSchema{SchemaID: "Message"}, "Message", []int{1, 2}, ErrMalformedPayload},
		{"missing schema id", PayloadSchema{SchemaVersion: 1}, "Message", []int{1, 2}, ErrMalformedPayload},
	} {
		err := tc.schema.CheckSchema(tc.id, tc.versions...)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, err, tc.want)
		}
	}
}
