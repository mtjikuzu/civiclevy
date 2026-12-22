package migration

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

// ImportRequest selects pending or failed rows from a staged source.
type ImportRequest struct {
	Source     string `json:"source"`
	FailedOnly bool   `json:"failed_only"`
	Limit      int    `json:"limit"`
}

// ImportRow reports the latest durable result for a source row.
type ImportRow struct {
	Row       int            `json:"row"`
	Key       string         `json:"row_key"`
	Status    string         `json:"status"`
	Attempts  int            `json:"attempts"`
	Reference string         `json:"reference,omitempty"`
	Issues    []PreviewIssue `json:"issues,omitempty"`
}

// ImportResult includes prior commits as well as the current run.
type ImportResult struct {
	Source string      `json:"source"`
	Rows   []ImportRow `json:"rows"`
}

// Import snapshots eligible attempts. Each row commits independently with
// its outcome, so concurrent resumes cannot apply the same attempt twice.
func (s *Service) Import(ctx context.Context, actor auth.Principal, id string, in ImportRequest) (ImportResult, error) {
	c := batchCommand{actor, id, in.Source}
	var work []ImportRow
	err := s.batchTx(ctx, c, func(tx pgx.Tx, _ storedBatch) error {
		if in.Limit < 0 {
			return domain.ErrBadRequest
		}
		var err error
		work, err = eligibleRows(ctx, tx, in)
		if err != nil || len(work) == 0 {
			return err
		}
		return s.event(ctx, tx, c, "migration_started", "", map[string]any{"failed_only": in.FailedOnly, "count": len(work)})
	})
	if err != nil {
		return ImportResult{}, err
	}
	for _, item := range work {
		err = s.batchTx(ctx, c, func(tx pgx.Tx, _ storedBatch) error {
			return s.importRow(ctx, tx, c, item)
		})
		if err != nil {
			return ImportResult{}, err
		}
	}
	out := ImportResult{Source: in.Source}
	err = s.batchTx(ctx, c, func(tx pgx.Tx, _ storedBatch) error {
		rows, err := importRows(ctx, tx, c.source)
		if err != nil {
			return err
		}
		out.Rows = rows
		if len(work) == 0 {
			return s.recordPreviewRead(ctx, tx, actor, id)
		}
		return s.event(ctx, tx, c, "migration_run_finished", "", map[string]any{"failed_only": in.FailedOnly, "count": len(work)})
	})
	return out, err
}

func (s *Service) importRow(ctx context.Context, tx pgx.Tx, c batchCommand, item ImportRow) error {
	row, repeated, found, err := loadAttempt(ctx, tx, c.source, item)
	if err != nil || !found {
		return err
	}
	// Roll back any partial writes before recording a race or unavailable
	// check. Unexpected errors abort the attempt and leave it resumable.
	err = pgx.BeginFunc(ctx, tx, func(inner pgx.Tx) error {
		issues, err := s.evaluateRow(ctx, inner, row, map[string]int{}, map[string]int{})
		if err != nil {
			return err
		}
		item.Issues = slices.Concat(repeated, issues)
		return s.applyRow(ctx, inner, c, row, &item)
	})
	if err != nil {
		issue, ok := attemptIssue(err, row.Row)
		if !ok {
			return err
		}
		item.Status = StatusFailed
		item.Reference = ""
		item.Issues = []PreviewIssue{issue}
	}
	if err = saveAttempt(ctx, tx, c.source, item); err != nil {
		return err
	}
	return s.event(ctx, tx, c, "migration_row_"+item.Status, "", map[string]any{"row_number": item.Row, "attempt": item.Attempts + 1, "reference": item.Reference})
}

func attemptIssue(err error, n int) (PreviewIssue, bool) {
	var pg *pgconn.PgError
	if !errors.As(err, &pg) {
		return PreviewIssue{}, false
	}
	switch pg.Code {
	case "55P03":
		return PreviewIssue{Row: n, Field: fieldIdentity, Reason: "check_unavailable", Detail: "register check unavailable"}, true
	case "23505":
		field := FieldTIN
		switch pg.ConstraintName {
		case "identity_record_blocking_key":
			field = FieldDocumentNumber
		case "taxpayer_tin_key":
		default:
			return PreviewIssue{}, false
		}
		return PreviewIssue{Row: n, Field: field, Reason: ReasonAlreadyRegistered, Detail: "already assigned in the register"}, true
	}
	return PreviewIssue{}, false
}

func (s *Service) applyRow(ctx context.Context, tx pgx.Tx, c batchCommand, row batchRow, item *ImportRow) error {
	for _, issue := range item.Issues {
		if issue.Reason != ReasonMissing {
			item.Status = StatusFailed
			return nil
		}
	}
	if len(item.Issues) > 0 {
		record, err := s.persistQuarantineRow(ctx, tx, c.actor, quarantineInput{
			requestID: c.requestID, reference: "quarantine-" + strings.ToLower(rand.Text()), source: c.source, sourceRow: row.Row, row: row, issues: item.Issues,
		})
		item.Status, item.Reference = StatusQuarantined, record.Reference
		return err
	}
	item.Status = StatusAdmitted
	item.Reference = "taxpayer-" + strings.ToLower(rand.Text())
	return s.importParty(ctx, tx, c, row, item.Reference)
}

func (s *Service) importParty(ctx context.Context, tx pgx.Tx, c batchCommand, row batchRow, taxpayer string) error {
	key, _, err := duplicate.NormalizeKey(subjectFromRow(row.RowInput), s.pack)
	if err != nil {
		return err
	}
	now := s.clock.Now().UTC()
	office := string(c.actor.Office)
	draft, err := s.party.CreateImportedPartialTx(ctx, tx, party.ImportedPartialInput{
		Actor: c.actor, RequestID: c.requestID, Office: office, Now: now, Kind: key.Kind, Profile: profileFromRow(key.Kind, row.RowInput),
	})
	if err != nil {
		return err
	}
	ref := "migrated-party-" + strings.ToLower(rand.Text())
	name := derefTrim(row.OfficialName)
	if err = completeParty(ctx, tx, draft, ref, taxpayer, name); err != nil {
		return err
	}
	if err = insertAdmittedTaxpayer(ctx, tx, taxpayer, ref, derefTrim(row.TIN), now); err != nil {
		return err
	}
	if err = insertActiveIdentity(ctx, tx, activeIdentityRecord{key: key, officialName: name, application: draft.Reference, party: ref, birthDate: derefTrim(row.BirthDate), office: office, packVersion: s.pack.Edition, now: now}); err != nil {
		return err
	}
	if err = s.recordAdmission(ctx, tx, c.actor, c.requestID, taxpayer, office); err != nil {
		return err
	}
	return s.audit.WriteHistory(ctx, tx, audit.HistoryRecord{
		Target: draft.Reference, TargetRevision: draft.Revision, Action: "migration_completed", Actor: c.actor.ID,
		Office: office, Outcome: outcomeSuccess, PreviousState: draft.State, NextState: "completed",
		ChangedFields: []string{FieldState, "party_ref", "taxpayer_ref"}, Purpose: importPurpose,
		Channel: channelForActor(c.actor), CorrelationReference: c.requestID, BasisReference: s.pack.Edition,
	})
}
