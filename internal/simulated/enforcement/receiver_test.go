package enforcement_test

import (
	"encoding/json"
	"errors"
	"io/fs"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/simulated/enforcement"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

var enforcementInstant = time.Date(2027, 5, 24, 9, 0, 0, 0, time.UTC)

const (
	testCaseRequestReference   = "NFR-000001"
	testSecondRequestReference = "NFR-000002"
	testObligationReference    = "OBL-000001"
	testReliefHoldReference    = "HOLD-000001"
	testRegistrationReference  = "CLREG-0000000000000001"
	testTaxpayerReference      = "TP-000001"
)

func openEnforcementTestStore(t *testing.T) *store.Store {
	t.Helper()
	base := storetest.MigratedURL(t)
	ctx := t.Context()
	registry, err := store.New(ctx, base)
	if err != nil {
		t.Fatalf("open registry store: %v", err)
	}
	t.Cleanup(registry.Close)
	if err := registry.Init(ctx); err != nil {
		t.Fatalf("apply registry migrations: %v", err)
	}
	st, err := store.New(ctx, base,
		store.WithSchema(enforcement.Schema),
		store.WithRuntimeRole(enforcement.RuntimeRole),
		store.WithVersionTable(enforcement.VersionTable),
		store.WithMigrations(enforcement.Migrations()),
		store.WithSchemaBootstrap(enforcement.Schema),
	)
	if err != nil {
		t.Fatalf("open enforcement store: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.Init(ctx); err != nil {
		t.Fatalf("apply enforcement migrations: %v", err)
	}
	return st
}

func caseRequestInput(requestReference string) filing.NonFilerCaseRequestInput {
	return filing.NonFilerCaseRequestInput{
		RequestReference:         requestReference,
		TaxpayerReference:        testTaxpayerReference,
		RegistrationReference:    testRegistrationReference,
		TaxType:                  "vat",
		CollectionActionsBlocked: true,
		RequestedOn:              "2027-05-24",
		Obligations: []filing.NonFilerCaseObligation{{
			Reference:   testObligationReference,
			PeriodStart: "2027-01-01",
			PeriodEnd:   "2027-02-01",
			DueDate:     "2027-02-22",
			DaysOverdue: 91,
		}},
	}
}

func caseRequestPayload(t *testing.T, requestReference string) []byte {
	t.Helper()
	payload, err := filing.BuildNonFilerCaseRequested(caseRequestInput(requestReference))
	if err != nil {
		t.Fatalf("build case request: %v", err)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode case request: %v", err)
	}
	return raw
}

func countRows(t *testing.T, st *store.Store, query string) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(), query).Scan(&count); err != nil {
		t.Fatalf("count rows with %q: %v", query, err)
	}
	return count
}

func TestEnforcementReceiverDeliveredTwiceHoldsOneRequest(t *testing.T) {
	t.Parallel()
	st := openEnforcementTestStore(t)
	receiver := enforcement.NewReceiver(st, clock.NewFixedClock(enforcementInstant))
	raw := caseRequestPayload(t, testCaseRequestReference)

	first, err := receiver.Apply(t.Context(), enforcement.FilingSource, raw)
	if err != nil {
		t.Fatalf("first delivery: %v", err)
	}
	second, err := receiver.Apply(t.Context(), enforcement.FilingSource, raw)
	if err != nil {
		t.Fatalf("second delivery: %v", err)
	}
	if !first.Recorded || second.Recorded || first.RequestReference != testCaseRequestReference ||
		second.RequestReference != testCaseRequestReference {
		t.Fatalf("receipts = %+v / %+v, want first recorded and second duplicate", first, second)
	}
	if got := countRows(t, st, `SELECT count(*) FROM enforcement.case_request`); got != 1 {
		t.Fatalf("case requests = %d, want 1", got)
	}
	assertStoredCaseRequest(t, st)
	if got := countRows(t, st, `SELECT count(*) FROM enforcement.outbox`); got != 0 {
		t.Fatalf("enforcement outbox rows = %d, want 0", got)
	}

	_, err = st.Exec(t.Context(), `INSERT INTO enforcement.case_request
		(request_reference, taxpayer_reference, registration_reference, tax_type,
		 obligations, collection_actions_blocked, requested_on, received_at)
		VALUES ('NFR-000001', 'TP-2', 'CLREG-2', 'vat', '[]'::jsonb, false,
		        '2027-05-24', now())`)
	if err == nil || !strings.Contains(err.Error(), "duplicate key") {
		t.Fatalf("direct duplicate case request = %v, want unique key refusal", err)
	}
}

func assertStoredCaseRequest(t *testing.T, st *store.Store) {
	t.Helper()
	var taxpayer, registration, taxType, requestedOn, obligations string
	var blocked bool
	if err := st.QueryRow(t.Context(), `SELECT taxpayer_reference, registration_reference,
		tax_type, collection_actions_blocked, requested_on, obligations::text
		FROM enforcement.case_request WHERE request_reference = $1`,
		testCaseRequestReference).Scan(&taxpayer, &registration, &taxType, &blocked,
		&requestedOn, &obligations); err != nil {
		t.Fatalf("read stored case request: %v", err)
	}
	if taxpayer != testTaxpayerReference || registration != testRegistrationReference ||
		taxType != "vat" || !blocked || requestedOn != "2027-05-24" {
		t.Fatalf("stored case request = %q/%q/%q/%v/%q",
			taxpayer, registration, taxType, blocked, requestedOn)
	}
	var decoded []map[string]any
	if err := json.Unmarshal([]byte(obligations), &decoded); err != nil || len(decoded) != 1 ||
		decoded[0]["reference"] != testObligationReference || decoded[0]["days_overdue"] != float64(91) {
		t.Fatalf("stored obligations = %q, decode error %v", obligations, err)
	}
}

func TestEnforcementReceiverRecordsDistinctRequestsSeparately(t *testing.T) {
	t.Parallel()
	st := openEnforcementTestStore(t)
	receiver := enforcement.NewReceiver(st, clock.NewFixedClock(enforcementInstant))
	for _, reference := range []string{testCaseRequestReference, testSecondRequestReference} {
		receipt, err := receiver.Apply(t.Context(), enforcement.FilingSource,
			caseRequestPayload(t, reference))
		if err != nil || !receipt.Recorded {
			t.Fatalf("apply %s = %+v, %v", reference, receipt, err)
		}
	}
	if got := countRows(t, st, `SELECT count(*) FROM enforcement.case_request`); got != 2 {
		t.Fatalf("case requests = %d, want 2", got)
	}
}

func TestEnforcementReceiverRefusesMalformedAndUnknownPayloads(t *testing.T) {
	t.Parallel()
	st := openEnforcementTestStore(t)
	receiver := enforcement.NewReceiver(st, clock.NewFixedClock(enforcementInstant))
	cases := []struct {
		name    string
		payload string
		want    error
	}{
		{"not json", `{`, domain.ErrMalformedPayload},
		{"not object", `[]`, domain.ErrMalformedPayload},
		{"missing schema id", `{"schema_version":1}`, domain.ErrMalformedPayload},
		{"non string schema id", `{"schema_id":7,"schema_version":1}`, domain.ErrMalformedPayload},
		{"missing schema version", `{"schema_id":"NonFilerCaseRequested"}`, domain.ErrMalformedPayload},
		{"null schema version", `{"schema_id":"NonFilerCaseRequested","schema_version":null}`, domain.ErrMalformedPayload},
		{"non integer version", `{"schema_id":"NonFilerCaseRequested","schema_version":"1"}`, domain.ErrMalformedPayload},
		{"schema version 99", `{"schema_id":"NonFilerCaseRequested","schema_version":99}`, domain.ErrUnknownVersion},
		{"wrong schema id", `{"schema_id":"Other","schema_version":1}`, domain.ErrMalformedPayload},
		{"missing fields", `{"schema_id":"NonFilerCaseRequested","schema_version":1}`, domain.ErrMalformedPayload},
		{"missing blocked flag", `{"schema_id":"NonFilerCaseRequested","schema_version":1,
			"request_reference":"NFR-1","taxpayer_reference":"TP-1","registration_reference":"CLREG-1",
			"tax_type":"vat","requested_on":"2027-05-24","obligations":[{
			"reference":"OBL-1","period_start":"2027-01-01","period_end":"2027-02-01",
			"due_date":"2027-02-22","days_overdue":91}]}`, domain.ErrMalformedPayload},
		{"obligation missing field", `{"schema_id":"NonFilerCaseRequested","schema_version":1,
			"request_reference":"NFR-1","taxpayer_reference":"TP-1","registration_reference":"CLREG-1",
			"tax_type":"vat","requested_on":"2027-05-24","collection_actions_blocked":false,
			"obligations":[{"reference":"OBL-1"}]}`, domain.ErrMalformedPayload},
		{"obligation not object", `{"schema_id":"NonFilerCaseRequested","schema_version":1,
			"request_reference":"NFR-1","taxpayer_reference":"TP-1","registration_reference":"CLREG-1",
			"tax_type":"vat","requested_on":"2027-05-24","collection_actions_blocked":false,
			"obligations":[1]}`, domain.ErrMalformedPayload},
	}
	for _, tc := range cases {
		if _, err := receiver.Apply(t.Context(), enforcement.FilingSource, []byte(tc.payload)); !errors.Is(err, tc.want) {
			t.Errorf("%s: error = %v, want %v", tc.name, err, tc.want)
		}
	}
	if got := countRows(t, st, `SELECT count(*) FROM enforcement.case_request`); got != 0 {
		t.Fatalf("case requests after malformed payloads = %d, want 0", got)
	}
	if _, err := receiver.Apply(t.Context(), enforcement.FilingSource,
		caseRequestPayload(t, testCaseRequestReference)); err != nil {
		t.Fatalf("valid case request after malformed payloads: %v", err)
	}
}

func TestEnforcementReceiverRefusesCaseRequestFieldProblems(t *testing.T) {
	t.Parallel()
	st := openEnforcementTestStore(t)
	receiver := enforcement.NewReceiver(st, clock.NewFixedClock(enforcementInstant))
	base, err := filing.BuildNonFilerCaseRequested(caseRequestInput(testCaseRequestReference))
	if err != nil {
		t.Fatalf("build base case request: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*filing.NonFilerCaseRequested)
	}{
		{"missing request", func(p *filing.NonFilerCaseRequested) { p.RequestReference = "" }},
		{"missing taxpayer", func(p *filing.NonFilerCaseRequested) { p.TaxpayerReference = "" }},
		{"missing registration", func(p *filing.NonFilerCaseRequested) { p.RegistrationReference = "" }},
		{"missing tax type", func(p *filing.NonFilerCaseRequested) { p.TaxType = "" }},
		{"invalid requested on", func(p *filing.NonFilerCaseRequested) { p.RequestedOn = "2027-5-24" }},
		{"no obligations", func(p *filing.NonFilerCaseRequested) { p.Obligations = nil }},
		{"missing obligation reference", func(p *filing.NonFilerCaseRequested) { p.Obligations[0].Reference = "" }},
		{"invalid period", func(p *filing.NonFilerCaseRequested) {
			p.Obligations[0].PeriodEnd = p.Obligations[0].PeriodStart
		}},
		{"invalid due date", func(p *filing.NonFilerCaseRequested) { p.Obligations[0].DueDate = "2027-02-30" }},
		{"zero days overdue", func(p *filing.NonFilerCaseRequested) { p.Obligations[0].DaysOverdue = 0 }},
		{"duplicate obligation", func(p *filing.NonFilerCaseRequested) {
			p.Obligations = append(p.Obligations, p.Obligations[0])
		}},
	}
	for _, tc := range cases {
		payload := base
		payload.Obligations = append([]filing.NonFilerCaseObligation(nil), base.Obligations...)
		tc.mutate(&payload)
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := receiver.Apply(t.Context(), enforcement.FilingSource, raw); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("%s: error = %v, want malformed-payload", tc.name, err)
		}
	}
	if got := countRows(t, st, `SELECT count(*) FROM enforcement.case_request`); got != 0 {
		t.Fatalf("case requests after field problems = %d, want 0", got)
	}
}

func TestEnforcementReceiverSendEventAndValidation(t *testing.T) {
	t.Parallel()
	st := openEnforcementTestStore(t)
	receiver := enforcement.NewReceiver(st, clock.NewFixedClock(enforcementInstant))
	raw := caseRequestPayload(t, testCaseRequestReference)
	event := delivery.Event{
		ID: "evt-case-1", Source: enforcement.FilingSource,
		Type: enforcement.FilingCaseRequestedType, Data: raw,
	}
	for attempt := range 2 {
		if err := receiver.SendEvent(t.Context(), enforcement.Destination, event); err != nil {
			t.Fatalf("SendEvent %d: %v", attempt, err)
		}
	}
	if got := countRows(t, st, `SELECT count(*) FROM enforcement.case_request`); got != 1 {
		t.Fatalf("case requests = %d, want 1", got)
	}
	if err := receiver.SendEvent(t.Context(), "other", event); err == nil {
		t.Fatal("wrong destination error = nil, want error")
	}
	if err := receiver.SendEvent(t.Context(), enforcement.Destination, delivery.Event{Source: "other"}); err == nil {
		t.Fatal("wrong source error = nil, want error")
	}
	if err := receiver.SendEvent(t.Context(), enforcement.Destination, delivery.Event{
		Source: enforcement.FilingSource, Type: "other",
	}); err == nil {
		t.Fatal("wrong type error = nil, want error")
	}
	if _, err := enforcement.NewReceiver(nil, nil).Apply(t.Context(), enforcement.FilingSource, raw); err == nil {
		t.Fatal("nil store Apply error = nil, want error")
	}
	if _, err := receiver.Apply(t.Context(), "", raw); err == nil {
		t.Fatal("empty source Apply error = nil, want error")
	}
}

func placedHoldInput() enforcement.ReliefHoldInput {
	return enforcement.ReliefHoldInput{
		HoldReference:         testReliefHoldReference,
		RegistrationReference: testRegistrationReference,
		EffectiveAt:           enforcementInstant,
	}
}

func liftedHoldInput() enforcement.ReliefHoldInput {
	return enforcement.ReliefHoldInput{
		HoldReference:     testReliefHoldReference,
		TaxpayerReference: testTaxpayerReference,
		TaxType:           "vat",
		EffectiveAt:       enforcementInstant.Add(24 * time.Hour),
	}
}

func TestEnforcementPlaceAndLiftHoldPublishesOutboxEvents(t *testing.T) {
	t.Parallel()
	st := openEnforcementTestStore(t)
	receiver := enforcement.NewReceiver(st, clock.NewFixedClock(enforcementInstant))
	placed, err := receiver.PlaceHold(t.Context(), placedHoldInput())
	if err != nil {
		t.Fatalf("PlaceHold: %v", err)
	}
	lifted, err := receiver.LiftHold(t.Context(), liftedHoldInput())
	if err != nil {
		t.Fatalf("LiftHold: %v", err)
	}
	if placed.Action() != enforcement.ActionReliefHoldPlaced ||
		lifted.Action() != enforcement.ActionReliefHoldLifted ||
		placed.Source != enforcement.Source || lifted.Source != enforcement.Source ||
		placed.Subject != testRegistrationReference ||
		lifted.Subject != testTaxpayerReference+":vat" ||
		placed.Time != enforcementInstant || !lifted.Time.Equal(enforcementInstant) ||
		placed.Sequence != 1 || lifted.Sequence != 2 {
		t.Fatalf("outbox events = %+v / %+v", placed, lifted)
	}
	if got := countRows(t, st, `SELECT count(*) FROM enforcement.outbox`); got != 2 {
		t.Fatalf("enforcement outbox rows = %d, want 2", got)
	}
	assertOutboxEvent(t, st, placed.ID, enforcement.ActionReliefHoldPlaced)
	assertOutboxEvent(t, st, lifted.ID, enforcement.ActionReliefHoldLifted)
	assertHoldPayloads(t, st)
}

func assertOutboxEvent(t *testing.T, st *store.Store, eventID, action string) {
	t.Helper()
	var raw []byte
	if err := st.QueryRow(t.Context(),
		`SELECT envelope FROM enforcement.outbox WHERE event_id = $1`, eventID).Scan(&raw); err != nil {
		t.Fatalf("read outbox envelope %s: %v", eventID, err)
	}
	event, err := enforcement.DecodeEvent(raw)
	if err != nil {
		t.Fatalf("decode outbox envelope %s: %v", eventID, err)
	}
	if err := event.Validate(); err != nil {
		t.Fatalf("validate outbox event %s: %v", eventID, err)
	}
	if event.Action() != action || event.Source != enforcement.Source {
		t.Fatalf("decoded outbox event = %+v", event)
	}
}

func assertHoldPayloads(t *testing.T, st *store.Store) {
	t.Helper()
	var placedData, liftedData []byte
	if err := st.QueryRow(t.Context(),
		`SELECT data FROM enforcement.outbox WHERE event_type = $1`,
		enforcement.EventType(enforcement.ActionReliefHoldPlaced)).Scan(&placedData); err != nil {
		t.Fatalf("read placed hold data: %v", err)
	}
	if err := st.QueryRow(t.Context(),
		`SELECT data FROM enforcement.outbox WHERE event_type = $1`,
		enforcement.EventType(enforcement.ActionReliefHoldLifted)).Scan(&liftedData); err != nil {
		t.Fatalf("read lifted hold data: %v", err)
	}
	var placed enforcement.ReliefHoldPlaced
	if err := json.Unmarshal(placedData, &placed); err != nil {
		t.Fatalf("decode placed hold data: %v", err)
	}
	var lifted enforcement.ReliefHoldLifted
	if err := json.Unmarshal(liftedData, &lifted); err != nil {
		t.Fatalf("decode lifted hold data: %v", err)
	}
	if placed.SchemaID != enforcement.SchemaReliefHoldPlaced ||
		placed.HoldReference != testReliefHoldReference ||
		placed.RegistrationReference != testRegistrationReference ||
		!placed.EffectiveAt.Equal(enforcementInstant) {
		t.Fatalf("placed hold payload = %+v", placed)
	}
	if lifted.SchemaID != enforcement.SchemaReliefHoldLifted ||
		lifted.TaxpayerReference != testTaxpayerReference || lifted.TaxType != "vat" ||
		!lifted.EffectiveAt.Equal(enforcementInstant.Add(24*time.Hour)) {
		t.Fatalf("lifted hold payload = %+v", lifted)
	}
}

func TestEnforcementHoldPublishersRefuseInvalidInput(t *testing.T) {
	t.Parallel()
	st := openEnforcementTestStore(t)
	receiver := enforcement.NewReceiver(st, clock.NewFixedClock(enforcementInstant))
	zoneInput := placedHoldInput()
	zoneInput.EffectiveAt = time.Date(2027, 5, 24, 11, 0, 0, 0, time.FixedZone("ahead", 2*60*60))
	normalized, err := receiver.PlaceHold(t.Context(), zoneInput)
	if err != nil || !normalized.Time.Equal(enforcementInstant) {
		t.Fatalf("PlaceHold non-UTC input = %+v, %v", normalized, err)
	}
	if got := countRows(t, st, `SELECT count(*) FROM enforcement.outbox`); got != 1 {
		t.Fatalf("outbox rows after non-UTC input = %d, want 1", got)
	}
	cases := []struct {
		name   string
		mutate func(*enforcement.ReliefHoldInput)
	}{
		{"missing hold", func(in *enforcement.ReliefHoldInput) { in.HoldReference = "" }},
		{"no scope", func(in *enforcement.ReliefHoldInput) { in.RegistrationReference = "" }},
		{"both scopes", func(in *enforcement.ReliefHoldInput) {
			in.TaxpayerReference = testTaxpayerReference
			in.TaxType = "vat"
		}},
		{"taxpayer without tax type", func(in *enforcement.ReliefHoldInput) {
			in.RegistrationReference = ""
			in.TaxpayerReference = testTaxpayerReference
		}},
		{"zero effective time", func(in *enforcement.ReliefHoldInput) { in.EffectiveAt = time.Time{} }},
	}
	for _, tc := range cases {
		in := placedHoldInput()
		tc.mutate(&in)
		if _, err := receiver.PlaceHold(t.Context(), in); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("%s PlaceHold error = %v, want malformed", tc.name, err)
		}
		if _, err := receiver.LiftHold(t.Context(), in); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("%s LiftHold error = %v, want malformed", tc.name, err)
		}
	}
	if _, err := enforcement.NewReceiver(nil, nil).PlaceHold(t.Context(), placedHoldInput()); err == nil {
		t.Fatal("nil receiver PlaceHold error = nil, want error")
	}
	if _, err := enforcement.NewReceiver(nil, nil).LiftHold(t.Context(), liftedHoldInput()); err == nil {
		t.Fatal("nil receiver LiftHold error = nil, want error")
	}
	if got := countRows(t, st, `SELECT count(*) FROM enforcement.outbox`); got != 1 {
		t.Fatalf("outbox rows after refused holds = %d, want 1", got)
	}
}

func TestEnforcementOutboxEventValidationAndMigrations(t *testing.T) {
	t.Parallel()
	placed := enforcement.ReliefHoldPlaced{
		SchemaID:              enforcement.SchemaReliefHoldPlaced,
		SchemaVersion:         enforcement.SchemaVersion,
		HoldReference:         testReliefHoldReference,
		RegistrationReference: testRegistrationReference,
		EffectiveAt:           enforcementInstant,
	}
	event, err := enforcement.NewEvent("evt-1", enforcement.ActionReliefHoldPlaced,
		testRegistrationReference, 1, 1, enforcementInstant, placed)
	if err != nil {
		t.Fatalf("NewEvent: %v", err)
	}
	if event.Action() != enforcement.ActionReliefHoldPlaced {
		t.Fatalf("event action = %q", event.Action())
	}
	if got := (enforcement.OutboxEvent{Type: "io.civiclevy.other.x"}).Action(); got != "" {
		t.Fatalf("foreign action = %q, want empty", got)
	}
	if _, err := enforcement.NewEvent("evt-2", "other", "s", 1, 1, enforcementInstant, placed); err == nil {
		t.Fatal("unknown action NewEvent error = nil, want error")
	}
	if _, err := enforcement.NewEvent("evt-3", enforcement.ActionReliefHoldPlaced,
		"s", 1, 1, enforcementInstant, nil); err == nil {
		t.Fatal("nil payload NewEvent error = nil, want error")
	}
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("encode event: %v", err)
	}
	decoded, err := enforcement.DecodeEvent(raw)
	if err != nil || decoded.Validate() != nil {
		t.Fatalf("decoded event = %+v, %v", decoded, err)
	}
	if _, err := enforcement.DecodeEvent([]byte(`{`)); err == nil {
		t.Fatal("DecodeEvent malformed error = nil, want error")
	}
	assertBadEnforcementEvents(t, event)
	entries, err := fs.ReadDir(enforcement.Migrations(), ".")
	if err != nil {
		t.Fatalf("read enforcement migrations: %v", err)
	}
	want := []string{
		"00001_enforcement_schema_roles.sql",
		"00002_enforcement_case_request.sql",
		"00003_enforcement_outbox.sql",
	}
	if len(entries) != len(want) {
		t.Fatalf("enforcement migrations = %v, want %v", entries, want)
	}
	for i, entry := range entries {
		if entry.Name() != want[i] {
			t.Fatalf("enforcement migration %d = %q, want %q", i, entry.Name(), want[i])
		}
	}
	if enforcement.Schema != "enforcement" ||
		enforcement.RuntimeRole != "civiclevy_enforcement_runtime" ||
		enforcement.VersionTable != "enforcement.goose_db_version" {
		t.Fatalf("enforcement constants = %q/%q/%q",
			enforcement.Schema, enforcement.RuntimeRole, enforcement.VersionTable)
	}
}

func assertBadEnforcementEvents(t *testing.T, event enforcement.OutboxEvent) {
	t.Helper()
	badEvents := []struct {
		name   string
		mutate func(*enforcement.OutboxEvent)
		want   error
	}{
		{"source", func(e *enforcement.OutboxEvent) { e.Source = "other" }, nil},
		{"specversion", func(e *enforcement.OutboxEvent) { e.SpecVersion = "0.3" }, domain.ErrMalformedPayload},
		{"type prefix", func(e *enforcement.OutboxEvent) { e.Type = "io.civiclevy.other.x" }, domain.ErrMalformedPayload},
		{"unknown action", func(e *enforcement.OutboxEvent) {
			e.Type = enforcement.EventType("other")
		}, domain.ErrMalformedPayload},
		{"missing id", func(e *enforcement.OutboxEvent) { e.ID = "" }, domain.ErrMalformedPayload},
		{"missing subject", func(e *enforcement.OutboxEvent) { e.Subject = "" }, domain.ErrMalformedPayload},
		{"missing time", func(e *enforcement.OutboxEvent) { e.Time = time.Time{} }, domain.ErrMalformedPayload},
		{"missing sequence", func(e *enforcement.OutboxEvent) { e.Sequence = 0 }, domain.ErrMalformedPayload},
		{"negative revision", func(e *enforcement.OutboxEvent) { e.Revision = -1 }, domain.ErrMalformedPayload},
		{"missing data", func(e *enforcement.OutboxEvent) { e.Data = nil }, domain.ErrMalformedPayload},
		{"malformed data", func(e *enforcement.OutboxEvent) {
			e.Data = json.RawMessage(`[]`)
		}, domain.ErrMalformedPayload},
		{"missing marker", func(e *enforcement.OutboxEvent) { e.Data = json.RawMessage(`{}`) }, domain.ErrMalformedPayload},
		{"wrong schema", func(e *enforcement.OutboxEvent) {
			e.Data = json.RawMessage(`{"schema_id":"Other","schema_version":1}`)
		}, domain.ErrMalformedPayload},
		{"version 99", func(e *enforcement.OutboxEvent) {
			e.Data = json.RawMessage(`{"schema_id":"ReliefHoldPlaced","schema_version":99}`)
		}, domain.ErrUnknownVersion},
	}
	for _, tc := range badEvents {
		candidate := event
		tc.mutate(&candidate)
		err := candidate.Validate()
		if tc.want == nil {
			if err == nil {
				t.Errorf("%s: Validate error = nil, want error", tc.name)
			}
			continue
		}
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: Validate error = %v, want %v", tc.name, err, tc.want)
		}
	}
	if !reflect.DeepEqual(enforcement.EventType(enforcement.ActionReliefHoldLifted),
		"io.civiclevy.enforcement.relief_hold_lifted") {
		t.Fatal("EventType did not build the lifted action type")
	}
}
