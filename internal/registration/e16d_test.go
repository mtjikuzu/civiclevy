package registration

import (
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestE16dFilingSchemaFixtures(t *testing.T) {
	t.Parallel()
	// This covers receive decoding and delivery into the in-memory adapter;
	// the queue's durable rows are asserted by the simulated Filing store
	// tests and the registry filing journey tests.
	const restore = `"reference":"restore-1","case_reference":"case","taxpayer":"payer","effective_date":"2026-01-01","instruction":"restore","created_at":"2026-01-01T00:00:00Z","targets":[]}`
	const truncate = `"reference":"final-1","case_reference":"case","taxpayer":"payer","effective_date":"2026-01-01","instruction":"truncate","due_interval_days":7,"created_at":"2026-01-01T00:00:00Z","targets":[]}`
	service := new(Service)
	adapter := newSuspensionFilingAdapter()
	for _, tc := range []struct {
		name, ref, kind, raw string
		want                 error
		finals, restores     int
	}{
		{"legacy final", "final-1", "truncate", "{" + truncate, nil, 1, 0},
		{"versioned final", "final-1", "truncate", `{"schema_id":"FinalPeriod","schema_version":1,` + truncate, nil, 1, 0},
		{"legacy restore", "restore-1", "restore", "{" + restore, nil, 1, 1},
		{"versioned restore", "restore-1", "restore", `{"schema_id":"Restore","schema_version":1,` + restore, nil, 1, 1},
		{"unknown restore", "restore-1", "restore", `{"schema_id":"Restore","schema_version":99,` + restore, domain.ErrUnknownVersion, 1, 1},
		{"unknown final", "final-1", "truncate", `{"schema_id":"FinalPeriod","schema_version":99,` + truncate, domain.ErrUnknownVersion, 1, 1},
		{"missing targets", "final-1", "truncate", `{"schema_id":"FinalPeriod","schema_version":1}`, domain.ErrMalformedPayload, 1, 1},
		{"wrong reference", "another", "restore", "{" + restore, domain.ErrMalformedPayload, 1, 1},
		{"bad final", "final-1", "truncate", "[", domain.ErrMalformedPayload, 1, 1},
		{"bad restore", "restore-1", "restore", "[", domain.ErrMalformedPayload, 1, 1},
		{"unknown instruction", "another", "other", "{}", domain.ErrMalformedPayload, 1, 1},
	} {
		t.Log(tc.name)
		err := service.receiveFiling(t.Context(), adapter, tc.ref, tc.kind, []byte(tc.raw))
		if !errors.Is(err, tc.want) {
			t.Fatalf("receive = %v, want %v", err, tc.want)
		}
		requireEqual(t, "finals", len(adapter.FinalPeriodInstructions()), tc.finals)
		requireEqual(t, "restores", len(adapter.RestoreInstructions()), tc.restores)
	}
}
