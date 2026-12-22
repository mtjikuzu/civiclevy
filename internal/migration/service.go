package migration

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	targetKindPreview = "migration-preview"
	purposePreview    = "migration_preview"
)

// Service validates, reviews and imports historical batches.
type Service struct {
	store *store.Store
	pack  *countrypack.Pack
	audit *audit.Writer
	clock clock.Clock
	party *party.Service
}

// NewService builds a migration service from a validated pack. It reuses the
// party draft service to store partial corrections for quarantined records.
func NewService(st *store.Store, pack *countrypack.Pack, writer *audit.Writer, c clock.Clock) *Service {
	if writer == nil {
		writer = audit.NewWriter(c)
	}
	return &Service{store: st, pack: pack, audit: writer, clock: c,
		party: party.NewService(st, pack, writer, c)}
}

// txOutcome carries a refusal cause from inside a transaction to the caller,
// which returns it after the transaction commits and the refusal is audited.
type txOutcome struct {
	cause error
}

// Preview parses format's batch from data, validates every row against the
// pack and the register, and returns row-numbered findings without writing any
// business record.
func (s *Service) Preview(ctx context.Context, actor auth.Principal, requestID, format string, data []byte) (PreviewResult, error) {
	return s.preview(ctx, actor, requestID, format, data, "")
}

func (s *Service) preview(ctx context.Context, actor auth.Principal, requestID, format string, data []byte, source string) (PreviewResult, error) {
	var out PreviewResult
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, refused, txErr := s.previewInput(ctx, tx, actor, requestID, format, data)
		if txErr != nil {
			return txErr
		}
		if refused != nil {
			outcomeErr = refused.cause
			return nil
		}
		result, evalErr := s.evaluate(ctx, tx, rows, format)
		if evalErr != nil {
			return evalErr
		}
		if auditErr := s.recordPreviewRead(ctx, tx, actor, requestID); auditErr != nil {
			return auditErr
		}
		result.Clusters = clusters(s.pack, rows, result.Issues)
		if source != "" {
			cmd := batchCommand{actor, requestID, source}
			if err := s.stage(ctx, tx, cmd, rows, &result); err != nil {
				return s.refuseBatch(ctx, tx, cmd, err, &outcomeErr)
			}
		}
		out = result
		return nil
	})
	if err != nil {
		return PreviewResult{}, err
	}
	if outcomeErr != nil {
		return PreviewResult{}, outcomeErr
	}
	return out, nil
}

// previewInput authorizes the actor and parses the batch. A non-nil outcome is
// reported after the transaction commits, once the refusal is audited.
func (s *Service) previewInput(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, format string, data []byte,
) ([]batchRow, *txOutcome, error) {
	if authErr := s.authorize(actor); authErr != nil {
		return nil, &txOutcome{cause: authErr}, s.recordRefusal(ctx, tx, actor, requestID, "forbidden")
	}
	rows, parseErr := parseBatch(format, data)
	if parseErr != nil {
		return nil, &txOutcome{cause: parseErr}, s.recordRefusal(ctx, tx, actor, requestID, "malformed_batch")
	}
	return rows, nil, nil
}

func (s *Service) recordPreviewRead(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string) error {
	return s.audit.RecordRead(ctx, tx, audit.Event{
		Actor:       actor.ID,
		Office:      refusalOffice(actor),
		Channel:     channelForActor(actor),
		Purpose:     purposePreview,
		Correlation: requestID,
		Target:      targetKindPreview,
		TargetKind:  targetKindPreview,
		Reason:      "migration_preview",
	})
}

func (s *Service) authorize(actor auth.Principal) error {
	if actor.ID == "" {
		return domain.ErrForbidden
	}
	if actor.HasRole(auth.RoleService) {
		if actor.Office != "" && !actor.OfficeScoped(actor.Office) {
			return domain.ErrForbidden
		}
		return nil
	}
	if actor.HasAnyRole(auth.RoleMaker, auth.RoleChecker) && s.validStaffOffice(actor) {
		return nil
	}
	return domain.ErrForbidden
}

func (s *Service) validStaffOffice(actor auth.Principal) bool {
	return actor.Office != "" && actor.OfficeScoped(actor.Office) && s.hasOffice(string(actor.Office))
}

func (s *Service) hasOffice(code string) bool {
	for _, office := range s.pack.Offices {
		if office.Code == code {
			return true
		}
	}
	return false
}

func refusalOffice(actor auth.Principal) string {
	if actor.Office != "" {
		return string(actor.Office)
	}
	return "unassigned"
}

func channelForActor(actor auth.Principal) string {
	switch {
	case actor.ID == "":
		return audit.ChannelNone
	case actor.HasAnyRole(auth.RoleService, auth.RoleMaker, auth.RoleChecker):
		return audit.ChannelStaff
	case actor.HasRole(auth.RoleApplicant):
		return audit.ChannelSelfService
	default:
		return audit.ChannelNone
	}
}

func (s *Service) recordRefusal(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID, reason string) error {
	return s.recordRefusalFor(ctx, tx, actor, requestID, targetKindPreview, purposePreview, reason)
}

func (s *Service) recordRefusalFor(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, targetKind, purpose, reason string) error {
	return s.audit.RecordActionFailed(ctx, tx, audit.Event{
		Actor:       actor.ID,
		Office:      refusalOffice(actor),
		Channel:     channelForActor(actor),
		Purpose:     purpose,
		Correlation: requestID,
		Target:      targetKind,
		TargetKind:  targetKind,
		Reason:      reason,
	})
}

func (s *Service) evaluate(ctx context.Context, tx pgx.Tx, rows []batchRow, format string) (PreviewResult, error) {
	result := PreviewResult{
		Format:    format,
		CheckedAt: s.clock.Now().UTC(),
		Total:     len(rows),
		Rows:      make([]PreviewRow, 0, len(rows)),
		Issues:    []PreviewIssue{},
	}
	seenTIN := map[string]int{}
	seenKey := map[string]int{}
	for _, row := range rows {
		rowIssues, err := s.evaluateRow(ctx, tx, row, seenTIN, seenKey)
		if err != nil {
			return PreviewResult{}, err
		}
		status := StatusPassed
		if len(rowIssues) > 0 {
			status = StatusFailed
			result.Failed++
		} else {
			result.Passed++
		}
		result.Rows = append(result.Rows, PreviewRow{Row: row.Row, Status: status})
		result.Issues = append(result.Issues, rowIssues...)
	}
	return result, nil
}

func (s *Service) evaluateRow(ctx context.Context, tx pgx.Tx, row batchRow, seenTIN, seenKey map[string]int) ([]PreviewIssue, error) {
	var issues []PreviewIssue
	tin, tinOK := validateRowTIN(row.RowInput, s.pack, &issues)
	key, keyOK := validateRowKey(row.RowInput, s.pack, &issues)

	if tinOK {
		if err := s.checkRowTIN(ctx, tx, row, tin, seenTIN, &issues); err != nil {
			return nil, err
		}
	}
	if keyOK {
		if err := s.checkRowKey(ctx, tx, row, key, seenKey, &issues); err != nil {
			return nil, err
		}
	}
	for i := range issues {
		issues[i].Row = row.Row
	}
	return issues, nil
}

func (s *Service) checkRowTIN(ctx context.Context, tx pgx.Tx, row batchRow, tin string,
	seenTIN map[string]int, issues *[]PreviewIssue,
) error {
	if previous, repeated := seenTIN[tin]; repeated {
		*issues = append(*issues, PreviewIssue{Field: FieldTIN, Reason: ReasonDuplicateInBatch,
			Detail: fmt.Sprintf("TIN repeats row %d", previous)})
	} else {
		seenTIN[tin] = row.Row
	}
	return checkTINReservation(ctx, tx, tin, issues)
}

func checkTINReservation(ctx context.Context, tx pgx.Tx, tin string, issues *[]PreviewIssue) error {
	status, err := store.TINStatus(ctx, tx, tin)
	if err != nil {
		return err
	}
	if domain.TerminalTaxpayerStatus(status) {
		*issues = append(*issues, PreviewIssue{Field: FieldTIN, Reason: domain.ReasonTINReuseForbidden, Detail: domain.ErrTINReuseForbidden.Error()})
	} else if status != "" {
		*issues = append(*issues, PreviewIssue{Field: FieldTIN, Reason: ReasonAlreadyRegistered,
			Detail: "TIN is already assigned in the register"})
	}
	return nil
}

func (s *Service) checkRowKey(ctx context.Context, tx pgx.Tx, row batchRow, key duplicate.Key,
	seenKey map[string]int, issues *[]PreviewIssue,
) error {
	fingerprint := keyFingerprint(key)
	if previous, repeated := seenKey[fingerprint]; repeated {
		*issues = append(*issues, PreviewIssue{Field: FieldDocumentNumber, Reason: ReasonDuplicateInBatch,
			Detail: fmt.Sprintf("identifier repeats row %d", previous)})
	} else {
		seenKey[fingerprint] = row.Row
	}
	registered, err := identityRegistered(ctx, tx, key)
	if err != nil {
		return err
	}
	if registered {
		*issues = append(*issues, PreviewIssue{Field: FieldDocumentNumber, Reason: ReasonAlreadyRegistered,
			Detail: "identifier is already assigned in the register"})
	}
	return nil
}
