package wiring

import (
	"log/slog"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/simulated/enforcement"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func openEnforcementModuleStores(t *testing.T) (string, *store.Store, *store.Store, *store.Store) {
	t.Helper()
	base, registry, filingStore := openModuleStores(t)
	enforcementStore, err := OpenEnforcementStore(t.Context(), base)
	if err != nil {
		t.Fatalf("open Enforcement store: %v", err)
	}
	t.Cleanup(enforcementStore.Close)
	if err := enforcementStore.Init(t.Context()); err != nil {
		t.Fatalf("apply Enforcement migrations: %v", err)
	}
	return base, registry, filingStore, enforcementStore
}

func enforcementCaseRequest(t *testing.T) filing.NonFilerCaseRequested {
	t.Helper()
	payload, err := filing.BuildNonFilerCaseRequested(filing.NonFilerCaseRequestInput{
		RequestReference:         "NFR-000001",
		TaxpayerReference:        "TP-000001",
		RegistrationReference:    wiringRegistration,
		TaxType:                  "vat",
		CollectionActionsBlocked: true,
		RequestedOn:              "2027-05-24",
		Obligations: []filing.NonFilerCaseObligation{{
			Reference:   "OBL-000001",
			PeriodStart: "2027-01-01",
			PeriodEnd:   "2027-02-01",
			DueDate:     "2027-02-22",
			DaysOverdue: 91,
		}},
	})
	if err != nil {
		t.Fatalf("build case request: %v", err)
	}
	return payload
}

func TestEnforcementCaseRequestAndHoldSourceThroughProductionWiring(t *testing.T) {
	t.Parallel()
	_, registryStore, filingStore, enforcementStore := openEnforcementModuleStores(t)
	instant := time.Date(2027, 5, 24, 9, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(instant)
	_, pack := wiringPack(t)
	env := fullEnvironment(t)
	services, err := Build(registryStore, pack, c,
		func(key string) string { return env[key] }, slog.New(slog.DiscardHandler),
		WithFilingStore(filingStore), WithEnforcementStore(enforcementStore))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	payload := enforcementCaseRequest(t)
	event, err := filing.NewEvent("evt-case-wiring", filing.ActionNonFilerCaseRequested,
		payload.RegistrationReference, 1, 1, instant, payload)
	if err != nil {
		t.Fatalf("NewEvent: %v", err)
	}
	if _, err := filing.Append(t.Context(), filingStore, event); err != nil {
		t.Fatalf("append case request event: %v", err)
	}
	assertEnforcementDispatch(t, services.Dispatcher, 1)
	record, found, err := services.Dispatcher.Delivery(t.Context(), enforcement.Destination, event.ID)
	if err != nil || !found || record.State != delivery.StateAcknowledged {
		t.Fatalf("case request delivery = %+v found=%v err=%v", record, found, err)
	}
	if got := assertEnforcementCount(t, enforcementStore,
		`SELECT count(*) FROM enforcement.case_request`); got != 1 {
		t.Fatalf("case requests = %d, want 1", got)
	}
	assertEnforcementDispatch(t, services.Dispatcher, 0)
	if got := assertEnforcementCount(t, enforcementStore,
		`SELECT count(*) FROM enforcement.case_request`); got != 1 {
		t.Fatalf("case requests after second dispatch = %d, want 1", got)
	}
	assertEnforcementHoldSource(t, enforcementStore, c, instant)
}

func assertEnforcementDispatch(t *testing.T, dispatcher *delivery.Dispatcher, acknowledged int) {
	t.Helper()
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil || result.Acknowledged != acknowledged || result.Failed != 0 ||
		result.DeadLettered != 0 {
		t.Fatalf("DispatchDue = %+v, %v; want acknowledged=%d", result, err, acknowledged)
	}
}

func assertEnforcementCount(t *testing.T, st *store.Store, query string) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(), query).Scan(&count); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return count
}

func assertEnforcementHoldSource(t *testing.T, st *store.Store, c clock.Clock, instant time.Time) {
	t.Helper()
	receiver := enforcement.NewReceiver(st, c)
	placed, err := receiver.PlaceHold(t.Context(), enforcement.ReliefHoldInput{
		HoldReference:         "HOLD-000001",
		RegistrationReference: wiringRegistration,
		EffectiveAt:           instant,
	})
	if err != nil {
		t.Fatalf("PlaceHold: %v", err)
	}
	lifted, err := receiver.LiftHold(t.Context(), enforcement.ReliefHoldInput{
		HoldReference:     "HOLD-000001",
		TaxpayerReference: wiringTaxpayer,
		TaxType:           "vat",
		EffectiveAt:       instant,
	})
	if err != nil {
		t.Fatalf("LiftHold: %v", err)
	}
	source := enforcementOutboxSource(st)
	if source.Name != enforcement.SourceName || source.CloudEventsSource != enforcement.Source ||
		source.Store != st ||
		source.Tables.Outbox != "enforcement.outbox" ||
		source.Tables.Deliveries != "enforcement.event_delivery" ||
		source.Tables.Attempts != "enforcement.event_delivery_attempt" ||
		source.Tables.DeadLetters != "enforcement.event_dead_letter" {
		t.Fatalf("enforcement outbox source = %+v", source)
	}
	if _, err := source.Decode([]byte(`{`)); err == nil {
		t.Fatal("Decode malformed enforcement envelope = nil, want error")
	}
	assertEnforcementEnvelope(t, st, source, placed.ID, enforcement.ActionReliefHoldPlaced)
	assertEnforcementEnvelope(t, st, source, lifted.ID, enforcement.ActionReliefHoldLifted)
	if got := assertEnforcementCount(t, st, `SELECT count(*) FROM enforcement.outbox`); got != 2 {
		t.Fatalf("enforcement outbox rows = %d, want 2", got)
	}
}

func assertEnforcementEnvelope(t *testing.T, st *store.Store, source delivery.Source,
	eventID, action string,
) {
	t.Helper()
	var raw []byte
	if err := st.QueryRow(t.Context(),
		`SELECT envelope FROM enforcement.outbox WHERE event_id = $1`, eventID).Scan(&raw); err != nil {
		t.Fatalf("read enforcement envelope %s: %v", eventID, err)
	}
	decoded, err := source.Decode(raw)
	if err != nil {
		t.Fatalf("Decode enforcement envelope %s: %v", eventID, err)
	}
	if decoded.ID != eventID || decoded.Source != enforcement.Source ||
		decoded.Action != action || decoded.PayloadError != nil {
		t.Fatalf("decoded enforcement event = %+v", decoded)
	}
}

func TestOpenEnforcementStoreSessionAndBoundary(t *testing.T) {
	t.Parallel()
	base, _, filingStore, accountingStore := openAccountingModuleStores(t)
	enforcementStore, err := OpenEnforcementStore(t.Context(), base)
	if err != nil {
		t.Fatalf("open Enforcement store: %v", err)
	}
	t.Cleanup(enforcementStore.Close)
	if err := enforcementStore.Init(t.Context()); err != nil {
		t.Fatalf("apply Enforcement migrations: %v", err)
	}
	var currentUser, schema, path string
	if err := enforcementStore.QueryRow(t.Context(),
		`SELECT current_user, current_schema(), current_setting('search_path')`,
	).Scan(&currentUser, &schema, &path); err != nil {
		t.Fatalf("Enforcement session identity: %v", err)
	}
	if currentUser != enforcement.RuntimeRole || schema != enforcement.Schema ||
		path != "enforcement, core" {
		t.Fatalf("Enforcement session = %s/%s/%s", currentUser, schema, path)
	}
	assertEnforcementBoundary(t, base, enforcementStore, filingStore, accountingStore)
}

func assertEnforcementBoundary(t *testing.T, base string, enforcementStore,
	filingStore, accountingStore *store.Store,
) {
	t.Helper()
	var count int
	if err := enforcementStore.QueryRow(t.Context(),
		`SELECT count(*) FROM enforcement.case_request`).Scan(&count); err != nil {
		t.Fatalf("Enforcement role reads own case_request: %v", err)
	}
	for _, tc := range []struct {
		name  string
		query func() error
	}{
		{"registry.taxpayer", func() error {
			return enforcementStore.QueryRow(t.Context(),
				`SELECT count(*) FROM registry.taxpayer`).Scan(&count)
		}},
		{"filing.marker", func() error {
			return enforcementStore.QueryRow(t.Context(),
				`SELECT count(*) FROM filing.marker`).Scan(&count)
		}},
		{"accounting.journal", func() error {
			return enforcementStore.QueryRow(t.Context(),
				`SELECT count(*) FROM accounting.journal`).Scan(&count)
		}},
		{"accounting role reads enforcement", func() error {
			return accountingStore.QueryRow(t.Context(),
				`SELECT count(*) FROM enforcement.case_request`).Scan(&count)
		}},
		{"filing role reads enforcement", func() error {
			return filingStore.QueryRow(t.Context(),
				`SELECT count(*) FROM enforcement.case_request`).Scan(&count)
		}},
	} {
		if !permissionDenied(tc.query()) {
			t.Fatalf("%s = allowed, want permission denied", tc.name)
		}
	}
	admin := connectURL(t, base)
	if owner := queryString(t, admin,
		`SELECT pg_get_userbyid(nspowner) FROM pg_namespace WHERE nspname = 'enforcement'`); owner != "civiclevy_owner" {
		t.Fatalf("enforcement schema owner = %q, want civiclevy_owner", owner)
	}
	for _, role := range []string{"civiclevy_filing_runtime", "civiclevy_accounting_runtime"} {
		if queryBool(t, admin, `SELECT has_schema_privilege($1, 'enforcement', 'USAGE')`, role) {
			t.Fatalf("%s has USAGE on enforcement", role)
		}
	}
	if queryBool(t, admin,
		`SELECT has_schema_privilege('civiclevy_enforcement_runtime', 'filing', 'USAGE')`) ||
		queryBool(t, admin,
			`SELECT has_schema_privilege('civiclevy_enforcement_runtime', 'accounting', 'USAGE')`) {
		t.Fatal("Enforcement role has USAGE outside enforcement")
	}
}
