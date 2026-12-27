package accounting_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/simulated/accounting"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

var accountingInstant = time.Date(2027, 1, 5, 9, 0, 5, 0, time.UTC)

const (
	testReturnReference        = "RET-000001"
	testPostReference          = "RET-000001/v1/post/1"
	testV2PostReference        = "RET-000001/v2/post/1"
	testHandoffReference       = "HND-000001"
	testSecondHandoffReference = "HND-000002"
	testAmount                 = "15000.00"
	testSecondAmount           = "16500.00"
	testCurrency               = "example"
)

func openAccountingTestStore(t *testing.T) *store.Store {
	t.Helper()
	_, st := openAccountingTestStores(t)
	return st
}

func openAccountingTestStores(t *testing.T) (string, *store.Store) {
	t.Helper()
	base := storetest.MigratedURL(t)
	ctx := t.Context()
	st, err := wiring.OpenAccountingStore(ctx, base)
	if err != nil {
		t.Fatalf("open accounting store: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatalf("apply Accounting runtime grants: %v", err)
	}
	return base, st
}

func handoffInput(handoffReference, amount string) filing.HandoffRequestInput {
	return filing.HandoffRequestInput{
		HandoffReference:      handoffReference,
		RegistrationReference: "CLREG-0000000000000001",
		TaxpayerReference:     "TP-000001",
		TaxType:               "vat",
		ReturnReference:       testReturnReference,
		ReturnType:            "vat_return",
		PeriodStart:           "2026-12-01",
		PeriodEnd:             "2027-01-01",
		Cause:                 filing.HandoffCauseFirstPosting,
		Entries: []filing.HandoffEntryInput{{
			Kind:      filing.HandoffEntryPost,
			VersionNo: 1,
			Sequence:  1,
			Amount:    amount,
			Currency:  testCurrency,
		}},
		DueDate:          "2027-01-20",
		StatutoryDueDate: "2027-01-20",
		FiledAt:          time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC),
		FiledOn:          "2027-01-05",
		FirstFiledOn:     "2027-01-05",
	}
}

func firstPostingPayload(t *testing.T, handoffReference, amount string) []byte {
	t.Helper()
	payload, err := filing.BuildLiabilityHandoffRequested(handoffInput(handoffReference, amount))
	if err != nil {
		t.Fatalf("build first posting: %v", err)
	}
	return marshalHandoff(t, payload)
}

func marshalHandoff(t *testing.T, payload any) []byte {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode handoff payload: %v", err)
	}
	return raw
}

func reversePayload(t *testing.T, handoffReference, cause, target string, versionNo, sequence int) []byte {
	t.Helper()
	in := handoffInput(handoffReference, testAmount)
	in.Cause = cause
	in.Entries = []filing.HandoffEntryInput{{
		Kind:      filing.HandoffEntryReverse,
		VersionNo: versionNo,
		Sequence:  sequence,
		Amount:    testAmount,
		Currency:  testCurrency,
		Reverses:  target,
	}}
	payload, err := filing.BuildLiabilityHandoffRequested(in)
	if err != nil {
		t.Fatalf("build reverse handoff: %v", err)
	}
	return marshalHandoff(t, payload)
}

func journalRows(t *testing.T, st *store.Store) []string {
	t.Helper()
	rows, err := st.Query(t.Context(), `SELECT kind || '|' || business_reference || '|' ||
		handoff_reference || '|' || return_reference || '|' || version_no || '|' ||
		amount || '|' || currency || '|' || reverses
		FROM accounting.journal ORDER BY id`)
	if err != nil {
		t.Fatalf("query accounting journal: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("scan accounting journal: %v", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate accounting journal: %v", err)
	}
	return out
}

func countRows(t *testing.T, st *store.Store, query string) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(), query).Scan(&count); err != nil {
		t.Fatalf("count rows with %q: %v", query, err)
	}
	return count
}

func outboxPayloads(t *testing.T, st *store.Store, action string) []json.RawMessage {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT data FROM accounting.outbox WHERE event_type = $1 ORDER BY id`,
		accounting.EventType(action))
	if err != nil {
		t.Fatalf("query accounting outbox: %v", err)
	}
	defer rows.Close()
	var out []json.RawMessage
	for rows.Next() {
		var data json.RawMessage
		if err := rows.Scan(&data); err != nil {
			t.Fatalf("scan accounting outbox: %v", err)
		}
		out = append(out, data)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate accounting outbox: %v", err)
	}
	return out
}

func TestSimulatedHandoffRefusalReasons(t *testing.T) {
	t.Parallel()
	reasons := accounting.HandoffRefusalReasons()
	if !slices.IsSorted(reasons) || slices.Contains(reasons, "") {
		t.Fatalf("simulated handoff refusal reasons = %q, want sorted non-empty", reasons)
	}
	seen := map[string]bool{}
	for _, reason := range reasons {
		if seen[reason] {
			t.Fatalf("simulated handoff refusal reason %q repeated", reason)
		}
		seen[reason] = true
	}
	for _, want := range []string{
		accounting.ReasonBusinessReferenceConflict, accounting.ReasonHandoffReferenceConflict,
		accounting.ReasonReversalAlreadyApplied, accounting.ReasonReversalTargetNotPosted,
	} {
		if !seen[want] {
			t.Errorf("simulated handoff refusal reasons missing %q", want)
		}
	}
}

func TestAccountingReceiverDeliveredTwiceReturnsOriginalAcknowledgement(t *testing.T) {
	t.Parallel()
	st := openAccountingTestStore(t)
	receiver := accounting.NewReceiver(st, clock.NewFixedClock(accountingInstant))
	raw := firstPostingPayload(t, testHandoffReference, testAmount)

	first, err := receiver.Apply(t.Context(), accounting.FilingSource, raw)
	if err != nil {
		t.Fatalf("first delivery: %v", err)
	}
	second, err := receiver.Apply(t.Context(), accounting.FilingSource, raw)
	if err != nil {
		t.Fatalf("second delivery: %v", err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("retry reply = %+v, want original %+v", second, first)
	}
	if first.Outcome != accounting.OutcomeAcknowledged ||
		first.HandoffReference != testHandoffReference ||
		first.JournalReference != "JRN-000001" ||
		len(first.BusinessReferences) != 1 ||
		first.BusinessReferences[0] != testPostReference {
		t.Fatalf("acknowledgement = %+v", first)
	}
	if first.AcknowledgedAt == nil || !first.AcknowledgedAt.Equal(accountingInstant) {
		t.Fatalf("acknowledged_at = %v, want %v", first.AcknowledgedAt, accountingInstant)
	}
	if got := len(journalRows(t, st)); got != 1 {
		t.Fatalf("journal rows = %d, want 1", got)
	}
	if got := countRows(t, st, `SELECT count(*) FROM accounting.handoff_acknowledgement`); got != 1 {
		t.Fatalf("acknowledgements = %d, want 1", got)
	}
	if got := countRows(t, st, `SELECT count(*) FROM accounting.outbox`); got != 1 {
		t.Fatalf("accounting outbox rows = %d, want 1", got)
	}
	payloads := outboxPayloads(t, st, accounting.ActionLiabilityHandoffAcknowledged)
	if len(payloads) != 1 {
		t.Fatalf("acknowledgement events = %d, want 1", len(payloads))
	}
	var acknowledged accounting.LiabilityHandoffAcknowledged
	if err := json.Unmarshal(payloads[0], &acknowledged); err != nil {
		t.Fatalf("decode acknowledgement payload: %v", err)
	}
	if acknowledged.JournalReference != first.JournalReference ||
		acknowledged.HandoffReference != testHandoffReference ||
		!acknowledged.AcknowledgedAt.Equal(accountingInstant) {
		t.Fatalf("acknowledgement event = %+v", acknowledged)
	}
}

func TestAccountingReceiverRefusesHandoffWithUnpostedReverse(t *testing.T) {
	t.Parallel()
	st := openAccountingTestStore(t)
	receiver := accounting.NewReceiver(st, clock.NewFixedClock(accountingInstant))
	missingTarget := handoffInput("HND-000010", "12000.00")
	missingTarget.Cause = filing.HandoffCauseSupersede
	missingTarget.Entries = []filing.HandoffEntryInput{
		{Kind: filing.HandoffEntryPost, VersionNo: 2, Sequence: 1, Amount: "12000.00", Currency: testCurrency},
		{Kind: filing.HandoffEntryReverse, VersionNo: 1, Sequence: 1, Amount: testAmount, Currency: testCurrency, Reverses: testPostReference},
	}
	payload, err := filing.BuildLiabilityHandoffRequested(missingTarget)
	if err != nil {
		t.Fatalf("build atomic handoff: %v", err)
	}
	raw := marshalHandoff(t, payload)
	refusal, err := receiver.Apply(t.Context(), accounting.FilingSource, raw)
	if err != nil {
		t.Fatalf("reverse of unposted entry: %v", err)
	}
	if refusal.Outcome != accounting.OutcomeRefused || refusal.Reason != accounting.ReasonReversalTargetNotPosted {
		t.Fatalf("reverse of unposted entry reply = %+v", refusal)
	}
	if got := journalRows(t, st); len(got) != 0 {
		t.Fatalf("journal after refused atomic handoff = %v, want empty", got)
	}
	if got := countRows(t, st, `SELECT count(*) FROM accounting.handoff_acknowledgement`); got != 0 {
		t.Fatalf("acknowledgements after refusal = %d, want 0", got)
	}
	if got := len(outboxPayloads(t, st, accounting.ActionLiabilityHandoffRefused)); got != 1 {
		t.Fatalf("refusal events = %d, want 1", got)
	}
	firstRefusalCount := countRows(t, st, `SELECT count(*) FROM accounting.outbox`)
	again, err := receiver.Apply(t.Context(), accounting.FilingSource, raw)
	if err != nil || again.Reason != accounting.ReasonReversalTargetNotPosted {
		t.Fatalf("repeated refusal = %+v, %v", again, err)
	}
	if got := countRows(t, st, `SELECT count(*) FROM accounting.outbox`); got != firstRefusalCount {
		t.Fatalf("outbox rows after repeat refusal = %d, want %d", got, firstRefusalCount)
	}
}

func TestAccountingReceiverReversesPostedEntryOnce(t *testing.T) {
	t.Parallel()
	st := openAccountingTestStore(t)
	receiver := accounting.NewReceiver(st, clock.NewFixedClock(accountingInstant))
	if reply, err := receiver.Apply(t.Context(), accounting.FilingSource,
		firstPostingPayload(t, testHandoffReference, testAmount)); err != nil || reply.Outcome != accounting.OutcomeAcknowledged {
		t.Fatalf("first posting = %+v, %v", reply, err)
	}
	reverse := reversePayload(t, "HND-000011", filing.HandoffCauseCancel, testPostReference, 1, 1)
	if reply, err := receiver.Apply(t.Context(), accounting.FilingSource, reverse); err != nil || reply.Outcome != accounting.OutcomeAcknowledged {
		t.Fatalf("valid reversal = %+v, %v", reply, err)
	}
	before := journalRows(t, st)
	if len(before) != 2 {
		t.Fatalf("journal rows = %v, want post and reverse", before)
	}
	secondReverse := reversePayload(t, "HND-000012", filing.HandoffCauseCancel, testPostReference, 1, 2)
	reply, err := receiver.Apply(t.Context(), accounting.FilingSource, secondReverse)
	if err != nil || reply.Outcome != accounting.OutcomeRefused || reply.Reason != accounting.ReasonReversalAlreadyApplied {
		t.Fatalf("second reversal = %+v, %v", reply, err)
	}
	if after := journalRows(t, st); !reflect.DeepEqual(after, before) {
		t.Fatalf("journal changed on second reversal: before=%v after=%v", before, after)
	}
}

func TestAccountingReceiverRefusesChangedContent(t *testing.T) {
	t.Parallel()
	st := openAccountingTestStore(t)
	receiver := accounting.NewReceiver(st, clock.NewFixedClock(accountingInstant))
	if reply, err := receiver.Apply(t.Context(), accounting.FilingSource,
		firstPostingPayload(t, testHandoffReference, testAmount)); err != nil || reply.Outcome != accounting.OutcomeAcknowledged {
		t.Fatalf("first posting = %+v, %v", reply, err)
	}
	before := journalRows(t, st)
	acknowledgements := countRows(t, st, `SELECT count(*) FROM accounting.handoff_acknowledgement`)

	changedBusinessReference := firstPostingPayload(t, testSecondHandoffReference, "15000.01")
	reply, err := receiver.Apply(t.Context(), accounting.FilingSource, changedBusinessReference)
	if err != nil || reply.Outcome != accounting.OutcomeRefused || reply.Reason != accounting.ReasonBusinessReferenceConflict {
		t.Fatalf("changed amount reply = %+v, %v", reply, err)
	}
	if after := journalRows(t, st); !reflect.DeepEqual(after, before) {
		t.Fatalf("journal changed on changed amount: before=%v after=%v", before, after)
	}
	if got := countRows(t, st, `SELECT count(*) FROM accounting.handoff_acknowledgement`); got != acknowledgements {
		t.Fatalf("acknowledgements changed on refusal = %d, want %d", got, acknowledgements)
	}
	refusals := outboxPayloads(t, st, accounting.ActionLiabilityHandoffRefused)
	if len(refusals) != 1 {
		t.Fatalf("refusal events = %d, want 1", len(refusals))
	}
	var refusal accounting.LiabilityHandoffRefused
	if err := json.Unmarshal(refusals[0], &refusal); err != nil {
		t.Fatalf("decode refusal: %v", err)
	}
	if refusal.HandoffReference != testSecondHandoffReference || refusal.Reason != accounting.ReasonBusinessReferenceConflict {
		t.Fatalf("refusal event = %+v", refusal)
	}

	changedHandoff := firstPostingPayload(t, testHandoffReference, "16000.00")
	reply, err = receiver.Apply(t.Context(), accounting.FilingSource, changedHandoff)
	if err != nil || reply.Outcome != accounting.OutcomeRefused || reply.Reason != accounting.ReasonHandoffReferenceConflict {
		t.Fatalf("changed handoff reply = %+v, %v", reply, err)
	}
	if after := journalRows(t, st); !reflect.DeepEqual(after, before) {
		t.Fatalf("journal changed on changed handoff: before=%v after=%v", before, after)
	}
	if got := len(outboxPayloads(t, st, accounting.ActionLiabilityHandoffRefused)); got != 2 {
		t.Fatalf("refusal events after changed handoff = %d, want 2", got)
	}
}

func TestAccountingReceiverSupersedeAppliesEntriesInOneTransaction(t *testing.T) {
	t.Parallel()
	st := openAccountingTestStore(t)
	receiver := accounting.NewReceiver(st, clock.NewFixedClock(accountingInstant))
	if reply, err := receiver.Apply(t.Context(), accounting.FilingSource,
		firstPostingPayload(t, testHandoffReference, testAmount)); err != nil || reply.Outcome != accounting.OutcomeAcknowledged {
		t.Fatalf("first posting = %+v, %v", reply, err)
	}
	supersede := handoffInput(testSecondHandoffReference, testSecondAmount)
	supersede.Cause = filing.HandoffCauseSupersede
	supersede.Entries = []filing.HandoffEntryInput{
		{Kind: filing.HandoffEntryReverse, VersionNo: 1, Sequence: 1, Amount: testAmount, Currency: testCurrency, Reverses: testPostReference},
		{Kind: filing.HandoffEntryPost, VersionNo: 2, Sequence: 1, Amount: testSecondAmount, Currency: testCurrency},
	}
	payload, err := filing.BuildLiabilityHandoffRequested(supersede)
	if err != nil {
		t.Fatalf("build supersede: %v", err)
	}
	reply, err := receiver.Apply(t.Context(), accounting.FilingSource, marshalHandoff(t, payload))
	if err != nil || reply.Outcome != accounting.OutcomeAcknowledged {
		t.Fatalf("supersede = %+v, %v", reply, err)
	}
	rows := journalRows(t, st)
	want := []string{
		"post|RET-000001/v1/post/1|HND-000001|RET-000001|1|15000.00|example|",
		"reverse|RET-000001/v1/reverse/1|HND-000002|RET-000001|1|15000.00|example|RET-000001/v1/post/1",
		"post|RET-000001/v2/post/1|HND-000002|RET-000001|2|16500.00|example|",
	}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("journal after supersede = %v, want %v", rows, want)
	}
	if reply.BusinessReferences[0] != "RET-000001/v1/reverse/1" ||
		reply.BusinessReferences[1] != testV2PostReference {
		t.Fatalf("supersede business references = %v", reply.BusinessReferences)
	}
}

func TestAccountingReceiverSwitchFixturesAndRetry(t *testing.T) {
	t.Parallel()
	st := openAccountingTestStore(t)
	dir := t.TempDir()
	receiver := accounting.NewReceiver(st, clock.NewFixedClock(accountingInstant),
		accounting.WithFixtureDirectory(dir))
	raw := firstPostingPayload(t, testHandoffReference, testAmount)

	writeFixture(t, dir, "unavailable", []byte("1"))
	_, err := receiver.Apply(t.Context(), accounting.FilingSource, raw)
	if !errors.Is(err, accounting.ErrUnavailable) {
		t.Fatalf("unavailable reply error = %v, want ErrUnavailable", err)
	}
	if got := len(journalRows(t, st)); got != 0 {
		t.Fatalf("journal rows while unavailable = %d, want 0", got)
	}
	if got := countRows(t, st, `SELECT count(*) FROM accounting.outbox`); got != 0 {
		t.Fatalf("outbox rows while unavailable = %d, want 0", got)
	}
	if err := os.Remove(filepath.Join(dir, "unavailable")); err != nil {
		t.Fatalf("remove unavailable fixture: %v", err)
	}
	reply, err := receiver.Apply(t.Context(), accounting.FilingSource, raw)
	if err != nil || reply.Outcome != accounting.OutcomeAcknowledged {
		t.Fatalf("delivery after available = %+v, %v", reply, err)
	}

	second := firstPostingPayload(t, testSecondHandoffReference, testSecondAmount)
	writeFixture(t, dir, "refuse.json", []byte(`{"`+testPostReference+`":"account_not_found"}`))
	before := journalRows(t, st)
	reply, err = receiver.Apply(t.Context(), accounting.FilingSource, second)
	if err != nil || reply.Outcome != accounting.OutcomeRefused || reply.Reason != "account_not_found" {
		t.Fatalf("fixture refusal = %+v, %v", reply, err)
	}
	if after := journalRows(t, st); !reflect.DeepEqual(after, before) {
		t.Fatalf("journal changed on fixture refusal: before=%v after=%v", before, after)
	}

	writeFixture(t, dir, "refuse.json", []byte(`{"*":"closed_period"}`))
	reply, err = receiver.Apply(t.Context(), accounting.FilingSource, second)
	if err != nil || reply.Outcome != accounting.OutcomeRefused || reply.Reason != "closed_period" {
		t.Fatalf("wildcard refusal = %+v, %v", reply, err)
	}
	writeFixture(t, dir, "refuse.json", []byte(`{`))
	if _, err := receiver.Apply(t.Context(), accounting.FilingSource, second); err == nil ||
		errors.Is(err, accounting.ErrUnavailable) {
		t.Fatalf("malformed fixture error = %v, want fixture error", err)
	}
	writeFixture(t, dir, "refuse.json", []byte(`{"*":" "}`))
	if _, err := receiver.Apply(t.Context(), accounting.FilingSource, second); err == nil {
		t.Fatal("blank fixture reason error = nil, want error")
	}
}

func writeFixture(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatalf("write fixture %s: %v", name, err)
	}
}

func TestAccountingReceiverRefusesMalformedAndUnknownPayloads(t *testing.T) {
	t.Parallel()
	st := openAccountingTestStore(t)
	receiver := accounting.NewReceiver(st, clock.NewFixedClock(accountingInstant))
	cases := []struct {
		name    string
		payload string
		want    error
	}{
		{"not json", `{`, domain.ErrMalformedPayload},
		{"not object", `[]`, domain.ErrMalformedPayload},
		{"missing schema id", `{"schema_version":1}`, domain.ErrMalformedPayload},
		{"schema version 99", `{"schema_id":"LiabilityHandoffRequested","schema_version":99}`, domain.ErrUnknownVersion},
		{"wrong schema id", `{"schema_id":"Other","schema_version":1}`, domain.ErrMalformedPayload},
		{"non integer version", `{"schema_id":"LiabilityHandoffRequested","schema_version":"1"}`, domain.ErrMalformedPayload},
		{"missing fields", `{"schema_id":"LiabilityHandoffRequested","schema_version":1}`, domain.ErrMalformedPayload},
	}
	for _, tc := range cases {
		_, err := receiver.Apply(t.Context(), accounting.FilingSource, []byte(tc.payload))
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: error = %v, want %v", tc.name, err, tc.want)
		}
	}
	if got := len(journalRows(t, st)); got != 0 {
		t.Fatalf("journal rows after malformed payloads = %d, want 0", got)
	}
	if got := countRows(t, st, `SELECT count(*) FROM accounting.outbox`); got != 0 {
		t.Fatalf("outbox rows after malformed payloads = %d, want 0", got)
	}
	base := handoffInput(testHandoffReference, testAmount)
	validPayload, err := filing.BuildLiabilityHandoffRequested(base)
	if err != nil {
		t.Fatalf("build valid handoff: %v", err)
	}
	if _, err := receiver.Apply(t.Context(), accounting.FilingSource, marshalHandoff(t, validPayload)); err != nil {
		t.Fatalf("valid handoff after malformed payloads: %v", err)
	}
}

func TestAccountingReceiverSendEventAndValidation(t *testing.T) {
	t.Parallel()
	st := openAccountingTestStore(t)
	receiver := accounting.NewReceiver(st, clock.NewFixedClock(accountingInstant))
	checkInvalidRefusal(t, st)
	raw := firstPostingPayload(t, testHandoffReference, testAmount)
	event := delivery.Event{
		ID: "evt-handoff-1", Source: accounting.FilingSource,
		Type: accounting.FilingHandoffRequestedType, Data: raw,
	}
	for attempt := range 2 {
		if err := receiver.SendEvent(t.Context(), accounting.Destination, event); err != nil {
			t.Fatalf("SendEvent %d: %v", attempt, err)
		}
	}
	if got := len(journalRows(t, st)); got != 1 {
		t.Fatalf("journal rows = %d, want 1", got)
	}
	if err := receiver.SendEvent(t.Context(), "other", event); err == nil {
		t.Fatal("wrong destination error = nil, want error")
	}
	if err := receiver.SendEvent(t.Context(), accounting.Destination, delivery.Event{Source: "other"}); err == nil {
		t.Fatal("wrong source error = nil, want error")
	}
	if err := receiver.SendEvent(t.Context(), accounting.Destination, delivery.Event{
		Source: accounting.FilingSource, Type: "other",
	}); err == nil {
		t.Fatal("wrong type error = nil, want error")
	}
	if _, err := accounting.NewReceiver(nil, nil).Apply(t.Context(), accounting.FilingSource, raw); err == nil {
		t.Fatal("nil store Apply error = nil, want error")
	}
	if _, err := receiver.Apply(t.Context(), "", raw); err == nil {
		t.Fatal("empty source Apply error = nil, want error")
	}
}

func checkInvalidRefusal(t *testing.T, st *store.Store) {
	t.Helper()
	appendRefusal := func(ctx context.Context, tx pgx.Tx) error {
		return accounting.AppendReply(ctx, tx, "refusal-1", accounting.ActionInstructionRefused,
			"CLM-1", accountingInstant, accounting.LiabilityHandoffRefused{})
	}
	if err := st.WithTx(t.Context(), appendRefusal); err == nil {
		t.Fatal("accepted a handoff refusal as an instruction refusal")
	}
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		return appendRefusal(cancelled, tx)
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled outbox write = %v", err)
	}
}

func TestAccountingOutboxEventValidation(t *testing.T) {
	t.Parallel()
	ack := accounting.LiabilityHandoffAcknowledged{
		SchemaID: accounting.SchemaLiabilityHandoffAcknowledged, SchemaVersion: 1,
		HandoffReference: testHandoffReference, BusinessReferences: []string{testPostReference},
		JournalReference: "JRN-000001", AcknowledgedAt: accountingInstant,
	}
	event, err := accounting.NewEvent("evt-1", accounting.ActionLiabilityHandoffAcknowledged,
		testHandoffReference, 1, 1, accountingInstant, ack)
	if err != nil {
		t.Fatalf("NewEvent: %v", err)
	}
	if event.Action() != accounting.ActionLiabilityHandoffAcknowledged {
		t.Fatalf("event action = %q", event.Action())
	}
	if _, err := accounting.NewEvent("evt-2", "other", "s", 1, 1, accountingInstant, ack); err == nil {
		t.Fatal("unknown action NewEvent error = nil, want error")
	}
	if _, err := accounting.NewEvent("evt-3", accounting.ActionLiabilityHandoffAcknowledged,
		"s", 1, 1, accountingInstant, nil); err == nil {
		t.Fatal("nil payload NewEvent error = nil, want error")
	}
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("encode event: %v", err)
	}
	decoded, err := accounting.DecodeEvent(raw)
	if err != nil {
		t.Fatalf("DecodeEvent: %v", err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("decoded Validate: %v", err)
	}
	if _, err := accounting.DecodeEvent([]byte(`{`)); err == nil {
		t.Fatal("DecodeEvent malformed error = nil, want error")
	}
	badEvents := []struct {
		name   string
		mutate func(*accounting.OutboxEvent)
		want   error
	}{
		{"source", func(e *accounting.OutboxEvent) { e.Source = "other" }, nil},
		{"specversion", func(e *accounting.OutboxEvent) { e.SpecVersion = "0.3" }, domain.ErrMalformedPayload},
		{"type", func(e *accounting.OutboxEvent) { e.Type = "io.civiclevy.other.x" }, domain.ErrMalformedPayload},
		{"missing id", func(e *accounting.OutboxEvent) { e.ID = "" }, domain.ErrMalformedPayload},
		{"missing subject", func(e *accounting.OutboxEvent) { e.Subject = "" }, domain.ErrMalformedPayload},
		{"missing time", func(e *accounting.OutboxEvent) { e.Time = time.Time{} }, domain.ErrMalformedPayload},
		{"missing sequence", func(e *accounting.OutboxEvent) { e.Sequence = 0 }, domain.ErrMalformedPayload},
		{"negative revision", func(e *accounting.OutboxEvent) { e.Revision = -1 }, domain.ErrMalformedPayload},
		{"missing data", func(e *accounting.OutboxEvent) { e.Data = nil }, domain.ErrMalformedPayload},
		{"missing marker", func(e *accounting.OutboxEvent) { e.Data = json.RawMessage(`{}`) }, domain.ErrMalformedPayload},
		{"wrong schema", func(e *accounting.OutboxEvent) {
			e.Data = json.RawMessage(`{"schema_id":"Other","schema_version":1}`)
		}, domain.ErrMalformedPayload},
		{"version 99", func(e *accounting.OutboxEvent) {
			e.Data = json.RawMessage(`{"schema_id":"LiabilityHandoffAcknowledged","schema_version":99}`)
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
}

func TestAccountingJournalIsAppendOnly(t *testing.T) {
	t.Parallel()
	st := openAccountingTestStore(t)
	receiver := accounting.NewReceiver(st, clock.NewFixedClock(accountingInstant))
	if _, err := receiver.Apply(t.Context(), accounting.FilingSource,
		firstPostingPayload(t, testHandoffReference, testAmount)); err != nil {
		t.Fatalf("post handoff: %v", err)
	}
	before := journalRows(t, st)
	_, updateErr := st.Exec(t.Context(), `UPDATE accounting.journal SET amount = '1.00'`)
	_, deleteErr := st.Exec(t.Context(), `DELETE FROM accounting.journal`)
	if updateErr == nil || !strings.Contains(updateErr.Error(), "permission denied") {
		t.Fatalf("journal UPDATE error = %v, want permission denied", updateErr)
	}
	if deleteErr == nil || !strings.Contains(deleteErr.Error(), "permission denied") {
		t.Fatalf("journal DELETE error = %v, want permission denied", deleteErr)
	}
	if after := journalRows(t, st); !reflect.DeepEqual(after, before) {
		t.Fatalf("journal changed by refused mutation: before=%v after=%v", before, after)
	}
}

func TestAccountingReceiverMissingFixtureDirectoryIsClean(t *testing.T) {
	t.Parallel()
	receiver := accounting.NewReceiver(openAccountingTestStore(t), clock.NewFixedClock(accountingInstant),
		accounting.WithFixtureDirectory(filepath.Join(t.TempDir(), "missing")))
	reply, err := receiver.Apply(t.Context(), accounting.FilingSource,
		firstPostingPayload(t, testHandoffReference, testAmount))
	if err != nil || reply.Outcome != accounting.OutcomeAcknowledged {
		t.Fatalf("missing fixture dir = %+v, %v", reply, err)
	}
}

func TestAccountingReceiverRefusesPayloadFieldProblems(t *testing.T) {
	t.Parallel()
	st := openAccountingTestStore(t)
	receiver := accounting.NewReceiver(st, clock.NewFixedClock(accountingInstant))
	base := handoffInput(testHandoffReference, testAmount)
	basePayload, err := filing.BuildLiabilityHandoffRequested(base)
	if err != nil {
		t.Fatalf("build base: %v", err)
	}
	basePayload.Entries = append([]filing.LiabilityHandoffEntry(nil), basePayload.Entries...)
	cases := []struct {
		name   string
		mutate func(*filing.LiabilityHandoffRequested)
	}{
		{"missing handoff", func(p *filing.LiabilityHandoffRequested) { p.HandoffReference = "" }},
		{"missing return", func(p *filing.LiabilityHandoffRequested) { p.ReturnReference = "" }},
		{"missing filed at", func(p *filing.LiabilityHandoffRequested) { p.FiledAt = time.Time{} }},
		{"negative lateness", func(p *filing.LiabilityHandoffRequested) { p.Lateness.DaysLate = -1 }},
		{"no entries", func(p *filing.LiabilityHandoffRequested) { p.Entries = nil }},
		{"unknown kind", func(p *filing.LiabilityHandoffRequested) { p.Entries[0].Kind = "other" }},
		{"empty business ref", func(p *filing.LiabilityHandoffRequested) { p.Entries[0].BusinessReference = "" }},
		{"bad version", func(p *filing.LiabilityHandoffRequested) { p.Entries[0].VersionNo = 0 }},
		{"bad amount", func(p *filing.LiabilityHandoffRequested) { p.Entries[0].Amount = "abc" }},
		{"empty currency", func(p *filing.LiabilityHandoffRequested) { p.Entries[0].Currency = "" }},
		{"post reverses", func(p *filing.LiabilityHandoffRequested) { p.Entries[0].Reverses = "x" }},
		{"duplicate reference", func(p *filing.LiabilityHandoffRequested) {
			p.Entries = append(p.Entries, p.Entries[0])
		}},
		{"reverse self", func(p *filing.LiabilityHandoffRequested) {
			p.Entries[0].Kind = "reverse"
			p.Entries[0].Reverses = p.Entries[0].BusinessReference
		}},
		{"reverse without target", func(p *filing.LiabilityHandoffRequested) {
			p.Entries[0].Kind = "reverse"
		}},
	}
	for _, tc := range cases {
		payload := basePayload
		payload.Entries = append([]filing.LiabilityHandoffEntry(nil), basePayload.Entries...)
		tc.mutate(&payload)
		_, err := receiver.Apply(t.Context(), accounting.FilingSource, marshalHandoff(t, payload))
		if !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("%s: error = %v, want malformed-payload", tc.name, err)
		}
	}
	if got := len(journalRows(t, st)); got != 0 {
		t.Fatalf("journal rows after field problems = %d, want 0", got)
	}
}

type f2jReplyResult struct {
	reply accounting.Reply
	err   error
}

func TestAccountingReceiverSupersedeCommitsEntriesTogether(t *testing.T) {
	t.Parallel()
	base, st := openAccountingTestStores(t)
	receiver := accounting.NewReceiver(st, clock.NewFixedClock(accountingInstant))
	f2jApplyInitialPosting(t, receiver)
	lockConn := f2jConnect(t, base)
	const pauseLock int64 = 77201945
	f2jInstallPauseTrigger(t, lockConn, pauseLock)
	raw := f2jSupersedeRaw(t)
	done := make(chan f2jReplyResult, 1)
	go func() {
		reply, applyErr := receiver.Apply(t.Context(), accounting.FilingSource, raw)
		done <- f2jReplyResult{reply: reply, err: applyErr}
	}()
	f2jWaitForPause(t, lockConn)
	reader := f2jConnect(t, base)
	f2jAssertJournal(t, reader, 1, testAmount)
	f2jUnlockPause(t, lockConn, pauseLock)
	result := f2jAwaitReply(t, done)
	if result.err != nil || result.reply.Outcome != accounting.OutcomeAcknowledged {
		t.Fatalf("supersede after pause = %+v, %v", result.reply, result.err)
	}
	f2jAssertJournal(t, reader, 3, testSecondAmount)
}

func f2jConnect(t *testing.T, base string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), base)
	if err != nil {
		t.Fatalf("connect test session: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func f2jApplyInitialPosting(t *testing.T, receiver *accounting.Receiver) {
	t.Helper()
	reply, err := receiver.Apply(t.Context(), accounting.FilingSource,
		firstPostingPayload(t, testHandoffReference, testAmount))
	if err != nil || reply.Outcome != accounting.OutcomeAcknowledged {
		t.Fatalf("initial posting = %+v, %v", reply, err)
	}
}

func f2jInstallPauseTrigger(t *testing.T, conn *pgx.Conn, pauseLock int64) {
	t.Helper()
	if _, err := conn.Exec(t.Context(), `CREATE SEQUENCE accounting.test_f2j_pause_seq AS integer;
CREATE FUNCTION accounting.test_f2j_pause_after_reverse() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
BEGIN
    IF NEW.business_reference = '`+testV2PostReference+`' THEN
        PERFORM setval('accounting.test_f2j_pause_seq', 1, false);
        PERFORM pg_advisory_xact_lock(`+strconv.FormatInt(pauseLock, 10)+`);
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER test_f2j_pause BEFORE INSERT ON accounting.journal
FOR EACH ROW EXECUTE FUNCTION accounting.test_f2j_pause_after_reverse();`); err != nil {
		t.Fatalf("install pause trigger: %v", err)
	}
	if _, err := conn.Exec(t.Context(), `SELECT pg_advisory_lock($1)`, pauseLock); err != nil {
		t.Fatalf("hold pause lock: %v", err)
	}
}

func f2jSupersedeRaw(t *testing.T) []byte {
	t.Helper()
	supersede := handoffInput(testSecondHandoffReference, testSecondAmount)
	supersede.Cause = filing.HandoffCauseSupersede
	supersede.Entries = []filing.HandoffEntryInput{
		{Kind: filing.HandoffEntryReverse, VersionNo: 1, Sequence: 1, Amount: testAmount,
			Currency: testCurrency, Reverses: testPostReference},
		{Kind: filing.HandoffEntryPost, VersionNo: 2, Sequence: 1, Amount: testSecondAmount,
			Currency: testCurrency},
	}
	payload, err := filing.BuildLiabilityHandoffRequested(supersede)
	if err != nil {
		t.Fatalf("build supersede: %v", err)
	}
	return marshalHandoff(t, payload)
}

func f2jAssertJournal(t *testing.T, conn *pgx.Conn, wantCount int, wantNet string) {
	t.Helper()
	var count int
	var net string
	if err := conn.QueryRow(t.Context(), `SELECT count(*),
		COALESCE(sum(CASE kind WHEN 'post' THEN amount::numeric
		                      ELSE -amount::numeric END)::text, '0')
		FROM accounting.journal`).Scan(&count, &net); err != nil {
		t.Fatalf("read accounting journal: %v", err)
	}
	if count != wantCount || net != wantNet {
		t.Fatalf("journal = %d rows net %s, want %d rows net %s",
			count, net, wantCount, wantNet)
	}
}

func f2jUnlockPause(t *testing.T, conn *pgx.Conn, pauseLock int64) {
	t.Helper()
	if _, err := conn.Exec(t.Context(), `SELECT pg_advisory_unlock($1)`, pauseLock); err != nil {
		t.Fatalf("release pause lock: %v", err)
	}
}

func f2jAwaitReply(t *testing.T, done <-chan f2jReplyResult) f2jReplyResult {
	t.Helper()
	select {
	case result := <-done:
		return result
	case <-time.After(5 * time.Second):
		t.Fatal("supersede did not finish after releasing pause")
		return f2jReplyResult{}
	}
}

func f2jWaitForPause(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	var value int64
	var called bool
	var err error
	for range 5000 {
		err = conn.QueryRow(t.Context(),
			`SELECT last_value, is_called FROM accounting.test_f2j_pause_seq`).
			Scan(&value, &called)
		if err == nil && value == 1 && !called {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("supersede never reached the pause trigger: value=%d called=%v err=%v",
		value, called, err)
}
