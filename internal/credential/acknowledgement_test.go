package credential

import "testing"

func TestAcknowledgementAuthenticatesOriginalAndCopyIndependently(t *testing.T) {
	t.Parallel()
	signer, _ := e9aSigner(t)
	original := signer.Acknowledge("APP-EXAMPLE", 2, testNow, "example-digest")
	duplicate := signer.Duplicate(original)
	key := signer.PublicKey()
	if !original.Verify(key) || !duplicate.Verify(key) || original.Watermark != "" || duplicate.Watermark != "DUPLICATE COPY" {
		t.Fatal("expected a verifiable original and a separately signed copy")
	}
	if original.Verify(nil) {
		t.Fatal("verified without a trusted key")
	}
	for name, alter := range map[string]func(*Acknowledgement){
		"issuer":      func(a *Acknowledgement) { a.Issuer += "x" },
		"key":         func(a *Acknowledgement) { a.KeyID += "x" },
		"application": func(a *Acknowledgement) { a.Reference += "x" },
		"revision":    func(a *Acknowledgement) { a.Revision++ },
		"time":        func(a *Acknowledgement) { a.SubmittedAt += "x" },
		"content":     func(a *Acknowledgement) { a.Digest += "x" },
		"watermark":   func(a *Acknowledgement) { a.Watermark = "" },
		"signature":   func(a *Acknowledgement) { a.Signature = original.Signature },
	} {
		changed := duplicate
		alter(&changed)
		if changed.Verify(key) {
			t.Errorf("accepted altered %s", name)
		}
	}
}
