package paper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

// CaptureReviewEvent carries review metadata only. Pass values and
// corrections must never reach the audit log.
type CaptureReviewEvent struct {
	Actor         auth.Principal
	Document      string
	Read          bool
	Refusal       string
	Discrepancy   string
	Pointer       string
	Revision      int
	DocumentState string
}

// CaptureReviewAudit writes a review event in the caller's transaction.
type CaptureReviewAudit func(context.Context, pgx.Tx, CaptureReviewEvent) error

// WithCaptureReviewAudit connects supervisor review to the shared audit writer.
func WithCaptureReviewAudit(write CaptureReviewAudit) ServiceOption {
	return func(s *Service) { s.reviewAudit = write }
}

func (s *Service) requireReview() error {
	if err := s.requireAvailable(); err != nil {
		return err
	}
	if s.reviewAudit == nil {
		return errors.New("capture review audit unavailable")
	}
	return nil
}

// CaptureDiscrepancy is one open difference. A missing value is JSON null.
type CaptureDiscrepancy struct {
	ID         string          `json:"id"`
	Pointer    string          `json:"pointer"`
	Pass1Value json.RawMessage `json:"pass1_value"`
	Pass2Value json.RawMessage `json:"pass2_value"`
	Revision   int             `json:"revision"`
}

// CaptureResolutionInput supplies either displayed value or a correction.
type CaptureResolutionInput struct {
	Revision      int             `json:"revision"`
	ResolvedValue json.RawMessage `json:"resolved_value"`
}

// CaptureResolution records the selected value and resulting document state.
type CaptureResolution struct {
	ID            string          `json:"id"`
	Revision      int             `json:"revision"`
	ResolvedValue json.RawMessage `json:"resolved_value"`
	DocumentState string          `json:"document_state"`
}

// Discrepancies returns only the unresolved fields of a double capture.
func (s *Service) Discrepancies(ctx context.Context, actor auth.Principal, document string) ([]CaptureDiscrepancy, error) {
	if err := s.requireReview(); err != nil {
		return nil, err
	}
	var list []CaptureDiscrepancy
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := s.reviewDocument(ctx, tx, actor, document); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id, pointer, pass1_value, pass2_value, revision
            FROM capture_discrepancy WHERE document = $1 AND resolved_by IS NULL ORDER BY pointer`, document)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, pgx.RowToStructByPos[CaptureDiscrepancy])
		if err != nil {
			return err
		}
		return s.reviewAudit(ctx, tx, CaptureReviewEvent{Actor: actor, Document: document, Read: true})
	})
	if err != nil {
		return nil, s.reviewRefusal(ctx, actor, err, true)
	}
	return list, nil
}

func (s *Service) reviewRefusal(ctx context.Context, actor auth.Principal, cause error, read bool) error {
	event := CaptureReviewEvent{Actor: actor, Read: read}
	var refusal *domain.Error
	var invalid *ValidationError
	switch {
	case errors.As(cause, &refusal):
		event.Refusal = string(refusal.Reason())
	case errors.As(cause, &invalid):
		event.Refusal = invalid.Issues[0].Reason
	default:
		return cause
	}
	if err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.reviewAudit(ctx, tx, event)
	}); err != nil {
		return err
	}
	return cause
}

// The document lock serializes decisions even when supervisors work on
// different fields. Check both contributors before the supervisor role so a
// capture officer also receives the precise separation refusal.
func (s *Service) reviewDocument(ctx context.Context, tx pgx.Tx, actor auth.Principal, document string) (captureDocument, error) {
	doc, err := loadCaptureDocument(ctx, tx, document)
	if err != nil {
		return doc, err
	}
	officers, err := loadCaptureOfficers(ctx, tx, document)
	if err != nil {
		return doc, err
	}
	if slices.Contains(officers, actor.ID.String()) {
		return doc, domain.NewForbidden(domain.ReasonSeparationOfDuties, pointerCaptureOfficer,
			"an officer who keyed either pass cannot review its differences")
	}
	if actor.ID == "" || !actor.HasRole(RoleCaptureSupervisor) {
		return doc, domain.NewForbidden(domain.ReasonRoleMissing, pointerRoles, "review requires a capture supervisor")
	}
	if err := requireOfficeAssigned(actor); err != nil {
		return doc, err
	}
	return doc, s.authorizeCaptureScope(actor, doc)
}

// ResolveDiscrepancy saves a single decision and finishes capture atomically
// with the last one. The original attempts remain append-only.
func (s *Service) ResolveDiscrepancy(ctx context.Context, actor auth.Principal, id string, in CaptureResolutionInput) (CaptureResolution, error) {
	if err := s.requireReview(); err != nil {
		return CaptureResolution{}, err
	}
	var out CaptureResolution
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var document, pointer string
		var blank bool
		err := tx.QueryRow(ctx, `SELECT document, pointer, pass1_value = 'null' OR pass2_value = 'null'
            FROM capture_discrepancy WHERE id = $1`, id).Scan(&document, &pointer, &blank)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		if err != nil {
			return err
		}
		doc, err := s.reviewDocument(ctx, tx, actor, document)
		if err != nil {
			return err
		}
		if doc.state != DocumentStateInCapture {
			return captureAlreadyComplete()
		}
		value, err := s.resolutionValue(doc, pointer, blank, in)
		if err != nil {
			return err
		}
		out = CaptureResolution{ID: id, ResolvedValue: value, DocumentState: doc.state}
		if err := s.saveResolution(ctx, tx, actor, doc, in.Revision, &out); err != nil {
			return err
		}
		return s.reviewAudit(ctx, tx, CaptureReviewEvent{
			Actor: actor, Document: document, Discrepancy: id, Pointer: pointer,
			Revision: out.Revision, DocumentState: out.DocumentState,
		})
	})
	if err != nil {
		return CaptureResolution{}, s.reviewRefusal(ctx, actor, err, false)
	}
	return out, nil
}

func (s *Service) resolutionValue(doc captureDocument, pointer string, blank bool, in CaptureResolutionInput) (json.RawMessage, error) {
	var issues []api.FieldError
	if in.Revision < 1 {
		issues = append(issues, api.FieldError{Pointer: "/revision", Reason: "required", Detail: "a positive discrepancy revision is required"})
	}
	value := in.ResolvedValue
	switch {
	case len(value) == 0:
		issues = append(issues, api.FieldError{Pointer: "/resolved_value", Reason: "required", Detail: "supply a resolved value"})
	case blank && string(value) == jsonNull:
		// Choosing the empty side removes the field from the captured return.
	default:
		def, ok := s.pack.ReturnDefinition(doc.returnType, doc.periodStart)
		if !ok {
			return nil, fmt.Errorf("missing capture definition for %s", doc.returnType)
		}
		var issue *api.FieldError
		value, issue = filing.NormalizeImportedValue(def, s.pack, pointer, value)
		if issue != nil {
			issues = append(issues, *issue)
		}
	}
	if len(issues) > 0 {
		return nil, &ValidationError{Issues: issues}
	}
	return value, nil
}

func (s *Service) saveResolution(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	doc captureDocument, revision int, out *CaptureResolution,
) error {
	err := tx.QueryRow(ctx, `UPDATE capture_discrepancy
        SET resolved_value = $2, resolved_by = $3, resolved_at = $4, revision = revision + 1
        WHERE id = $1 AND revision = $5::bigint AND resolved_by IS NULL
        RETURNING revision`,
		out.ID, out.ResolvedValue, actor.ID.String(), s.clock.Now().UTC(), revision).Scan(&out.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.NewConflict(domain.ReasonStaleRevision, "/revision", "the discrepancy has changed")
	}
	if err != nil {
		return err
	}
	var pending bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM capture_discrepancy
        WHERE document = $1 AND resolved_by IS NULL)`, doc.reference).Scan(&pending); err != nil {
		return err
	}
	if !pending {
		updated, err := moveCaptureDocument(ctx, tx, doc, captureStateCaptured)
		if err != nil {
			return err
		}
		out.DocumentState = updated.state
	}
	return nil
}
