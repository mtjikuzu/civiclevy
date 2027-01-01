package registration

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestAuditedSnapshotSurvivesConcurrentAudit(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()
	actor := testPrincipal(t, tokenCheckerA)
	head, err := audit.ReadChainHead(ctx, s.store)
	if err != nil {
		t.Fatal(err)
	}
	event := auditReadInput{requestID: "snapshot", purpose: audit.PurposeReadHistory, targetKind: targetKindProfile, reason: "taxpayer_history"}
	var isolation string
	var readOnly bool
	reads := 0
	got, err := auditedSnapshot(ctx, s.svc, actor, event, nil, func(ctx context.Context, tx pgx.Tx, in *auditReadInput) (string, error, error) {
		reads++
		// Establish the snapshot, then commit an unrelated audit on another
		// connection before this read can record its own audit.
		err := tx.QueryRow(ctx, `SELECT current_setting('transaction_isolation'),
			current_setting('transaction_read_only')::boolean, 'party-1'`).Scan(&isolation, &readOnly, &in.target)
		if err != nil {
			return "", nil, err
		}
		_, err = s.svc.ReviewQueue(ctx, actor, "other-reader")
		return in.target, nil, err
	})
	if err != nil || got != "party-1" || reads != 1 {
		t.Fatalf("snapshot = %q, reads = %d, error = %v", got, reads, err)
	}
	if isolation != "repeatable read" || !readOnly {
		t.Fatalf("snapshot isolation = %s, read only = %t", isolation, readOnly)
	}
	r13aAssertAuditCount(t, s, "other-reader", 1)
	r13aAssertAuditCount(t, s, event.requestID, 1)
	r13aAssertEvent(t, s, event.requestID, r13aWant{
		action: audit.ActionProtectedRead, outcome: audit.OutcomeSuccess, actor: string(actor.ID),
		office: string(actor.Office), channel: audit.ChannelStaff, purpose: event.purpose, targetKind: event.targetKind, reason: event.reason,
	})
	if err := audit.VerifyChain(ctx, s.store, head); err != nil {
		t.Fatal(err)
	}
}

func TestAuditedSnapshotWithholdsResultWhenAuditStorageDisappears(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	event := auditReadInput{requestID: "lost-audit", purpose: audit.PurposeReadHistory, targetKind: targetKindProfile}
	got, err := auditedSnapshot(t.Context(), s.svc, checkerAPrincipal, event, nil, func(ctx context.Context, tx pgx.Tx, in *auditReadInput) (string, error, error) {
		if err := tx.QueryRow(ctx, "SELECT 'party-1'").Scan(&in.target); err != nil {
			return "", nil, err
		}
		_, err := s.store.Exec(ctx, "ALTER TABLE audit_record RENAME TO audit_unavailable")
		return in.target, nil, err
	})
	renameTable(t, s, "audit_unavailable", "audit_record")
	var dbErr *pgconn.PgError
	if !errors.As(err, &dbErr) || dbErr.Code != "42P01" || got != "" {
		t.Fatalf("missing audit storage returned %q, %v", got, err)
	}
	r13aAssertAuditCount(t, s, event.requestID, 0)
}

func TestAuditedSnapshotCancellationWithholdsResult(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	event := auditReadInput{requestID: "cancelled-read", purpose: audit.PurposeReadHistory, targetKind: targetKindProfile}
	got, err := auditedSnapshot(ctx, s.svc, checkerAPrincipal, event, nil, func(context.Context, pgx.Tx, *auditReadInput) (string, error, error) {
		cancel()
		return "protected", nil, nil
	})
	if !errors.Is(err, context.Canceled) || got != "" {
		t.Fatalf("cancelled read returned %q, %v", got, err)
	}
	r13aAssertAuditCount(t, s, event.requestID, 0)
}

func TestAuditedSnapshotCommitFailureWithholdsReadAndRefusal(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	// Both inserts can succeed. Only the deferred chain trigger fails.
	execR7bSQL(t, s, "DELETE FROM audit_head")
	for _, token := range []string{tokenCheckerA, tokenCheckerB} {
		got, err := s.svc.TaxpayerHistoryAsOf(t.Context(), testPrincipal(t, token), token, app.Taxpayer.TIN, "", "")
		var dbErr *pgconn.PgError
		if !errors.As(err, &dbErr) || dbErr.Message != "audit head is missing" || got.Party != "" || !got.Cutoff.IsZero() {
			t.Fatalf("failed audit commit for %s returned party %q, cutoff %s, error %v", token, got.Party, got.Cutoff, err)
		}
		r13aAssertAuditCount(t, s, token, 0)
	}
}

func TestRegistrySnapshotDistinguishesScopeDenialFromStorageFailure(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	ctx := t.Context()
	actor := testPrincipal(t, tokenCheckerB)
	_, err := s.svc.EffectivePermissions(ctx, actor, "other-office", app.Taxpayer.TIN)
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("other office got %v, want not found", err)
	}
	r13aAssertAuditCount(t, s, "other-office", 1)
	row := r13aAssertEvent(t, s, "other-office", r13aWant{
		action: audit.ActionRefusal, outcome: audit.OutcomeDenied, actor: string(actor.ID), office: string(actor.Office),
		channel: audit.ChannelStaff, purpose: audit.PurposeReadHistory, targetKind: refusalTargetEffectivePermissions, reason: refusalReasonNotFound,
	})
	if row.target != refusalTargetEffectivePermissions {
		t.Fatalf("unexpected refusal: %+v", row)
	}
	renameTable(t, s, "transfer_dossier_grant", "grant_unavailable")
	got, err := s.svc.EffectivePermissions(ctx, actor, "scope-failure", app.Taxpayer.TIN)
	if err == nil || isRefusal(err) || got.TIN != "" {
		t.Fatalf("failed scope check returned TIN %q, %v", got.TIN, err)
	}
	r13aAssertAuditCount(t, s, "scope-failure", 0)
}
