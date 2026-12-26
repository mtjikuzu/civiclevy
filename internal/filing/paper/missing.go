package paper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

// DocumentStateMissing is the state of a paper document named absent from a
// received batch. The obligation stays filed on its original stamp date.
const DocumentStateMissing = "missing"

// DocumentStateDiscarded is the state of a missing paper document removed once
// another return version stands for the period.
const DocumentStateDiscarded = "discarded"

const (
	pointerMissingDocuments = "/missing_documents"
	pointerState            = "/state"

	noticeNumberQuery = `SELECT 'notice-' || lpad(nextval('filing.filing_notice_number_seq')::text, 6, '0')`
)

type missingBatchDocument struct {
	reference             string
	receipt               string
	registrationReference string
	returnType            string
	obligation            string
	stampDate             string
	office                string
	revision              int
	periodStart           string
	periodEnd             string
	taxpayerReference     string
	viewRevision          int
}

// validateBatchReceiptMissing reconciles the physical count with the named
// missing documents and returns the normalised document references.
func validateBatchReceiptMissing(view BatchView, count int,
	missingRefs []string,
) ([]string, error) {
	if count > view.SystemCount {
		return nil, countMismatchError(count, view.SystemCount)
	}
	missing, err := normaliseMissingDocuments(missingRefs)
	if err != nil {
		return nil, err
	}
	if count == view.SystemCount {
		if len(missing) > 0 {
			return nil, &ValidationError{Issues: []api.FieldError{{
				Pointer: pointerMissingDocuments, Reason: reasonMismatch,
				Detail: "missing_documents must be empty when the count equals the system count",
			}}}
		}
		return nil, nil
	}
	if len(missing) == 0 {
		return nil, countMismatchError(count, view.SystemCount)
	}
	shortfall := view.SystemCount - count
	if len(missing) != shortfall {
		return nil, &ValidationError{Issues: []api.FieldError{{
			Pointer: pointerMissingDocuments, Reason: reasonMismatch,
			Detail: fmt.Sprintf("name exactly %d missing documents to match the shortfall", shortfall),
		}}}
	}
	return missing, nil
}

func normaliseMissingDocuments(refs []string) ([]string, error) {
	seen := make(map[string]bool, len(refs))
	missing := make([]string, 0, len(refs))
	for index, ref := range refs {
		ref = strings.TrimSpace(ref)
		if ref == "" || seen[ref] {
			return nil, &ValidationError{Issues: []api.FieldError{{
				Pointer: fmt.Sprintf("%s/%d", pointerMissingDocuments, index),
				Reason:  reasonMismatch,
				Detail:  "missing document reference is blank or repeated",
			}}}
		}
		seen[ref] = true
		missing = append(missing, ref)
	}
	return missing, nil
}

func splitMissingDocuments(ctx context.Context, tx pgx.Tx, batchRef string,
	missing []string, now time.Time,
) error {
	records, err := lockMissingBatchDocuments(ctx, tx, batchRef, missing)
	if err != nil {
		return err
	}
	refs := make([]string, 0, len(missing))
	for index, ref := range missing {
		if _, found := records[ref]; !found {
			return &ValidationError{Issues: []api.FieldError{{
				Pointer: fmt.Sprintf("%s/%d", pointerMissingDocuments, index),
				Reason:  reasonMismatch,
				Detail:  "document is not batched in this paper batch",
			}}}
		}
		refs = append(refs, ref)
	}
	tag, err := tx.Exec(ctx,
		`UPDATE paper_document
		 SET state = $2, batch = '', revision = revision + 1
		 WHERE reference = ANY($3) AND batch = $1 AND state = $4`,
		batchRef, DocumentStateMissing, refs, documentStateBatched)
	if err != nil {
		return fmt.Errorf("mark paper documents missing from batch %s: %w", batchRef, err)
	}
	if tag.RowsAffected() != int64(len(refs)) {
		return domain.NewConflict(domain.ReasonInvalidState, pointerBatchState,
			"a paper document changed while the batch was being split")
	}
	for _, ref := range missing {
		if err := publishMissingReturnNotice(ctx, tx, records[ref], now); err != nil {
			return err
		}
	}
	return nil
}

func lockMissingBatchDocuments(ctx context.Context, tx pgx.Tx, batchRef string,
	missing []string,
) (map[string]missingBatchDocument, error) {
	rows, err := tx.Query(ctx,
		`SELECT d.reference, d.receipt, d.registration_reference, d.return_type,
		        d.obligation, d.stamp_date, d.office, d.revision,
		        o.period_start, o.period_end,
		        COALESCE(rv.taxpayer_reference, ''), COALESCE(rv.revision, 1)
		 FROM paper_document d
		 JOIN obligation o ON o.reference = d.obligation
		 LEFT JOIN registration_view rv
		   ON rv.registration_reference = d.registration_reference
		 WHERE d.batch = $1 AND d.state = $2 AND d.reference = ANY($3)
		 FOR UPDATE OF d`, batchRef, documentStateBatched, missing)
	if err != nil {
		return nil, fmt.Errorf("lock missing documents for batch %s: %w", batchRef, err)
	}
	defer rows.Close()
	records := make(map[string]missingBatchDocument, len(missing))
	for rows.Next() {
		var record missingBatchDocument
		if err := rows.Scan(&record.reference, &record.receipt,
			&record.registrationReference, &record.returnType, &record.obligation,
			&record.stampDate, &record.office, &record.revision,
			&record.periodStart, &record.periodEnd,
			&record.taxpayerReference, &record.viewRevision); err != nil {
			return nil, fmt.Errorf("scan missing document for batch %s: %w", batchRef, err)
		}
		records[record.reference] = record
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate missing documents for batch %s: %w", batchRef, err)
	}
	return records, nil
}

func publishMissingReturnNotice(ctx context.Context, tx pgx.Tx,
	doc missingBatchDocument, now time.Time,
) error {
	noticeNumber, err := nextMissingNoticeNumber(ctx, tx)
	if err != nil {
		return err
	}
	revision := doc.viewRevision
	if revision < 1 {
		revision = 1
	}
	var sequence int
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(MAX(sequence), 0) + 1 FROM outbox
		 WHERE subject = $1 AND revision = $2`,
		doc.registrationReference, revision).Scan(&sequence); err != nil {
		return fmt.Errorf("next outbox sequence for %s: %w", doc.registrationReference, err)
	}
	payload := filing.MissingReturnNoticePayload{
		NoticeNumber:          noticeNumber,
		TaxpayerReference:     doc.taxpayerReference,
		RegistrationReference: doc.registrationReference,
		Obligation:            doc.obligation,
		ReturnType:            doc.returnType,
		PeriodStart:           doc.periodStart,
		PeriodEnd:             doc.periodEnd,
		Document:              doc.reference,
		ReceiptReference:      doc.receipt,
		StampDate:             doc.stampDate,
		Office:                doc.office,
	}
	eventID := fmt.Sprintf("filing-missing-return-notice:%s:r%d",
		doc.reference, doc.revision+1)
	event, err := filing.NewEvent(eventID, filing.ActionFilingMissingReturnNotice,
		doc.registrationReference, revision, sequence, now.UTC(), payload)
	if err != nil {
		return fmt.Errorf("build missing return notice for %s: %w", doc.reference, err)
	}
	if _, err := filing.Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append missing return notice for %s: %w", doc.reference, err)
	}
	return nil
}

func nextMissingNoticeNumber(ctx context.Context, tx pgx.Tx) (string, error) {
	var number string
	if err := tx.QueryRow(ctx, noticeNumberQuery).Scan(&number); err != nil {
		return "", fmt.Errorf("next Filing notice number: %w", err)
	}
	return number, nil
}

type representedDocument struct {
	reference             string
	registrationReference string
	returnType            string
	obligation            string
	stampDate             string
	office                string
	captureMode           string
	state                 string
	revision              int
	periodStart           string
	periodEnd             string
	obligationState       string
	obligationRevision    int
	tin                   string
	taxpayerReference     string
	viewState             string
	viewRevision          int
}

func (s *Service) representMissingInTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, in ReceiptInput, now time.Time,
) (DocumentView, error) {
	doc, err := lockRepresentedDocument(ctx, tx, in.Document)
	if err != nil {
		return DocumentView{}, err
	}
	if err := validateRepresentIdentity(doc, in); err != nil {
		return DocumentView{}, err
	}
	if doc.state != DocumentStateMissing {
		return DocumentView{}, domain.NewConflict(domain.ReasonInvalidState,
			pointerState, "only a missing paper document can be presented again")
	}
	if doc.viewState != filing.ViewReady {
		return DocumentView{}, registrationViewNotReady()
	}
	if doc.obligationState != obligationStateFiled {
		return DocumentView{}, domain.NewConflict(domain.ReasonInvalidState,
			pointerObligation, "the obligation for this missing paper document is not filed")
	}
	if _, err := s.authorizeIntakeScope(ctx, tx, actor,
		doc.registrationReference, in.Office, in.StampDate); err != nil {
		return DocumentView{}, err
	}
	newRevision := doc.revision + 1
	issued, err := s.issueRepresentedReceipt(ctx, tx, actor, doc, in, now, newRevision)
	if err != nil {
		return DocumentView{}, err
	}
	attachments, err := json.Marshal(in.Attachments)
	if err != nil {
		return DocumentView{}, fmt.Errorf("encode represented attachments: %w", err)
	}
	if err := replaceRepresentedDocument(ctx, tx, representedDocumentUpdate{
		doc: doc, actor: actor, in: in, receipt: issued.receipt,
		incomplete: issued.incomplete, missing: issued.missing,
		attachments: attachments,
	}); err != nil {
		return DocumentView{}, err
	}
	if err := replaceCounterAttachments(ctx, tx, doc.reference, in.Attachments,
		actor, now); err != nil {
		return DocumentView{}, err
	}
	if err := refileRepresentedObligation(ctx, tx, doc, in.StampDate); err != nil {
		return DocumentView{}, err
	}
	notice := factReceiptNotice{
		document: doc.reference,
		eventID: fmt.Sprintf("filing-fact-of-filing-receipt:%s:r%d",
			doc.reference, newRevision),
	}
	if err := publishFactReceiptEvent(ctx, tx, issued.record, issued.receipt, in,
		now, notice); err != nil {
		return DocumentView{}, err
	}
	represented, err := loadPaperDocument(ctx, tx, doc.reference)
	if err != nil {
		return DocumentView{}, err
	}
	return represented.view, nil
}

type representedReceipt struct {
	record     paperObligation
	receipt    ReceiptView
	missing    []string
	incomplete bool
}

func (s *Service) issueRepresentedReceipt(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, doc representedDocument, in ReceiptInput, now time.Time,
	newRevision int,
) (representedReceipt, error) {
	channel, err := s.checkPaperChannel(doc.returnType, doc.periodStart)
	if err != nil {
		return representedReceipt{}, err
	}
	missing := missingChecklistCodes(channel.definition, in.Attachments)
	incomplete := len(missing) > 0
	record := paperObligation{
		obligation: filing.Obligation{
			Reference: doc.obligation, RegistrationReference: doc.registrationReference,
			ReturnType: doc.returnType, PeriodStart: doc.periodStart,
			PeriodEnd: doc.periodEnd,
		},
		taxpayerReference:     doc.taxpayerReference,
		registrationReference: doc.registrationReference,
		viewState:             doc.viewState,
		viewRevision:          doc.viewRevision,
	}
	digest, err := paperDocumentDigest(doc.reference, record, in, actor)
	if err != nil {
		return representedReceipt{}, err
	}
	issuanceKey := fmt.Sprintf("filing_receipt:%s:%d", doc.reference, newRevision)
	receipt, err := s.issueFactReceipt(ctx, tx, issuanceKey, record, in, digest, now)
	if err != nil {
		return representedReceipt{}, err
	}
	receipt.Incomplete = incomplete
	receipt.MissingAttachments = append([]string{}, missing...)
	return representedReceipt{record: record, receipt: receipt,
		missing: missing, incomplete: incomplete}, nil
}

func lockRepresentedDocument(ctx context.Context, tx pgx.Tx,
	ref string,
) (representedDocument, error) {
	var doc representedDocument
	err := tx.QueryRow(ctx,
		`SELECT d.reference, d.registration_reference, d.return_type, d.obligation,
		        d.stamp_date, d.office, d.capture_mode, d.state, d.revision,
		        o.period_start, o.period_end, o.state, o.revision,
		        COALESCE(rv.tin, ''), COALESCE(rv.taxpayer_reference, ''),
		        COALESCE(rv.view_state, ''), COALESCE(rv.revision, 1)
		 FROM paper_document d
		 JOIN obligation o ON o.reference = d.obligation
		 LEFT JOIN registration_view rv
		   ON rv.registration_reference = d.registration_reference
		 WHERE d.reference = $1
		 FOR UPDATE OF d, o`, ref).
		Scan(&doc.reference, &doc.registrationReference, &doc.returnType,
			&doc.obligation, &doc.stampDate, &doc.office, &doc.captureMode,
			&doc.state, &doc.revision, &doc.periodStart, &doc.periodEnd,
			&doc.obligationState, &doc.obligationRevision, &doc.tin,
			&doc.taxpayerReference, &doc.viewState, &doc.viewRevision)
	if errors.Is(err, pgx.ErrNoRows) {
		return representedDocument{}, domain.ErrNotFound
	}
	if err != nil {
		return representedDocument{}, fmt.Errorf("lock represented paper document %s: %w", ref, err)
	}
	return doc, nil
}

func validateRepresentIdentity(doc representedDocument, in ReceiptInput) error {
	var issues []api.FieldError
	if doc.tin != in.TIN {
		issues = append(issues, api.FieldError{
			Pointer: pointerTin, Reason: reasonMismatch,
			Detail: "TIN does not match the missing paper document",
		})
	}
	if doc.returnType != in.ReturnType {
		issues = append(issues, api.FieldError{
			Pointer: pointerReturnType, Reason: reasonMismatch,
			Detail: "return type does not match the missing paper document",
		})
	}
	if doc.periodStart != in.PeriodStart {
		issues = append(issues, api.FieldError{
			Pointer: pointerPeriodStart, Reason: reasonMismatch,
			Detail: "period does not match the missing paper document",
		})
	}
	if doc.office != in.Office {
		issues = append(issues, api.FieldError{
			Pointer: pointerOffice, Reason: reasonMismatch,
			Detail: "office does not match the missing paper document",
		})
	}
	if len(issues) > 0 {
		return &ValidationError{Issues: issues}
	}
	return nil
}

type representedDocumentUpdate struct {
	doc         representedDocument
	actor       auth.Principal
	in          ReceiptInput
	receipt     ReceiptView
	incomplete  bool
	missing     []string
	attachments []byte
}

func replaceRepresentedDocument(ctx context.Context, tx pgx.Tx,
	update representedDocumentUpdate,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE paper_document
		 SET receipt = $2, stamp_date = $3, state = $4,
		     incomplete = $5, missing_attachments = $6, received_by = $9,
		     attachments = $10::jsonb, revision = revision + 1
		 WHERE reference = $1 AND revision = $7 AND state = $8`,
		update.doc.reference, update.receipt.Reference, update.in.StampDate,
		DocumentStateReceived, update.incomplete, update.missing,
		update.doc.revision, DocumentStateMissing,
		update.actor.ID.String(), update.attachments)
	if err != nil {
		return fmt.Errorf("represent paper document %s: %w", update.doc.reference, err)
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonInvalidState, pointerState,
			"the paper document changed while it was being presented again")
	}
	return nil
}

func replaceCounterAttachments(ctx context.Context, tx pgx.Tx, documentRef string,
	attachments AttachmentList, actor auth.Principal, now time.Time,
) error {
	if _, err := tx.Exec(ctx,
		`DELETE FROM return_attachment WHERE paper_document = $1`, documentRef); err != nil {
		return fmt.Errorf("clear attachments for %s: %w", documentRef, err)
	}
	return insertReturnAttachments(ctx, tx, documentRef, attachments, actor, now)
}

func refileRepresentedObligation(ctx context.Context, tx pgx.Tx,
	doc representedDocument, stampDate string,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE obligation
		 SET first_filed_on = CASE WHEN first_filed_on = $2 THEN $3 ELSE first_filed_on END,
		     revision = revision + 1
		 WHERE reference = $1 AND state = $4 AND revision = $5`,
		doc.obligation, doc.stampDate, stampDate, obligationStateFiled,
		doc.obligationRevision)
	if err != nil {
		return fmt.Errorf("refile obligation %s for represented document: %w", doc.obligation, err)
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonInvalidState, pointerObligation,
			"the obligation changed while the paper return was being presented again")
	}
	return nil
}

// DiscardDocument discards a missing paper document when another return
// version stands for the period.
func (s *Service) DiscardDocument(ctx context.Context, actor auth.Principal,
	ref string,
) (DocumentView, error) {
	if err := s.requireAvailable(); err != nil {
		return DocumentView{}, err
	}
	if err := requireDispatchOfficer(actor); err != nil {
		return DocumentView{}, err
	}
	if err := requireOfficeAssigned(actor); err != nil {
		return DocumentView{}, err
	}
	var out DocumentView
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := s.discardDocumentInTx(ctx, tx, actor, ref)
		if err != nil {
			return err
		}
		out = view
		return nil
	})
	if err != nil {
		return DocumentView{}, err
	}
	return out, nil
}

type discardDocumentRecord struct {
	reference  string
	obligation string
	office     string
	segment    string
	state      string
	revision   int
	viewState  string
}

func (s *Service) discardDocumentInTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, ref string,
) (DocumentView, error) {
	doc, err := lockDiscardDocument(ctx, tx, ref)
	if err != nil {
		return DocumentView{}, err
	}
	if doc.viewState == filing.ViewBootstrapping {
		return DocumentView{}, registrationViewNotReady()
	}
	assignment := filing.Assignment{Office: doc.office, Segment: doc.segment}
	if !filing.StaffScopeAllows(actor, assignment, s.pack) {
		return DocumentView{}, domain.NewForbidden(domain.ReasonOfficeScope,
			pointerOffice, "caller office or segment scope does not cover this paper document")
	}
	if doc.state != DocumentStateMissing {
		return DocumentView{}, domain.NewConflict(domain.ReasonInvalidState,
			pointerState, "only a missing paper document can be discarded")
	}
	stands, err := standingVersionExists(ctx, tx, doc.obligation)
	if err != nil {
		return DocumentView{}, err
	}
	if !stands {
		return DocumentView{}, domain.NewConflict(
			domain.ReasonDiscardRequiresOtherVersion, pointerObligation,
			"a missing paper document can be discarded only when another return version stands for the period")
	}
	tag, err := tx.Exec(ctx,
		`UPDATE paper_document
		 SET state = $2, revision = revision + 1
		 WHERE reference = $1 AND revision = $3 AND state = $4`,
		ref, DocumentStateDiscarded, doc.revision, DocumentStateMissing)
	if err != nil {
		return DocumentView{}, fmt.Errorf("discard paper document %s: %w", ref, err)
	}
	if tag.RowsAffected() != 1 {
		return DocumentView{}, domain.NewConflict(domain.ReasonInvalidState, pointerState,
			"the paper document changed while it was being discarded")
	}
	discarded, err := loadPaperDocument(ctx, tx, ref)
	if err != nil {
		return DocumentView{}, err
	}
	return discarded.view, nil
}

func lockDiscardDocument(ctx context.Context, tx pgx.Tx,
	ref string,
) (discardDocumentRecord, error) {
	var doc discardDocumentRecord
	err := tx.QueryRow(ctx,
		`SELECT d.reference, d.obligation, d.office, d.state, d.revision,
		        COALESCE(rv.segment, ''), COALESCE(rv.view_state, '')
		 FROM paper_document d
		 LEFT JOIN registration_view rv
		   ON rv.registration_reference = d.registration_reference
		 WHERE d.reference = $1
		 FOR UPDATE OF d`, ref).
		Scan(&doc.reference, &doc.obligation, &doc.office, &doc.state,
			&doc.revision, &doc.segment, &doc.viewState)
	if errors.Is(err, pgx.ErrNoRows) {
		return discardDocumentRecord{}, domain.ErrNotFound
	}
	if err != nil {
		return discardDocumentRecord{}, fmt.Errorf("lock discarded paper document %s: %w", ref, err)
	}
	return doc, nil
}

func standingVersionExists(ctx context.Context, tx pgx.Tx, obligation string) (bool, error) {
	var stands bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (
		   SELECT 1 FROM tax_return tr
		   JOIN return_version rv
		     ON rv."return" = tr.reference AND rv.version_no = tr.standing_version
		   WHERE tr.obligation = $1 AND tr.standing_version > 0)`,
		obligation).Scan(&stands); err != nil {
		return false, fmt.Errorf("read standing version for obligation %s: %w", obligation, err)
	}
	return stands, nil
}
