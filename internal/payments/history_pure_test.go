package payments

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
)

type historyRow struct {
	State  string `json:"state"`
	Amount string `json:"amount"`
}

const (
	testOfficerID      = "principal-officer"
	testServiceID      = "principal-service"
	testSession        = "session-1"
	testClientAddress  = "203.0.113.9"
	testRequestID      = "req-payments"
	testTarget         = "PAY-1"
	testJobRun         = "payments-job-42"
	testCustomMetadata = "custom"
	testCustomValue    = "kept"
	testAction         = "payment_cleared"
	testStaleSession   = "stale-session"
	testStaleJobRun    = "stale-job"
	testFallbackIP     = "198.51.100.7"
	testErrorFormat    = "historyRecord: %v"
	beforeRowJSON      = `{"state":"pending","amount":"10.00"}`
	afterRowJSON       = `{"state":"cleared","amount":"10.00"}`
)

var (
	beforeRow = historyRow{State: "pending", Amount: "10.00"}
	afterRow  = historyRow{State: "cleared", Amount: "10.00"}
)

func TestDigestValue(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		value   any
		wantRaw string
		wantErr bool
	}{
		{name: "nil", value: nil, wantRaw: "null"},
		{name: "struct", value: afterRow, wantRaw: afterRowJSON},
		{name: "map sorted keys", value: map[string]int{"b": 2, "a": 1}, wantRaw: `{"a":1,"b":2}`},
		{name: "unmarshalable", value: make(chan int), wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := digestValue(tc.value)
			if tc.wantErr {
				if err == nil {
					t.Fatal("digestValue error = nil, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("digestValue: %v", err)
			}
			if want := digestOf(tc.wantRaw); got != want {
				t.Fatalf("digestValue = %s, want %s", got, want)
			}
		})
	}
}

func TestHistoryRecordAddsPaymentAttribution(t *testing.T) {
	t.Parallel()
	t.Run("officer request", func(t *testing.T) {
		t.Parallel()
		ctx := officerContext(t)
		original := map[string]any{
			testCustomMetadata:       testCustomValue,
			MetadataSessionReference: testStaleSession,
			MetadataJobRun:           testStaleJobRun,
		}
		record, err := historyRecord(ctx, HistoryChange{
			Record: audit.HistoryRecord{
				Target: testTarget, Action: testAction, Metadata: original,
			},
			Before: beforeRow,
			After:  afterRow,
		})
		if err != nil {
			t.Fatalf(testErrorFormat, err)
		}
		if record.Actor != testOfficerID || record.Office != "A" ||
			record.CorrelationReference != testRequestID || record.Outcome != audit.OutcomeSuccess {
			t.Fatalf("record attribution = %+v", record)
		}
		assertMetadata(t, record.Metadata, map[string]any{
			MetadataRole:             RolePaymentsOfficer,
			MetadataSessionReference: testSession,
			MetadataClientAddress:    testClientAddress,
			testCustomMetadata:       testCustomValue,
		})
		if original[MetadataSessionReference] != testStaleSession || original[testCustomMetadata] != testCustomValue {
			t.Fatalf("caller metadata changed: %+v", original)
		}
		if _, exists := record.Metadata[MetadataJobRun]; exists {
			t.Fatalf("request metadata kept a job run: %+v", record.Metadata)
		}
		assertDigests(t, record.Metadata, beforeRow, afterRow)
	})

	t.Run("job run replaces session", func(t *testing.T) {
		t.Parallel()
		ctx := jobContext(t)
		record, err := historyRecord(ctx, HistoryChange{
			Record: audit.HistoryRecord{Target: testTarget, Action: testAction},
			Before: beforeRow,
			After:  afterRow,
			JobRun: testJobRun,
		})
		if err != nil {
			t.Fatalf(testErrorFormat, err)
		}
		if record.Actor != testServiceID {
			t.Fatalf("actor = %q, want %q", record.Actor, testServiceID)
		}
		assertMetadata(t, record.Metadata, map[string]any{
			MetadataRole:          string(auth.RoleService),
			MetadataJobRun:        testJobRun,
			MetadataClientAddress: testClientAddress,
		})
		if _, exists := record.Metadata[MetadataSessionReference]; exists {
			t.Fatalf("job metadata kept a session: %+v", record.Metadata)
		}
		assertDigests(t, record.Metadata, beforeRow, afterRow)
	})

	t.Run("creation differs from nil", func(t *testing.T) {
		t.Parallel()
		record, err := historyRecord(officerContext(t), HistoryChange{
			Record: audit.HistoryRecord{Target: testTarget, Action: "payment_created"},
			After:  afterRow,
		})
		if err != nil {
			t.Fatalf(testErrorFormat, err)
		}
		assertDigests(t, record.Metadata, nil, afterRow)
	})

	t.Run("missing request metadata omits empty fields", func(t *testing.T) {
		t.Parallel()
		ctx := auth.WithRequestMetadata(t.Context(), auth.RequestMetadata{IPAddress: testFallbackIP})
		ctx = auth.WithPrincipal(ctx, auth.Principal{
			ID: testServiceID, Roles: []auth.Role{auth.RoleService},
		})
		record, err := historyRecord(ctx, HistoryChange{
			Record: audit.HistoryRecord{
				Target: testTarget, Action: testAction,
				Metadata: map[string]any{MetadataSessionReference: testStaleSession, MetadataJobRun: testStaleJobRun},
			},
			Before: beforeRow,
			After:  afterRow,
		})
		if err != nil {
			t.Fatalf(testErrorFormat, err)
		}
		assertMetadata(t, record.Metadata, map[string]any{MetadataClientAddress: testFallbackIP})
		for _, key := range []string{MetadataSessionReference, MetadataJobRun} {
			if _, exists := record.Metadata[key]; exists {
				t.Fatalf("metadata kept %q without provenance: %+v", key, record.Metadata)
			}
		}
		assertDigests(t, record.Metadata, beforeRow, afterRow)
	})
}

func TestHistoryRecordRejectsUndigestableRow(t *testing.T) {
	t.Parallel()
	if _, err := historyRecord(officerContext(t), HistoryChange{
		Record: audit.HistoryRecord{Target: testTarget, Action: testAction},
		Before: make(chan int),
	}); err == nil {
		t.Fatal("historyRecord with undigestable before row = nil, want error")
	}
	if _, err := historyRecord(officerContext(t), HistoryChange{
		Record: audit.HistoryRecord{Target: testTarget, Action: testAction},
		After:  make(chan int),
	}); err == nil {
		t.Fatal("historyRecord with undigestable after row = nil, want error")
	}
	if err := WriteHistory(t.Context(), nil, nil, HistoryChange{
		Record: audit.HistoryRecord{Target: testTarget, Action: testAction},
		Before: make(chan int),
	}); err == nil {
		t.Fatal("WriteHistory with undigestable before row = nil, want error")
	}
}

func officerContext(t *testing.T) context.Context {
	t.Helper()
	ctx := auth.WithPrincipal(t.Context(), auth.Principal{
		ID: testOfficerID, Roles: []auth.Role{auth.Role(RolePaymentsOfficer)}, Office: "A",
	})
	ctx = auth.WithRequestMetadata(ctx, auth.RequestMetadata{IPAddress: testFallbackIP})
	ctx = api.WithRequestMetadata(ctx, api.RequestMetadata{
		SessionReference: testSession, ClientAddress: testClientAddress,
	})
	return api.WithRequestID(ctx, testRequestID)
}

func jobContext(t *testing.T) context.Context {
	t.Helper()
	ctx := auth.WithPrincipal(t.Context(), auth.Principal{
		ID: testServiceID, Roles: []auth.Role{auth.RoleService},
	})
	ctx = api.WithRequestMetadata(ctx, api.RequestMetadata{
		SessionReference: testSession, ClientAddress: testClientAddress,
	})
	return api.WithRequestID(ctx, testRequestID)
}

func assertMetadata(t *testing.T, metadata, want map[string]any) {
	t.Helper()
	for key, value := range want {
		if metadata[key] != value {
			t.Fatalf("metadata[%q] = %v, want %v", key, metadata[key], value)
		}
	}
}

func assertDigests(t *testing.T, metadata map[string]any, before, after any) {
	t.Helper()
	beforeDigest := digestOfJSON(t, before)
	afterDigest := digestOfJSON(t, after)
	if metadata[MetadataBeforeSHA256] != beforeDigest || metadata[MetadataAfterSHA256] != afterDigest {
		t.Fatalf("digests = %v/%v, want %s/%s",
			metadata[MetadataBeforeSHA256], metadata[MetadataAfterSHA256], beforeDigest, afterDigest)
	}
	if beforeDigest == afterDigest {
		t.Fatal("before and after digests are equal")
	}
}

func digestOfJSON(t *testing.T, value any) string {
	t.Helper()
	switch value {
	case nil:
		return digestOf("null")
	case beforeRow:
		return digestOf(beforeRowJSON)
	case afterRow:
		return digestOf(afterRowJSON)
	default:
		t.Fatalf("unexpected digest fixture %#v", value)
		return ""
	}
}

func digestOf(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}
