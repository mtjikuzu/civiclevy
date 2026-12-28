package audit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/protected"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func e2lChange(t *testing.T, key protected.Key, path, before, after string) ProtectedChange {
	t.Helper()
	beforeCipher, err := key.Seal([]byte(before))
	if err != nil {
		t.Fatalf("seal before value: %v", err)
	}
	afterCipher, err := key.Seal([]byte(after))
	if err != nil {
		t.Fatalf("seal after value: %v", err)
	}
	return ProtectedChange{
		FieldPath:        path,
		BeforeCiphertext: beforeCipher,
		AfterCiphertext:  afterCipher,
	}
}

func e2lThreeChanges(t *testing.T, key protected.Key) []ProtectedChange {
	t.Helper()
	return []ProtectedChange{
		e2lChange(t, key, "/profile/addresses/0/first_line", `"1 Main St"`, `"2 Changed Road"`),
		e2lChange(t, key, "/profile/contact/email", `"ada@example.test"`, `"changed@example.test"`),
		e2lChange(t, key, "/profile/contact/phone", `"+12345678"`, `"+87654321"`),
	}
}

func TestE2lThreeFieldPairsBindContext(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistryAdmin(t)
	w := NewWriter(clock.NewFixedClock(fixedTime()))
	key := protected.NewKey([]byte("e2l-audit-test-key"))
	changes := e2lThreeChanges(t, key)
	rec := MutationRecord{
		Target:               "party-e2l-1",
		TargetKind:           "party_profile",
		TargetRevision:       2,
		Action:               "profile_amended",
		Outcome:              OutcomeSuccess,
		Purpose:              "profile_effective_intervals",
		CorrelationReference: "req-e2l-1",
		VersionReference:     "changeset-e2l-1",
		Context: MutationContext{
			Actor:     domain.PrincipalID("principal-checker-a"),
			Role:      "checker",
			Channel:   ChannelStaff,
			IPAddress: "203.0.113.10",
			Reason:    "verified amendment",
		},
		Changes: changes,
	}
	err := s.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return w.WriteMutation(ctx, tx, rec)
	})
	if err != nil {
		t.Fatalf("WriteMutation = %v, want nil", err)
	}
	entries, err := ReadMutationAudit(t.Context(), s, rec.Target)
	if err != nil {
		t.Fatalf("ReadMutationAudit = %v", err)
	}
	if len(entries) != len(changes) {
		t.Fatalf("mutation audit pairs = %d, want %d", len(entries), len(changes))
	}
	byPath := make(map[string]MutationEntry, len(entries))
	for _, entry := range entries {
		if _, duplicate := byPath[entry.FieldPath]; duplicate {
			t.Fatalf("duplicate pair for field %q", entry.FieldPath)
		}
		byPath[entry.FieldPath] = entry
		assertMutationEntryContext(t, entry, rec)
	}
	assertMutationValues(t, key, changes, byPath)
}

func assertMutationEntryContext(t *testing.T, entry MutationEntry, rec MutationRecord) {
	t.Helper()
	if entry.Actor != string(rec.Context.Actor) || entry.Role != rec.Context.Role ||
		entry.Channel != rec.Context.Channel || entry.IPAddress != rec.Context.IPAddress ||
		entry.DeviceFingerprint != "" || entry.Reason != rec.Context.Reason {
		t.Fatalf("pair %q context = %+v", entry.FieldPath, entry)
	}
	if !entry.RecordedAt.Equal(fixedTime()) {
		t.Fatalf("pair %q recorded_at = %v, want %v", entry.FieldPath, entry.RecordedAt, fixedTime())
	}
	if entry.VersionReference != rec.VersionReference {
		t.Fatalf("pair %q version reference = %q, want %q", entry.FieldPath, entry.VersionReference, rec.VersionReference)
	}
}

func assertMutationValues(t *testing.T, key protected.Key, changes []ProtectedChange, byPath map[string]MutationEntry) {
	t.Helper()
	for _, change := range changes {
		entry, ok := byPath[change.FieldPath]
		if !ok {
			t.Fatalf("pair for field %q missing", change.FieldPath)
		}
		before, err := key.Open(entry.BeforeCiphertext)
		if err != nil {
			t.Fatalf("open before value for %q: %v", change.FieldPath, err)
		}
		after, err := key.Open(entry.AfterCiphertext)
		if err != nil {
			t.Fatalf("open after value for %q: %v", change.FieldPath, err)
		}
		wantBefore, _ := key.Open(change.BeforeCiphertext)
		wantAfter, _ := key.Open(change.AfterCiphertext)
		if !bytes.Equal(before, wantBefore) || !bytes.Equal(after, wantAfter) {
			t.Fatalf("pair %q values = %q/%q, want %q/%q", change.FieldPath,
				before, after, wantBefore, wantAfter)
		}
	}
}

func TestE2lFailedCommitLeavesNoRecords(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistryAdmin(t)
	w := NewWriter(clock.NewFixedClock(fixedTime()))
	key := protected.NewKey([]byte("e2l-failed-commit-key"))
	rec := MutationRecord{
		Target:               "party-e2l-failed",
		TargetKind:           "party_profile",
		TargetRevision:       2,
		Action:               "profile_amended",
		Outcome:              OutcomeSuccess,
		CorrelationReference: "req-e2l-failed",
		VersionReference:     "changeset-e2l-failed",
		Context: MutationContext{
			Actor:     domain.PrincipalID("principal-checker-a"),
			Role:      "checker",
			Channel:   ChannelStaff,
			IPAddress: "203.0.113.10",
			Reason:    "verified amendment",
		},
		Changes: e2lThreeChanges(t, key),
	}
	err := s.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := w.WriteMutation(ctx, tx, rec); err != nil {
			return err
		}
		return errors.New("forced commit failure")
	})
	if err == nil {
		t.Fatal("WithTx = nil, want forced failure")
	}
	entries, err := ReadMutationAudit(t.Context(), s, rec.Target)
	if err != nil {
		t.Fatalf("ReadMutationAudit = %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("mutation audit records after failed commit = %d, want 0", len(entries))
	}
	if got := scalarCount(t, s,
		`SELECT count(*) FROM mutation_audit WHERE target = $1`, rec.Target); got != 0 {
		t.Fatalf("stored mutation audit rows after failed commit = %d, want 0", got)
	}
	if got := scalarCount(t, s,
		`SELECT count(*) FROM history_record WHERE target = $1`, rec.Target); got != 0 {
		t.Fatalf("history records after failed commit = %d, want 0", got)
	}
}

func TestE2lServiceIdentityActorPreserved(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistryAdmin(t)
	w := NewWriter(clock.NewFixedClock(fixedTime()))
	key := protected.NewKey([]byte("e2l-service-key"))
	ctx := auth.WithPrincipal(t.Context(), auth.Principal{
		ID:     domain.PrincipalID("principal-service"),
		Roles:  []auth.Role{auth.RoleService},
		Office: "A",
	})
	mutationContext := MutationContextFor(ctx, "principal-service", "", "scheduled maintenance")
	if mutationContext.Actor != "principal-service" || mutationContext.Role != "service" ||
		mutationContext.Channel != ChannelService {
		t.Fatalf("resolved service context = %+v", mutationContext)
	}
	rec := MutationRecord{
		Target:               "party-e2l-service",
		TargetRevision:       3,
		Action:               "profile_interval_recorded",
		Outcome:              OutcomeSuccess,
		CorrelationReference: "req-e2l-service",
		VersionReference:     "party-e2l-service@3",
		Context:              mutationContext,
		Changes: []ProtectedChange{
			e2lChange(t, key, "/profile/given_names", `"Ada"`, `"Grace"`),
		},
	}
	if err := s.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return w.WriteMutation(ctx, tx, rec)
	}); err != nil {
		t.Fatalf("WriteMutation service identity: %v", err)
	}
	entries, err := ReadMutationAudit(t.Context(), s, rec.Target)
	if err != nil {
		t.Fatalf("ReadMutationAudit = %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("mutation entries = %d, want 1", len(entries))
	}
	if entries[0].Actor != "principal-service" || entries[0].Role != "service" ||
		entries[0].Channel != ChannelService {
		t.Fatalf("stored service actor = %+v", entries[0])
	}
}

func TestE2lTransportContexts(t *testing.T) {
	t.Parallel()
	transportStore := storetest.NewRegistryAdmin(t)
	cases := []struct {
		name        string
		context     MutationContext
		wantIP      string
		wantDevice  string
		wantChannel string
		wantActor   string
		wantRole    string
		wantReason  string
	}{
		{
			name: "ip_only",
			context: MutationContext{
				Actor: domain.PrincipalID("principal-checker-a"), Role: "checker",
				Channel: ChannelStaff, IPAddress: " 198.51.100.7 ", Reason: "ip request",
			},
			wantIP: "198.51.100.7", wantChannel: ChannelStaff,
			wantActor: "principal-checker-a", wantRole: "checker", wantReason: "ip request",
		},
		{
			name: "device_fingerprint_only",
			context: MutationContext{
				Actor: domain.PrincipalID("principal-owner"), Role: "applicant",
				Channel: ChannelSelfService, DeviceFingerprint: " device-fp-42 ", Reason: "device request",
			},
			wantDevice: "device-fp-42", wantChannel: ChannelSelfService,
			wantActor: "principal-owner", wantRole: "applicant", wantReason: "device request",
		},
		{
			name: "both_prefers_ip",
			context: MutationContext{
				Actor: domain.PrincipalID("principal-maker-a"), Role: "maker",
				Channel: ChannelStaff, IPAddress: "203.0.113.8",
				DeviceFingerprint: "device-fp-ignored", Reason: "both request",
			},
			wantIP: "203.0.113.8", wantChannel: ChannelStaff,
			wantActor: "principal-maker-a", wantRole: "maker", wantReason: "both request",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := transportStore
			w := NewWriter(clock.NewFixedClock(fixedTime()))
			key := protected.NewKey([]byte("e2l-transport-key"))
			rec := MutationRecord{
				Target:               "party-e2l-" + tc.name,
				Action:               "profile_amended",
				Outcome:              OutcomeSuccess,
				CorrelationReference: "req-" + tc.name,
				Context:              tc.context,
				Changes: []ProtectedChange{
					e2lChange(t, key, "/profile/family_name", `"Lovelace"`, `"Hopper"`),
				},
			}
			if err := s.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
				return w.WriteMutation(ctx, tx, rec)
			}); err != nil {
				t.Fatalf("WriteMutation = %v", err)
			}
			entries, err := ReadMutationAudit(t.Context(), s, rec.Target)
			if err != nil {
				t.Fatalf("ReadMutationAudit = %v", err)
			}
			if len(entries) != 1 {
				t.Fatalf("mutation entries = %d, want 1", len(entries))
			}
			entry := entries[0]
			if entry.IPAddress != tc.wantIP || entry.DeviceFingerprint != tc.wantDevice ||
				entry.Channel != tc.wantChannel || entry.Actor != tc.wantActor ||
				entry.Role != tc.wantRole || entry.Reason != tc.wantReason {
				t.Fatalf("stored context = %+v", entry)
			}
		})
	}
}

func TestE2lVersionReferenceContext(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistryAdmin(t)
	w := NewWriter(clock.NewFixedClock(fixedTime()))
	rec := MutationRecord{
		Target:               "party-e2l-version",
		TargetKind:           "party_profile",
		TargetRevision:       4,
		Action:               "profile_interval_recorded",
		Outcome:              OutcomeSuccess,
		Purpose:              "profile_effective_intervals",
		CorrelationReference: "req-e2l-version",
		VersionReference:     "changeset-e2l-version",
		Context: MutationContext{
			Actor: domain.PrincipalID("principal-checker-a"), Role: "checker",
			Channel: ChannelStaff, IPAddress: "203.0.113.9", Reason: "version reference",
		},
	}
	if err := s.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return w.WriteMutation(ctx, tx, rec)
	}); err != nil {
		t.Fatalf("WriteMutation version reference: %v", err)
	}
	entries, err := ReadMutationAudit(t.Context(), s, rec.Target)
	if err != nil {
		t.Fatalf("ReadMutationAudit = %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("mutation entries = %d, want 1", len(entries))
	}
	entry := entries[0]
	if entry.FieldPath != "" || entry.VersionReference != rec.VersionReference ||
		len(entry.BeforeCiphertext) != 0 || len(entry.AfterCiphertext) != 0 {
		t.Fatalf("version reference entry = %+v", entry)
	}
	if entry.Actor != "principal-checker-a" || entry.Role != "checker" ||
		entry.Reason != rec.Context.Reason || !entry.RecordedAt.Equal(fixedTime()) {
		t.Fatalf("version reference context = %+v", entry)
	}
}

func TestE2lEmptyMutationRowsAreANoOp(t *testing.T) {
	t.Parallel()
	if err := insertMutationRows(t.Context(), nil, nil); err != nil {
		t.Fatalf("insertMutationRows with no rows = %v, want nil", err)
	}
}

func TestE2lManyPairsWriteInOrderAcrossInsertChunks(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistryAdmin(t)
	w := NewWriter(clock.NewFixedClock(fixedTime()))
	key := protected.NewKey([]byte("e2l-many-pairs-key"))
	changes := make([]ProtectedChange, 105)
	for i := range changes {
		changes[i] = e2lChange(t, key, fmt.Sprintf("/profile/field-%03d", i), "before", "after")
	}
	rec := MutationRecord{
		Target:               "party-e2l-many",
		Action:               "profile_amended",
		Outcome:              OutcomeSuccess,
		CorrelationReference: "req-e2l-many",
		Context: MutationContext{
			Actor: domain.PrincipalID("principal-checker-a"), Role: "checker",
			Channel: ChannelStaff, Reason: "many fields",
		},
		Changes: changes,
	}
	err := s.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return w.WriteMutation(ctx, tx, rec)
	})
	if err != nil {
		t.Fatalf("WriteMutation = %v, want nil", err)
	}
	entries, err := ReadMutationAudit(t.Context(), s, rec.Target)
	if err != nil {
		t.Fatalf("ReadMutationAudit: %v", err)
	}
	if len(entries) != len(changes) {
		t.Fatalf("mutation entries = %d, want %d", len(entries), len(changes))
	}
	for i, entry := range entries {
		if entry.FieldPath != changes[i].FieldPath || entry.Sequence != i+1 {
			t.Fatalf("entry %d = %q/%d, want %q/%d",
				i, entry.FieldPath, entry.Sequence, changes[i].FieldPath, i+1)
		}
	}
}

func TestE2lRollbackSeveralPairs(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistryAdmin(t)
	w := NewWriter(clock.NewFixedClock(fixedTime()))
	key := protected.NewKey([]byte("e2l-partial-key"))
	rec := MutationRecord{
		Target:               "party-e2l-partial",
		Action:               "profile_amended",
		Outcome:              OutcomeSuccess,
		CorrelationReference: "req-e2l-partial",
		VersionReference:     "changeset-e2l-partial",
		Context: MutationContext{
			Actor: domain.PrincipalID("principal-checker-a"), Role: "checker",
			Channel: ChannelStaff, DeviceFingerprint: "fp-partial", Reason: "partial failure",
		},
		Changes: e2lThreeChanges(t, key),
	}
	if _, err := s.Exec(t.Context(), `
		CREATE FUNCTION fail_third_mutation_audit_row() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.sequence = 3 THEN
				RAISE EXCEPTION 'forced mutation audit failure';
			END IF;
			RETURN NEW;
		END; $$`); err != nil {
		t.Fatalf("create failure function: %v", err)
	}
	if _, err := s.Exec(t.Context(), `
		CREATE TRIGGER fail_third_mutation_audit_row
		BEFORE INSERT ON mutation_audit
		FOR EACH ROW EXECUTE FUNCTION fail_third_mutation_audit_row()`); err != nil {
		t.Fatalf("create failure trigger: %v", err)
	}
	err := s.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return w.WriteMutation(ctx, tx, rec)
	})
	if err == nil {
		t.Fatal("WriteMutation with failing trigger = nil, want error")
	}
	entries, err := ReadMutationAudit(t.Context(), s, rec.Target)
	if err != nil {
		t.Fatalf("ReadMutationAudit after rollback: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("mutation audit records after partial failure = %d, want 0", len(entries))
	}
}

func TestE2lMutationAuditValidationAndErrors(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistryAdmin(t)
	w := NewWriter(clock.NewFixedClock(fixedTime()))
	key := protected.NewKey([]byte("e2l-validation-key"))
	base := MutationRecord{
		Target:  "party-e2l-validation",
		Action:  "profile_amended",
		Context: MutationContext{Actor: domain.PrincipalID("principal-checker-a"), Role: "checker", Channel: ChannelStaff},
		Changes: []ProtectedChange{e2lChange(t, key, "/profile/family_name", `"A"`, `"B"`)},
	}
	cases := []struct {
		name   string
		mutate func(*MutationRecord)
	}{
		{name: "missing target", mutate: func(r *MutationRecord) { r.Target = " " }},
		{name: "missing action", mutate: func(r *MutationRecord) { r.Action = "" }},
		{name: "no subject", mutate: func(r *MutationRecord) { r.Changes = nil }},
		{name: "empty field path", mutate: func(r *MutationRecord) { r.Changes[0].FieldPath = " " }},
		{name: "duplicate field path", mutate: func(r *MutationRecord) {
			r.Changes = append(r.Changes, r.Changes[0])
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := base
			rec.Changes = append([]ProtectedChange(nil), base.Changes...)
			tc.mutate(&rec)
			if err := w.WriteMutation(t.Context(), s, rec); err == nil {
				t.Fatal("WriteMutation = nil, want validation error")
			}
		})
	}

	rec := base
	rec.MutationID = "fixed-mutation-id"
	rec.Context.Timestamp = fixedTime()
	if err := w.WriteMutation(t.Context(), s, rec); err != nil {
		t.Fatalf("WriteMutation with explicit id/timestamp: %v", err)
	}
	entries, err := ReadMutationAudit(t.Context(), s, rec.Target)
	if err != nil {
		t.Fatalf("ReadMutationAudit: %v", err)
	}
	if len(entries) != 1 || entries[0].MutationID != rec.MutationID || entries[0].Sequence != 1 {
		t.Fatalf("explicit mutation row = %+v", entries)
	}

	closed := storetest.NewRegistryAdmin(t)
	closed.Close()
	if err := w.WriteMutation(t.Context(), closed, base); err == nil {
		t.Fatal("WriteMutation on closed store = nil, want error")
	}
	if _, err := ReadMutationAudit(t.Context(), closed, base.Target); err == nil {
		t.Fatal("ReadMutationAudit on closed store = nil, want error")
	}
}

func TestE2lContextResolutionRoles(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		ctx         context.Context
		actor       domain.PrincipalID
		channel     string
		wantActor   domain.PrincipalID
		wantRole    string
		wantChannel string
	}{
		{
			name: "service principal",
			ctx: auth.WithPrincipal(t.Context(), auth.Principal{
				ID: "principal-service", Roles: []auth.Role{auth.RoleService},
			}),
			actor: "principal-service", wantActor: "principal-service",
			wantRole: "service", wantChannel: ChannelService,
		},
		{
			name: "applicant principal",
			ctx: auth.WithPrincipal(t.Context(), auth.Principal{
				ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant},
			}),
			actor: "principal-owner", wantActor: "principal-owner",
			wantRole: "applicant", wantChannel: ChannelSelfService,
		},
		{
			name: "staff principal with explicit channel",
			ctx: auth.WithPrincipal(t.Context(), auth.Principal{
				ID: "principal-checker-a", Roles: []auth.Role{auth.RoleChecker, auth.RoleAuditor},
			}),
			actor: "principal-checker-a", channel: ChannelStaff,
			wantActor: "principal-checker-a", wantRole: "checker", wantChannel: ChannelStaff,
		},
		{
			name: "service role wins when combined",
			ctx: auth.WithPrincipal(t.Context(), auth.Principal{
				ID: "principal-service", Roles: []auth.Role{auth.RoleMaker, auth.RoleService},
			}),
			actor: "principal-service", wantActor: "principal-service",
			wantRole: "service", wantChannel: ChannelService,
		},
		{
			name:  "no principal",
			ctx:   t.Context(),
			actor: "principal-direct", wantActor: "principal-direct",
			wantRole: "", wantChannel: ChannelNone,
		},
		{
			name: "principal from request with metadata",
			ctx: auth.WithRequestMetadata(
				auth.WithPrincipal(t.Context(), auth.Principal{
					ID: "principal-maker-a", Roles: []auth.Role{auth.RoleMaker},
				}),
				auth.RequestMetadata{IPAddress: "203.0.113.5", DeviceFingerprint: "fp-ignored"},
			),
			actor: "principal-maker-a", wantActor: "principal-maker-a",
			wantRole: "maker", wantChannel: ChannelStaff,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := MutationContextFor(tc.ctx, tc.actor, tc.channel, "reason")
			if got.Actor != tc.wantActor || got.Role != tc.wantRole ||
				got.Channel != tc.wantChannel || got.Reason != "reason" {
				t.Fatalf("MutationContextFor = %+v", got)
			}
		})
	}
	if got := PrincipalRole(auth.Principal{}); got != "" {
		t.Fatalf("PrincipalRole(empty) = %q, want empty", got)
	}
	if got := channelForPrincipal(auth.Principal{}); got != ChannelNone {
		t.Fatalf("channelForPrincipal(empty) = %q, want %q", got, ChannelNone)
	}
	if got := channelForPrincipal(auth.Principal{ID: "p", Roles: []auth.Role{"custom"}}); got != ChannelService {
		t.Fatalf("channelForPrincipal(custom) = %q, want %q", got, ChannelService)
	}
}
