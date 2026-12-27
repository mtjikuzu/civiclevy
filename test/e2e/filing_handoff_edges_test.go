package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

const (
	a1xV1Fields = `{"box_01_std_sales":"250000.00","box_02_output_vat":"25000.00",` +
		`"box_03_input_vat":"9000.00","box_04_import_vat":"1000.00",` +
		`"box_05_net_tax_due":"15000.00"}`
	a1xV2Fields = `{"box_01_std_sales":"250000.00","box_02_output_vat":"25000.00",` +
		`"box_03_input_vat":"12000.00","box_04_import_vat":"1000.00",` +
		`"box_05_net_tax_due":"12000.00"}`
	a1xV3Fields = `{"box_01_std_sales":"250000.00","box_02_output_vat":"25000.00",` +
		`"box_03_input_vat":"10000.00","box_04_import_vat":"1000.00",` +
		`"box_05_net_tax_due":"14000.00"}`
	a1xRefundFields = `{"box_01_std_sales":"100000.00","box_02_output_vat":"10000.00",` +
		`"box_03_input_vat":"0.00","box_04_import_vat":"70000.00",` +
		`"box_05_net_tax_due":"-60000.00"}`

	a1xReversalTargetNotPosted = "reversal_target_not_posted"
)

type a1xReply struct {
	EventID            string
	Type               string
	Time               time.Time
	Reason             string
	JournalReference   string
	BusinessReferences []string
}

type a1xRealRoute struct {
	a        *app
	pack     *countrypack.Pack
	receiver accounting.HandoffReceiver
	inbox    *filing.Inbox
}

func newA1xRealRoute(t *testing.T, a *app) *a1xRealRoute {
	t.Helper()
	packCopy := *a.pack
	pack := &packCopy
	hasRule := func(kind string) bool {
		return slices.ContainsFunc(pack.Accounting.PostingRules, func(rule countrypack.PostingRule) bool {
			return rule.Kind == kind
		})
	}
	handlers := append(accounting.AssessmentHandlers(pack, a.clock), accounting.AllocationHandler())
	handlers = append(handlers, accounting.ChargeHandlers(pack, a.clock)...)
	service, err := accounting.NewService(hasRule, handlers...)
	if err != nil {
		t.Fatalf("build real accounting service: %v", err)
	}
	acks := filing.NewHandoffAcknowledgements(pack)
	refusals := filing.NewHandoffRefusals()
	inbox := filing.NewInbox(a.filingStore, a.clock, filing.WithInboxApply(
		func(ctx context.Context, tx pgx.Tx, event filing.Event) error {
			if event.Type == filing.EventTypeLiabilityHandoffRefused {
				return refusals.Apply(ctx, tx, event)
			}
			return acks.Apply(ctx, tx, event)
		}))
	return &a1xRealRoute{
		a:    a,
		pack: pack,
		receiver: accounting.HandoffReceiver{
			Store:   a.accountingStore,
			Intake:  accounting.HandoffIntake{Pack: pack, Clock: a.clock},
			Service: service,
		},
		inbox: inbox,
	}
}

func (r *a1xRealRoute) deliver(t *testing.T, handoffRef string) []a1xReply {
	t.Helper()
	marker := r.send(t, handoffRef)
	return r.readReplies(t, handoffRef, marker, true)
}

func (r *a1xRealRoute) deliverToReceiver(t *testing.T, handoffRef string) []a1xReply {
	t.Helper()
	marker := r.send(t, handoffRef)
	return r.readReplies(t, handoffRef, marker, false)
}

func (r *a1xRealRoute) send(t *testing.T, handoffRef string) int64 {
	t.Helper()
	ctx := t.Context()
	event := a1xLatestHandoffEvent(t, r.a, handoffRef)
	var marker int64
	if err := r.a.accountingStore.QueryRow(ctx,
		`SELECT COALESCE(MAX(id), 0) FROM accounting.outbox`).Scan(&marker); err != nil {
		t.Fatalf("read accounting outbox marker: %v", err)
	}
	if err := r.receiver.SendEvent(ctx, "accounting", event); err != nil {
		t.Fatalf("deliver handoff %s to the real receiver: %v", handoffRef, err)
	}
	return marker
}

func (r *a1xRealRoute) readReplies(t *testing.T, handoffRef string, marker int64,
	feedInbox bool,
) []a1xReply {
	t.Helper()
	ctx := t.Context()
	rows, err := r.a.accountingStore.Query(ctx,
		`SELECT event_id, source, event_type, subject, event_time, data
		 FROM accounting.outbox
		 WHERE id > $1 AND event_type IN ($2, $3)
		 ORDER BY id`, marker,
		filing.EventTypeLiabilityHandoffAcknowledged,
		filing.EventTypeLiabilityHandoffRefused)
	if err != nil {
		t.Fatalf("read accounting replies for %s: %v", handoffRef, err)
	}
	defer rows.Close()
	var replies []a1xReply
	for rows.Next() {
		var reply a1xReply
		var source, subject string
		var data []byte
		if err := rows.Scan(&reply.EventID, &source, &reply.Type, &subject, &reply.Time, &data); err != nil {
			t.Fatalf("scan accounting reply: %v", err)
		}
		if feedInbox {
			if err := r.inbox.Receive(ctx, filing.Destination, filing.Event{
				ID: reply.EventID, Source: source, Type: reply.Type,
				Subject: subject, Time: reply.Time, Data: data,
			}); err != nil {
				t.Fatalf("apply accounting reply %s: %v", reply.EventID, err)
			}
		}
		if reply.Type == filing.EventTypeLiabilityHandoffRefused {
			refusal, err := filing.ReadLiabilityHandoffRefused(data)
			if err != nil {
				t.Fatalf("decode refusal %s: %v", reply.EventID, err)
			}
			reply.Reason = refusal.Reason
		} else {
			ack, err := filing.ReadLiabilityHandoffAcknowledged(data)
			if err != nil {
				t.Fatalf("decode acknowledgement %s: %v", reply.EventID, err)
			}
			reply.JournalReference = ack.JournalReference
			reply.BusinessReferences = ack.BusinessReferences
		}
		replies = append(replies, reply)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate accounting replies for %s: %v", handoffRef, err)
	}
	if len(replies) == 0 {
		t.Fatalf("handoff %s produced no accounting reply", handoffRef)
	}
	return replies
}

func a1xLatestHandoffEvent(t *testing.T, a *app, handoffRef string) delivery.Event {
	t.Helper()
	var event delivery.Event
	if err := a.filingStore.QueryRow(t.Context(),
		`SELECT event_id, source, event_type, subject, event_time, data
		 FROM filing.outbox
		 WHERE event_type = $1 AND data->>'handoff_reference' = $2
		 ORDER BY id DESC LIMIT 1`,
		filing.EventType(filing.ActionLiabilityHandoffRequested), handoffRef).
		Scan(&event.ID, &event.Source, &event.Type, &event.Subject, &event.Time, &event.Data); err != nil {
		t.Fatalf("read filing handoff event for %s: %v", handoffRef, err)
	}
	return event
}

func a1xFilingHandoffPayload(t *testing.T, a *app, handoffRef string) filing.LiabilityHandoffRequested {
	t.Helper()
	event := a1xLatestHandoffEvent(t, a, handoffRef)
	payload, err := filing.ReadLiabilityHandoffRequested(event.Data)
	if err != nil {
		t.Fatalf("decode filing handoff payload for %s: %v", handoffRef, err)
	}
	return payload
}

func a1xStartReturn(t *testing.T, a *app, fields string) string {
	t.Helper()
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)
	clk := newFilingClock(t, a)
	clk.atLocal("2027-01-05", "09:00:00")
	clk.runDailyWork()
	obligation := filingOpenObligation(t, a, testTokenApplicant1, vat.Reference)
	opened := filingOpenReturn(t, a, testTokenApplicant1, obligation.Reference)
	var parsed any
	if err := json.Unmarshal([]byte(fields), &parsed); err != nil {
		t.Fatalf("decode return fields: %v", err)
	}
	saved := journeyCall(t, a, "save A1x return draft", http.MethodPut,
		"/api/v1/returns/"+opened.Reference+"/draft", testTokenApplicant1,
		journeyBody(t, "save A1x return draft", map[string]any{"revision": 1, "fields": parsed}))
	journeyStatus(t, "save A1x return draft", saved, http.StatusOK)
	return opened.Reference
}

func a1xSubmitVersion(t *testing.T, a *app, returnRef, key string) {
	t.Helper()
	resp := a.filingSubmitCall(t, "submit return version "+key, http.MethodPost,
		"/api/v1/returns/"+returnRef+"/submission", testTokenApplicant1,
		`{"acknowledged_warnings":[],"confirm_supersede":true}`, key)
	version := journeyDecodeResponse[filing.ReturnVersionView](t,
		"submit return version "+key, resp, http.StatusCreated)
	if version.Return != returnRef {
		t.Fatalf("submitted return = %q, want %s", version.Return, returnRef)
	}
}

func a1xAmendVersion(t *testing.T, a *app, returnRef, fields, key string) {
	t.Helper()
	started := journeyCall(t, a, "start amendment", http.MethodPost,
		"/api/v1/returns/"+returnRef+"/amendments", testTokenApplicant1,
		journeyBody(t, "start amendment", map[string]any{"reason": "A1x edge case amendment"}))
	journeyStatus(t, "start amendment", started, http.StatusCreated)
	var parsed any
	if err := json.Unmarshal([]byte(fields), &parsed); err != nil {
		t.Fatalf("decode amendment fields: %v", err)
	}
	saved := journeyCall(t, a, "save amendment draft", http.MethodPut,
		"/api/v1/returns/"+returnRef+"/draft", testTokenApplicant1,
		journeyBody(t, "save amendment draft", map[string]any{"revision": 1, "fields": parsed}))
	journeyStatus(t, "save amendment draft", saved, http.StatusOK)
	a1xSubmitVersion(t, a, returnRef, key)
}

func a1xCancelStandingVersion(t *testing.T, a *app, returnRef string) {
	t.Helper()
	proposed := journeyCall(t, a, "propose cancellation", http.MethodPost,
		"/api/v1/returns/"+returnRef+"/cancellation-requests", testTokenMakerA,
		journeyBody(t, "propose cancellation", map[string]any{"reason": "A1x cancel"}))
	request := journeyDecodeResponse[filing.RequestView](t,
		"propose cancellation", proposed, http.StatusCreated)
	decided := journeyCall(t, a, "approve cancellation", http.MethodPost,
		"/api/v1/filing-requests/"+request.Reference+"/decision", testTokenCheckerA,
		`{"decision":"approve","revision":1}`)
	view := journeyDecodeResponse[filing.RequestView](t, "approve cancellation",
		decided, http.StatusOK)
	if view.State != filing.RequestStateApproved {
		t.Fatalf("approved cancellation state = %q, want approved", view.State)
	}
}

func a1xHandoffRef(t *testing.T, a *app, returnRef, cause string, postVersion int) string {
	t.Helper()
	var ref string
	if err := a.filingStore.QueryRow(t.Context(),
		`SELECT h.reference FROM filing.liability_handoff h
		 JOIN filing.liability_handoff_entry e ON e.handoff = h.reference
		 WHERE h."return" = $1 AND h.cause = $2 AND e.kind = 'post' AND e.version_no = $3
		 ORDER BY h.requested_at DESC, h.reference DESC LIMIT 1`,
		returnRef, cause, postVersion).Scan(&ref); err != nil {
		t.Fatalf("read %s handoff for %s v%d: %v", cause, returnRef, postVersion, err)
	}
	return ref
}

func a1xReadHandoff(t *testing.T, a *app, handoffRef string) filing.LiabilityHandoffView {
	t.Helper()
	resp := journeyCall(t, a, "read handoff", http.MethodGet,
		"/api/v1/liability-handoffs/"+handoffRef, "supervisor-a", "")
	return journeyDecodeResponse[filing.LiabilityHandoffView](t, "read handoff",
		resp, http.StatusOK)
}

func a1xAttemptRetry(t *testing.T, a *app, handoffRef string) httpResult {
	t.Helper()
	return journeyCall(t, a, "retry refused handoff", http.MethodPost,
		"/api/v1/liability-handoffs/"+handoffRef+"/retry", "supervisor-a", "")
}

func a1xRetryHandoff(t *testing.T, a *app, handoffRef string) filing.LiabilityHandoffView {
	t.Helper()
	resp := a1xAttemptRetry(t, a, handoffRef)
	return journeyDecodeResponse[filing.LiabilityHandoffView](t, "retry refused handoff",
		resp, http.StatusOK)
}

func a1xAssertAcknowledged(t *testing.T, replies []a1xReply) a1xReply {
	t.Helper()
	if len(replies) != 1 || replies[0].Type != filing.EventTypeLiabilityHandoffAcknowledged {
		t.Fatalf("handoff replies = %+v, want one acknowledgement", replies)
	}
	return replies[0]
}

func a1xAssertRefused(t *testing.T, replies []a1xReply, reason string) a1xReply {
	t.Helper()
	if len(replies) != 1 || replies[0].Type != filing.EventTypeLiabilityHandoffRefused ||
		replies[0].Reason != reason {
		t.Fatalf("handoff replies = %+v, want one refusal with %s", replies, reason)
	}
	return replies[0]
}

type a1xReplacementSetup struct {
	returnRef        string
	cancelRef        string
	cancelPayload    filing.LiabilityHandoffRequested
	replacementRef   string
	replacementEntry filing.LiabilityHandoffRequested
}

func a1xStageReplacement(t *testing.T, a *app, route *a1xRealRoute) a1xReplacementSetup {
	t.Helper()
	returnRef := a1xStartReturn(t, a, a1xV1Fields)
	a1xSubmitVersion(t, a, returnRef, "a1x-v1")
	first := a1xHandoffRef(t, a, returnRef, filing.HandoffCauseFirstPosting, 1)
	a1xAssertAcknowledged(t, route.deliver(t, first))
	a1xAmendVersion(t, a, returnRef, a1xV2Fields, "a1x-v2")
	second := a1xHandoffRef(t, a, returnRef, filing.HandoffCauseSupersede, 2)
	a1xAssertAcknowledged(t, route.deliver(t, second))
	a1xCancelStandingVersion(t, a, returnRef)
	cancelRef := a1xHandoffRef(t, a, returnRef, filing.HandoffCauseCancel, 1)
	cancelPayload := a1xFilingHandoffPayload(t, a, cancelRef)
	a1xAmendVersion(t, a, returnRef, a1xV3Fields, "a1x-v3")
	replacementRef := a1xHandoffRef(t, a, returnRef, filing.HandoffCauseSupersede, 3)
	replacement := a1xFilingHandoffPayload(t, a, replacementRef)
	if len(replacement.Entries) != 2 ||
		replacement.Entries[0].Kind != filing.HandoffEntryReverse ||
		replacement.Entries[1].Kind != filing.HandoffEntryPost ||
		replacement.Entries[0].Reverses != cancelPayload.Entries[1].BusinessReference {
		t.Fatalf("replacement entries = %+v, want reverse of restored posting then post", replacement.Entries)
	}
	return a1xReplacementSetup{
		returnRef: returnRef, cancelRef: cancelRef, cancelPayload: cancelPayload,
		replacementRef: replacementRef, replacementEntry: replacement,
	}
}

func a1xAssertJournalHoldsReplacement(t *testing.T, a *app,
	entries []filing.LiabilityHandoffEntry,
) {
	t.Helper()
	reverseRef, postRef := entries[0].BusinessReference, entries[1].BusinessReference
	var journals, rows, refs int
	if err := a.accountingStore.QueryRow(t.Context(),
		`SELECT count(DISTINCT journal_id), count(*), count(DISTINCT business_reference)
		 FROM accounting.ledger_entry
		 WHERE source = $1 AND business_reference IN ($2, $3)`,
		filing.Source, reverseRef, postRef).Scan(&journals, &rows, &refs); err != nil {
		t.Fatalf("read replacement ledger entries: %v", err)
	}
	if journals != 1 || rows != 2 || refs != 2 {
		t.Fatalf("replacement ledger entries = %d journals, %d rows, %d references; want one journal with both entries",
			journals, rows, refs)
	}
	var duplicates int
	if err := a.accountingStore.QueryRow(t.Context(),
		`SELECT count(*) FROM (
		   SELECT business_reference FROM accounting.ledger_entry
		   GROUP BY business_reference HAVING count(*) > 1) d`).Scan(&duplicates); err != nil {
		t.Fatalf("count duplicate business references: %v", err)
	}
	if duplicates != 0 {
		t.Fatalf("duplicate business references in the real ledger = %d, want 0", duplicates)
	}
	for _, want := range []struct {
		ref  string
		kind string
	}{
		{reverseRef, "assessment_reversal"},
		{postRef, "assessment"},
	} {
		var kind string
		if err := a.accountingStore.QueryRow(t.Context(),
			`SELECT kind FROM accounting.ledger_entry
			 WHERE source = $1 AND business_reference = $2`,
			filing.Source, want.ref).Scan(&kind); err != nil {
			t.Fatalf("read ledger entry %s: %v", want.ref, err)
		}
		if kind != want.kind {
			t.Fatalf("ledger entry %s kind = %q, want %s", want.ref, kind, want.kind)
		}
	}
}

func TestA1xRefusedReplacementRetriedThroughFilingAPI(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "a1xreplacement").url)
	route := newA1xRealRoute(t, a)
	setup := a1xStageReplacement(t, a, route)

	refused := a1xAssertRefused(t, route.deliver(t, setup.replacementRef),
		a1xReversalTargetNotPosted)
	if got := a1xReadHandoff(t, a, setup.replacementRef); got.State != filing.HandoffStateRefused ||
		got.RefusalReason != a1xReversalTargetNotPosted {
		t.Fatalf("refused replacement view = %+v", got)
	}

	a1xAssertAcknowledged(t, route.deliver(t, setup.cancelRef))
	retryResp := a1xAttemptRetry(t, a, setup.replacementRef)
	if retryResp.Status != http.StatusInternalServerError {
		t.Fatalf("retry refused replacement status = %d, want 500 from Filing's retry builder; body=%s",
			retryResp.Status, string(retryResp.Body))
	}
	_, retryErr := filing.NewHandoffService(a.filingStore, a.pack, a.clock).Retry(
		t.Context(), journeyPrincipals()["supervisor-a"], setup.replacementRef)
	if retryErr == nil || !strings.Contains(retryErr.Error(), "business reference") ||
		!strings.Contains(retryErr.Error(), "disagrees with") {
		t.Fatalf("Filing retry error = %v, want business reference mismatch", retryErr)
	}
	if got := a1xReadHandoff(t, a, setup.replacementRef); got.State != filing.HandoffStateRefused ||
		got.Attempts != 0 || got.RefusalReason != a1xReversalTargetNotPosted {
		t.Fatalf("handoff after failed Filing retry = %+v, want unchanged refused", got)
	}
	var retryEvents int
	if err := a.filingStore.QueryRow(t.Context(),
		`SELECT count(*) FROM filing.outbox
		 WHERE event_type = $1 AND data->>'handoff_reference' = $2
		   AND event_id LIKE '%:retry:%'`,
		filing.EventType(filing.ActionLiabilityHandoffRequested), setup.replacementRef).
		Scan(&retryEvents); err != nil {
		t.Fatalf("count emitted retry events: %v", err)
	}
	if retryEvents != 0 {
		t.Fatalf("failed Filing retry emitted %d handoff events, want 0", retryEvents)
	}

	ack := a1xAssertAcknowledged(t, route.deliverToReceiver(t, setup.replacementRef))
	if len(ack.BusinessReferences) != 2 ||
		ack.BusinessReferences[0] != setup.replacementEntry.Entries[0].BusinessReference ||
		ack.BusinessReferences[1] != setup.replacementEntry.Entries[1].BusinessReference {
		t.Fatalf("same-instruction retry acknowledgement references = %v, want %+v",
			ack.BusinessReferences, setup.replacementEntry.Entries)
	}
	a1xAssertJournalHoldsReplacement(t, a, setup.replacementEntry.Entries)
	refusedView := a1xReadHandoff(t, a, setup.replacementRef)
	if refusedView.State != filing.HandoffStateRefused ||
		refusedView.RefusalReason != a1xReversalTargetNotPosted ||
		refusedView.Attempts != 0 {
		t.Fatalf("replacement view after same-instruction receiver retry = %+v; refusal event was %s",
			refusedView, refused.EventID)
	}
	if got := a1xHandoffRef(t, a, setup.returnRef, filing.HandoffCauseSupersede, 3); got != setup.replacementRef {
		t.Fatalf("replacement handoff reference changed to %s, want %s", got, setup.replacementRef)
	}
}

func TestA1xRestoredRefundReturnHandoffFlagThroughFilingAPI(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "a1xrefund").url)
	route := newA1xRealRoute(t, a)
	returnRef := a1xStartReturn(t, a, a1xRefundFields)
	a1xSubmitVersion(t, a, returnRef, "a1x-refund-v1")
	firstRef := a1xHandoffRef(t, a, returnRef, filing.HandoffCauseFirstPosting, 1)
	firstPayload := a1xFilingHandoffPayload(t, a, firstRef)
	if !firstPayload.RefundVerifyHold {
		t.Fatalf("original refund handoff refund_verify_hold = false, want true")
	}
	a1xAssertAcknowledged(t, route.deliver(t, firstRef))

	a1xAmendVersion(t, a, returnRef, a1xV1Fields, "a1x-refund-v2")
	supersedeRef := a1xHandoffRef(t, a, returnRef, filing.HandoffCauseSupersede, 2)
	a1xAssertAcknowledged(t, route.deliver(t, supersedeRef))

	a1xCancelStandingVersion(t, a, returnRef)
	cancelRef := a1xHandoffRef(t, a, returnRef, filing.HandoffCauseCancel, 1)
	restored := a1xFilingHandoffPayload(t, a, cancelRef)
	if len(restored.Entries) != 2 ||
		restored.Entries[1].Kind != filing.HandoffEntryPost ||
		restored.Entries[1].VersionNo != 1 || restored.Entries[1].Amount != "-60000.00" {
		t.Fatalf("restored cancellation handoff entries = %+v", restored.Entries)
	}
	if !restored.RefundVerifyHold {
		t.Fatalf("restored refund handoff refund_verify_hold = false, want true like the original")
	}
	var refundFlag bool
	if err := a.filingStore.QueryRow(t.Context(),
		`SELECT refund_flag FROM filing.assessment
		 WHERE "return" = $1 AND version_no = 1`, returnRef).Scan(&refundFlag); err != nil {
		t.Fatalf("read restored assessment refund_flag: %v", err)
	}
	if !refundFlag {
		t.Fatalf("restored assessment refund_flag = false, want true")
	}
	ack := a1xAssertAcknowledged(t, route.deliver(t, cancelRef))
	if len(ack.BusinessReferences) != 2 ||
		ack.BusinessReferences[1] != restored.Entries[1].BusinessReference {
		t.Fatalf("restored handoff acknowledgement references = %v", ack.BusinessReferences)
	}
	var creditRefs int
	if err := a.accountingStore.QueryRow(t.Context(),
		`SELECT count(*) FROM accounting.credit WHERE origin_reference = $1`,
		restored.Entries[1].BusinessReference).Scan(&creditRefs); err != nil {
		t.Fatalf("count restored credits: %v", err)
	}
	if creditRefs != 1 {
		t.Fatalf("restored assessment credits = %d, want 1", creditRefs)
	}
	var activeHolds int
	if err := a.accountingStore.QueryRow(t.Context(),
		`SELECT count(*) FROM accounting.hold h
		 JOIN accounting.credit c ON c.id = h.credit_id
		 WHERE c.origin_reference = $1 AND h.kind = 'refund_verify' AND h.state = 'active'`,
		restored.Entries[1].BusinessReference).Scan(&activeHolds); err != nil {
		t.Fatalf("count restored refund holds: %v", err)
	}
	if activeHolds != 1 {
		t.Fatalf("restored refund credit active verification holds = %d, want 1", activeHolds)
	}
}

func a1xMismatchedCurrencyDelivery(t *testing.T, a *app, route *a1xRealRoute,
	handoffRef, reason string,
) a1xReply {
	t.Helper()
	route.pack.Currency = "not-" + a.pack.Currency
	reply := a1xAssertRefused(t, route.deliver(t, handoffRef), reason)
	route.pack.Currency = a.pack.Currency
	return reply
}

func a1xAssertRefusedView(t *testing.T, view filing.LiabilityHandoffView, reason string,
	attempts, revision int, requestedAt time.Time,
) {
	t.Helper()
	if view.State != filing.HandoffStateRefused {
		t.Fatalf("handoff state = %q, want refused; view=%+v", view.State, view)
	}
	if view.RefusalReason != reason {
		t.Fatalf("handoff refusal reason = %q, want %s", view.RefusalReason, reason)
	}
	if view.Attempts != attempts || view.Revision != revision {
		t.Fatalf("handoff attempts/revision = %d/%d, want %d/%d",
			view.Attempts, view.Revision, attempts, revision)
	}
	if !view.RequestedAt.Equal(requestedAt) {
		t.Fatalf("handoff requested_at = %s, want %s", view.RequestedAt, requestedAt)
	}
}

func a1xAssertRequestedView(t *testing.T, view filing.LiabilityHandoffView,
	requestedAt time.Time,
) {
	t.Helper()
	if view.State != filing.HandoffStateRequested {
		t.Fatalf("handoff state = %q, want requested; view=%+v", view.State, view)
	}
	if view.Attempts != 1 || view.Revision != 3 || !view.RequestedAt.Equal(requestedAt) {
		t.Fatalf("retried handoff view = %+v, want requested attempt 1 at %s", view, requestedAt)
	}
}

func a1xAssertSameInstruction(t *testing.T, got, want filing.LiabilityHandoffRequested) {
	t.Helper()
	if got.HandoffReference != want.HandoffReference {
		t.Fatalf("retried handoff reference = %s, want %s", got.HandoffReference, want.HandoffReference)
	}
	if !reflect.DeepEqual(got.Entries, want.Entries) {
		t.Fatalf("retried handoff entries = %+v, want %+v", got.Entries, want.Entries)
	}
}

func a1xFilingInboxAppliedAt(t *testing.T, a *app, eventID string) time.Time {
	t.Helper()
	var appliedAt time.Time
	if err := a.filingStore.QueryRow(t.Context(),
		`SELECT applied_at FROM filing.inbox_event
		 WHERE source = $1 AND event_id = $2`,
		filing.AccountingSource, eventID).Scan(&appliedAt); err != nil {
		t.Fatalf("read Filing inbox record for %s: %v", eventID, err)
	}
	return appliedAt.UTC()
}

func a1xCountFilingInboxEvents(t *testing.T, a *app, eventIDs ...string) int {
	t.Helper()
	var count int
	if err := a.filingStore.QueryRow(t.Context(),
		`SELECT count(*) FROM filing.inbox_event
		 WHERE source = $1 AND event_id = ANY($2)`,
		filing.AccountingSource, eventIDs).Scan(&count); err != nil {
		t.Fatalf("count Filing inbox events: %v", err)
	}
	return count
}

func a1xAccountingRefusalInstants(t *testing.T, a *app, handoffRef, reason string) []time.Time {
	t.Helper()
	rows, err := a.accountingStore.Query(t.Context(),
		`SELECT refused_at FROM accounting.instruction_refusal
		 WHERE reference = $1 AND reason = $2 ORDER BY id`, handoffRef, reason)
	if err != nil {
		t.Fatalf("read accounting instruction refusals: %v", err)
	}
	defer rows.Close()
	var instants []time.Time
	for rows.Next() {
		var at time.Time
		if err := rows.Scan(&at); err != nil {
			t.Fatalf("scan accounting instruction refusal: %v", err)
		}
		instants = append(instants, at.UTC())
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate accounting instruction refusals: %v", err)
	}
	return instants
}

func TestA1xSecondRefusalThroughFilingAPI(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "a1xsecond").url)
	route := newA1xRealRoute(t, a)
	returnRef := a1xStartReturn(t, a, a1xV1Fields)
	a1xSubmitVersion(t, a, returnRef, "a1x-second-v1")
	handoffRef := a1xHandoffRef(t, a, returnRef, filing.HandoffCauseFirstPosting, 1)
	original := a1xFilingHandoffPayload(t, a, handoffRef)
	requestedAt := a1xReadHandoff(t, a, handoffRef).RequestedAt
	const reason = "currency_not_ledger_currency"

	firstAt := a.clock.Now().Add(time.Hour)
	a.clock.Set(firstAt)
	first := a1xMismatchedCurrencyDelivery(t, a, route, handoffRef, reason)
	if !first.Time.Equal(firstAt) {
		t.Fatalf("first refusal event time = %s, want %s", first.Time, firstAt)
	}
	firstView := a1xReadHandoff(t, a, handoffRef)
	a1xAssertRefusedView(t, firstView, reason, 0, 2, requestedAt)

	retryAt := firstAt.Add(time.Hour)
	a.clock.Set(retryAt)
	retried := a1xRetryHandoff(t, a, handoffRef)
	a1xAssertRequestedView(t, retried, retryAt)
	a1xAssertSameInstruction(t, a1xFilingHandoffPayload(t, a, handoffRef), original)

	secondAt := retryAt.Add(time.Hour)
	a.clock.Set(secondAt)
	second := a1xMismatchedCurrencyDelivery(t, a, route, handoffRef, reason)
	if second.EventID == first.EventID {
		t.Fatalf("second refusal reused event id %s", first.EventID)
	}
	if !second.Time.Equal(secondAt) {
		t.Fatalf("second refusal event time = %s, want %s", second.Time, secondAt)
	}
	secondView := a1xReadHandoff(t, a, handoffRef)
	a1xAssertRefusedView(t, secondView, reason, 1, firstView.Revision+2, retryAt)
	if got := a1xFilingInboxAppliedAt(t, a, second.EventID); !got.Equal(secondAt) {
		t.Fatalf("second refusal applied at %s, want %s", got, secondAt)
	}
	if got := a1xCountFilingInboxEvents(t, a, first.EventID, second.EventID); got != 2 {
		t.Fatalf("Filing inbox refusal events = %d, want 2", got)
	}
	wantRefusedAt := []time.Time{firstAt, secondAt}
	if got := a1xAccountingRefusalInstants(t, a, handoffRef, reason); !reflect.DeepEqual(got, wantRefusedAt) {
		t.Fatalf("accounting refusal instants = %v, want %v", got, wantRefusedAt)
	}
}
