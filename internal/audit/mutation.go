package audit

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// MutationContext is the trusted context resolved once for one protected
// mutation. The writer stamps the same resolved context onto every protected
// before/after pair or version reference emitted for that mutation. Actor is
// stored unchanged, so service identities remain identifiable as themselves.
type MutationContext struct {
	Origin            string
	Actor             domain.PrincipalID
	Role              string
	Channel           string
	IPAddress         string
	DeviceFingerprint string
	Reason            string
	Timestamp         time.Time
}

// ProtectedChange is one sealed before/after field pair. The ciphertext values
// are stored as supplied; raw protected values never enter the audit writer.
type ProtectedChange struct {
	FieldPath        string
	BeforeCiphertext []byte
	AfterCiphertext  []byte
}

// MutationRecord is one protected mutation. Changes holds each changed field
// once; VersionReference identifies the resulting version when callers have
// one. The writer emits exactly one audit row per changed field, or a single
// row for a version reference when no field pairs are supplied.
type MutationRecord struct {
	MutationID               string
	Target                   string
	TargetKind               string
	TargetRevision           int
	Action                   string
	Outcome                  string
	Purpose                  string
	CorrelationReference     string
	PreviousVersionReference string
	PreviousState            string
	NextState                string
	VersionReference         string
	Context                  MutationContext
	Changes                  []ProtectedChange
}

// MutationEntry is one stored mutation audit row, including its resolved
// context and either a protected field pair or a version reference.
type MutationEntry struct {
	ID                       int64
	Origin                   string
	MutationID               string
	Target                   string
	TargetKind               string
	TargetRevision           int
	Action                   string
	Outcome                  string
	Purpose                  string
	Actor                    string
	Role                     string
	Channel                  string
	IPAddress                string
	DeviceFingerprint        string
	RecordedAt               time.Time
	Reason                   string
	CorrelationReference     string
	Sequence                 int
	FieldPath                string
	BeforeCiphertext         []byte
	AfterCiphertext          []byte
	PreviousVersionReference string
	PreviousState            string
	NextState                string
	VersionReference         string
}

// WriteMutation binds one mutation context to every protected before/after
// pair or version reference in r. db must be the transaction that also writes
// the protected change, so the audit rows commit or roll back with it. Every
// emitted row shares the context resolved here: callers supply the context
// once rather than stamping each pair individually.
func (w *Writer) WriteMutation(ctx context.Context, db store.DBTX, r MutationRecord) error {
	if strings.TrimSpace(r.Target) == "" {
		return errors.New("write mutation audit: target and action are required")
	}
	if strings.TrimSpace(r.Action) == "" {
		return errors.New("write mutation audit: target and action are required")
	}
	changes, err := validateProtectedChanges(r.Changes)
	if err != nil {
		return err
	}
	if len(changes) == 0 && strings.TrimSpace(r.VersionReference) == "" {
		return errors.New("write mutation audit: at least one protected change or version reference is required")
	}
	now := r.Context.Timestamp
	if now.IsZero() {
		now = w.clock.Now()
	}
	context := normalizeMutationContext(r.Context)
	mutationID := r.MutationID
	if mutationID == "" {
		mutationID = fmt.Sprintf("%s:%d:%s:%s", r.Target, r.TargetRevision, r.Action, r.CorrelationReference)
	}
	if len(changes) == 0 {
		return insertMutationRows(ctx, db, []mutationRow{{
			mutationID: mutationID, record: r, context: context, recordedAt: now,
			versionReference: r.VersionReference, sequence: 0,
		}})
	}
	rows := make([]mutationRow, 0, len(changes))
	for index, change := range changes {
		rows = append(rows, mutationRow{
			mutationID: mutationID, record: r, context: context, recordedAt: now,
			fieldPath: change.FieldPath, before: change.BeforeCiphertext,
			after: change.AfterCiphertext, versionReference: r.VersionReference,
			sequence: index + 1,
		})
	}
	if err := insertMutationRows(ctx, db, rows); err != nil {
		return fmt.Errorf("write mutation audit pairs: %w", err)
	}
	return nil
}

func validateProtectedChanges(in []ProtectedChange) ([]ProtectedChange, error) {
	seen := make(map[string]struct{}, len(in))
	out := make([]ProtectedChange, 0, len(in))
	for _, change := range in {
		path := strings.TrimSpace(change.FieldPath)
		if path == "" {
			return nil, errors.New("write mutation audit: protected change field path is required")
		}
		if _, exists := seen[path]; exists {
			return nil, fmt.Errorf("write mutation audit: duplicate protected change field %q", path)
		}
		seen[path] = struct{}{}
		change.FieldPath = path
		out = append(out, change)
	}
	return out, nil
}

func normalizeMutationContext(in MutationContext) MutationContext {
	in.IPAddress = strings.TrimSpace(in.IPAddress)
	in.DeviceFingerprint = strings.TrimSpace(in.DeviceFingerprint)
	// The context carries one of the two request identifiers.
	if in.IPAddress != "" {
		in.DeviceFingerprint = ""
	}
	return in
}

type mutationRow struct {
	mutationID       string
	record           MutationRecord
	context          MutationContext
	recordedAt       time.Time
	sequence         int
	fieldPath        string
	before           []byte
	after            []byte
	versionReference string
}

const mutationInsertColumns = 24

func insertMutationRows(ctx context.Context, db store.DBTX, rows []mutationRow) error {
	if len(rows) == 0 {
		return nil
	}
	if len(rows) == 1 {
		return insertMutationRow(ctx, db, rows[0])
	}
	const chunkSize = 100
	for start := 0; start < len(rows); start += chunkSize {
		end := min(start+chunkSize, len(rows))
		if err := insertMutationChunk(ctx, db, rows[start:end]); err != nil {
			return err
		}
	}
	return nil
}

func insertMutationChunk(ctx context.Context, db store.DBTX, rows []mutationRow) error {
	var query strings.Builder
	query.WriteString(`INSERT INTO mutation_audit
		(mutation_id, target, target_kind, target_revision, action, outcome, purpose,
		 actor, role, channel, ip_address, device_fingerprint, recorded_at, reason,
		 correlation_reference, sequence, field_path, before_ciphertext, after_ciphertext,
		 version_reference, previous_version_reference, previous_state, next_state, origin) VALUES `)
	args := make([]any, 0, len(rows)*mutationInsertColumns)
	for i, row := range rows {
		if i > 0 {
			query.WriteString(", ")
		}
		query.WriteByte('(')
		for column, value := range mutationRowValues(row) {
			if column > 0 {
				query.WriteByte(',')
			}
			fmt.Fprintf(&query, "$%d", len(args)+1)
			args = append(args, value)
		}
		query.WriteByte(')')
	}
	if _, err := db.Exec(ctx, query.String(), args...); err != nil {
		return fmt.Errorf("write mutation audit: %w", err)
	}
	return nil
}

func mutationRowValues(row mutationRow) [mutationInsertColumns]any {
	before := row.before
	if before == nil {
		before = []byte{}
	}
	after := row.after
	if after == nil {
		after = []byte{}
	}
	return [mutationInsertColumns]any{
		row.mutationID, row.record.Target, row.record.TargetKind, row.record.TargetRevision,
		row.record.Action, row.record.Outcome, row.record.Purpose,
		string(row.context.Actor), row.context.Role, row.context.Channel,
		row.context.IPAddress, row.context.DeviceFingerprint, row.recordedAt,
		row.context.Reason, row.record.CorrelationReference, row.sequence,
		row.fieldPath, before, after, row.versionReference,
		row.record.PreviousVersionReference, row.record.PreviousState, row.record.NextState, row.context.Origin,
	}
}

func insertMutationRow(ctx context.Context, db store.DBTX, row mutationRow) error {
	values := mutationRowValues(row)
	_, err := db.Exec(ctx,
		`INSERT INTO mutation_audit
		 (mutation_id, target, target_kind, target_revision, action, outcome, purpose,
		  actor, role, channel, ip_address, device_fingerprint, recorded_at, reason,
		  correlation_reference, sequence, field_path, before_ciphertext, after_ciphertext,
		  version_reference, previous_version_reference, previous_state, next_state, origin)
		 VALUES ($1, $2, $3, NULLIF($4, 0), $5, $6, $7, $8, $9, $10, $11, $12, $13, $14,
		         $15, $16, $17, $18, $19, $20, $21, $22, $23, $24)`,
		values[:]...,
	)
	if err != nil {
		return fmt.Errorf("write mutation audit: %w", err)
	}
	return nil
}

// ReadMutationAudit returns every mutation audit row for target in append
// order.
func ReadMutationAudit(ctx context.Context, db store.DBTX, target string) ([]MutationEntry, error) {
	rows, err := db.Query(ctx,
		`SELECT id, mutation_id, target, target_kind, COALESCE(target_revision, 0), action,
		        outcome, purpose, actor, role, channel, ip_address, device_fingerprint,
		        recorded_at, reason, correlation_reference, sequence, field_path,
		        before_ciphertext, after_ciphertext, version_reference,
		        previous_version_reference, previous_state, next_state, origin
		 FROM mutation_audit
		 WHERE target = $1
		 ORDER BY id`,
		target,
	)
	if err != nil {
		return nil, fmt.Errorf("query mutation audit: %w", err)
	}
	defer rows.Close()

	entries := make([]MutationEntry, 0)
	for rows.Next() {
		var entry MutationEntry
		if err := rows.Scan(
			&entry.ID, &entry.MutationID, &entry.Target, &entry.TargetKind, &entry.TargetRevision,
			&entry.Action, &entry.Outcome, &entry.Purpose, &entry.Actor, &entry.Role,
			&entry.Channel, &entry.IPAddress, &entry.DeviceFingerprint, &entry.RecordedAt,
			&entry.Reason, &entry.CorrelationReference, &entry.Sequence, &entry.FieldPath,
			&entry.BeforeCiphertext, &entry.AfterCiphertext, &entry.VersionReference,
			&entry.PreviousVersionReference, &entry.PreviousState, &entry.NextState, &entry.Origin,
		); err != nil {
			return nil, fmt.Errorf("scan mutation audit: %w", err)
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate mutation audit: %w", err)
	}
	return entries, nil
}

// MutationContextFor resolves one mutation context from the trusted principal
// and request metadata attached to ctx. The actor is kept exactly as supplied.
func MutationContextFor(ctx context.Context, actor domain.PrincipalID, channel, reason string) MutationContext {
	resolved := MutationContext{Actor: actor, Channel: channel, Reason: reason}
	if principal, ok := auth.PrincipalFrom(ctx); ok && (actor == "" || principal.ID == actor) {
		if resolved.Actor == "" {
			resolved.Actor = principal.ID
		}
		resolved.Role = PrincipalRole(principal)
		if resolved.Channel == "" {
			resolved.Channel = channelForPrincipal(principal)
		}
	}
	if resolved.Channel == "" {
		resolved.Channel = ChannelNone
	}
	resolved.Origin, _ = ctx.Value(originKey{}).(string)
	metadata := auth.RequestMetadataFrom(ctx)
	resolved.IPAddress = metadata.IPAddress
	resolved.DeviceFingerprint = metadata.DeviceFingerprint
	return normalizeMutationContext(resolved)
}

// PrincipalRole resolves the recorded role from a trusted principal,
// preserving the service role when the actor is a service identity.
func PrincipalRole(p auth.Principal) string {
	for _, role := range p.Roles {
		if role == auth.RoleService {
			return string(role)
		}
	}
	if len(p.Roles) == 0 {
		return ""
	}
	return string(p.Roles[0])
}

func channelForPrincipal(p auth.Principal) string {
	switch {
	case p.ID == "":
		return ChannelNone
	case p.HasRole(auth.RoleService):
		return ChannelService
	case p.HasAnyRole(auth.RoleMaker, auth.RoleChecker, auth.RoleAuditor, auth.RoleSupervisor):
		return ChannelStaff
	case p.HasRole(auth.RoleApplicant):
		return ChannelSelfService
	default:
		return ChannelService
	}
}
