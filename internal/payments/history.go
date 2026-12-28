package payments

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Metadata keys recorded on every Payments history record.
const (
	MetadataRole             = "role"
	MetadataSessionReference = "session_reference"
	MetadataClientAddress    = "client_address"
	MetadataJobRun           = "job_run"
	MetadataBeforeSHA256     = "before_sha256"
	MetadataAfterSHA256      = "after_sha256"
)

// HistoryChange is one Payments state change to append to the shared audit
// history. Before and After are the changed row before and after the change;
// nil means the row was absent. JobRun names a background job run and replaces
// the session reference in the record metadata.
type HistoryChange struct {
	Record audit.HistoryRecord
	Before any
	After  any
	JobRun string
}

// WriteHistory appends one Payments change to the shared audit history in db.
// Every Payments handler and job records its state changes through this
// helper. It adds the acting role, the session reference (or job run) and the
// client address to the record metadata, together with the SHA-256 digest of
// the changed row before and after.
func WriteHistory(ctx context.Context, db store.DBTX, writer *audit.Writer, change HistoryChange) error {
	record, err := historyRecord(ctx, change)
	if err != nil {
		return err
	}
	return writer.WriteLocalHistory(ctx, db, record)
}

func historyRecord(ctx context.Context, change HistoryChange) (audit.HistoryRecord, error) {
	record := change.Record
	resolved := audit.MutationContextFor(ctx, record.Actor, record.Channel, "")
	if record.Actor == "" {
		record.Actor = resolved.Actor
	}
	if record.Channel == "" {
		record.Channel = resolved.Channel
	}
	if principal, ok := auth.PrincipalFrom(ctx); ok && record.Office == "" {
		record.Office = string(principal.Office)
	}
	if record.CorrelationReference == "" {
		record.CorrelationReference = api.RequestID(ctx)
	}
	if record.Outcome == "" {
		record.Outcome = audit.OutcomeSuccess
	}
	metadata, err := historyMetadata(ctx, change, resolved.Role)
	if err != nil {
		return audit.HistoryRecord{}, err
	}
	record.Metadata = metadata
	return record, nil
}

func historyMetadata(ctx context.Context, change HistoryChange, role string) (map[string]any, error) {
	metadata := maps.Clone(change.Record.Metadata)
	if metadata == nil {
		metadata = make(map[string]any)
	}
	metadata[MetadataRole] = role
	applyProvenance(ctx, metadata, change.JobRun)
	before, err := digestValue(change.Before)
	if err != nil {
		return nil, fmt.Errorf("payments history before digest: %w", err)
	}
	after, err := digestValue(change.After)
	if err != nil {
		return nil, fmt.Errorf("payments history after digest: %w", err)
	}
	metadata[MetadataBeforeSHA256] = before
	metadata[MetadataAfterSHA256] = after
	return metadata, nil
}

func applyProvenance(ctx context.Context, metadata map[string]any, jobRun string) {
	if jobRun != "" {
		metadata[MetadataJobRun] = jobRun
		delete(metadata, MetadataSessionReference)
	} else {
		delete(metadata, MetadataJobRun)
		setOrDelete(metadata, MetadataSessionReference, requestSession(ctx))
	}
	setOrDelete(metadata, MetadataClientAddress, requestClientAddress(ctx))
}

func requestSession(ctx context.Context) string {
	return api.SessionReference(ctx)
}

func requestClientAddress(ctx context.Context) string {
	if address := api.ClientAddress(ctx); address != "" {
		return address
	}
	return auth.RequestMetadataFrom(ctx).IPAddress
}

func setOrDelete(metadata map[string]any, key, value string) {
	if value == "" {
		delete(metadata, key)
		return
	}
	metadata[key] = value
}

func digestValue(value any) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}
