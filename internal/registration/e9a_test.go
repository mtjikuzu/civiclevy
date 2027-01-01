package registration

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func e9aEvent(t *testing.T, s *testServer, action, target string) outbox.Event {
	t.Helper()
	var raw []byte
	err := s.store.QueryRow(t.Context(),
		`SELECT envelope FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'target' = $2 ORDER BY id LIMIT 1`,
		outbox.EventType(action), target).Scan(&raw)
	if err != nil {
		t.Fatalf("load %s event for %s: %v", action, target, err)
	}
	var event outbox.Event
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatalf("decode event: %v", err)
	}
	return event
}

func TestE9aCase1TwoDeliveriesYieldOneVerifiableCredential(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000981", "Nora", "North", "500000.00", []any{})
	signer, err := credential.NewSigner(s.pack)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}
	consumer := NewCredentialConsumer(s.store, s.clock, signer)
	event := e9aEvent(t, s, ActionCompleted, app.Reference)
	for range 2 {
		if err := consumer.Receive(t.Context(), outbox.DestinationCredentials, event); err != nil {
			t.Fatalf("receive registration completion: %v", err)
		}
	}
	records, err := credential.ListSignedByTaxpayer(t.Context(), s.store, app.TaxpayerRef)
	if err != nil {
		t.Fatalf("list signed credentials: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("signed credentials = %d, want 1", len(records))
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM issued_credential WHERE taxpayer = $1 AND credential <> ''`, app.TaxpayerRef); got != 1 {
		t.Fatalf("fresh signed credential rows = %d, want 1", got)
	}
	if records[0].Serial == "" || !strings.HasPrefix(records[0].Serial, s.pack.Credential.RegistrationSerialPrefix+"-") {
		t.Fatalf("serial = %q, want configured registration prefix", records[0].Serial)
	}
	document, err := credential.VerifyCredential(records[0].Credential, signer.PublicKey())
	if err != nil {
		t.Fatalf("offline verification: %v", err)
	}
	if document.CredentialSubject.ID != app.TaxpayerRef || document.Issuer != s.pack.Credential.Issuer ||
		document.CredentialSubject.TIN != app.Taxpayer.TIN {
		t.Fatalf("verified document = %+v", document)
	}
}

func TestE9aCase2ChangingVATEffectiveDateFailsVerification(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000982", "Owen", "Oak", "500000.00", []any{})
	regs := activateTypes(t, s, app.Taxpayer.TIN, "2026-12-15", "vat")
	vat := regs["vat"]
	signer, err := credential.NewSigner(s.pack)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}
	consumer := NewCredentialConsumer(s.store, s.clock, signer)
	event := e9aEvent(t, s, ActionTypeRegistrationActivated, vat.Reference)
	if err := consumer.Receive(t.Context(), outbox.DestinationCredentials, event); err != nil {
		t.Fatalf("receive VAT activation: %v", err)
	}
	records, err := credential.ListSignedByTaxpayer(t.Context(), s.store, app.TaxpayerRef)
	if err != nil || len(records) != 1 || records[0].Kind != credential.KindTaxType || records[0].TaxType != "vat" {
		t.Fatalf("VAT credentials = %+v err=%v", records, err)
	}
	document, err := credential.VerifyCredential(records[0].Credential, signer.PublicKey())
	if err != nil {
		t.Fatalf("verify signed VAT credential: %v", err)
	}
	next, err := time.Parse("2006-01-02", document.CredentialSubject.EffectiveDate)
	if err != nil {
		t.Fatalf("parse effective date: %v", err)
	}
	document.CredentialSubject.EffectiveDate = next.AddDate(0, 0, 1).Format("2006-01-02")
	tampered, err := tamperCompact(records[0].Credential, document)
	if err != nil {
		t.Fatalf("tamper credential: %v", err)
	}
	if _, err := credential.VerifyCredential(tampered, signer.PublicKey()); err == nil {
		t.Fatal("tampered effective date verified, want signature failure")
	}
}

func tamperCompact(compact string, document credential.Document) (string, error) {
	parts := strings.Split(compact, ".")
	payload, err := json.Marshal(document)
	if err != nil {
		return "", err
	}
	parts[1] = base64.RawURLEncoding.EncodeToString(payload)
	return strings.Join(parts, "."), nil
}

func e9aConsumer(t *testing.T, s *testServer, signer *credential.Signer) *CredentialConsumer {
	t.Helper()
	return NewCredentialConsumer(s.store, s.clock, signer)
}

func TestE9aCredentialConsumerReceiveValidationErrors(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	signer, err := credential.NewSigner(s.pack)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}
	consumer := e9aConsumer(t, s, signer)
	event := outbox.Event{
		ID: "evt-e9a-validation", Type: outbox.EventType(ActionCompleted), Time: fixedInstant,
		Data: outbox.TransitionData{Action: ActionCompleted, Target: "app-e9a-validation"},
	}
	var nilConsumer *CredentialConsumer
	if err := nilConsumer.Receive(t.Context(), outbox.DestinationCredentials, event); err == nil ||
		!strings.Contains(err.Error(), "credential consumer unavailable") {
		t.Fatalf("nil consumer error = %v", err)
	}
	if err := consumer.Receive(t.Context(), "filing", event); err == nil ||
		!strings.Contains(err.Error(), "received delivery for destination") {
		t.Fatalf("wrong destination error = %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*outbox.Event)
	}{
		{name: "unsupported action", mutate: func(e *outbox.Event) { e.Data.Action = "unknown_action" }},
		{name: "missing event id", mutate: func(e *outbox.Event) { e.ID = "" }},
		{name: "missing event time", mutate: func(e *outbox.Event) { e.Time = time.Time{} }},
		{name: "event type mismatch", mutate: func(e *outbox.Event) { e.Type = "wrong.type" }},
		{name: "missing target", mutate: func(e *outbox.Event) { e.Data.Target = ""; e.Subject = "" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			broken := event
			tc.mutate(&broken)
			if err := consumer.Receive(t.Context(), outbox.DestinationCredentials, broken); err == nil {
				t.Fatalf("Receive %s = nil, want error", tc.name)
			}
		})
	}
	subjectFallback := event
	subjectFallback.Data.Target = ""
	subjectFallback.Subject = "app-missing"
	if err := consumer.Receive(t.Context(), "", subjectFallback); err == nil {
		t.Fatal("subject fallback for missing application = nil, want error")
	}
}

func TestE9aCredentialConsumerNilDependenciesAndMissingSources(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	noSigner := e9aConsumer(t, s, nil)
	event := outbox.Event{
		ID: "evt-e9a-nosigner", Type: outbox.EventType(ActionCompleted), Time: fixedInstant,
		Data: outbox.TransitionData{Action: ActionCompleted, Target: "app-e9a-nosigner"},
	}
	if err := noSigner.Receive(t.Context(), outbox.DestinationCredentials, event); err == nil ||
		!strings.Contains(err.Error(), "signer unavailable") {
		t.Fatalf("nil signer error = %v", err)
	}
	signer, err := credential.NewSigner(s.pack)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}
	consumer := e9aConsumer(t, s, signer)
	if err := consumer.Receive(t.Context(), outbox.DestinationCredentials, event); err == nil ||
		!strings.Contains(err.Error(), "application") {
		t.Fatalf("missing application error = %v", err)
	}
	taxEvent := event
	taxEvent.ID = "evt-e9a-notaxtype"
	taxEvent.Type = outbox.EventType(ActionTypeRegistrationActivated)
	taxEvent.Data.Action = ActionTypeRegistrationActivated
	taxEvent.Data.Target = "typereg-e9a-missing"
	if err := consumer.Receive(t.Context(), outbox.DestinationCredentials, taxEvent); err == nil ||
		!strings.Contains(err.Error(), "type registration") {
		t.Fatalf("missing type registration error = %v", err)
	}
	defaultClock := NewCredentialConsumer(s.store, nil, signer)
	if defaultClock == nil || defaultClock.clock == nil {
		t.Fatal("NewCredentialConsumer with nil clock left clock nil")
	}
	if err := defaultClock.Receive(t.Context(), outbox.DestinationCredentials, event); err == nil {
		t.Fatal("default clock consumer missing application = nil, want error")
	}
	if err := e9aConsumer(t, s, signer).Receive(t.Context(), outbox.DestinationCredentials, event); err == nil {
		t.Fatal("missing application on fresh consumer = nil, want error")
	}
}

func TestE9aCredentialSourceIncompleteAndQueryErrors(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	e9aSeedIncompleteSources(t, s)
	e9aAssertIncompleteSourceErrors(t, s)
	e9aAssertSourceQueryErrors(t, s)
}

func e9aSeedIncompleteSources(t *testing.T, s *testServer) {
	t.Helper()
	err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx,
			`INSERT INTO party_application
			 (reference, kind, purpose, state, owner, source, maker, office, pack_version,
			  revision, lineage, created_at, updated_at, taxpayer_ref)
			 VALUES ('app-e9a-missing-taxpayer', 'individual', 'full', 'draft', 'owner', 'self_service',
			         'principal-maker-a', 'A', 'EXAMPLE-1', 1, 'app-e9a-missing-taxpayer', $1, $1, 'taxpayer-e9a-missing')`, fixedInstant); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO taxpayer (reference, party, tin, registered_on, status, created_at)
			 VALUES ('taxpayer-e9a', 'party-e9a', 'TIN-E9A', '2026-01-01', 'active', $1)`, fixedInstant); err != nil {
			return err
		}
		_, err := tx.Exec(ctx,
			`INSERT INTO type_registration
			 (reference, taxpayer, type, state, requested_start, requester, requested_at,
			  pack_version, revision, effective_start, created_at, updated_at)
			 VALUES ('typereg-e9a-nodate', 'taxpayer-e9a', 'vat', 'active', '2026-12-15',
			         'principal-owner', $1, 'EXAMPLE-1', 1, NULL, $1, $1)`, fixedInstant)
		return err
	})
	if err != nil {
		t.Fatalf("seed incomplete credential sources: %v", err)
	}
}

func e9aAssertIncompleteSourceErrors(t *testing.T, s *testServer) {
	t.Helper()
	err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, _, err := loadRegistrationCredentialSource(ctx, tx, "app-e9a-missing-taxpayer"); err == nil ||
			!strings.Contains(err.Error(), "incomplete") {
			t.Fatalf("incomplete registration source error = %v", err)
		}
		if _, _, err := loadTaxTypeCredentialSource(ctx, tx, "typereg-e9a-nodate"); err == nil ||
			!strings.Contains(err.Error(), "incomplete") {
			t.Fatalf("incomplete tax type source error = %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("check incomplete credential sources: %v", err)
	}
}

func e9aAssertSourceQueryErrors(t *testing.T, s *testServer) {
	t.Helper()
	if _, err := s.store.Exec(t.Context(), `ALTER TABLE party_application RENAME TO party_application_moved`); err != nil {
		t.Fatalf("rename party_application: %v", err)
	}
	err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := loadRegistrationCredentialSource(ctx, tx, "app-e9a-missing-taxpayer")
		return err
	})
	if err == nil {
		t.Fatal("registration query error = nil, want error")
	}
	if _, err := s.store.Exec(t.Context(), `ALTER TABLE type_registration RENAME TO type_registration_moved`); err != nil {
		t.Fatalf("rename type_registration: %v", err)
	}
	err = s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := loadTaxTypeCredentialSource(ctx, tx, "typereg-e9a-nodate")
		return err
	})
	if err == nil {
		t.Fatal("tax type query error = nil, want error")
	}
	if err := e9aEventlessReceipt(t, s); err == nil {
		t.Fatal("consumer missing source tables = nil, want error")
	}
}

func TestE9aCredentialConsumerApplyEdgePaths(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	signer, err := credential.NewSigner(s.pack)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}
	consumer := NewCredentialConsumer(s.store, s.clock, signer)
	err = s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx,
			`INSERT INTO party_application
			 (reference, kind, purpose, state, owner, source, maker, office, pack_version,
			  revision, lineage, created_at, updated_at, taxpayer_ref)
			 VALUES ('app-e9a-blank-taxpayer', 'individual', 'full', 'draft', 'owner', 'self_service',
			         'principal-maker-a', 'A', 'EXAMPLE-1', 1, 'app-e9a-blank-taxpayer', $1, $1, '')`, fixedInstant); err != nil {
			return err
		}
		badEvent := outbox.Event{
			ID: "evt-e9a-bad-apply", Type: outbox.EventType(ActionCompleted), Time: fixedInstant,
			Data: outbox.TransitionData{Action: "unknown_action", Target: "app-e9a-blank-taxpayer"},
		}
		if err := consumer.apply(ctx, tx, outbox.DestinationCredentials, badEvent); err == nil {
			t.Fatal("apply with unsupported action = nil, want error")
		}
		blankEvent := outbox.Event{
			ID: "evt-e9a-blank-apply", Type: outbox.EventType(ActionCompleted), Time: fixedInstant,
			Data: outbox.TransitionData{Action: ActionCompleted, Target: "app-e9a-blank-taxpayer"},
		}
		return consumer.apply(ctx, tx, outbox.DestinationCredentials, blankEvent)
	})
	if err != nil {
		t.Fatalf("apply edge paths: %v", err)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM issued_credential WHERE issuance_key = $1`, "registration:evt-e9a-blank-apply"); got != 0 {
		t.Fatalf("credential rows for blank taxpayer = %d, want 0", got)
	}
}

func TestE9aCredentialConsumerSignAndStoreErrors(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000983", "Pia", "Pine", "500000.00", []any{})
	event := e9aEvent(t, s, ActionCompleted, app.Reference)
	broken := NewCredentialConsumer(s.store, s.clock, &credential.Signer{})
	if err := broken.Receive(t.Context(), outbox.DestinationCredentials, event); err == nil ||
		!strings.Contains(err.Error(), "credential signer unavailable") {
		t.Fatalf("broken signer error = %v", err)
	}
	signer, err := credential.NewSigner(s.pack)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}
	storeErr := NewCredentialConsumer(s.store, s.clock, signer)
	if _, err := s.store.Exec(t.Context(), `ALTER TABLE issued_credential RENAME TO issued_credential_gone`); err != nil {
		t.Fatalf("rename issued_credential: %v", err)
	}
	if err := storeErr.Receive(t.Context(), outbox.DestinationCredentials, event); err == nil {
		t.Fatal("credential store failure = nil, want error")
	}
}

func e9aEventlessReceipt(t *testing.T, s *testServer) error {
	t.Helper()
	signer, err := credential.NewSigner(s.pack)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}
	consumer := NewCredentialConsumer(s.store, clock.NewFixedClock(fixedInstant), signer)
	return consumer.Receive(t.Context(), outbox.DestinationCredentials, outbox.Event{
		ID: "evt-e9a-moved-sources", Type: outbox.EventType(ActionCompleted), Time: fixedInstant,
		Data: outbox.TransitionData{Action: ActionCompleted, Target: "app-e9a-missing-taxpayer"},
	})
}

func TestCredentialActivationRacingDeregistration(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000982", "Owen", "Oak")
	s := fx.s
	signer, err := credential.NewSigner(s.pack)
	if err != nil {
		t.Fatal(err)
	}
	consumer := e9aConsumer(t, s, signer)
	event := e9aEvent(t, s, ActionTypeRegistrationActivated, fx.vat.Reference)
	req := e4cProposeDeregistration(t, fx, "CESS-301")
	path := taxpayerStatusDecisionPath(fx.app.Taxpayer.TIN, req.Reference, "approve")
	body := actionBody(t, 1, "clearance cleared")
	var approval *httptest.ResponseRecorder
	var deliveryErr error
	storetest.RaceOnRow(t, s.store, `SELECT reference FROM taxpayer WHERE reference=$1 FOR UPDATE`, fx.app.TaxpayerRef,
		func() {
			approval = s.request(t, tokenCheckerA, http.MethodPost, path, body, "")
		}, func() {
			deliveryErr = consumer.Receive(t.Context(), outbox.DestinationCredentials, event)
		})
	assertStatus(t, approval, http.StatusOK)
	if deliveryErr != nil {
		t.Fatal(deliveryErr)
	}
	r9cAssertTypesClosed(t, s, []string{fx.vat.Reference}, "2026-06-18", "closed registration")
	requireRows(t, s, "credentials issued after closure", 0,
		`SELECT count(*) FROM issued_credential WHERE taxpayer=$1`, fx.app.TaxpayerRef)
}
