package paper

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/filing/canon"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	obligationStateFiled = "filed"
	obligationCauseFiled = "filed"

	receiptCredentialPrefix = "cred-"
)

var paperReadRoles = []auth.Role{
	auth.Role(RoleCaptureOfficer), auth.Role(RoleIntakeOfficer),
	auth.RoleMaker, auth.RoleChecker, auth.RoleAuditor, auth.RoleSupervisor,
	auth.RoleCommissioner, auth.RoleService,
}

var paperPrintRoles = []auth.Role{
	auth.RoleAuditor, auth.Role(RoleCaptureOfficer), auth.Role(RoleCaptureSupervisor),
	auth.RoleChecker, auth.RoleCommissioner, auth.Role(RoleDispatchOfficer),
	auth.Role(RoleIntakeOfficer), auth.RoleMaker, auth.RoleService, auth.RoleSupervisor,
}

// Service records paper counter receipts in Filing's own schema.
type Service struct {
	store       *store.Store
	pack        *countrypack.Pack
	clock       clock.Clock
	signer      filing.ReceiptSigner
	officers    []auth.Principal
	reviewAudit CaptureReviewAudit
}

// ServiceOption configures a Service.
type ServiceOption func(*Service)

// WithReceiptSigner supplies the shared signer for fact-of-filing receipts.
func WithReceiptSigner(signer filing.ReceiptSigner) ServiceOption {
	return func(s *Service) { s.signer = signer }
}

// WithCaptureOfficers supplies the capture officers eligible for automatic
// paper batch allocation. Officers are matched to a batch by active office.
func WithCaptureOfficers(officers []auth.Principal) ServiceOption {
	copied := append([]auth.Principal(nil), officers...)
	return func(s *Service) { s.officers = copied }
}

// NewService builds the counter receipt service over a Filing store.
func NewService(st *store.Store, pack *countrypack.Pack, c clock.Clock,
	opts ...ServiceOption,
) *Service {
	if c == nil {
		c = clock.RealClock{}
	}
	s := &Service{store: st, pack: pack, clock: c}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func (s *Service) requireAvailable() error {
	if s == nil || s.store == nil || s.pack == nil {
		return errors.New("filing paper service unavailable")
	}
	return nil
}

type paperObligation struct {
	obligation            filing.Obligation
	taxpayerReference     string
	registrationReference string
	viewState             string
	viewRevision          int
}

type paperChannel struct {
	captureMode string
	definition  countrypack.ReturnDefinition
}

// CreateReceipt records a paper return at the counter in one transaction: the
// document is received, the obligation becomes filed on the stamp date and a
// fact-of-filing receipt is issued once.
func (s *Service) CreateReceipt(ctx context.Context, actor auth.Principal,
	in ReceiptInput,
) (DocumentView, error) {
	if err := s.requireAvailable(); err != nil {
		return DocumentView{}, err
	}
	if err := requireIntakeOfficer(actor); err != nil {
		return DocumentView{}, err
	}
	now := s.clock.Now().UTC()
	today, err := s.pack.LocalDay(now)
	if err != nil {
		return DocumentView{}, fmt.Errorf("paper receipt local day: %w", err)
	}
	in, issues := validateReceiptInput(in, s.pack, today)
	if len(issues) > 0 {
		return DocumentView{}, &ValidationError{Issues: issues}
	}
	if err := requireOfficeAssigned(actor); err != nil {
		return DocumentView{}, err
	}
	var out DocumentView
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var view DocumentView
		var err error
		if in.Document != "" {
			view, err = s.representMissingInTx(ctx, tx, actor, in, now)
		} else {
			view, err = s.createReceiptInTx(ctx, tx, actor, in, now)
		}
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

func requireIntakeOfficer(actor auth.Principal) error {
	if actor.ID == "" || !actor.HasRole(auth.Role(RoleIntakeOfficer)) {
		return domain.NewForbidden(domain.ReasonRoleMissing, pointerRoles,
			"caller lacks the intake_officer role")
	}
	return nil
}

func requireOfficeAssigned(actor auth.Principal) error {
	if actor.Office == "" || !actor.OfficeScoped(actor.Office) {
		return domain.NewForbidden(domain.ReasonOfficeScope, pointerOffice,
			"caller has no assigned active office in scope")
	}
	return nil
}

func (s *Service) createReceiptInTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, in ReceiptInput, now time.Time,
) (DocumentView, error) {
	record, err := lockPaperObligation(ctx, tx, in.TIN, in.ReturnType, in.PeriodStart)
	if err != nil {
		return DocumentView{}, err
	}
	if record.viewState != filing.ViewReady {
		return DocumentView{}, registrationViewNotReady()
	}
	segment, err := s.authorizeIntakeScope(ctx, tx, actor, record.registrationReference,
		in.Office, in.StampDate)
	if err != nil {
		return DocumentView{}, err
	}
	if err := checkPaperObligation(record.obligation); err != nil {
		return DocumentView{}, err
	}
	channel, err := s.checkPaperChannel(record.obligation.ReturnType,
		record.obligation.PeriodStart)
	if err != nil {
		return DocumentView{}, err
	}
	return s.recordPaperReceipt(ctx, tx, paperReceiptRecord{
		actor: actor, record: record, in: in, channel: channel,
		requiresWaiver: s.pack.RequiresElectronicFiling(segment), now: now,
	})
}

func (s *Service) authorizeIntakeScope(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, registration, office, stampDate string,
) (string, error) {
	segment, err := filing.RegistrationSegmentOn(ctx, tx, registration, stampDate)
	if err != nil {
		return "", fmt.Errorf("resolve segment for paper receipt: %w", err)
	}
	assignment := filing.Assignment{Office: office, Segment: segment}
	if !filing.StaffScopeAllows(actor, assignment, s.pack) {
		return "", domain.NewForbidden(domain.ReasonOfficeScope, pointerOffice,
			"caller office or segment scope does not cover this counter receipt")
	}
	return segment, nil
}

func checkPaperObligation(o filing.Obligation) error {
	switch o.State {
	case obligationStateFiled:
		return returnAlreadyFiled()
	case filing.ObligationScheduled:
		return obligationNotOpen()
	case filing.ObligationCancelled:
		return domain.NewConflict(domain.ReasonObligationCancelled, pointerObligation,
			"the obligation has been cancelled")
	case filing.ObligationWaived:
		return domain.NewConflict(domain.ReasonObligationWaived, pointerObligation,
			"the obligation has been waived")
	case filing.ObligationOpen, filing.ObligationOverdue, filing.ObligationEscalated:
		if o.FiledReturn != "" {
			return returnAlreadyFiled()
		}
		return nil
	default:
		return domain.NewConflict(domain.ReasonInvalidState, pointerObligation,
			"the obligation cannot be filed from its current state")
	}
}

func returnAlreadyFiled() error {
	return domain.NewConflict(domain.ReasonReturnAlreadyFiled, pointerObligation,
		"the period is already filed; amend the standing return instead")
}

func obligationNotOpen() error {
	return domain.NewConflict(domain.ReasonObligationNotOpen, pointerObligation,
		"the filing window for this obligation has not opened")
}

func (s *Service) checkPaperChannel(returnType, periodStart string,
) (paperChannel, error) {
	rt, ok := s.pack.ReturnType(returnType)
	if !ok || rt.CaptureMode == "" {
		return paperChannel{},
			fmt.Errorf("return type %s has no counter capture mode", returnType)
	}
	definition, ok := s.pack.ReturnDefinition(returnType, periodStart)
	if !ok {
		return paperChannel{},
			fmt.Errorf("return type %s has no definition for %s", returnType, periodStart)
	}
	if !slices.Contains(definition.Channels, countrypack.ReturnChannelCounter) {
		return paperChannel{},
			domain.NewConflict(domain.ReasonChannelNotAllowed, pointerChannel,
				"the return form does not accept the counter channel")
	}
	return paperChannel{captureMode: rt.CaptureMode, definition: definition}, nil
}

type paperReceiptRecord struct {
	actor          auth.Principal
	record         paperObligation
	in             ReceiptInput
	channel        paperChannel
	requiresWaiver bool
	now            time.Time
}

func (s *Service) recordPaperReceipt(ctx context.Context, tx pgx.Tx,
	run paperReceiptRecord,
) (DocumentView, error) {
	actor, record, in := run.actor, run.record, run.in
	channel, requiresWaiver, now := run.channel, run.requiresWaiver, run.now
	documentRef := documentReferencePrefix + strings.ToLower(rand.Text())
	if requiresWaiver {
		consumed, err := filing.ConsumeElectronicFilingWaiver(ctx, tx,
			record.obligation.Reference, record.obligation.ReturnType,
			record.obligation.PeriodStart, documentRef, now)
		if err != nil {
			return DocumentView{}, err
		}
		if !consumed {
			return DocumentView{}, domain.NewConflict(domain.ReasonElectronicFilingRequired,
				pointerChannel, "this taxpayer segment must file electronically")
		}
	}
	digest, err := paperDocumentDigest(documentRef, record, in, actor)
	if err != nil {
		return DocumentView{}, err
	}
	missing := missingChecklistCodes(channel.definition, in.Attachments)
	incomplete := len(missing) > 0
	issuanceKey := fmt.Sprintf("filing_receipt:%s:1", documentRef)
	receipt, err := s.issueFactReceipt(ctx, tx, issuanceKey, record, in, digest, now)
	if err != nil {
		return DocumentView{}, err
	}
	state := documentStateForCaptureMode(channel.captureMode)
	receipt.Incomplete = incomplete
	receipt.MissingAttachments = append([]string{}, missing...)
	if err := insertPaperDocument(ctx, tx, paperDocumentInsert{
		reference: documentRef, receipt: receipt.Reference, record: record,
		input: in, captureMode: channel.captureMode, state: state, actor: actor,
		incomplete: incomplete, missingAttachments: missing,
	}); err != nil {
		return DocumentView{}, err
	}
	if err := insertReturnAttachments(ctx, tx, documentRef, in.Attachments, actor, now); err != nil {
		return DocumentView{}, err
	}
	if err := filePaperObligation(ctx, tx, record, documentRef, actor, now, in.StampDate); err != nil {
		return DocumentView{}, err
	}
	if err := publishFactReceipt(ctx, tx, record, documentRef, receipt, in, now); err != nil {
		return DocumentView{}, err
	}
	view := buildDocumentView(documentRef, receipt, record, in, channel.captureMode, actor)
	view.State = state
	return view, nil
}

// documentStateForCaptureMode moves a front-capture document straight to
// in_capture, opening the intake officer's capture attempt at once. Single,
// double and barcode documents start received and wait for batch assembly or a
// decoded barcode payload.
func documentStateForCaptureMode(captureMode string) string {
	if captureMode == countrypack.CaptureModeFront {
		return DocumentStateInCapture
	}
	return DocumentStateReceived
}

func missingChecklistCodes(definition countrypack.ReturnDefinition,
	attachments AttachmentList,
) []string {
	present := make(map[string]bool, len(attachments))
	for _, item := range attachments {
		present[item.Code] = true
	}
	missing := make([]string, 0)
	for _, code := range definition.Attachments {
		if !present[code] {
			missing = append(missing, code)
		}
	}
	return missing
}

func paperDocumentDigest(documentRef string, record paperObligation,
	in ReceiptInput, actor auth.Principal,
) (string, error) {
	digest, err := canon.Digest(map[string]any{
		"document":               documentRef,
		"obligation":             record.obligation.Reference,
		"registration_reference": record.registrationReference,
		"taxpayer_reference":     record.taxpayerReference,
		"return_type":            in.ReturnType,
		"period_start":           record.obligation.PeriodStart,
		"period_end":             record.obligation.PeriodEnd,
		"stamp_date":             in.StampDate,
		"office":                 in.Office,
		"received_by":            actor.ID.String(),
	})
	if err != nil {
		return "", fmt.Errorf("digest paper document %s: %w", documentRef, err)
	}
	return digest, nil
}

func (s *Service) issueFactReceipt(ctx context.Context, tx pgx.Tx, issuanceKey string,
	record paperObligation, in ReceiptInput, digest string, now time.Time,
) (ReceiptView, error) {
	if s.signer == nil {
		return ReceiptView{}, errors.New("fact-of-filing receipt signer unavailable")
	}
	signed, err := s.signer.SignReceipt(filing.ReceiptSigningInput{
		FiledAt:     now.UTC(),
		IssuanceKey: issuanceKey,
		Kind:        filing.ReceiptKindFactOfFiling,
		Taxpayer:    record.taxpayerReference,
		ReturnType:  in.ReturnType,
		PeriodStart: record.obligation.PeriodStart,
		PeriodEnd:   record.obligation.PeriodEnd,
		Version:     1,
		Digest:      digest,
		FiledOn:     in.StampDate,
	})
	if err != nil {
		return ReceiptView{}, fmt.Errorf("sign fact-of-filing receipt for %s: %w", issuanceKey, err)
	}
	if signed.Serial == "" || signed.Credential == "" {
		return ReceiptView{}, fmt.Errorf("sign fact-of-filing receipt for %s: empty signature", issuanceKey)
	}
	credentialReference := receiptCredentialPrefix + signed.Serial
	var reference string
	var issuedAt time.Time
	var printCount int
	var revoked *time.Time
	err = tx.QueryRow(ctx,
		`INSERT INTO filing_receipt
		 (kind, serial, digest, issued_at, credential_reference, credential)
		 VALUES ($1, $2, $3, $4, $5, $6)
		 RETURNING reference, issued_at, print_count, revoked_at`,
		filing.ReceiptKindFactOfFiling, signed.Serial, digest, now.UTC(),
		credentialReference, signed.Credential).
		Scan(&reference, &issuedAt, &printCount, &revoked)
	if err != nil {
		return ReceiptView{}, fmt.Errorf("insert fact-of-filing receipt for %s: %w", issuanceKey, err)
	}
	view := ReceiptView{
		Reference: reference, Kind: filing.ReceiptKindFactOfFiling,
		Serial: signed.Serial, Digest: digest, FiledAt: now.UTC(),
		FiledOn: in.StampDate, IssuedAt: issuedAt.UTC(),
		CredentialReference: credentialReference, Credential: signed.Credential,
		PrintCount: printCount,
	}
	if revoked != nil {
		utc := revoked.UTC()
		view.RevokedAt = &utc
	}
	return view, nil
}

type paperDocumentInsert struct {
	reference          string
	receipt            string
	record             paperObligation
	input              ReceiptInput
	captureMode        string
	state              string
	actor              auth.Principal
	incomplete         bool
	missingAttachments []string
}

func insertPaperDocument(ctx context.Context, tx pgx.Tx, insert paperDocumentInsert) error {
	missing := insert.missingAttachments
	if missing == nil {
		missing = []string{}
	}
	_, err := tx.Exec(ctx,
		`INSERT INTO paper_document
		 (reference, receipt, registration_reference, return_type, obligation,
		  stamp_date, office, capture_mode, state, batch, barcode_token,
		  received_by, resulting_return, resulting_version, revision,
		  incomplete, missing_attachments)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, '', '', $10, '', 0, 1, $11, $12)`,
		insert.reference, insert.receipt, insert.record.registrationReference,
		insert.input.ReturnType, insert.record.obligation.Reference,
		insert.input.StampDate, insert.input.Office, insert.captureMode,
		insert.state, insert.actor.ID.String(), insert.incomplete, missing)
	if err != nil {
		return fmt.Errorf("insert paper document %s: %w", insert.reference, err)
	}
	return nil
}

func insertReturnAttachments(ctx context.Context, tx pgx.Tx, documentRef string,
	attachments AttachmentList, actor auth.Principal, now time.Time,
) error {
	for _, item := range attachments {
		_, err := tx.Exec(ctx,
			`INSERT INTO return_attachment
			 (paper_document, checklist_code, evidence_reference, digest,
			  recorded_by, recorded_at)
			 VALUES ($1, $2, $3, $4, $5, $6)`,
			documentRef, item.Code, item.EvidenceReference, item.Digest,
			actor.ID.String(), now.UTC())
		if err != nil {
			return fmt.Errorf("insert attachment %s for %s: %w", item.Code, documentRef, err)
		}
	}
	return nil
}

func filePaperObligation(ctx context.Context, tx pgx.Tx, record paperObligation,
	documentRef string, actor auth.Principal, now time.Time, stampDate string,
) error {
	o := record.obligation
	tag, err := tx.Exec(ctx,
		`UPDATE obligation
		 SET state = $2,
		     first_filed_on = CASE WHEN first_filed_on = '' THEN $3 ELSE first_filed_on END,
		     revision = revision + 1
		 WHERE reference = $1 AND state = $4 AND revision = $5`,
		o.Reference, obligationStateFiled, stampDate, o.State, o.Revision)
	if err != nil {
		return fmt.Errorf("file obligation %s from paper receipt: %w", o.Reference, err)
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonInvalidState, pointerObligation,
			"the obligation changed while the paper return was being recorded")
	}
	sequence, err := nextHistorySequence(ctx, tx, o.Reference)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx,
		`INSERT INTO obligation_history
		 (obligation, sequence, from_state, to_state, cause, source_event, actor, recorded_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		o.Reference, sequence, o.State, obligationStateFiled, obligationCauseFiled,
		documentRef, actor.ID.String(), now.UTC())
	if err != nil {
		return fmt.Errorf("append obligation history for %s: %w", o.Reference, err)
	}
	return nil
}

func nextHistorySequence(ctx context.Context, tx pgx.Tx, obligation string) (int, error) {
	var sequence int
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(MAX(sequence), 0) + 1 FROM obligation_history WHERE obligation = $1`,
		obligation).Scan(&sequence); err != nil {
		return 0, fmt.Errorf("next obligation history sequence for %s: %w", obligation, err)
	}
	return sequence, nil
}

type factReceiptNotice struct {
	document string
	eventID  string
}

func publishFactReceipt(ctx context.Context, tx pgx.Tx, record paperObligation,
	documentRef string, receipt ReceiptView, in ReceiptInput, now time.Time,
) error {
	return publishFactReceiptEvent(ctx, tx, record, receipt, in, now, factReceiptNotice{
		document: documentRef,
		eventID:  "filing-fact-of-filing-receipt:" + documentRef,
	})
}

func publishFactReceiptEvent(ctx context.Context, tx pgx.Tx, record paperObligation,
	receipt ReceiptView, in ReceiptInput, now time.Time, notice factReceiptNotice,
) error {
	revision := record.viewRevision
	if revision < 1 {
		revision = 1
	}
	var sequence int
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(MAX(sequence), 0) + 1 FROM outbox
		 WHERE subject = $1 AND revision = $2`,
		record.registrationReference, revision).Scan(&sequence); err != nil {
		return fmt.Errorf("next outbox sequence for %s: %w", record.registrationReference, err)
	}
	payload := filing.FactOfFilingReceiptPayload{
		Document:              notice.document,
		Receipt:               receipt.Reference,
		Obligation:            record.obligation.Reference,
		RegistrationReference: record.registrationReference,
		TaxpayerReference:     record.taxpayerReference,
		ReturnType:            in.ReturnType,
		PeriodStart:           record.obligation.PeriodStart,
		PeriodEnd:             record.obligation.PeriodEnd,
		StampDate:             in.StampDate,
		Office:                in.Office,
		Serial:                receipt.Serial,
		Digest:                receipt.Digest,
		IssuedAt:              receipt.IssuedAt.UTC(),
		Incomplete:            receipt.Incomplete,
		MissingAttachments:    append([]string{}, receipt.MissingAttachments...),
	}
	event, err := filing.NewEvent(
		notice.eventID,
		filing.ActionFilingFactOfFilingReceipt,
		record.registrationReference, revision, sequence, now.UTC(), payload)
	if err != nil {
		return fmt.Errorf("build fact-of-filing receipt event for %s: %w", notice.document, err)
	}
	if _, err := filing.Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append fact-of-filing receipt event for %s: %w", notice.document, err)
	}
	return nil
}

func buildDocumentView(documentRef string, receipt ReceiptView, record paperObligation,
	in ReceiptInput, captureMode string, actor auth.Principal,
) DocumentView {
	attachments := make([]AttachmentView, 0, len(in.Attachments))
	for _, item := range in.Attachments {
		attachments = append(attachments, AttachmentView{
			Code: item.Code, EvidenceReference: item.EvidenceReference,
			Digest: item.Digest, RecordedBy: actor.ID.String(),
		})
	}
	return DocumentView{
		Reference:             documentRef,
		Receipt:               receipt,
		RegistrationReference: record.registrationReference,
		ReturnType:            in.ReturnType,
		Obligation:            record.obligation.Reference,
		StampDate:             in.StampDate,
		Office:                in.Office,
		CaptureMode:           captureMode,
		State:                 DocumentStateReceived,
		ReceivedBy:            actor.ID.String(),
		Revision:              1,
		Incomplete:            receipt.Incomplete,
		MissingAttachments:    append([]string{}, receipt.MissingAttachments...),
		Attachments:           attachments,
	}
}

func lockPaperObligation(ctx context.Context, tx pgx.Tx, tin, returnType, periodStart string,
) (paperObligation, error) {
	var record paperObligation
	o := &record.obligation
	err := tx.QueryRow(ctx,
		`SELECT o.reference, o.registration_reference, o.return_type, o.period_start,
		        o.period_end, o.opens_on, o.statutory_due_date, o.effective_due_date,
		        o.extended_due_date, o.state, o.cancel_reason, o.final_period,
		        o.original_period_end, o.filed_return, o.first_filed_on, o.escalated_on,
		        o.review_flag, o.revision, rv.taxpayer_reference, COALESCE(rv.view_state, ''),
		        COALESCE(rv.revision, 1)
		 FROM obligation o
		 JOIN registration_view rv ON rv.registration_reference = o.registration_reference
		 WHERE rv.tin = $1 AND o.return_type = $2 AND o.period_start = $3
		 ORDER BY rv.registration_reference
		 LIMIT 1
		 FOR UPDATE OF o`, tin, returnType, periodStart).
		Scan(&o.Reference, &o.RegistrationReference, &o.ReturnType, &o.PeriodStart,
			&o.PeriodEnd, &o.OpensOn, &o.StatutoryDueDate, &o.EffectiveDueDate,
			&o.ExtendedDueDate, &o.State, &o.CancelReason, &o.FinalPeriod,
			&o.OriginalPeriodEnd, &o.FiledReturn, &o.FirstFiledOn, &o.EscalatedOn,
			&o.ReviewFlag, &o.Revision, &record.taxpayerReference, &record.viewState,
			&record.viewRevision)
	if errors.Is(err, pgx.ErrNoRows) {
		return paperObligation{}, domain.ErrNotFound
	}
	if err != nil {
		return paperObligation{}, fmt.Errorf("lock obligation for paper receipt: %w", err)
	}
	record.registrationReference = o.RegistrationReference
	return record, nil
}

// PrintReceipt records one print of a fact-of-filing receipt and returns the
// document of that print. The first print is the original; later prints are
// copies numbered from 2. The receipt, document and obligation rows are never
// mutated and the receipt digest stays the same.
func (s *Service) PrintReceipt(ctx context.Context, actor auth.Principal,
	receiptRef string,
) (PrintView, error) {
	if err := s.requireAvailable(); err != nil {
		return PrintView{}, err
	}
	if err := requirePaperPrinter(actor); err != nil {
		return PrintView{}, err
	}
	now := s.clock.Now().UTC()
	var out PrintView
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := s.printReceiptInTx(ctx, tx, actor, receiptRef, now)
		if err != nil {
			return err
		}
		out = view
		return nil
	})
	if err != nil {
		return PrintView{}, err
	}
	return out, nil
}

func (s *Service) printReceiptInTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, receiptRef string, now time.Time,
) (PrintView, error) {
	if err := lockPrintSubject(ctx, tx, receiptRef); err != nil {
		return PrintView{}, err
	}
	record, err := loadPaperDocumentBy(ctx, tx, receiptRef, true)
	if err != nil {
		return PrintView{}, err
	}
	if err := s.authorizePrint(actor, record); err != nil {
		return PrintView{}, err
	}
	next, err := nextPrintNumber(ctx, tx, receiptRef)
	if err != nil {
		return PrintView{}, err
	}
	if err := recordPrintEvent(ctx, tx, receiptRef, next, actor, now); err != nil {
		return PrintView{}, err
	}
	updated, err := loadPaperDocumentBy(ctx, tx, receiptRef, true)
	if err != nil {
		return PrintView{}, err
	}
	return buildPrintView(updated.view, next, actor, now), nil
}

func lockPrintSubject(ctx context.Context, tx pgx.Tx, receiptRef string) error {
	if _, err := tx.Exec(ctx,
		`SELECT pg_advisory_xact_lock(hashtext($1), hashtext($2))`,
		"filing_receipt_print", receiptRef); err != nil {
		return fmt.Errorf("lock fact-of-filing receipt %s: %w", receiptRef, err)
	}
	var locked string
	err := tx.QueryRow(ctx,
		`SELECT r.reference
		 FROM filing_receipt r
		 JOIN paper_document d ON d.receipt = r.reference
		 WHERE r.reference = $1`, receiptRef).Scan(&locked)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("read fact-of-filing receipt %s: %w", receiptRef, err)
	}
	return nil
}

func (s *Service) authorizePrint(actor auth.Principal, record paperDocumentRecord) error {
	if record.viewState == filing.ViewBootstrapping {
		return registrationViewNotReady()
	}
	assignment := filing.Assignment{Office: record.view.Office, Segment: record.viewSegment}
	if !filing.StaffScopeAllows(actor, assignment, s.pack) {
		return domain.NewForbidden(domain.ReasonOfficeScope, pointerOffice,
			"caller office or segment scope does not cover this paper document")
	}
	return nil
}

func nextPrintNumber(ctx context.Context, tx pgx.Tx, receiptRef string) (int, error) {
	var next int
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(MAX(print_no), 0) + 1 FROM print_event WHERE subject = $1`,
		receiptRef).Scan(&next); err != nil {
		return 0, fmt.Errorf("next print number for %s: %w", receiptRef, err)
	}
	return next, nil
}

func recordPrintEvent(ctx context.Context, tx pgx.Tx, receiptRef string, next int,
	actor auth.Principal, now time.Time,
) error {
	if _, err := tx.Exec(ctx,
		`INSERT INTO print_event (subject, print_no, printed_by, printed_at)
		 VALUES ($1, $2, $3, $4)`,
		receiptRef, next, actor.ID.String(), now); err != nil {
		return fmt.Errorf("record print for %s: %w", receiptRef, err)
	}
	return nil
}

func buildPrintView(document DocumentView, next int, actor auth.Principal,
	now time.Time,
) PrintView {
	copyNumber := 0
	if next > 1 {
		copyNumber = next
	}
	return PrintView{
		DocumentView: document,
		PrintNumber:  next,
		Copy:         next > 1,
		CopyNumber:   copyNumber,
		PrintedBy:    actor.ID.String(),
		PrintedAt:    now,
	}
}

func requirePaperPrinter(actor auth.Principal) error {
	return requirePaperStaff(actor, "print a fact-of-filing receipt")
}

func requirePaperStaff(actor auth.Principal, action string) error {
	if actor.ID == "" || !actor.HasAnyRole(paperPrintRoles...) {
		return domain.NewForbidden(domain.ReasonRoleMissing, pointerRoles,
			"caller lacks a role that may "+action)
	}
	return nil
}

// GetDocument returns one counter document with its fact-of-filing receipt.
func (s *Service) GetDocument(ctx context.Context, actor auth.Principal,
	ref string,
) (DocumentView, error) {
	if err := s.requireAvailable(); err != nil {
		return DocumentView{}, err
	}
	if err := requirePaperReader(actor); err != nil {
		return DocumentView{}, err
	}
	record, err := loadPaperDocument(ctx, s.store, ref)
	if err != nil {
		return DocumentView{}, err
	}
	if record.viewState == filing.ViewBootstrapping {
		return DocumentView{}, registrationViewNotReady()
	}
	assignment := filing.Assignment{Office: record.view.Office, Segment: record.viewSegment}
	if !filing.StaffScopeAllows(actor, assignment, s.pack) {
		return DocumentView{}, domain.NewForbidden(domain.ReasonOfficeScope, pointerOffice,
			"caller office or segment scope does not cover this paper document")
	}
	workspace, err := s.captureWorkspace(ctx, actor, record)
	if err != nil {
		return DocumentView{}, err
	}
	record.view.Capture = workspace
	return record.view, nil
}

func requirePaperReader(actor auth.Principal) error {
	if actor.ID == "" || !actor.HasAnyRole(paperReadRoles...) {
		return domain.NewForbidden(domain.ReasonRoleMissing, pointerRoles,
			"caller lacks a role that may read paper documents")
	}
	return nil
}

type paperDocumentRecord struct {
	view        DocumentView
	viewSegment string
	viewState   string
}

type paperDocumentQueryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func loadPaperDocument(ctx context.Context, q paperDocumentQueryer, ref string,
) (paperDocumentRecord, error) {
	return loadPaperDocumentBy(ctx, q, ref, false)
}

func loadPaperDocumentBy(ctx context.Context, q paperDocumentQueryer, ref string,
	byReceipt bool,
) (paperDocumentRecord, error) {
	var record paperDocumentRecord
	v := &record.view
	r := &v.Receipt
	var revoked *time.Time
	var missing []string
	err := q.QueryRow(ctx,
		`SELECT d.reference, d.registration_reference, d.return_type, d.obligation,
		        d.stamp_date, d.office, d.capture_mode, d.state, d.batch, d.barcode_token,
		        d.received_by, d.resulting_return, d.resulting_version, d.revision,
		        d.incomplete, d.missing_attachments,
		        r.reference, r.kind, r.serial, r.digest, r.issued_at,
		        r.credential_reference, r.credential,
		        (SELECT count(*)::integer FROM print_event pe
		          WHERE pe.subject = r.reference), r.revoked_at,
		        COALESCE(rv.segment, ''), COALESCE(rv.view_state, '')
		 FROM paper_document d
		 JOIN filing_receipt r ON r.reference = d.receipt
		 LEFT JOIN registration_view rv
		   ON rv.registration_reference = d.registration_reference
		 WHERE CASE WHEN $2::boolean THEN d.receipt ELSE d.reference END = $1`,
		ref, byReceipt).
		Scan(&v.Reference, &v.RegistrationReference, &v.ReturnType, &v.Obligation,
			&v.StampDate, &v.Office, &v.CaptureMode, &v.State, &v.Batch,
			&v.BarcodeToken, &v.ReceivedBy, &v.ResultingReturn, &v.ResultingVersion,
			&v.Revision, &v.Incomplete, &missing,
			&r.Reference, &r.Kind, &r.Serial, &r.Digest, &r.IssuedAt,
			&r.CredentialReference, &r.Credential, &r.PrintCount, &revoked,
			&record.viewSegment, &record.viewState)
	if errors.Is(err, pgx.ErrNoRows) {
		return paperDocumentRecord{}, domain.ErrNotFound
	}
	if err != nil {
		return paperDocumentRecord{}, fmt.Errorf("load paper document %s: %w", ref, err)
	}
	if missing == nil {
		missing = []string{}
	}
	v.MissingAttachments = append([]string{}, missing...)
	r.FiledAt = r.IssuedAt.UTC()
	r.FiledOn = v.StampDate
	r.IssuedAt = r.IssuedAt.UTC()
	r.Incomplete = v.Incomplete
	r.MissingAttachments = append([]string{}, missing...)
	if revoked != nil {
		utc := revoked.UTC()
		r.RevokedAt = &utc
	}
	attachments, err := loadPaperAttachments(ctx, q, v.Reference)
	if err != nil {
		return paperDocumentRecord{}, err
	}
	v.Attachments = attachments
	return record, nil
}

func loadPaperAttachments(ctx context.Context, q paperDocumentQueryer, ref string,
) ([]AttachmentView, error) {
	rows, err := q.Query(ctx,
		`SELECT checklist_code, evidence_reference, digest, recorded_by
		 FROM return_attachment WHERE paper_document = $1
		 ORDER BY checklist_code`, ref)
	if err != nil {
		return nil, fmt.Errorf("load paper attachments %s: %w", ref, err)
	}
	defer rows.Close()
	attachments := make([]AttachmentView, 0)
	for rows.Next() {
		var item AttachmentView
		if err := rows.Scan(&item.Code, &item.EvidenceReference, &item.Digest,
			&item.RecordedBy); err != nil {
			return nil, fmt.Errorf("scan paper attachment %s: %w", ref, err)
		}
		attachments = append(attachments, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read paper attachments %s: %w", ref, err)
	}
	return attachments, nil
}

func registrationViewNotReady() error {
	return domain.NewConflict(domain.ReasonRegistrationViewNotReady, "/registration_reference",
		"registration view is missing or stale; repair it from the registry snapshot before continuing")
}
