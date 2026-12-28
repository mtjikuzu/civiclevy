package domain

import (
	"errors"
	"slices"
)

// PayloadSchema names an AsyncAPI component independently of transport versions.
type PayloadSchema struct {
	SchemaID      string `json:"schema_id,omitempty"`
	SchemaVersion int    `json:"schema_version,omitempty"`
}

// Stable delivery failures distinguish unsupported contracts from invalid data.
var (
	// ErrUnknownVersion means the receiver cannot interpret this version.
	ErrUnknownVersion = errors.New("unknown-version")
	// ErrMalformedPayload identifies an invalid body for a known schema.
	ErrMalformedPayload = errors.New("malformed-payload")
)

// VersionOne identifies a newly built payload.
func VersionOne(id string) PayloadSchema {
	return PayloadSchema{SchemaID: id, SchemaVersion: 1}
}

// CheckSchema accepts the original unmarked shape and the versions named for a schema.
// A partial marker is never legacy.
func (s PayloadSchema) CheckSchema(id string, versions ...int) error {
	if s == (PayloadSchema{}) {
		return nil
	}
	if len(versions) == 0 {
		versions = []int{1}
	}
	if s.SchemaVersion == 0 {
		return ErrMalformedPayload
	}
	if !slices.Contains(versions, s.SchemaVersion) {
		return ErrUnknownVersion
	}
	if s.SchemaID != id {
		return ErrMalformedPayload
	}
	return nil
}
