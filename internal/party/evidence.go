package party

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/protected"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// SiteVisitProof identifies the revision-bound report verified by a checker.
const SiteVisitProof = "SITEVISIT"

const cleanScan = "clean"
const attachmentContentPointer = "/content"

// Attachment describes one attachment without disclosing its contents.
type Attachment struct {
	Version         int        `json:"version"`
	ReviewState     string     `json:"review_state"`
	RejectionReason string     `json:"rejection_reason,omitempty"`
	PaperReceivedAt *time.Time `json:"paper_received_at,omitempty"`
	Reference       string     `json:"reference"`
	Revision        int        `json:"revision"`
	MediaType       string     `json:"media_type"`
	IssuedOn        string     `json:"issued_on,omitempty"`
	ExpiresOn       string     `json:"expires_on,omitempty"`
	SHA256          string     `json:"sha256,omitempty"`
	Verified        bool       `json:"verified"`
}

type uploadRequest struct {
	Replaces  int    `json:"replaces,omitempty"`
	Reference string `json:"reference"`
	Revision  int    `json:"revision"`
	MediaType string `json:"media_type"`
	IssuedOn  string `json:"issued_on"`
	ExpiresOn string `json:"expires_on"`
	Content   []byte `json:"content"`
}

func (u uploadRequest) matchesSignature() bool {
	switch u.MediaType {
	case "application/pdf":
		return bytes.HasPrefix(u.Content, []byte("%PDF-"))
	case "image/png":
		return bytes.HasPrefix(u.Content, []byte("\x89PNG\r\n\x1a\n"))
	case "image/jpeg":
		return bytes.HasPrefix(u.Content, []byte{0xff, 0xd8, 0xff})
	default:
		return false
	}
}

func (e Attachment) current(r countrypack.EvidenceRules, now time.Time) bool {
	today := now.UTC().Truncate(24 * time.Hour)
	if e.ExpiresOn != "" {
		end, err := time.Parse(time.DateOnly, e.ExpiresOn)
		if err != nil || !today.Before(end) {
			return false
		}
	}
	if e.IssuedOn == "" {
		return true
	}
	start, err := time.Parse(time.DateOnly, e.IssuedOn)
	return err == nil && !start.After(today) && !start.Before(today.AddDate(0, 0, -r.MaxAgeDays)) && today.Before(start.AddDate(0, 0, r.ExpiryDays))
}

func (u uploadRequest) validate(d Draft, p *countrypack.Pack, now time.Time) (Attachment, error) {
	e := Attachment{Version: u.Replaces + 1, ReviewState: ReviewAttached, Reference: u.Reference, Revision: u.Revision, MediaType: u.MediaType, IssuedOn: u.IssuedOn, ExpiresOn: u.ExpiresOn}
	var issues issueList
	switch {
	case d.Revision != u.Revision:
		return e, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "application revision does not match")
	case u.Replaces < 0 || !u.canAttach(d, p):
		return e, domain.NewConflict(domain.ReasonEvidenceConflict, pointerEvidence, "evidence cannot be attached to this application")
	case !validEvidenceToken(u.Reference, p.Identity.EvidenceToken):
		issues.add("/reference", "invalid", "invalid attachment reference")
	case !slices.Contains(p.Evidence.Types, u.MediaType):
		issues.add("/media_type", "unsupported", "file type is not permitted")
	case len(u.Content) == 0:
		issues.add(attachmentContentPointer, "empty", "file is empty")
	case len(u.Content) > p.Evidence.MaxMB<<20:
		issues.add(attachmentContentPointer, "too_large", fmt.Sprintf("file exceeds the %d MB limit", p.Evidence.MaxMB))
	case !u.matchesSignature():
		issues.add(attachmentContentPointer, "signature", "file signature does not match its declared type")
	case !e.current(p.Evidence, now):
		issues.add("/issued_on", "invalid_date", "provide current evidence with valid dates")
	default:
		return e, nil
	}
	return e, &ValidationError{Issues: issues}
}

// SetEvidenceScanner supplies the local malware scanner before serving requests.
func (s *Service) SetEvidenceScanner(scan func(context.Context, []byte) (string, error)) {
	s.scan = scan
}

func missingProof(ref string) FieldIssue {
	return FieldIssue{Pointer: "/evidence/" + ref, Reason: "unverified_evidence", Detail: "Provide a current, clean copy of this attachment."}
}

func (s *Service) upload(ctx context.Context, actor auth.Principal, requestID, id string, u uploadRequest) (Attachment, error) {
	var e Attachment
	var outcome error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		d, refused, err := s.openRevisionTx(ctx, tx, actor, requestID, id)
		if err != nil {
			return err
		}
		if refused != nil {
			outcome = refused.cause
			return nil
		}
		e, outcome = u.validate(d, s.pack, s.clock.Now())
		if outcome == nil {
			outcome = s.screen(ctx, tx, d, &e, u.Content)
		}
		if errors.Is(outcome, domain.ErrUnavailable) {
			return outcome
		}
		if outcome != nil {
			return s.recordActionFailed(ctx, tx, actor, d.Office, requestID, id, refusalReason(outcome))
		}
		if err := addContributor(ctx, tx, id, string(actor.ID)); err != nil {
			return err
		}
		return s.audit.WriteHistory(ctx, tx, audit.HistoryRecord{
			Target: id, TargetRevision: d.Revision, Action: "evidence_uploaded",
			Actor: actor.ID, Office: d.Office, Outcome: draftSuccess, ChangedFields: []string{"evidence"},
			Purpose: purposePartyDraft, Channel: d.Source, CorrelationReference: requestID, BasisReference: s.pack.Edition,
			Metadata: map[string]any{"reference": e.Reference, "version": e.Version, "sha256": e.SHA256},
		})
	})
	if err != nil {
		return Attachment{}, domain.ErrUnavailable
	}
	return e, outcome
}

func (s *Service) screen(ctx context.Context, tx pgx.Tx, d Draft, e *Attachment, data []byte) error {
	status, err := s.scan(ctx, data)
	if err != nil {
		return domain.ErrUnavailable
	}
	var sealed []byte
	switch status {
	case cleanScan:
		e.SHA256 = fmt.Sprintf("%x", sha256.Sum256(data))
		e.Verified = true
		sealed, err = s.ownershipKey.Seal(append(e.binding(d.Reference), data...))
		if err != nil {
			return domain.ErrUnavailable
		}
	case "infected", "pending":
	// Only retain the missing slot. Never store unapproved bytes.
	default:
		return domain.ErrUnavailable
	}
	if e.Version > 1 && !e.Verified {
		return &ValidationError{Issues: []FieldIssue{missingProof(e.Reference)}}
	}
	if err := saveEvidence(ctx, tx, d.Reference, *e, status, sealed, s.pack.Edition); err != nil {
		return err
	}
	if !e.Verified {
		return &ValidationError{Issues: []FieldIssue{missingProof(e.Reference)}}
	}
	return nil
}

// Bind the protected bytes to their exact slot and dates to detect row swaps.
func (e Attachment) binding(id string) []byte {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s/%d/%s/%s/%s/%s", id, e.Revision, e.Reference, e.MediaType, e.IssuedOn, e.ExpiresOn)))
	if e.Version > 1 {
		sum = sha256.Sum256([]byte(fmt.Sprintf("%x/%d", sum, e.Version)))
	}
	return sum[:]
}

func saveEvidence(ctx context.Context, tx pgx.Tx, id string, e Attachment, status string, sealed []byte, edition string) error {
	if e.Version > 1 {
		tag, err := tx.Exec(ctx, `UPDATE application_evidence SET review_state='superseded'
 WHERE application=$1 AND revision=$2 AND reference=$3 AND version=$4 AND review_state<>'superseded'`, id, e.Revision, e.Reference, e.Version-1)
		if err != nil {
			return domain.ErrUnavailable
		}
		if tag.RowsAffected() != 1 {
			return domain.NewConflict(domain.ReasonEvidenceConflict, pointerEvidence, "evidence version changed")
		}
	}
	tag, err := tx.Exec(ctx, `INSERT INTO application_evidence
 (application,revision,reference,media_type,issued_on,expires_on,scan,digest,sealed_content,pack_version,version)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
 ON CONFLICT (application,revision,reference) WHERE review_state<>'superseded' DO UPDATE SET
 (media_type,issued_on,expires_on,scan,digest,sealed_content,pack_version)=
 (EXCLUDED.media_type,EXCLUDED.issued_on,EXCLUDED.expires_on,EXCLUDED.scan,EXCLUDED.digest,EXCLUDED.sealed_content,EXCLUDED.pack_version)
 WHERE application_evidence.scan <> 'clean'`, id, e.Revision, e.Reference, e.MediaType, e.IssuedOn, e.ExpiresOn, status, e.SHA256, sealed, edition, e.Version)
	if err != nil {
		return domain.ErrUnavailable
	}
	if tag.RowsAffected() == 0 {
		return domain.NewConflict(domain.ReasonEvidenceConflict, pointerEvidence, "evidence could not be stored")
	}
	return nil
}

// ReadEvidence authenticates and checks each attachment for this revision at use time.
func ReadEvidence(ctx context.Context, db store.DBTX, id string, revision int, key protected.Key, r countrypack.EvidenceRules, now time.Time) ([]Attachment, error) {
	rows, err := db.Query(ctx, `SELECT reference,media_type,issued_on,expires_on,scan,digest,sealed_content,version,review_state,rejection_reason,paper_received_at FROM application_evidence WHERE application=$1 AND revision=$2 AND review_state<>'superseded' ORDER BY reference`, id, revision)
	if err != nil {
		return nil, domain.ErrUnavailable
	}
	defer rows.Close()
	var result []Attachment
	for rows.Next() {
		e := Attachment{Revision: revision}
		var status string
		var sealed []byte
		if err := rows.Scan(&e.Reference, &e.MediaType, &e.IssuedOn, &e.ExpiresOn, &status, &e.SHA256, &sealed, &e.Version, &e.ReviewState, &e.RejectionReason, &e.PaperReceivedAt); err != nil {
			return nil, domain.ErrUnavailable
		}
		e.Verified = status == cleanScan && e.current(r, now) && e.content(key, id, sealed) != nil
		if !e.Verified {
			e.SHA256 = ""
		}
		result = append(result, e)
	}
	if err := rows.Err(); err != nil {
		return nil, domain.ErrUnavailable
	}
	return result, nil
}

func (e Attachment) content(key protected.Key, id string, sealed []byte) []byte {
	data, err := key.Open(sealed)
	prefix := e.binding(id)
	if err != nil || !bytes.HasPrefix(data, prefix) || fmt.Sprintf("%x", sha256.Sum256(data[len(prefix):])) != e.SHA256 {
		return nil
	}
	return data[len(prefix):]
}

func (s *Service) draftEvidence(ctx context.Context, tx pgx.Tx, d Draft) ([]Attachment, error) {
	return ReadEvidence(ctx, tx, d.Reference, d.Revision, s.ownershipKey, s.pack.Evidence, s.clock.Now())
}

func (u uploadRequest) canAttach(d Draft, p *countrypack.Pack) bool {
	if u.Reference == SiteVisitProof && (d.State == stateSubmitted || d.State == stateHeld) {
		return true
	}
	return d.State == string(StateDraft) || (d.State == stateCompleted && p.TaxEvidenceKind(u.Reference))
}
