package credential

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestConsultationReferencesAreFreshAndBoundToAnswer(t *testing.T) {
	t.Parallel()
	signer, _ := e9aSigner(t)
	answer := domain.Consultation{Number: "VAT-ABC", AnswerTime: testNow.Format(time.RFC3339Nano), Result: domain.PublicValidity{Status: "active", Valid: true, Name: "Example"}}
	token, err := signer.SignConsultation(answer)
	if err != nil {
		t.Fatal(err)
	}
	pub := signer.PublicKey()
	again, err := signer.SignConsultation(answer)
	if err != nil || again == token || !VerifyConsultation(token, pub, answer) {
		t.Fatalf("expected fresh verifiable references: %v", err)
	}
	for _, bad := range []string{"", token + "!", "a.b.c"} {
		if VerifyConsultation(bad, pub, answer) {
			t.Fatal("malformed reference accepted")
		}
	}
	if _, err := VerifyCredential(token, pub); err == nil {
		t.Fatal("consultation accepted as credential")
	}
	for _, change := range []func(*domain.Consultation){
		func(a *domain.Consultation) { a.Number = "VAT-XYZ" },
		func(a *domain.Consultation) { a.AnswerTime = "" },
		func(a *domain.Consultation) { a.Result.Name = "Other" },
		func(a *domain.Consultation) { a.Result.Valid = false },
		func(a *domain.Consultation) { a.Result.Cessation = "2027-06-18" },
	} {
		changed := answer
		change(&changed)
		if VerifyConsultation(token, pub, changed) {
			t.Fatalf("accepted altered answer %+v", changed)
		}
	}
}
