package party

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Review states are independent of scanner and digest verification.
const (
	ReviewAttached   = "attached"
	ReviewVerified   = "verified"
	ReviewRejected   = "rejected"
	reviewSuperseded = "superseded"
	actionLink       = "link"
	actionReceipt    = "receipt"
	actionDownload   = "download"
)

type evidenceRequest struct {
	Revision                  int    `json:"revision"`
	Version                   int    `json:"version"`
	Action                    string `json:"action"`
	Reason                    string `json:"reason"`
	id, ref, requestID, token string
}

type evidenceGrant struct {
	Application, Reference, Officer string
	Revision, Version               int
	Expires                         time.Time
}

type evidenceResult struct {
	*Attachment
	URL     string     `json:"url,omitempty"`
	Expires *time.Time `json:"expires_at,omitempty"`
	content []byte
}

func (s *Service) evidenceItem(ctx context.Context, actor auth.Principal, q evidenceRequest) (evidenceResult, error) {
	var result evidenceResult
	var refusal error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		d, found, err := loadDraft(ctx, tx, q.id, true)
		if err != nil {
			return err
		}
		switch {
		case !found:
			refusal = domain.ErrNotFound
			d.Office = refusalOffice(actor)
		case !actor.HasAnyRole(auth.RoleChecker, auth.RoleMaker) || d.Owner == string(actor.ID):
			refusal = domain.ErrForbidden
		case !s.assignmentMatches(actor, d.Office, d.segment):
			refusal = domain.ErrNotFound
		default:
			result, refusal = s.processEvidence(ctx, tx, actor, d, q)
		}
		if refusal == nil || errors.Is(refusal, domain.ErrUnavailable) {
			return refusal
		}
		if q.Action == actionDownload {
			reason := "evidence_access_denied"
			if errors.Is(refusal, errLinkExpired) {
				reason = "evidence_link_expired"
				refusal = domain.ErrForbidden
			}
			return s.recordReadDenied(ctx, tx, actor, d.Office, q.requestID, reason)
		}
		return s.recordActionFailed(ctx, tx, actor, d.Office, q.requestID, q.id, refusalReason(refusal))
	})
	if err != nil {
		return evidenceResult{}, domain.ErrUnavailable
	}
	return result, refusal
}

var errLinkExpired = errors.New("expired evidence link")

func (s *Service) authorizeGrant(actor auth.Principal, q *evidenceRequest) error {
	raw, err := base64.RawURLEncoding.DecodeString(q.token)
	if err != nil {
		return domain.ErrForbidden
	}
	plain, err := s.ownershipKey.Open(raw)
	var g evidenceGrant
	if err != nil || json.Unmarshal(plain, &g) != nil || g.Application != q.id || g.Reference != q.ref || g.Officer != string(actor.ID) {
		return domain.ErrForbidden
	}
	if !s.clock.Now().Before(g.Expires) {
		return errLinkExpired
	}
	q.Revision, q.Version = g.Revision, g.Version
	return nil
}

func (s *Service) issueGrant(actor auth.Principal, q evidenceRequest) (evidenceResult, error) {
	end := s.clock.Now().Add(time.Duration(s.pack.Evidence.LinkMinutes) * time.Minute)
	raw, err := json.Marshal(evidenceGrant{q.id, q.ref, string(actor.ID), q.Revision, q.Version, end})
	if err != nil {
		return evidenceResult{}, domain.ErrUnavailable
	}
	sealed, err := s.ownershipKey.Seal(raw)
	if err != nil {
		return evidenceResult{}, domain.ErrUnavailable
	}
	return evidenceResult{URL: "/api/v1/parties/drafts/" + q.id + "/evidence/" + q.ref + "?link=" + base64.RawURLEncoding.EncodeToString(sealed), Expires: &end}, nil
}

func (s *Service) processEvidence(ctx context.Context, tx pgx.Tx, actor auth.Principal, d Draft, q evidenceRequest) (evidenceResult, error) {
	if q.Action == actionDownload {
		if err := s.authorizeGrant(actor, &q); err != nil {
			return evidenceResult{}, err
		}
	}
	e, sealed, contributor, err := loadEvidenceVersion(ctx, tx, q, actor)
	if err != nil {
		return evidenceResult{}, err
	}
	data := e.content(s.ownershipKey, q.id, sealed)
	if data == nil {
		return evidenceResult{}, domain.ErrForbidden
	}
	if q.Action == actionLink || q.Action == actionDownload {
		if err := s.recordRead(ctx, tx, actor, readAuditRecord{office: d.Office, requestID: q.requestID, targetKind: targetKindDraft, target: d.Reference, reason: "evidence_" + q.Action}); err != nil {
			return evidenceResult{}, domain.ErrUnavailable
		}
		if q.Action == actionLink {
			return s.issueGrant(actor, q)
		}
		return evidenceResult{Attachment: &e, content: data}, nil
	}
	if contributor || !actor.HasRole(auth.RoleChecker) {
		return evidenceResult{}, domain.ErrForbidden
	}
	return s.reviewEvidence(ctx, tx, actor, d, q, e)
}
func (s *Service) reviewEvidence(ctx context.Context, tx pgx.Tx, actor auth.Principal, d Draft, q evidenceRequest, e Attachment) (evidenceResult, error) {
	now := s.clock.Now()
	e.Verified = e.current(s.pack.Evidence, now)
	if err := e.transition(d, q, now); err != nil {
		return evidenceResult{}, err
	}
	if err := persistReview(ctx, tx, q, e, actor); err != nil {
		return evidenceResult{}, err
	}
	err := s.audit.WriteHistory(ctx, tx, audit.HistoryRecord{
		Target: d.Reference, TargetRevision: e.Revision, Action: "evidence_" + q.Action,
		Actor: actor.ID, Office: d.Office, Outcome: draftSuccess, ChangedFields: []string{"evidence"},
		Purpose: purposePartyDraft, Channel: channelForActor(actor), CorrelationReference: q.requestID, BasisReference: s.pack.Edition,
		Reason: e.RejectionReason, Metadata: map[string]any{"reference": e.Reference, "version": e.Version, "review_state": e.ReviewState},
	})
	if err != nil {
		return evidenceResult{}, domain.ErrUnavailable
	}
	return evidenceResult{Attachment: &e}, nil
}

func (e *Attachment) transition(d Draft, q evidenceRequest, now time.Time) error {
	if e.Revision != d.Revision {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "evidence revision does not match the application")
	}
	if e.ReviewState == reviewSuperseded {
		return domain.NewConflict(domain.ReasonEvidenceConflict, pointerEvidence, "evidence version was superseded")
	}
	if q.Action == actionReceipt && e.PaperReceivedAt == nil {
		e.PaperReceivedAt = &now
		return nil
	}
	if e.ReviewState != ReviewAttached {
		return domain.NewConflict(domain.ReasonEvidenceConflict, "/review_state", "evidence is not awaiting review")
	}
	switch d.State {
	case string(StateDraft), stateSubmitted, stateHeld, stateCompleted, string(StateProgramme):
	default:
		return domain.NewConflict(domain.ReasonInvalidState, "/state", "application state does not allow evidence review")
	}
	switch q.Action {
	case "verify":
		if !e.Verified {
			return domain.NewConflict(domain.ReasonEvidenceConflict, "/review_state", "evidence verification did not pass")
		}
		e.ReviewState = ReviewVerified
	case "reject":
		e.RejectionReason = strings.TrimSpace(q.Reason)
		if e.RejectionReason == "" {
			return &ValidationError{Issues: []FieldIssue{{Pointer: "/reason", Reason: "required", Detail: "Provide a rejection reason."}}}
		}
		e.ReviewState = ReviewRejected
	default:
		return domain.NewConflict(domain.ReasonNotAllowed, "/action", "evidence action is not supported")
	}
	return nil
}
