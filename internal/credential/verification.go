package credential

import (
	"context"
	"errors"
	"image"
	"strings"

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
	return (prefix == s.regPrefix || prefix == s.taxPrefix || prefix == s.noticePrefix) && strings.Trim(serial[i+1:], "0123456789ABCDEF") == ""
}

type verificationResult struct {
	SignatureValid bool `json:"signature_valid"`
	Current        bool `json:"current"`
}

// Read the proof and lifecycle state in one snapshot, including revoked rows.
func (s *Signer) verifySerial(ctx context.Context, db store.DBTX, serial string) (verificationResult, error) {
	var compact string
	var result verificationResult
	err := db.QueryRow(ctx, `SELECT credential, status = 'valid' FROM issued_credential
 WHERE serial = $1 AND credential <> ''`, serial).Scan(&compact, &result.Current)
	if err != nil {
		return verificationResult{}, err
	}
	_, result.SignatureValid = s.verifiedDocument(serial, compact)
	return result, nil
}

func (s *Signer) verifiedDocument(serial, compact string) (Document, bool) {
	doc, err := VerifyCredential(compact, s.publicKey)
	return doc, err == nil && doc.ID == "urn:civiclevy:credential:"+serial && doc.Issuer == s.issuer
}

// RegistrationPDF holds a shared lock through the caller's reprint history
// commit so a concurrent replacement cannot revoke the selected row midway.
func (s *Signer) RegistrationPDF(ctx context.Context, tx store.DBTX, taxpayer string) (string, []byte, error) {
	var serial, compact string
	err := tx.QueryRow(ctx, `SELECT serial, credential FROM issued_credential
 WHERE taxpayer=$1 AND kind=$2 AND status='valid' AND credential <> ''
 ORDER BY issued_at DESC, status_index DESC LIMIT 1 FOR SHARE`, taxpayer, KindRegistration).Scan(&serial, &compact)
	if err != nil {
		return "", nil, err
	}
	doc, valid := s.verifiedDocument(serial, compact)
	if !valid || doc.CredentialSubject.ID != taxpayer {
		return "", nil, errors.New("invalid registration credential")
	}
	link, symbol, err := s.VerificationQR(serial)
	if err != nil {
		return "", nil, err
	}
	return serial, registrationPDF(doc, serial, link, symbol), nil
}
