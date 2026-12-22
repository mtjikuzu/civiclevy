package credential

import (
	"context"
	"errors"
	"image"
	"slices"
	"strings"
	"time"

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/qrcode"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

// VerificationQR returns the printable link and its version 4-M symbol,
// one pixel per module including the four-module quiet zone.
func (s *Signer) VerificationQR(serial string) (string, image.Image, error) {
	if !s.validSerial(serial) {
		return "", nil, errors.New("invalid credential serial")
	}
	link := s.verificationBase + serial
	symbol, err := qrcode.NewQRCodeWriter().Encode(link, gozxing.BarcodeFormat_QR_CODE, 0, 0, map[gozxing.EncodeHintType]any{
		gozxing.EncodeHintType_QR_VERSION:       4,
		gozxing.EncodeHintType_ERROR_CORRECTION: "M",
		gozxing.EncodeHintType_QR_MASK_PATTERN:  4,
	})
	if err != nil {
		return "", nil, err
	}
	return link, symbol, nil
}

func (s *Signer) validSerial(serial string) bool {
	i := strings.LastIndexByte(serial, '-')
	if i < 1 || len(serial)-i != 17 {
		return false
	}
	prefix := serial[:i]
	return (prefix == s.regPrefix || prefix == s.taxPrefix || prefix == s.noticePrefix || prefix == s.refundPrefix || prefix == s.closurePrefix) && strings.Trim(serial[i+1:], "0123456789ABCDEF") == ""
}

type verificationResult struct {
	SignatureValid bool `json:"signature_valid"`
	Lapsed         bool `json:"lapsed,omitempty"`
	Current        bool `json:"current"`
}

// Read the proof and lifecycle state in one snapshot, including revoked rows.
func (s *Signer) verifySerial(ctx context.Context, db store.DBTX, serial string, now time.Time) (verificationResult, error) {
	var compact string
	var result verificationResult
	err := db.QueryRow(ctx, `SELECT credential, status = 'valid' AND (kind <> 'vat_refund' OR effective_date <= $2::date), COALESCE(valid_until < $2::date,false) FROM issued_credential
 WHERE serial = $1 AND credential <> ''`, serial, now.UTC().Format(time.DateOnly)).Scan(&compact, &result.Current, &result.Lapsed)
	if err != nil {
		return verificationResult{}, err
	}
	result.Current = result.Current && !result.Lapsed
	_, result.SignatureValid = s.verifiedDocument(serial, compact)
	return result, nil
}

func (s *Signer) verifiedDocument(serial, compact string) (Document, bool) {
	doc, err := VerifyCredential(compact, s.publicKey)
	return doc, err == nil && doc.ID == "urn:civiclevy:credential:"+serial && doc.Issuer == s.issuer
}

// RegistrationPDF holds a shared lock through the caller's reprint history
// commit so a concurrent replacement cannot revoke the selected row midway.
func (s *Signer) RegistrationPDF(ctx context.Context, tx store.DBTX, taxpayer string, now time.Time) (string, []byte, error) {
	serial, _, doc, err := s.registrationDocument(ctx, tx, taxpayer, now)
	if err != nil {
		return "", nil, err
	}
	return s.renderPDF(doc, serial, "Registration certificate")
}

// ClosurePDF renders only the owner's signed document for this closure case.
func (s *Signer) ClosurePDF(ctx context.Context, tx store.DBTX, taxpayer, request, kind string, now time.Time) (string, []byte, error) {
	title, types := "Deregistration certificate", s.closureTypes
	if kind == KindNotice {
		title, types = "Deregistration notice", s.noticeTypes
	} else if kind != KindDeregistration {
		return "", nil, errors.New("invalid closure kind")
	}
	var serial, compact string
	err := tx.QueryRow(ctx, `SELECT serial,credential FROM issued_credential
 WHERE taxpayer=$1 AND registration_reference=$2 AND kind=$3 AND status='valid'
 AND credential<>'' AND (valid_until IS NULL OR valid_until >= $4::date) FOR SHARE`, taxpayer, request, kind, now.UTC().Format(time.DateOnly)).Scan(&serial, &compact)
	if err != nil {
		return "", nil, err
	}
	doc, valid := s.verifiedDocument(serial, compact)
	subject := doc.CredentialSubject
	if !valid || subject.ID != taxpayer || subject.RegistrationReference != request || subject.Status != subjectDeregistered || !slices.Equal(doc.Type, types) {
		return "", nil, errors.New("invalid closure credential")
	}
	date, err := time.Parse(time.DateOnly, subject.EffectiveDate)
	if err != nil {
		return "", nil, err
	}
	doc.CredentialSubject.EffectiveDate = date.Format("2 January 2006")
	return s.renderPDF(doc, serial, title)
}

func (s *Signer) renderPDF(doc Document, serial, title string) (string, []byte, error) {
	link, symbol, err := s.VerificationQR(serial)
	if err != nil {
		return "", nil, err
	}
	doc.CredentialSubject.TIN = s.tinRule.Display(doc.CredentialSubject.TIN)
	return serial, credentialPDF(doc, serial, link, title, symbol), nil
}

func (s *Signer) registrationDocument(ctx context.Context, tx store.DBTX, taxpayer string, now time.Time) (string, string, Document, error) {
	var serial, compact string
	err := tx.QueryRow(ctx, `SELECT serial, credential FROM issued_credential
 WHERE taxpayer=$1 AND kind=$2 AND status='valid' AND credential <> ''
 AND (valid_until IS NULL OR valid_until >= $3::date)
 ORDER BY issued_at DESC, status_index DESC LIMIT 1 FOR SHARE`, taxpayer, KindRegistration, now.UTC().Format(time.DateOnly)).Scan(&serial, &compact)
	if err != nil {
		return "", "", Document{}, err
	}
	doc, valid := s.verifiedDocument(serial, compact)
	if !valid || doc.CredentialSubject.ID != taxpayer {
		return "", "", Document{}, errors.New("invalid registration credential")
	}
	return serial, compact, doc, nil
}

// RefundPDF uses the original signed terms, even after a change of pack.
func (s *Signer) RefundPDF(ctx context.Context, tx store.DBTX, taxpayer, serial string, now time.Time) (string, []byte, error) {
	var compact string
	err := tx.QueryRow(ctx, `SELECT credential FROM issued_credential
 WHERE taxpayer=$1 AND serial=$2 AND kind=$3 AND status='valid'
 AND valid_until >= $4::date FOR SHARE`, taxpayer, serial, KindRefund, now.UTC().Format(time.DateOnly)).Scan(&compact)
	if err != nil {
		return "", nil, err
	}
	doc, valid := s.verifiedDocument(serial, compact)
	subject := doc.CredentialSubject
	if !valid || subject.ID != taxpayer || subject.Refund == nil || doc.ValidUntil == "" || !slices.Equal(doc.Type, s.refundTypes) {
		return "", nil, errors.New("invalid refund credential")
	}
	return s.renderPDF(doc, serial, "VAT refund certificate")
}
