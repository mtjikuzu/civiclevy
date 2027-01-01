package wiring

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	ledger "github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/simulated/accounting"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	wiringHandoffReference = "HND-000001"
	wiringPostReference    = "RET-000001/v1/post/1"
	wiringReturnReference  = "RET-000001"
	wiringCurrency         = "example"
	wiringAmount           = "42500.00"
	wiringRegistration     = "CLREG-0000000000000001"
	wiringTaxpayer         = "TP-000001"
)

type accountingMutableClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *accountingMutableClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *accountingMutableClock) Set(at time.Time) {
	c.mu.Lock()
	c.at = at
	c.mu.Unlock()
}

func openAccountingModuleStores(t *testing.T) (string, *store.Store, *store.Store, *store.Store) {
	t.Helper()
	base, registry, filingStore := openModuleStores(t)
	accountingStore, err := OpenAccountingStore(t.Context(), base)
	if err != nil {
		t.Fatalf("open Accounting store: %v", err)
	}
	t.Cleanup(accountingStore.Close)
	if err := accountingStore.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatalf("apply Accounting runtime grants: %v", err)
	}
	return base, registry, filingStore, accountingStore
}

func newAccountingDispatcher(t *testing.T, dir string, c clock.Clock) (*store.Store, *store.Store, *store.Store, *delivery.Dispatcher) {
	t.Helper()
	_, registryStore, filingStore, accountingStore := openAccountingModuleStores(t)
	if err := storetest.EnableAccountingSimulation(t.Context(), accountingStore); err != nil {
		t.Fatal(err)
	}
	double := accounting.NewReceiver(accountingStore, c, accounting.WithFixtureDirectory(dir))
	config := applyBuildOptions([]BuildOption{WithHandoffDoubleForTest(double)})
	dispatcher, err := buildEventDeliveryWithModules(registryStore,
		deliveryModuleStores{filing: filingStore, accounting: accountingStore, handoffDouble: config.handoffDouble},
		c, func(string) string { return "" }, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatalf("build event delivery: %v", err)
	}
	return registryStore, filingStore, accountingStore, dispatcher
}

func writeAccountingFixture(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatalf("write fixture %s: %v", name, err)
	}
}

func accountingHandoffRequest(t *testing.T) filing.HandoffRequestInput {
	t.Helper()
	return filing.HandoffRequestInput{
		HandoffReference:      wiringHandoffReference,
		RegistrationReference: wiringRegistration,
		TaxpayerReference:     wiringTaxpayer,
		TaxType:               "vat",
		ReturnReference:       wiringReturnReference,
		ReturnType:            "vat_return",
		PeriodStart:           "2026-12-01",
		PeriodEnd:             "2027-01-01",
		Cause:                 filing.HandoffCauseFirstPosting,
		Entries: []filing.HandoffEntryInput{{
			Kind:      filing.HandoffEntryPost,
			VersionNo: 1,
			Sequence:  1,
			Amount:    wiringAmount,
			Currency:  wiringCurrency,
		}},
		DueDate:          "2027-01-20",
		StatutoryDueDate: "2027-01-20",
		FiledAt:          time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC),
		FiledOn:          "2027-01-05",
		FirstFiledOn:     "2027-01-05",
	}
}

func appendAccountingHandoffEvent(t *testing.T, filingStore *store.Store, id string, sequence int, at time.Time) filing.OutboxEvent {
	t.Helper()
	payload, err := filing.BuildLiabilityHandoffRequested(accountingHandoffRequest(t))
	if err != nil {
		t.Fatalf("build handoff: %v", err)
	}
	event, err := filing.NewEvent(id, filing.ActionLiabilityHandoffRequested,
		payload.RegistrationReference, 1, sequence, at, payload)
	if err != nil {
		t.Fatalf("build handoff event: %v", err)
	}
	if err := filingStore.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, appendErr := filing.Append(ctx, tx, event)
		return appendErr
	}); err != nil {
		t.Fatalf("append handoff event: %v", err)
	}
	return event
}

func seedAccountingOwner(t *testing.T, registryStore *store.Store, instant time.Time) {
	t.Helper()
	for _, statement := range []string{
		`INSERT INTO party_application
		 (reference, kind, purpose, state, owner, source, maker, office, pack_version,
		  revision, created_at, updated_at, lineage)
		 VALUES ('app-wiring-accounting', 'individual', 'full', 'draft', 'principal-owner',
		         'self_service', 'principal-owner', 'A', 'EXAMPLE-1', 1, $1, $1,
		         'app-wiring-accounting')`,
		`INSERT INTO party
		 (reference, application, kind, owner, office, pack_version, revision,
		  display_name, created_at, updated_at)
		 VALUES ('party-wiring-accounting', 'app-wiring-accounting', 'individual',
		         'principal-owner', 'A', 'EXAMPLE-1', 1, 'Wiring Taxpayer', $1, $1)`,
		`INSERT INTO party_profile_version (party, revision, profile, recorded_at)
		 VALUES ('party-wiring-accounting', 1,
		         '{"contact":{"email":"owner@example.test","phone":"+12345678"}}'::jsonb, $1)`,
		`INSERT INTO taxpayer (reference, party, tin, registered_on, status, created_at)
		 VALUES ('TP-000001', 'party-wiring-accounting', '000000991',
		         '2026-12-15', 'active', $1)`,
	} {
		if _, err := registryStore.Exec(t.Context(), statement, instant); err != nil {
			t.Fatalf("seed accounting wiring registry owner: %v", err)
		}
	}
}

func seedAccountingWiringHandoff(t *testing.T, registryStore, filingStore *store.Store, instant time.Time) {
	t.Helper()
	seedAccountingOwner(t, registryStore, instant)
	statements := []string{
		`INSERT INTO registration_view
		 (registration_reference, taxpayer_reference, tax_type, office, state, view_state, revision)
		 VALUES ($1, $2, 'vat', 'A', 'active', 'ready', 1)`,
		`INSERT INTO obligation
		 (reference, registration_reference, return_type, period_start, period_end,
		  opens_on, statutory_due_date, effective_due_date, state)
		 VALUES ('ob-f1u', $1, 'vat_return', '2026-12-01', '2027-01-01',
		         '2026-12-01', '2027-01-20', '2027-01-20', 'filed')`,
		`INSERT INTO tax_return
		 (reference, obligation, registration_reference, return_type,
		  standing_version, latest_version_no, revision)
		 VALUES ($2, 'ob-f1u', $1, 'vat_return', 1, 1, 2)`,
		`INSERT INTO return_version
		 ("return", version_no, kind, state, channel, definition_code,
		  definition_version, content, content_digest, submitted_by,
		  filed_at, filed_on, revision)
		 VALUES ($1, 1, 'original', 'handed_over', 'api', 'vat_return', 1,
		         '{"fields":{}}'::jsonb, repeat('0', 64), 'principal-owner', $2,
		         '2027-01-05', 3)`,
		`INSERT INTO assessment
		 ("return", version_no, outcome, definition_code, definition_version,
		  pack_edition, pack_checksum, engine_version, rule_rows, inputs_digest,
		  computed, declared_tax_due, assessed_tax_due, currency, due_date, filed_on)
		 VALUES ($1, 1, 'passed', 'vat_return', 1, 'EXAMPLE-1', repeat('a', 64), 1,
		         '[]'::jsonb, repeat('b', 64), '{}'::jsonb, 4250000, 4250000,
		         'example', '2027-01-20', '2027-01-05')`,
		`INSERT INTO liability_handoff
		 (reference, "return", registration_reference, cause, state, revision, requested_at)
		 VALUES ('HND-000001', $2, $1, 'first_posting', 'requested', 1, $3)`,
		`INSERT INTO liability_handoff_entry
		 (handoff, sequence, kind, business_reference, version_no, amount, currency, reverses)
		 VALUES ('HND-000001', 1, 'post', 'RET-000001/v1/post/1', 1, 4250000, 'example', '')`,
	}
	for i, statement := range statements {
		var args []any
		switch i {
		case 0:
			args = []any{wiringRegistration, wiringTaxpayer}
		case 1:
			args = []any{wiringRegistration}
		case 2:
			args = []any{wiringRegistration, wiringReturnReference}
		case 3:
			args = []any{wiringReturnReference, instant}
		case 4:
			args = []any{wiringReturnReference}
		case 5:
			args = []any{wiringRegistration, wiringReturnReference, instant}
		default:
			args = nil
		}
		if _, err := filingStore.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("seed accounting wiring handoff statement %d: %v", i+1, err)
		}
	}
}

func assertFilingHandoffPosted(t *testing.T, filingStore *store.Store, wantHandoffRevision int) {
	t.Helper()
	var handoffState, journal, versionState string
	var handoffRevision, versionRevision int
	if err := filingStore.QueryRow(t.Context(), `SELECT
		(SELECT state FROM liability_handoff WHERE reference = 'HND-000001'),
		(SELECT journal_reference FROM liability_handoff WHERE reference = 'HND-000001'),
		(SELECT revision FROM liability_handoff WHERE reference = 'HND-000001'),
		(SELECT state FROM return_version WHERE "return" = $1),
		(SELECT revision FROM return_version WHERE "return" = $1)`,
		wiringReturnReference).Scan(&handoffState, &journal, &handoffRevision,
		&versionState, &versionRevision); err != nil {
		t.Fatalf("read filing handoff posting state: %v", err)
	}
	if handoffState != filing.HandoffStateAcknowledged || journal != "JRN-000001" ||
		handoffRevision != wantHandoffRevision || versionState != filing.ReturnStatePosted ||
		versionRevision != 4 {
		t.Fatalf("filing handoff posting = %s journal=%s rev=%d version=%s rev=%d",
			handoffState, journal, handoffRevision, versionState, versionRevision)
	}
	var posted int
	if err := filingStore.QueryRow(t.Context(), `SELECT count(*) FROM outbox
		WHERE event_type = $1`, filing.EventType(filing.ActionLiabilityPosted)).Scan(&posted); err != nil {
		t.Fatalf("count liability_posted events: %v", err)
	}
	if posted != 1 {
		t.Fatalf("liability_posted events = %d, want 1", posted)
	}
}

func insertAccountingAcknowledgement(t *testing.T, st *store.Store,
	eventID, handoffRef string, references []string, journal string, at time.Time,
) string {
	t.Helper()
	var sequence int
	if err := st.QueryRow(t.Context(), `SELECT nextval('accounting.outbox_sequence_seq')`).Scan(&sequence); err != nil {
		t.Fatalf("next accounting outbox sequence: %v", err)
	}
	event, err := accountingcontract.NewEvent(eventID, accounting.ActionLiabilityHandoffAcknowledged,
		handoffRef, 1, sequence, at, accounting.LiabilityHandoffAcknowledged{
			SchemaID:           accounting.SchemaLiabilityHandoffAcknowledged,
			SchemaVersion:      1,
			HandoffReference:   handoffRef,
			BusinessReferences: references,
			JournalReference:   journal,
			AcknowledgedAt:     at,
		})
	if err != nil {
		t.Fatalf("build accounting acknowledgement event: %v", err)
	}
	envelope, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("encode accounting acknowledgement envelope: %v", err)
	}
	if _, err := st.Exec(t.Context(), `INSERT INTO accounting.outbox
		(event_id, specversion, event_type, source, subject, revision, sequence,
		 event_time, data, envelope)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		event.ID, event.SpecVersion, event.Type, event.Source, event.Subject,
		event.Revision, event.Sequence, event.Time, []byte(event.Data), envelope); err != nil {
		t.Fatalf("insert accounting acknowledgement outbox row: %v", err)
	}
	return event.ID
}

func accountingJournalCount(t *testing.T, st *store.Store) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM accounting.journal`).Scan(&count); err != nil {
		t.Fatalf("count accounting journal: %v", err)
	}
	return count
}

func accountingOutboxCount(t *testing.T, st *store.Store, action string) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM accounting.outbox WHERE event_type = $1`,
		accountingcontract.EventType(action)).Scan(&count); err != nil {
		t.Fatalf("count accounting outbox: %v", err)
	}
	return count
}

func assertAccountingDispatch(t *testing.T, dispatcher *delivery.Dispatcher, acknowledged, failed int) {
	t.Helper()
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil || result.Acknowledged != acknowledged || result.Failed != failed ||
		result.DeadLettered != 0 {
		t.Fatalf("DispatchDue = %+v, %v; want ack=%d failed=%d dead=0",
			result, err, acknowledged, failed)
	}
}

func assertAccountingDelivery(t *testing.T, dispatcher *delivery.Dispatcher,
	eventID, state string, attempts int, errorText string,
) {
	t.Helper()
	record, found, err := dispatcher.Delivery(t.Context(), accounting.Destination, eventID)
	if err != nil || !found || record.State != state || record.Attempts != attempts {
		t.Fatalf("delivery for %s = %+v found=%v err=%v; want state=%s attempts=%d",
			eventID, record, found, err, state, attempts)
	}
	if errorText != "" && !strings.Contains(record.LastError, errorText) {
		t.Fatalf("delivery last error = %q, want containing %q", record.LastError, errorText)
	}
}

func assertAccountingJournalRows(t *testing.T, st *store.Store, want int) {
	t.Helper()
	if got := accountingJournalCount(t, st); got != want {
		t.Fatalf("journal rows = %d, want %d", got, want)
	}
}

func assertAccountingOutboxRows(t *testing.T, st *store.Store, action string, want int) {
	t.Helper()
	if got := accountingOutboxCount(t, st, action); got != want {
		t.Fatalf("%s events = %d, want %d", action, got, want)
	}
}

func TestAccountingReceiverUnavailableThenRetriedThroughProductionWiring(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeAccountingFixture(t, dir, "unavailable", []byte("1"))
	instant := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	c := &accountingMutableClock{at: instant}
	registryStore, filingStore, accountingStore, dispatcher := newAccountingDispatcher(t, dir, c)
	seedAccountingWiringHandoff(t, registryStore, filingStore, instant)
	event := appendAccountingHandoffEvent(t, filingStore, "evt-handoff-wiring-unavailable", 1, instant)

	assertAccountingDispatch(t, dispatcher, 0, 1)
	assertAccountingDelivery(t, dispatcher, event.ID, delivery.StatePending, 1, "accounting unavailable")
	assertAccountingJournalRows(t, accountingStore, 0)
	assertAccountingOutboxRows(t, accountingStore, accounting.ActionLiabilityHandoffAcknowledged, 0)
	c.Set(instant.Add(time.Hour))
	assertAccountingDispatch(t, dispatcher, 0, 1)
	assertNoAssessmentNotice(t, filingStore, registryStore)

	if err := os.Remove(filepath.Join(dir, "unavailable")); err != nil {
		t.Fatalf("remove unavailable fixture: %v", err)
	}
	c.Set(instant.Add(time.Hour + 2*time.Minute))
	assertAccountingDispatch(t, dispatcher, 1, 0)
	assertAccountingDelivery(t, dispatcher, event.ID, delivery.StateAcknowledged, 3, "")
	assertAccountingJournalRows(t, accountingStore, 1)
	assertAccountingOutboxRows(t, accountingStore, accounting.ActionLiabilityHandoffAcknowledged, 1)
	assertAccountingDispatch(t, dispatcher, 1, 0)
	assertFilingHandoffPosted(t, filingStore, 2)
	assertAccountingDispatch(t, dispatcher, 1, 0)
	assertAssessmentNoticeOnce(t, filingStore, registryStore)
	assertAccountingDispatch(t, dispatcher, 0, 0)
	assertAccountingJournalRows(t, accountingStore, 1)
	assertAccountingSourceDescriptor(t, accountingStore)
}

func assertNoAssessmentNotice(t *testing.T, filingStore, registryStore *store.Store) {
	t.Helper()
	if got := countRows(t, filingStore,
		`SELECT count(*) FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionFilingAssessmentNotice)); got != 0 {
		t.Fatalf("assessment notice events = %d, want 0 before acknowledgement", got)
	}
	if got := countRows(t, registryStore,
		`SELECT count(*) FROM owner_notice WHERE family = 'filing_assessment_notice'`); got != 0 {
		t.Fatalf("assessment notices = %d, want 0 before acknowledgement", got)
	}
}

func assertAssessmentNoticeOnce(t *testing.T, filingStore, registryStore *store.Store) {
	t.Helper()
	if got := countRows(t, filingStore,
		`SELECT count(*) FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionFilingAssessmentNotice)); got != 1 {
		t.Fatalf("assessment notice events = %d, want 1", got)
	}
	var channel, recipient, body, noticeNumber string
	if err := registryStore.QueryRow(t.Context(),
		`SELECT COALESCE(channel,''), COALESCE(recipient,''), COALESCE(body,''),
		        COALESCE(notice_number,'')
		 FROM owner_notice WHERE family = 'filing_assessment_notice'`).
		Scan(&channel, &recipient, &body, &noticeNumber); err != nil {
		t.Fatalf("read assessment notice: %v", err)
	}
	if channel != "email" || recipient != "owner@example.test" ||
		noticeNumber != "notice-000001" {
		t.Fatalf("assessment notice = %s/%s number=%s",
			channel, recipient, noticeNumber)
	}
	for _, want := range []string{"42500.00", "2026-12-01", "2027-01-01", "version 1", "2027-01-20"} {
		if !strings.Contains(body, want) {
			t.Errorf("assessment notice body %q does not contain %q", body, want)
		}
	}
}

func countRows(t *testing.T, st *store.Store, query string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := st.QueryRow(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return count
}

func assertAccountingSourceDescriptor(t *testing.T, accountingStore *store.Store) {
	t.Helper()
	source := accountingOutboxSource(accountingStore, nil)
	if source.Name != accountingcontract.SourceName || source.CloudEventsSource != accountingcontract.Source ||
		source.Store != accountingStore ||
		source.Tables.Outbox != "accounting.outbox" ||
		source.Tables.Deliveries != "accounting.event_delivery" ||
		source.Tables.Attempts != "accounting.event_delivery_attempt" ||
		source.Tables.DeadLetters != "accounting.event_dead_letter" {
		t.Fatalf("accounting outbox source = %+v", source)
	}
	if _, err := source.Decode([]byte(`{`)); err == nil {
		t.Fatal("Decode malformed accounting envelope = nil, want error")
	}
	assertAccountingAckEnvelope(t, accountingStore, source)
}

func assertAccountingAckEnvelope(t *testing.T, accountingStore *store.Store, source delivery.Source) {
	t.Helper()
	var envelope []byte
	if err := accountingStore.QueryRow(t.Context(),
		`SELECT envelope FROM accounting.outbox LIMIT 1`).Scan(&envelope); err != nil {
		t.Fatalf("read accounting envelope: %v", err)
	}
	decoded, err := source.Decode(envelope)
	if err != nil {
		t.Fatalf("Decode accounting envelope: %v", err)
	}
	if decoded.ID == "" || decoded.Source != accountingcontract.Source ||
		decoded.Action != accounting.ActionLiabilityHandoffAcknowledged || decoded.PayloadError != nil {
		t.Fatalf("decoded accounting event = %+v", decoded)
	}
}

func TestAccountingFixtureRefusalAndRegistryTaskRoutingThroughWiring(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeAccountingFixture(t, dir, "refuse.json",
		[]byte(`{"`+wiringPostReference+`":"account_closed"}`))
	instant := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(instant)
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	registryStore, filingStore, accountingStore, dispatcher := newAccountingDispatcher(t, dir, c)
	seedAccountingWiringHandoff(t, registryStore, filingStore, instant)
	handoff := appendAccountingHandoffEvent(t, filingStore, "evt-handoff-wiring-refused", 1, instant)

	assertFixtureRefusal(t, dispatcher, accountingStore, handoff.ID)
	var owners []domain.OfficeSubject
	err = accountingStore.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ ONLY"); err != nil {
			return err
		}
		var err error
		owners, err = accountingSubjects(filingStore)(ctx, tx, wiringHandoffReference, "")
		return err
	})
	if err != nil || len(owners) != 1 || owners[0].Taxpayer != wiringTaxpayer || owners[0].Registration != wiringRegistration {
		t.Fatalf("refusal assignment = %+v, %v", owners, err)
	}
	assertFilingHandoffRefused(t, dispatcher, filingStore)
	assertNoAssessmentNotice(t, filingStore, registryStore)
	if err := os.Remove(filepath.Join(dir, "refuse.json")); err != nil {
		t.Fatalf("remove refuse fixture: %v", err)
	}
	assertSupervisorRetry(t, filingStore, pack, c)
	assertAcceptedAfterFixtureRemoval(t, dispatcher, accountingStore)
	assertRegistryTaskStillRouted(t, registryStore, accountingStore, dispatcher, instant)
	assertFilingHandoffPosted(t, filingStore, 4)
}

func assertFilingHandoffRefused(t *testing.T, dispatcher *delivery.Dispatcher,
	filingStore *store.Store,
) {
	t.Helper()
	assertAccountingDispatch(t, dispatcher, 1, 0)
	var state, reason, versionState string
	if err := filingStore.QueryRow(t.Context(), `SELECT
		(SELECT state FROM liability_handoff WHERE reference = 'HND-000001'),
		(SELECT refusal_reason FROM liability_handoff WHERE reference = 'HND-000001'),
		(SELECT state FROM return_version WHERE "return" = $1)`,
		wiringReturnReference).Scan(&state, &reason, &versionState); err != nil {
		t.Fatalf("read refused handoff state: %v", err)
	}
	if state != filing.HandoffStateRefused || reason != "account_closed" ||
		versionState != filing.ReturnStateHandedOver {
		t.Fatalf("refused handoff = %s %q version %s", state, reason, versionState)
	}
}

func assertSupervisorRetry(t *testing.T, filingStore *store.Store,
	pack *countrypack.Pack, c clock.Clock,
) {
	t.Helper()
	supervisor := auth.Principal{
		ID: "principal-supervisor-a", Roles: []auth.Role{auth.RoleSupervisor},
		Office: "A", Offices: []auth.Office{"A"},
	}
	view, err := filing.NewHandoffService(filingStore, pack, c).Retry(
		t.Context(), supervisor, wiringHandoffReference)
	if err != nil {
		t.Fatalf("retry refused handoff: %v", err)
	}
	if view.State != filing.HandoffStateRequested || view.Attempts != 1 ||
		view.Revision != 3 || view.RefusalReason != "" {
		t.Fatalf("retried handoff view = %+v", view)
	}
}

func assertFixtureRefusal(t *testing.T, dispatcher *delivery.Dispatcher, accountingStore *store.Store, handoffID string) {
	t.Helper()
	assertAccountingDispatch(t, dispatcher, 1, 0)
	assertAccountingJournalRows(t, accountingStore, 0)
	assertAccountingOutboxRows(t, accountingStore, accounting.ActionLiabilityHandoffRefused, 1)
	assertAccountingDelivery(t, dispatcher, handoffID, delivery.StateAcknowledged, 1, "")
	var refusalData []byte
	if err := accountingStore.QueryRow(t.Context(),
		`SELECT data FROM accounting.outbox WHERE event_type = $1`,
		accountingcontract.EventType(accounting.ActionLiabilityHandoffRefused)).Scan(&refusalData); err != nil {
		t.Fatalf("read refusal payload: %v", err)
	}
	var refusal accounting.LiabilityHandoffRefused
	if err := json.Unmarshal(refusalData, &refusal); err != nil {
		t.Fatalf("decode refusal payload: %v", err)
	}
	if refusal.HandoffReference != wiringHandoffReference || refusal.Reason != "account_closed" {
		t.Fatalf("refusal payload = %+v", refusal)
	}
}

func assertAcceptedAfterFixtureRemoval(t *testing.T, dispatcher *delivery.Dispatcher, accountingStore *store.Store) {
	t.Helper()
	assertAccountingDispatch(t, dispatcher, 1, 0)
	assertAccountingJournalRows(t, accountingStore, 1)
	assertAccountingOutboxRows(t, accountingStore, accounting.ActionLiabilityHandoffAcknowledged, 1)
}

func assertRegistryTaskStillRouted(t *testing.T, registryStore, accountingStore *store.Store,
	dispatcher *delivery.Dispatcher, instant time.Time,
) {
	t.Helper()
	taskEvent := appendAccountingTaskEvent(t, registryStore, instant)
	assertAccountingDispatch(t, dispatcher, 2, 0)
	var applied int
	if err := registryStore.QueryRow(t.Context(),
		`SELECT count(*) FROM receiver_applied_change WHERE receiver = $1 AND event_id = $2`,
		outbox.TaskDestinationAccounting, taskEvent.ID).Scan(&applied); err != nil {
		t.Fatalf("count task applied rows: %v", err)
	}
	if applied != 1 {
		t.Fatalf("task applied rows = %d, want 1", applied)
	}
	assertAccountingJournalRows(t, accountingStore, 1)
}

func appendAccountingTaskEvent(t *testing.T, registryStore *store.Store, instant time.Time) outbox.Event {
	t.Helper()
	var taskEvent outbox.Event
	err := registryStore.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var appendErr error
		taskEvent, appendErr = outbox.AppendTaskEvent(ctx, tx, outbox.TaskEvent{
			SchemaVersion:  outbox.TaskEventSchemaVersion,
			TaskID:         11,
			Destination:    outbox.TaskDestinationAccounting,
			IdempotencyKey: "task-accounting-wiring",
			OrderingKey:    "case:accounting-wiring",
			Payload: outbox.TaskPayload{
				CaseReference: "case-accounting-wiring",
				Action:        "refund",
				Deadline:      instant.Add(48 * time.Hour),
			},
			Time: instant,
		})
		return appendErr
	})
	if err != nil {
		t.Fatalf("append task event: %v", err)
	}
	return taskEvent
}

func TestFilingDeadLettersUnmatchedAccountingAcknowledgementThroughProductionWiring(t *testing.T) {
	t.Parallel()
	_, registryStore, filingStore, accountingStore := openAccountingModuleStores(t)
	instant := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(instant)
	env := map[string]string{"CIVICLEVY_DELIVERY_MAX_ATTEMPTS": "1"}
	dispatcher, err := buildEventDeliveryWithModules(registryStore,
		deliveryModuleStores{filing: filingStore, accounting: accountingStore},
		c, func(key string) string { return env[key] }, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatalf("build event delivery: %v", err)
	}
	eventID := insertAccountingAcknowledgement(t, accountingStore,
		"evt-ack-unknown-handoff", "HND-MISSING", []string{wiringPostReference},
		"JRN-000001", instant)
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("DispatchDue: %v", err)
	}
	if result.DeadLettered != 1 || result.Acknowledged != 0 || result.Failed != 0 {
		t.Fatalf("DispatchDue = %+v, want one dead letter", result)
	}
	var letters int
	if err := accountingStore.QueryRow(t.Context(),
		`SELECT count(*) FROM accounting.event_dead_letter WHERE event_id = $1`,
		eventID).Scan(&letters); err != nil {
		t.Fatalf("count accounting dead letters: %v", err)
	}
	if letters != 1 {
		t.Fatalf("accounting dead letters for %s = %d, want 1", eventID, letters)
	}
	var lastError string
	if err := accountingStore.QueryRow(t.Context(),
		`SELECT last_error FROM accounting.event_dead_letter WHERE event_id = $1`,
		eventID).Scan(&lastError); err != nil {
		t.Fatalf("read accounting dead letter error: %v", err)
	}
	if !strings.Contains(lastError, "names no handoff") {
		t.Fatalf("dead letter last_error = %q, want unknown handoff refusal", lastError)
	}
	var inbox int
	if err := filingStore.QueryRow(t.Context(),
		`SELECT count(*) FROM filing.inbox_event`).Scan(&inbox); err != nil {
		t.Fatalf("count filing inbox events: %v", err)
	}
	if inbox != 0 {
		t.Fatalf("filing inbox events after unmatchable acknowledgement = %d, want 0", inbox)
	}
}

func TestOpenAccountingStoreSessionAndBoundary(t *testing.T) {
	t.Parallel()
	base, _, filingStore, accountingStore := openAccountingModuleStores(t)
	var currentUser, schema, path string
	if err := accountingStore.QueryRow(t.Context(),
		`SELECT current_user, current_schema(), current_setting('search_path')`,
	).Scan(&currentUser, &schema, &path); err != nil {
		t.Fatalf("Accounting session identity: %v", err)
	}
	if currentUser != ledger.RuntimeRole || schema != ledger.Schema || path != "accounting, core" {
		t.Fatalf("Accounting session = %s/%s/%s", currentUser, schema, path)
	}
	var count int
	if err := accountingStore.QueryRow(t.Context(), `SELECT count(*) FROM accounting.journal`).Scan(&count); err != nil {
		t.Fatalf("Accounting role reads own journal: %v", err)
	}
	err := accountingStore.QueryRow(t.Context(), `SELECT count(*) FROM registry.taxpayer`).Scan(&count)
	if !permissionDenied(err) {
		t.Fatalf("Accounting role reads registry.taxpayer = %v, want permission denied", err)
	}
	err = accountingStore.QueryRow(t.Context(), `SELECT count(*) FROM filing.marker`).Scan(&count)
	if !permissionDenied(err) {
		t.Fatalf("Accounting role reads filing.marker = %v, want permission denied", err)
	}
	err = filingStore.QueryRow(t.Context(), `SELECT count(*) FROM accounting.journal`).Scan(&count)
	if !permissionDenied(err) {
		t.Fatalf("Filing role reads accounting.journal = %v, want permission denied", err)
	}
	admin := connectURL(t, base)
	assertAccountingCoreAccess(t, admin, accountingStore)
	if owner := queryString(t, admin, `SELECT pg_get_userbyid(nspowner) FROM pg_namespace WHERE nspname = 'accounting'`); owner != "civiclevy_owner" {
		t.Fatalf("accounting schema owner = %q, want civiclevy_owner", owner)
	}
	if queryBool(t, admin, `SELECT has_schema_privilege('civiclevy_filing_runtime', 'accounting', 'USAGE')`) {
		t.Fatal("Filing role has USAGE on accounting")
	}
	if queryBool(t, admin, `SELECT has_schema_privilege('civiclevy_accounting_runtime', 'filing', 'USAGE')`) {
		t.Fatal("Accounting role has USAGE on filing")
	}
}

func queryString(t *testing.T, conn *pgx.Conn, query string, args ...any) string {
	t.Helper()
	var value string
	if err := conn.QueryRow(t.Context(), query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

func assertAccountingCoreAccess(t *testing.T, admin *pgx.Conn, st *store.Store) {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(), "SELECT count(*) FROM core.audit_record").Scan(&count); err != nil {
		t.Fatalf("Accounting cannot read core audit records: %v", err)
	}
	// Compare each grant, including append-only limits and future objects.
	const differences = `WITH objects AS (
		SELECT oid, nspacl AS acl FROM pg_namespace WHERE nspname = 'core'
		UNION ALL SELECT oid, relacl FROM pg_class WHERE relnamespace = 'core'::regnamespace
		UNION ALL SELECT oid, proacl FROM pg_proc WHERE pronamespace = 'core'::regnamespace
		UNION ALL SELECT oid, defaclacl FROM pg_default_acl WHERE defaclnamespace = 'core'::regnamespace
	)
	SELECT count(*) FROM (
		SELECT oid, privilege_type, is_grantable FROM objects, aclexplode(acl)
		WHERE grantee IN ($1::regrole, $2::regrole)
		GROUP BY oid, privilege_type, is_grantable
		HAVING count(DISTINCT grantee) <> 2
	) AS unmatched`
	if n := queryCount(t, admin, differences, ledger.RuntimeRole, filing.RuntimeRole); n != 0 {
		t.Errorf("Accounting and Filing differ on %d core privileges", n)
	}
}

func TestBankStatementUploadLimitSetting(t *testing.T) {
	t.Parallel()
	got, err := bankStatementUploadLimit(func(string) string { return "" })
	if err != nil || got != ledger.DefaultBankStatementUploadLimit {
		t.Fatalf("default bank statement upload limit = %d, %v; want %d", got, err, ledger.DefaultBankStatementUploadLimit)
	}
	got, err = bankStatementUploadLimit(func(key string) string {
		if key == BankStatementUploadLimitEnv {
			return "2097152"
		}
		return ""
	})
	if err != nil || got != 2<<20 {
		t.Fatalf("configured bank statement upload limit = %d, %v; want 2097152", got, err)
	}
	for _, value := range []string{"0", "-1", "many"} {
		if _, err := bankStatementUploadLimit(func(string) string { return value }); err == nil {
			t.Fatalf("bank statement upload limit %q = nil error, want refusal", value)
		}
	}
}
