package domain

import "errors"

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

// CheckSchema accepts the original unmarked shape. A partial marker is never legacy.
func (s PayloadSchema) CheckSchema(id string) error {
	if s == (PayloadSchema{}) {
		return nil
	}
	if s.SchemaVersion != 0 && s.SchemaVersion != 1 {
		return ErrUnknownVersion
	}
	if s != VersionOne(id) {
		return ErrMalformedPayload
	}
	return nil
}
