package filing_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/simulated/accounting"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

const (
	f2jFields42500 = `{"box_01_std_sales":"600000.00","box_02_output_vat":"60000.00",` +
		`"box_03_input_vat":"15000.00","box_04_import_vat":"2500.00",` +
		`"box_05_net_tax_due":"42500.00"}`
	f2jFields38000 = `{"box_01_std_sales":"500000.00","box_02_output_vat":"50000.00",` +
		`"box_03_input_vat":"12000.00","box_04_import_vat":"0.00",` +
		`"box_05_net_tax_due":"38000.00"}`
	f2jReason       = "Reduce sales to the audited figure"
	f2jCurrency     = "example"
	f2jAmount42500  = "42500.00"
	f2jAmount38000  = "38000.00"
	f2jJournalOne   = "JRN-000001"
	f2jJournalTwo   = "JRN-000002"
	f2jV2Body       = `{"acknowledged_warnings":[],"confirm_supersede":true}`
	f2jV1PostRef    = "/v1/post/1"
	f2jV1ReverseRef = "/v1/reverse/1"
	f2jV2PostRef    = "/v2/post/1"
)

func f2jStores(t *testing.T) (string, *store.Store, *store.Store, http.Handler) {
	t.Helper()
	base := storetest.MigratedURL(t)
	filingStore, err := store.New(t.Context(), base,
		store.WithSchema(filing.Schema),
		store.WithRuntimeRole(filing.RuntimeRole),
		store.WithVersionTable(filing.VersionTable),
		store.WithMigrations(filing.Migrations()),
		store.WithFilingSchemaBootstrap(),
	)
	if err != nil {
		t.Fatalf("open filing store: %v", err)
	}
	t.Cleanup(filingStore.Close)
	if err := filingStore.Init(t.Context()); err != nil {
		t.Fatalf("apply filing migrations: %v", err)
	}
	accountingStore, err := store.New(t.Context(), base,
		store.WithSchema(accounting.Schema),
		store.WithRuntimeRole(accounting.RuntimeRole),
		store.WithVersionTable(accounting.VersionTable),
		store.WithMigrations(accounting.Migrations()),
		store.WithSchemaBootstrap(accounting.Schema),
	)
	if err != nil {
		t.Fatalf("open accounting store: %v", err)
	}
	t.Cleanup(accountingStore.Close)
	if err := accountingStore.Init(t.Context()); err != nil {
		t.Fatalf("apply accounting migrations: %v", err)
	}
	handler := filing.NewReturnHandler(filingStore, f1iPack(t), f1iClock(),
		f1oTestOptions()...)
	return base, accountingStore, filingStore, handler
}

func f2jOutboxHandoff(t *testing.T, st *store.Store) (string, filing.LiabilityHandoffRequested, []byte) {
	t.Helper()
	var raw []byte
	if err := st.QueryRow(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1 ORDER BY id DESC LIMIT 1`,
		filing.EventType(filing.ActionLiabilityHandoffRequested)).Scan(&raw); err != nil {
		t.Fatalf("read latest handoff event: %v", err)
	}
	payload, err := filing.ReadLiabilityHandoffRequested(raw)
	if err != nil {
		t.Fatalf("decode latest handoff event: %v; body=%s", err, raw)
	}
	return payload.HandoffReference, payload, raw
}

func f2jAcknowledge(t *testing.T, inbox *filing.Inbox, id string, reply accounting.Reply) {
	t.Helper()
	if reply.AcknowledgedAt == nil {
		t.Fatal("acknowledgement reply has no acknowledged_at")
	}
	ack, err := filing.BuildLiabilityHandoffAcknowledged(reply.HandoffReference,
		reply.BusinessReferences, reply.JournalReference, *reply.AcknowledgedAt)
	if err != nil {
		t.Fatalf("build acknowledgement: %v", err)
	}
	data, err := json.Marshal(ack)
	if err != nil {
		t.Fatalf("encode acknowledgement: %v", err)
	}
	event := filing.Event{
		ID: id, Source: filing.AccountingSource,
		Type:    filing.EventTypeLiabilityHandoffAcknowledged,
		Subject: ack.HandoffReference, Time: *reply.AcknowledgedAt, Data: data,
	}
	if err := inbox.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("receive acknowledgement %s: %v", id, err)
	}
}

func f2jJournalRows(t *testing.T, st *store.Store) string {
	t.Helper()
	var rows string
	if err := st.QueryRow(t.Context(), `SELECT COALESCE(string_agg(
		kind || '|' || business_reference || '|' || handoff_reference || '|' ||
		return_reference || '|' || version_no || '|' || amount || '|' || currency ||
		'|' || reverses, E'\n' ORDER BY id), '') FROM accounting.journal`).Scan(&rows); err != nil {
		t.Fatalf("read accounting journal: %v", err)
	}
	return rows
}

func f2jJournalNet(t *testing.T, st *store.Store, returnRef string) string {
	t.Helper()
	var net string
	if err := st.QueryRow(t.Context(), `SELECT
		sum(CASE kind WHEN 'post' THEN amount::numeric ELSE -amount::numeric END)::text
		FROM accounting.journal WHERE return_reference = $1`, returnRef).Scan(&net); err != nil {
		t.Fatalf("sum accounting journal for %s: %v", returnRef, err)
	}
	return net
}

func f2jCount(t *testing.T, st *store.Store, query string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := st.QueryRow(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatalf("count query %q: %v", query, err)
	}
	return count
}

func TestF2jSupersedeHandoffReversesStandingAndPostsReplacement(t *testing.T) {
	t.Parallel()
	_, accountingStore, filingStore, handler := f2jStores(t)
	opened := f1sSeedAndOpen(t, handler, filingStore, f2jFields42500)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, "f2j-v1"), http.StatusCreated)
	receiver := accounting.NewReceiver(accountingStore, f1iClock())
	inbox := filing.NewInbox(filingStore, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(f1iPack(t)).Apply))
	handoffOne := f2jPostFirstVersion(t, accountingStore, filingStore, receiver, inbox)
	versionOneBefore := f2iVersionRow(t, filingStore, opened.Reference, 1)

	f2jSubmitAmendment(t, handler, filingStore, opened.Reference, versionOneBefore)
	handoffTwo, payloadTwo, rawTwo := f2jOutboxHandoff(t, filingStore)
	f2jAssertSupersedePayload(t, opened.Reference, handoffOne, handoffTwo, payloadTwo)
	f2jAssertStoredSupersede(t, filingStore, opened.Reference, handoffTwo, payloadTwo)
	f2jAssertSupersededEvent(t, filingStore, opened.Reference)

	replyTwo := f2jDeliverSupersede(t, accountingStore, receiver, opened.Reference,
		handoffOne, handoffTwo, rawTwo)
	f2jAssertRepeatedDelivery(t, accountingStore, receiver, rawTwo, replyTwo)

	f2jAcknowledge(t, inbox, "f2j-ack-2", replyTwo)
	f2jAssertPostedAfterSupersede(t, handler, filingStore, opened.Reference, handoffOne,
		handoffTwo, versionOneBefore)
	f2jAssertPostedEvent(t, filingStore, opened.Reference)
}

func f2jPostFirstVersion(t *testing.T, accountingStore, filingStore *store.Store,
	receiver *accounting.Receiver, inbox *filing.Inbox,
) string {
	t.Helper()
	handoffRef, payload, raw := f2jOutboxHandoff(t, filingStore)
	if payload.Cause != filing.HandoffCauseFirstPosting || len(payload.Entries) != 1 ||
		payload.Entries[0].Amount != f2jAmount42500 {
		t.Fatalf("first handoff = %+v", payload)
	}
	reply, err := receiver.Apply(t.Context(), filing.Source, raw)
	if err != nil || reply.Outcome != accounting.OutcomeAcknowledged ||
		reply.JournalReference != f2jJournalOne {
		t.Fatalf("first handoff delivery = %+v, %v", reply, err)
	}
	f2jAcknowledge(t, inbox, "f2j-ack-1", reply)
	if got := f2jJournalNet(t, accountingStore, payload.ReturnReference); got != f2jAmount42500 {
		t.Fatalf("journal net after first posting = %s, want %s", got, f2jAmount42500)
	}
	return handoffRef
}

func f2jSubmitAmendment(t *testing.T, handler http.Handler, st *store.Store,
	returnRef, versionOneBefore string,
) {
	t.Helper()
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		f2iAmendPath(returnRef), `{"reason":"`+f2jReason+`"}`), http.StatusCreated)
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(returnRef), `{"revision":1,"fields":`+f2jFields38000+`}`),
		http.StatusOK)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), returnRef,
		f2jV2Body, "f2j-v2"), http.StatusCreated)
	detail := f1lDecodeVersion(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(returnRef, 2), "", ""), http.StatusOK)
	if detail.State != filing.ReturnStateHandedOver || detail.PriorVersion != 1 ||
		detail.Version != 2 {
		t.Fatalf("version 2 after assessment = %+v, want handed_over with prior version 1", detail)
	}
	if got := f2iVersionRow(t, st, returnRef, 1); got != versionOneBefore {
		t.Fatalf("version 1 changed on supersession:\nbefore=%s\nafter=%s",
			versionOneBefore, got)
	}
}

func f2jAssertSupersedePayload(t *testing.T, returnRef, handoffOne, handoffTwo string,
	payload filing.LiabilityHandoffRequested,
) {
	t.Helper()
	if handoffTwo == handoffOne || payload.Cause != filing.HandoffCauseSupersede ||
		len(payload.Entries) != 2 {
		t.Fatalf("supersede handoff = %s %+v", handoffTwo, payload)
	}
	reverse, post := payload.Entries[0], payload.Entries[1]
	if reverse.Kind != filing.HandoffEntryReverse ||
		reverse.BusinessReference != returnRef+f2jV1ReverseRef ||
		reverse.VersionNo != 1 || reverse.Amount != f2jAmount42500 ||
		reverse.Reverses != returnRef+f2jV1PostRef ||
		post.Kind != filing.HandoffEntryPost ||
		post.BusinessReference != returnRef+f2jV2PostRef ||
		post.VersionNo != 2 || post.Amount != f2jAmount38000 {
		t.Fatalf("supersede entries = %+v", payload.Entries)
	}
}

func f2jAssertStoredSupersede(t *testing.T, st *store.Store, returnRef,
	handoffTwo string, payload filing.LiabilityHandoffRequested,
) {
	t.Helper()
	var cause, state string
	var revision int
	if err := st.QueryRow(t.Context(),
		`SELECT cause, state, revision FROM liability_handoff WHERE reference = $1`,
		handoffTwo).Scan(&cause, &state, &revision); err != nil {
		t.Fatalf("read supersede handoff: %v", err)
	}
	if cause != filing.HandoffCauseSupersede || state != filing.HandoffStateRequested ||
		revision != 1 {
		t.Fatalf("supersede handoff = cause %s state %s revision %d",
			cause, state, revision)
	}
	f2jAssertStoredEntries(t, st, returnRef, handoffTwo)
	var standingVersion int
	if err := st.QueryRow(t.Context(),
		`SELECT standing_version FROM tax_return WHERE reference = $1`,
		returnRef).Scan(&standingVersion); err != nil {
		t.Fatalf("read standing pointer: %v", err)
	}
	if standingVersion != 2 {
		t.Fatalf("standing version = %d, want 2", standingVersion)
	}
	var causeText, handoffRef string
	var sequence int
	var versionNo *int
	if err := st.QueryRow(t.Context(), `SELECT sequence, version_no, cause, handoff
		FROM return_standing WHERE "return" = $1 AND sequence = 2`, returnRef).
		Scan(&sequence, &versionNo, &causeText, &handoffRef); err != nil {
		t.Fatalf("read supersede standing row: %v", err)
	}
	if sequence != 2 || versionNo == nil || *versionNo != 2 ||
		causeText != "supersede" || handoffRef != handoffTwo {
		t.Fatalf("supersede standing row = seq %d version=%v cause=%s handoff=%s",
			sequence, versionNo, causeText, handoffRef)
	}
	if got := f2jCount(t, st, `SELECT count(*) FROM return_standing WHERE "return" = $1`,
		returnRef); got != 2 {
		t.Fatalf("standing history rows = %d, want 2", got)
	}
	if len(payload.Entries) != 2 {
		t.Fatalf("payload entries = %d, want 2", len(payload.Entries))
	}
}

type f2jEntryRow struct {
	sequence  int
	kind      string
	business  string
	versionNo int
	amount    int64
	currency  string
	reverses  string
}

func f2jAssertStoredEntries(t *testing.T, st *store.Store, returnRef, handoffTwo string) {
	t.Helper()
	rows, err := st.Query(t.Context(), `SELECT sequence, kind, business_reference,
		version_no, amount, currency, reverses
		FROM liability_handoff_entry WHERE handoff = $1 ORDER BY sequence`, handoffTwo)
	if err != nil {
		t.Fatalf("read supersede entries: %v", err)
	}
	defer rows.Close()
	var entries []f2jEntryRow
	for rows.Next() {
		var entry f2jEntryRow
		if err := rows.Scan(&entry.sequence, &entry.kind, &entry.business,
			&entry.versionNo, &entry.amount, &entry.currency, &entry.reverses); err != nil {
			t.Fatalf("scan supersede entry: %v", err)
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate supersede entries: %v", err)
	}
	want := []f2jEntryRow{
		{1, filing.HandoffEntryReverse, returnRef + f2jV1ReverseRef, 1, 4250000,
			f2jCurrency, returnRef + f2jV1PostRef},
		{2, filing.HandoffEntryPost, returnRef + f2jV2PostRef, 2, 3800000,
			f2jCurrency, ""},
	}
	if !reflect.DeepEqual(entries, want) {
		t.Fatalf("supersede entry rows = %+v, want %+v", entries, want)
	}
}

func f2jAssertSupersededEvent(t *testing.T, st *store.Store, returnRef string) {
	t.Helper()
	var raw []byte
	if err := st.QueryRow(t.Context(), `SELECT data FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionReturnVersionSuperseded)).Scan(&raw); err != nil {
		t.Fatalf("read return_version_superseded event: %v", err)
	}
	var superseded filing.ReturnVersionSupersededPayload
	if err := json.Unmarshal(raw, &superseded); err != nil {
		t.Fatalf("decode return_version_superseded: %v; body=%s", err, raw)
	}
	want := filing.ReturnVersionSupersededPayload{
		SchemaID: "ReturnVersionSuperseded", SchemaVersion: 1,
		Return: returnRef, OldVersion: 1, NewVersion: 2,
	}
	if superseded != want {
		t.Fatalf("return_version_superseded payload = %+v, want %+v", superseded, want)
	}
}

func f2jDeliverSupersede(t *testing.T, accountingStore *store.Store,
	receiver *accounting.Receiver, returnRef, handoffOne, handoffTwo string, raw []byte,
) accounting.Reply {
	t.Helper()
	reply, err := receiver.Apply(t.Context(), filing.Source, raw)
	if err != nil || reply.Outcome != accounting.OutcomeAcknowledged ||
		reply.JournalReference != f2jJournalTwo {
		t.Fatalf("supersede delivery = %+v, %v", reply, err)
	}
	wantRefs := []string{returnRef + f2jV1ReverseRef, returnRef + f2jV2PostRef}
	if !reflect.DeepEqual(reply.BusinessReferences, wantRefs) {
		t.Fatalf("supersede references = %v, want %v", reply.BusinessReferences, wantRefs)
	}
	wantRows := []string{
		"post|" + returnRef + f2jV1PostRef + "|" + handoffOne + "|" +
			returnRef + "|1|" + f2jAmount42500 + "|" + f2jCurrency + "|",
		"reverse|" + returnRef + f2jV1ReverseRef + "|" + handoffTwo + "|" +
			returnRef + "|1|" + f2jAmount42500 + "|" + f2jCurrency + "|" +
			returnRef + f2jV1PostRef,
		"post|" + returnRef + f2jV2PostRef + "|" + handoffTwo + "|" +
			returnRef + "|2|" + f2jAmount38000 + "|" + f2jCurrency + "|",
	}
	if got := f2jJournalRows(t, accountingStore); got != strings.Join(wantRows, "\n") {
		t.Fatalf("journal after supersede = %s, want %v", got, wantRows)
	}
	if got := f2jJournalNet(t, accountingStore, returnRef); got != f2jAmount38000 {
		t.Fatalf("journal net after supersede = %s, want %s", got, f2jAmount38000)
	}
	return reply
}

func f2jAssertRepeatedDelivery(t *testing.T, accountingStore *store.Store,
	receiver *accounting.Receiver, raw []byte, reply accounting.Reply,
) {
	t.Helper()
	before := f2jJournalRows(t, accountingStore)
	repeated, err := receiver.Apply(t.Context(), filing.Source, raw)
	if err != nil || !reflect.DeepEqual(repeated, reply) {
		t.Fatalf("repeated supersede delivery = %+v, %v; want %+v", repeated, err, reply)
	}
	if after := f2jJournalRows(t, accountingStore); after != before {
		t.Fatalf("repeated delivery changed journal: before=%s after=%s", before, after)
	}
}

func f2jAssertPostedAfterSupersede(t *testing.T, handler http.Handler, st *store.Store,
	returnRef, handoffOne, handoffTwo, versionOneBefore string,
) {
	t.Helper()
	detail := f1lDecodeVersion(t, f1lRequest(t, handler, f1eOwner1(),
		http.MethodGet, f1lVersionPath(returnRef, 2), "", ""), http.StatusOK)
	if detail.State != filing.ReturnStatePosted {
		t.Fatalf("version 2 after acknowledgement = %+v, want posted", detail)
	}
	if got := f2iVersionRow(t, st, returnRef, 1); got != versionOneBefore {
		t.Fatalf("version 1 changed after supersede acknowledgement:\nbefore=%s\nafter=%s",
			versionOneBefore, got)
	}
	for version, want := range map[int]string{1: f2jJournalOne, 2: f2jJournalTwo} {
		f2jAssertPostingAcknowledgement(t, st, returnRef, version, want)
	}
	var standing int
	if err := st.QueryRow(t.Context(),
		`SELECT standing_version FROM tax_return WHERE reference = $1`,
		returnRef).Scan(&standing); err != nil {
		t.Fatalf("read standing version: %v", err)
	}
	if standing != 2 {
		t.Fatalf("standing version after acknowledgement = %d, want 2", standing)
	}
	for _, ref := range []string{handoffOne, handoffTwo} {
		if got := f2jCount(t, st, `SELECT count(*) FROM liability_handoff WHERE reference = $1`,
			ref); got != 1 {
			t.Fatalf("handoff %s rows = %d, want 1", ref, got)
		}
	}
}

func f2jAssertPostingAcknowledgement(t *testing.T, st *store.Store, returnRef string,
	version int, wantJournal string,
) {
	t.Helper()
	var state, journal string
	if err := st.QueryRow(t.Context(), `SELECT h.state, h.journal_reference
		FROM liability_handoff h JOIN liability_handoff_entry e ON e.handoff = h.reference
		WHERE h."return" = $1 AND e.kind = 'post' AND e.version_no = $2`,
		returnRef, version).Scan(&state, &journal); err != nil {
		t.Fatalf("read posting acknowledgement for version %d: %v", version, err)
	}
	if state != filing.HandoffStateAcknowledged || journal != wantJournal {
		t.Fatalf("version %d handoff = state %s journal %s, want acknowledged %s",
			version, state, journal, wantJournal)
	}
}

func f2jAssertPostedEvent(t *testing.T, st *store.Store, returnRef string) {
	t.Helper()
	var raw []byte
	if err := st.QueryRow(t.Context(), `SELECT data FROM outbox
		WHERE event_type = $1 AND data->>'journal_reference' = $2`,
		filing.EventType(filing.ActionLiabilityPosted), f2jJournalTwo).Scan(&raw); err != nil {
		t.Fatalf("read version 2 liability_posted event: %v", err)
	}
	var posted filing.LiabilityPostedPayload
	if err := json.Unmarshal(raw, &posted); err != nil {
		t.Fatalf("decode version 2 liability_posted: %v; body=%s", err, raw)
	}
	if posted.Return != returnRef || posted.Version != 2 ||
		posted.Amount != f2jAmount38000 || posted.Currency != f2jCurrency ||
		posted.JournalReference != f2jJournalTwo {
		t.Fatalf("version 2 liability_posted = %+v", posted)
	}
}

func TestF2jSupersedeRollbackLeavesStandingAndVersionUnchanged(t *testing.T) {
	t.Parallel()
	base, _, filingStore, handler := f2jStores(t)
	opened := f1sSeedAndOpen(t, handler, filingStore, f2jFields42500)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, "f2j-rollback-v1"), http.StatusCreated)
	inbox := filing.NewInbox(filingStore, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(f1iPack(t)).Apply))
	handoffRef := f2jAcknowledgeFirstHandoff(t, filingStore, inbox)
	versionOneBefore := f2iVersionRow(t, filingStore, opened.Reference, 1)

	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		f2iAmendPath(opened.Reference), `{"reason":"`+f2jReason+`"}`), http.StatusCreated)
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(opened.Reference), `{"revision":1,"fields":`+f2jFields38000+`}`),
		http.StatusOK)
	f1sInstallHandoffFailure(t, base)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		f2jV2Body, "f2j-rollback-v2"), http.StatusCreated)
	f2jAssertRolledBackSupersede(t, handler, filingStore, opened.Reference,
		handoffRef, versionOneBefore)

	f1sRemoveHandoffFailure(t, base)
	if err := filing.NewAssessmentService(filingStore, f1iPack(t), f1iClock()).
		Sweep(t.Context()); err != nil {
		t.Fatalf("assessment sweep after rollback healed: %v", err)
	}
	_, payload, _ := f2jOutboxHandoff(t, filingStore)
	if payload.Cause != filing.HandoffCauseSupersede || len(payload.Entries) != 2 {
		t.Fatalf("supersede handoff after retry = %+v", payload)
	}
	if got := f2jCount(t, filingStore,
		`SELECT count(*) FROM return_version_history`); got != 7 {
		t.Fatalf("version history rows after retry = %d, want 7", got)
	}
}

func f2jAcknowledgeFirstHandoff(t *testing.T, st *store.Store, inbox *filing.Inbox) string {
	t.Helper()
	var handoffRef, businessRef string
	if err := st.QueryRow(t.Context(),
		`SELECT h.reference, e.business_reference FROM liability_handoff h
		 JOIN liability_handoff_entry e ON e.handoff = h.reference`).
		Scan(&handoffRef, &businessRef); err != nil {
		t.Fatalf("read first handoff: %v", err)
	}
	ackTime := f1iInstant.Add(5 * time.Second)
	f2jAcknowledge(t, inbox, "f2j-rollback-ack-1", accounting.Reply{
		Outcome: accounting.OutcomeAcknowledged, HandoffReference: handoffRef,
		BusinessReferences: []string{businessRef},
		JournalReference:   f2jJournalOne, AcknowledgedAt: &ackTime,
	})
	return handoffRef
}

func f2jAssertRolledBackSupersede(t *testing.T, handler http.Handler, st *store.Store,
	returnRef, handoffRef, versionOneBefore string,
) {
	t.Helper()
	detail := f1lDecodeVersion(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(returnRef, 2), "", ""), http.StatusOK)
	if detail.State != filing.ReturnStateSubmitted || detail.Revision != 1 ||
		len(detail.History) != 1 {
		t.Fatalf("version 2 after rolled back supersede = %+v, want submitted revision 1",
			detail)
	}
	if got := f2iVersionRow(t, st, returnRef, 1); got != versionOneBefore {
		t.Fatalf("version 1 changed on rolled back supersede:\nbefore=%s\nafter=%s",
			versionOneBefore, got)
	}
	var standing int
	if err := st.QueryRow(t.Context(),
		`SELECT standing_version FROM tax_return WHERE reference = $1`,
		returnRef).Scan(&standing); err != nil {
		t.Fatalf("read standing pointer after rollback: %v", err)
	}
	if standing != 1 {
		t.Fatalf("standing pointer after rollback = %d, want 1", standing)
	}
	for query, want := range map[string]int64{
		`SELECT count(*) FROM liability_handoff`:       1,
		`SELECT count(*) FROM liability_handoff_entry`: 1,
		`SELECT count(*) FROM return_standing`:         1,
		`SELECT count(*) FROM outbox WHERE event_type = '` +
			filing.EventType(filing.ActionReturnVersionSuperseded) + `'`: 0,
		`SELECT count(*) FROM outbox WHERE event_type = '` +
			filing.EventType(filing.ActionLiabilityHandoffRequested) + `'`: 1,
	} {
		if got := f2jCount(t, st, query); got != want {
			t.Fatalf("count %q = %d, want %d", query, got, want)
		}
	}
	if got := f2jCount(t, st,
		`SELECT count(*) FROM liability_handoff WHERE reference = $1 AND state = 'acknowledged'`,
		handoffRef); got != 1 {
		t.Fatalf("acknowledged first handoff count = %d, want 1", got)
	}
}
