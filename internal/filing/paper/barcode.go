package paper

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

// Barcode payload kinds and fixed reasons introduced by F7p.
const (
	BarcodeKindToken   = "token"
	BarcodeKindPayload = "payload"

	reasonBarcodeUnreadable = "barcode_unreadable"
	reasonBarcodeUnknown    = "barcode_unknown"

	pointerPayload  = "/payload"
	pointerDocument = "/document"

	barcodeDecodeReferencePrefix = "barcode-decode-"
	barcodePayloadPrefix         = "cvf1"
)

var barcodeTokenPattern = regexp.MustCompile(`^barcode-[a-z0-9][a-z0-9_-]*$`)

// BarcodeDecodingInput is the body of POST /api/v1/paper-barcodes/decoding.
// Payload is the scanned token of a pre-populated return or a full cvf1
// payload. Document optionally names the received paper document to bind the
// decoded capture pass to.
type BarcodeDecodingInput struct {
	Payload  string `json:"payload"`
	Document string `json:"document,omitempty"`
}

// BarcodeDecodingContent is the checked content carried by a full barcode
// payload, keyed by field id in wire form. A token carries empty fields.
type BarcodeDecodingContent struct {
	Fields map[string]json.RawMessage `json:"fields"`
}

// BarcodeDecodingView is the resolved taxpayer, return type and period of a
// decoded barcode, with the checked content of a full payload.
type BarcodeDecodingView struct {
	Reference             string                 `json:"reference"`
	Kind                  string                 `json:"kind"`
	TaxpayerReference     string                 `json:"taxpayer_reference"`
	TIN                   string                 `json:"tin"`
	RegistrationReference string                 `json:"registration_reference"`
	Obligation            string                 `json:"obligation"`
	ReturnType            string                 `json:"return_type"`
	PeriodStart           string                 `json:"period_start"`
	PeriodEnd             string                 `json:"period_end"`
	Office                string                 `json:"office"`
	CaptureMode           string                 `json:"capture_mode"`
	PrepopulatedReturn    string                 `json:"prepopulated_return"`
	Document              string                 `json:"document"`
	Content               BarcodeDecodingContent `json:"content"`
}

type parsedBarcode struct {
	kind          string
	payloadDigest string
	token         string
	scannedToken  string
	tin           string
	returnType    string
	periodStart   string
	fields        map[string]json.RawMessage
}

type fullBarcodeEnvelope struct {
	TIN         string                     `json:"tin"`
	ReturnType  string                     `json:"return_type"`
	PeriodStart string                     `json:"period_start"`
	Fields      map[string]json.RawMessage `json:"fields"`
}

type barcodeResolution struct {
	prepopulatedReturn    string
	obligation            string
	registrationReference string
	taxpayerReference     string
	tin                   string
	returnType            string
	periodStart           string
	periodEnd             string
	office                string
	segment               string
	viewState             string
	captureMode           string
}

type barcodeDocument struct {
	reference  string
	obligation string
}

// DecodeBarcode resolves a scanned barcode payload at the counter. A token
// from an issued pre-populated return names its taxpayer, return type and
// period for the receipt. A full cvf1 payload for a barcode-mode return type
// also carries return content, which is checked like a draft import and stored
// as the document's single capture pass. A second scan of the same payload is
// refused.
func (s *Service) DecodeBarcode(ctx context.Context, actor auth.Principal,
	in BarcodeDecodingInput,
) (BarcodeDecodingView, error) {
	if err := s.requireAvailable(); err != nil {
		return BarcodeDecodingView{}, err
	}
	if err := requireIntakeOfficer(actor); err != nil {
		return BarcodeDecodingView{}, err
	}
	if err := requireOfficeAssigned(actor); err != nil {
		return BarcodeDecodingView{}, err
	}
	in.Payload = strings.TrimSpace(in.Payload)
	in.Document = strings.TrimSpace(in.Document)
	parsed, err := parseBarcodeInput(in.Payload)
	if err != nil {
		return BarcodeDecodingView{}, err
	}
	now := s.clock.Now().UTC()
	var out BarcodeDecodingView
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := s.decodeBarcodeTx(ctx, tx, actor, in, parsed, now)
		if err != nil {
			return err
		}
		out = view
		return nil
	})
	if err != nil {
		return BarcodeDecodingView{}, err
	}
	return out, nil
}

func parseBarcodeInput(payload string) (parsedBarcode, error) {
	if payload == "" {
		return parsedBarcode{}, barcodeValidation(reasonBarcodeUnreadable,
			"barcode payload is required")
	}
	if strings.HasPrefix(payload, prepopulatedTokenPrefix) {
		return parseBarcodeToken(payload)
	}
	if strings.HasPrefix(payload, barcodePayloadPrefix+":") {
		return parseFullBarcodePayload(payload)
	}
	return parsedBarcode{}, barcodeValidation(reasonBarcodeUnreadable,
		"barcode payload is not a token or cvf1 payload")
}

func parseBarcodeToken(token string) (parsedBarcode, error) {
	if !barcodeTokenPattern.MatchString(token) {
		return parsedBarcode{}, barcodeValidation(reasonBarcodeUnreadable,
			"barcode token is malformed")
	}
	digest := sha256Hex([]byte(token))
	return parsedBarcode{
		kind: BarcodeKindToken, token: token, scannedToken: token, payloadDigest: digest,
	}, nil
}

func parseFullBarcodePayload(payload string) (parsedBarcode, error) {
	parts := strings.Split(payload, ":")
	if len(parts) != 3 || parts[0] != barcodePayloadPrefix {
		return parsedBarcode{}, barcodeValidation(reasonBarcodeUnreadable,
			"full barcode payload is malformed")
	}
	raw, err := decodeBarcodeBytes(parts[2])
	if err != nil {
		return parsedBarcode{}, err
	}
	if !barcodeChecksumMatches(parts[1], raw) {
		return parsedBarcode{}, barcodeValidation(reasonBarcodeUnreadable,
			"barcode checksum does not match the payload")
	}
	envelope, err := decodeBarcodeEnvelope(raw)
	if err != nil {
		return parsedBarcode{}, err
	}
	if !validDay(envelope.PeriodStart) {
		return parsedBarcode{}, barcodeValidation(reasonBarcodeUnreadable,
			"barcode payload period start is not a date")
	}
	return parsedBarcode{
		kind:          BarcodeKindPayload,
		payloadDigest: sha256Hex([]byte(payload)),
		scannedToken:  payload,
		tin:           strings.TrimSpace(envelope.TIN),
		returnType:    strings.TrimSpace(envelope.ReturnType),
		periodStart:   strings.TrimSpace(envelope.PeriodStart),
		fields:        envelope.Fields,
	}, nil
}

func decodeBarcodeBytes(encoded string) ([]byte, error) {
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, barcodeValidation(reasonBarcodeUnreadable,
			"barcode payload is not valid base64url")
	}
	return raw, nil
}

func barcodeChecksumMatches(checksum string, raw []byte) bool {
	expected := []byte(sha256Hex(raw))
	return subtle.ConstantTimeCompare([]byte(checksum), expected) == 1
}

func decodeBarcodeEnvelope(raw []byte) (fullBarcodeEnvelope, error) {
	var envelope fullBarcodeEnvelope
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&envelope); err != nil {
		return fullBarcodeEnvelope{}, barcodeValidation(reasonBarcodeUnreadable,
			"barcode payload is not a valid cvf1 object")
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return fullBarcodeEnvelope{}, barcodeValidation(reasonBarcodeUnreadable,
			"barcode payload contains more than one JSON value")
	}
	if strings.TrimSpace(envelope.TIN) == "" ||
		strings.TrimSpace(envelope.ReturnType) == "" ||
		strings.TrimSpace(envelope.PeriodStart) == "" ||
		envelope.Fields == nil {
		return fullBarcodeEnvelope{}, barcodeValidation(reasonBarcodeUnreadable,
			"barcode payload must name tin, return_type, period_start and fields")
	}
	return envelope, nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func barcodeValidation(reason, detail string) error {
	return &ValidationError{Issues: []api.FieldError{{
		Pointer: pointerPayload, Reason: reason, Detail: detail,
	}}}
}

func barcodeAlreadyDecoded() error {
	return domain.NewConflict(domain.ReasonInvalidState, pointerPayload,
		"this barcode payload has already been decoded")
}

func (s *Service) decodeBarcodeTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, in BarcodeDecodingInput, parsed parsedBarcode, now time.Time,
) (BarcodeDecodingView, error) {
	decoded, err := barcodePayloadDecoded(ctx, tx, parsed.payloadDigest)
	if err != nil {
		return BarcodeDecodingView{}, err
	}
	if decoded {
		return BarcodeDecodingView{}, barcodeAlreadyDecoded()
	}
	resolution, err := s.resolveBarcode(ctx, tx, parsed)
	if err != nil {
		return BarcodeDecodingView{}, err
	}
	if err := s.authorizeBarcodeActor(actor, resolution); err != nil {
		return BarcodeDecodingView{}, err
	}
	if resolution.viewState != filing.ViewReady {
		return BarcodeDecodingView{}, registrationViewNotReady()
	}
	content, err := s.barcodeContent(parsed, resolution)
	if err != nil {
		return BarcodeDecodingView{}, err
	}
	document, err := lockBarcodeDocument(ctx, tx, in.Document, resolution.obligation)
	if err != nil {
		return BarcodeDecodingView{}, err
	}
	if err := applyBarcodeDocument(ctx, tx, document, parsed.scannedToken); err != nil {
		return BarcodeDecodingView{}, err
	}
	reference := barcodeDecodeReferencePrefix + strings.ToLower(rand.Text())
	record := barcodeDecodeRecord{
		reference: reference, parsed: parsed, resolution: resolution,
		document: document, content: content, actor: actor, now: now,
	}
	if err := insertBarcodeDecoding(ctx, tx, record); err != nil {
		return BarcodeDecodingView{}, err
	}
	return barcodeView(reference, parsed.kind, resolution, document, content), nil
}

func barcodePayloadDecoded(ctx context.Context, tx pgx.Tx, digest string) (bool, error) {
	var exists bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM paper_barcode_decoding WHERE payload_digest = $1)`,
		digest).Scan(&exists); err != nil {
		return false, fmt.Errorf("check decoded barcode %s: %w", digest, err)
	}
	return exists, nil
}

func (s *Service) resolveBarcode(ctx context.Context, tx pgx.Tx,
	parsed parsedBarcode,
) (barcodeResolution, error) {
	if parsed.kind == BarcodeKindToken {
		return s.resolveBarcodeToken(ctx, tx, parsed.token)
	}
	return s.resolveBarcodePayload(ctx, tx, parsed)
}

func (s *Service) resolveBarcodeToken(ctx context.Context, tx pgx.Tx,
	token string,
) (barcodeResolution, error) {
	var res barcodeResolution
	err := tx.QueryRow(ctx,
		`SELECT p.reference, o.reference, o.registration_reference,
		        rv.taxpayer_reference, rv.tin, o.return_type, o.period_start,
		        o.period_end, rv.office, rv.segment, rv.view_state
		 FROM prepopulated_return p
		 JOIN obligation o ON o.reference = p.obligation
		 JOIN registration_view rv ON rv.registration_reference = o.registration_reference
		 WHERE p.barcode_token = $1 AND p.state IN ('issued', 'filed')
		 FOR KEY SHARE OF o`,
		token).
		Scan(&res.prepopulatedReturn, &res.obligation, &res.registrationReference,
			&res.taxpayerReference, &res.tin, &res.returnType, &res.periodStart,
			&res.periodEnd, &res.office, &res.segment, &res.viewState)
	if errors.Is(err, pgx.ErrNoRows) {
		return barcodeResolution{}, barcodeValidation(reasonBarcodeUnknown,
			"barcode token does not match an issued pre-populated return")
	}
	if err != nil {
		return barcodeResolution{}, fmt.Errorf("resolve barcode token: %w", err)
	}
	rt, ok := s.pack.ReturnType(res.returnType)
	if !ok || rt.CaptureMode == "" {
		return barcodeResolution{}, fmt.Errorf("return type %s has no capture mode",
			res.returnType)
	}
	res.captureMode = rt.CaptureMode
	return res, nil
}

func (s *Service) resolveBarcodePayload(ctx context.Context, tx pgx.Tx,
	parsed parsedBarcode,
) (barcodeResolution, error) {
	var res barcodeResolution
	err := tx.QueryRow(ctx,
		`SELECT o.reference, o.registration_reference, rv.taxpayer_reference, rv.tin,
		        o.return_type, o.period_start, o.period_end, rv.office, rv.segment,
		        rv.view_state
		 FROM registration_view rv
		 JOIN obligation o ON o.registration_reference = rv.registration_reference
		 WHERE rv.tin = $1 AND o.return_type = $2 AND o.period_start = $3
		 ORDER BY rv.registration_reference
		 LIMIT 1
		 FOR UPDATE OF o`,
		parsed.tin, parsed.returnType, parsed.periodStart).
		Scan(&res.obligation, &res.registrationReference, &res.taxpayerReference,
			&res.tin, &res.returnType, &res.periodStart, &res.periodEnd,
			&res.office, &res.segment, &res.viewState)
	if errors.Is(err, pgx.ErrNoRows) {
		return barcodeResolution{}, barcodeValidation(reasonBarcodeUnknown,
			"barcode payload does not match a filing obligation")
	}
	if err != nil {
		return barcodeResolution{}, fmt.Errorf("resolve barcode payload: %w", err)
	}
	rt, ok := s.pack.ReturnType(res.returnType)
	if !ok || rt.CaptureMode != countrypack.CaptureModeBarcode {
		return barcodeResolution{}, barcodeValidation(reasonBarcodeUnreadable,
			"full barcode payload is accepted only for a barcode capture return type")
	}
	res.captureMode = rt.CaptureMode
	return res, nil
}

func (s *Service) authorizeBarcodeActor(actor auth.Principal,
	resolution barcodeResolution,
) error {
	assignment := filing.Assignment{
		Office: resolution.office, Segment: resolution.segment,
	}
	if !filing.StaffScopeAllows(actor, assignment, s.pack) {
		return domain.NewForbidden(domain.ReasonOfficeScope, pointerOffice,
			"caller office or segment scope does not cover this barcode")
	}
	return nil
}

func (s *Service) barcodeContent(parsed parsedBarcode,
	resolution barcodeResolution,
) (BarcodeDecodingContent, error) {
	empty := BarcodeDecodingContent{Fields: map[string]json.RawMessage{}}
	if parsed.kind == BarcodeKindToken {
		return empty, nil
	}
	if resolution.captureMode != countrypack.CaptureModeBarcode {
		return BarcodeDecodingContent{}, barcodeValidation(reasonBarcodeUnreadable,
			"full barcode payload is accepted only for a barcode capture return type")
	}
	definition, ok := s.pack.ReturnDefinition(resolution.returnType, resolution.periodStart)
	if !ok {
		return BarcodeDecodingContent{}, barcodeValidation(reasonBarcodeUnreadable,
			"no return definition is in force for this barcode payload")
	}
	normalized, issues := filing.NormalizeImportedFields(definition, s.pack, parsed.fields)
	if len(issues) > 0 {
		return BarcodeDecodingContent{}, &ValidationError{Issues: issues}
	}
	return BarcodeDecodingContent{Fields: normalized}, nil
}

func lockBarcodeDocument(ctx context.Context, tx pgx.Tx, explicitRef, obligation string,
) (*barcodeDocument, error) {
	if explicitRef == "" {
		return findBarcodeDocument(ctx, tx, obligation)
	}
	var doc barcodeDocument
	var captureMode, state, barcodeToken string
	err := tx.QueryRow(ctx,
		`SELECT reference, obligation, capture_mode, state, barcode_token
		 FROM paper_document WHERE reference = $1 FOR UPDATE`, explicitRef).
		Scan(&doc.reference, &doc.obligation, &captureMode, &state, &barcodeToken)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("lock paper document %s for barcode: %w", explicitRef, err)
	}
	if doc.obligation != obligation {
		return nil, domain.NewConflict(domain.ReasonInvalidState, pointerDocument,
			"paper document is for a different filing obligation")
	}
	if captureMode != countrypack.CaptureModeBarcode {
		return nil, domain.NewConflict(domain.ReasonInvalidState, pointerDocument,
			"paper document is not in barcode capture mode")
	}
	if state != DocumentStateReceived || barcodeToken != "" {
		return nil, domain.NewConflict(domain.ReasonInvalidState, pointerDocument,
			"paper document is not awaiting barcode decoding")
	}
	return &doc, nil
}

func findBarcodeDocument(ctx context.Context, tx pgx.Tx, obligation string,
) (*barcodeDocument, error) {
	var doc barcodeDocument
	err := tx.QueryRow(ctx,
		`SELECT reference, obligation
		 FROM paper_document
		 WHERE obligation = $1 AND capture_mode = 'barcode'
		   AND state = 'received' AND barcode_token = ''
		 ORDER BY reference
		 LIMIT 1
		 FOR UPDATE`, obligation).
		Scan(&doc.reference, &doc.obligation)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find paper document for barcode obligation %s: %w",
			obligation, err)
	}
	return &doc, nil
}

func applyBarcodeDocument(ctx context.Context, tx pgx.Tx, document *barcodeDocument,
	token string,
) error {
	if document == nil {
		return nil
	}
	tag, err := tx.Exec(ctx,
		`UPDATE paper_document
		 SET state = $2, barcode_token = $3, revision = revision + 1
		 WHERE reference = $1 AND state = $4 AND barcode_token = ''`,
		document.reference, DocumentStateInCapture, token, DocumentStateReceived)
	if err != nil {
		return fmt.Errorf("move paper document %s to capture: %w", document.reference, err)
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonInvalidState, pointerDocument,
			"paper document changed while decoding its barcode")
	}
	return nil
}

type barcodeDecodeRecord struct {
	reference  string
	parsed     parsedBarcode
	resolution barcodeResolution
	document   *barcodeDocument
	content    BarcodeDecodingContent
	actor      auth.Principal
	now        time.Time
}

func insertBarcodeDecoding(ctx context.Context, tx pgx.Tx,
	record barcodeDecodeRecord,
) error {
	encoded, err := json.Marshal(record.content.Fields)
	if err != nil {
		return fmt.Errorf("encode barcode content %s: %w", record.reference, err)
	}
	var prepopulated any
	if record.resolution.prepopulatedReturn != "" {
		prepopulated = record.resolution.prepopulatedReturn
	}
	var documentRef any
	if record.document != nil {
		documentRef = record.document.reference
	}
	_, err = tx.Exec(ctx,
		`INSERT INTO paper_barcode_decoding
		 (reference, payload_digest, kind, token, prepopulated_return, document,
		  registration_reference, obligation, taxpayer_reference, tin, return_type,
		  period_start, period_end, office, capture_mode, content, decoded_by,
		  decoded_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14,
		         $15, $16, $17, $18)`,
		record.reference, record.parsed.payloadDigest, record.parsed.kind,
		record.parsed.scannedToken, prepopulated, documentRef,
		record.resolution.registrationReference, record.resolution.obligation,
		record.resolution.taxpayerReference, record.resolution.tin,
		record.resolution.returnType, record.resolution.periodStart,
		record.resolution.periodEnd, record.resolution.office,
		record.resolution.captureMode, encoded, record.actor.ID.String(), record.now)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return barcodeAlreadyDecoded()
		}
		return fmt.Errorf("insert barcode decoding %s: %w", record.reference, err)
	}
	return nil
}

func barcodeView(reference, kind string, resolution barcodeResolution,
	document *barcodeDocument, content BarcodeDecodingContent,
) BarcodeDecodingView {
	documentRef := ""
	if document != nil {
		documentRef = document.reference
	}
	fields := content.Fields
	if fields == nil {
		fields = map[string]json.RawMessage{}
	}
	return BarcodeDecodingView{
		Reference:             reference,
		Kind:                  kind,
		TaxpayerReference:     resolution.taxpayerReference,
		TIN:                   resolution.tin,
		RegistrationReference: resolution.registrationReference,
		Obligation:            resolution.obligation,
		ReturnType:            resolution.returnType,
		PeriodStart:           resolution.periodStart,
		PeriodEnd:             resolution.periodEnd,
		Office:                resolution.office,
		CaptureMode:           resolution.captureMode,
		PrepopulatedReturn:    resolution.prepopulatedReturn,
		Document:              documentRef,
		Content:               BarcodeDecodingContent{Fields: fields},
	}
}
