package registration

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/outbound"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func e9bAmendmentCredentialEvents(t *testing.T, s *testServer, amendment string) (outbox.Event, outbox.Event) {
	t.Helper()
	completion := e9aEvent(t, s, ActionCompleted, amendment)
	replacement := e9aEvent(t, s, outbox.ActionCertificateReplacement,
		outbound.RequestKey(amendment, outbound.KindCertificateReplacement))
	return completion, replacement
}

func e9bDeliverRepeated(t *testing.T, s *testServer, events ...outbox.Event) {
	t.Helper()
	signer, err := credential.NewSigner(s.pack)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}
	consumer := NewCredentialConsumer(s.store, s.clock, signer)
	for _, event := range events {
		for range 2 {
			if err := consumer.Receive(t.Context(), outbox.DestinationCredentials, event); err != nil {
				t.Fatalf("receive %s: %v", event.ID, err)
			}
		}
	}
}

func e9bAssertOneRegistrationCredential(t *testing.T, s *testServer, taxpayer, oldSerial string) {
	t.Helper()
	requireRows(t, s, "registration credentials", 2,
		`SELECT count(*) FROM issued_credential WHERE taxpayer = $1 AND kind = 'registration'`, taxpayer)
	requireRows(t, s, "valid registration credentials", 1,
		`SELECT count(*) FROM issued_credential WHERE taxpayer = $1 AND status = 'valid'`, taxpayer)
	requireRows(t, s, "invalid registration credentials", 1,
		`SELECT count(*) FROM issued_credential WHERE taxpayer = $1 AND status = 'invalid'`, taxpayer)
	requireRows(t, s, "old registration credential invalidated", 1,
		`SELECT count(*) FROM issued_credential WHERE taxpayer = $1 AND serial = $2 AND status = 'invalid'`,
		taxpayer, oldSerial)
	newSerial := currentSerial(t, s)
	if newSerial == oldSerial {
		t.Fatalf("replacement serial = old serial %q", oldSerial)
	}
}

func TestE9bAmendmentCompletionAndReplacementDeliverRepeatedInEitherOrder(t *testing.T) {
	t.Parallel()
	for _, completionFirst := range []bool{true, false} {
		name := "replacement before completion"
		if completionFirst {
			name = "completion before replacement"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			app := e2gApproveCompany(t, s, e2gCompanyProfile("6201", "02-28", "1 Main St"))
			deliverCredential(t, s, ActionCompleted, app.Reference)
			oldSerial := currentSerial(t, s)
			amendment := e2gCompanyAmendment(t, s, e2gCompanyProfile("6201", "02-28", "2 Printed Road"))
			assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment),
				reviewApproveBody(t, 1), "e9b-replacement"), http.StatusOK)
			completion, replacement := e9bAmendmentCredentialEvents(t, s, amendment)
			if completionFirst {
				e9bDeliverRepeated(t, s, completion)
				requireRows(t, s, "registration credentials after amendment completion", 1,
					`SELECT count(*) FROM issued_credential WHERE taxpayer = $1`, app.TaxpayerRef)
				requireRows(t, s, "valid registration credential after amendment completion", 1,
					`SELECT count(*) FROM issued_credential WHERE taxpayer = $1 AND status = 'valid'`, app.TaxpayerRef)
				e9bDeliverRepeated(t, s, replacement)
			} else {
				e9bDeliverRepeated(t, s, replacement)
				e9bDeliverRepeated(t, s, completion)
			}
			e9bAssertOneRegistrationCredential(t, s, app.TaxpayerRef, oldSerial)
		})
	}
}
