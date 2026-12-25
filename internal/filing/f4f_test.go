package filing_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func f4fPackWithChannels(t *testing.T, channels ...string) *countrypack.Pack {
	t.Helper()
	base := f1iPack(t)
	copied := *base
	copied.Filing.Definitions = append([]countrypack.ReturnDefinition(nil), base.Filing.Definitions...)
	for i := range copied.Filing.Definitions {
		if copied.Filing.Definitions[i].ReturnType != "vat_monthly" {
			continue
		}
		definition := copied.Filing.Definitions[i]
		definition.Channels = append([]string(nil), channels...)
		copied.Filing.Definitions[i] = definition
	}
	return &copied
}

func f4fPackMandatoryLarge(t *testing.T) *countrypack.Pack {
	t.Helper()
	base := f1iPack(t)
	copied := *base
	copied.Filing.Paper.MandatoryElectronicSegments = []string{countrypack.SizeLarge}
	return &copied
}

func f4fPrepareCleanDraft(t *testing.T, handler http.Handler,
	obligation string,
) filing.ReturnView {
	t.Helper()
	opened := f1iOpenReturn(t, handler, obligation)
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(opened.Reference), `{"revision":1,"fields":`+f1jCleanDraft+`}`),
		http.StatusOK)
	return opened
}

func f4fAssertConflict(t *testing.T, err error, reason domain.Code) {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want 409 %s", reason)
	}
	if status := api.Status(err); status != http.StatusConflict {
		t.Fatalf("status = %d, want 409; err=%v", status, err)
	}
	fields, ok := api.ConflictFields(err)
	if !ok || len(fields) != 1 || fields[0].Pointer != "/channel" ||
		fields[0].Reason != string(reason) || fields[0].Detail == "" {
		t.Fatalf("conflict fields = %+v (%v), want /channel %s with detail",
			fields, ok, reason)
	}
}

func f4fAssertStoredChannel(t *testing.T, st *store.Store, ref, channel string) {
	t.Helper()
	var stored string
	if err := st.QueryRow(t.Context(),
		`SELECT channel FROM return_version WHERE "return" = $1 AND version_no = 1`,
		ref).Scan(&stored); err != nil {
		t.Fatalf("read stored channel: %v", err)
	}
	if stored != channel {
		t.Fatalf("stored channel = %q, want %q", stored, channel)
	}
	var payloadJSON []byte
	if err := st.QueryRow(t.Context(),
		`SELECT data FROM outbox
		 WHERE event_type = $1 AND data->>'return' = $2`,
		filing.EventType(filing.ActionReturnSubmitted), ref).Scan(&payloadJSON); err != nil {
		t.Fatalf("read return_submitted event: %v", err)
	}
	var payload filing.ReturnSubmittedPayload
	if err := json.Unmarshal(payloadJSON, &payload); err != nil {
		t.Fatalf("decode return_submitted payload: %v", err)
	}
	if payload.Channel != channel {
		t.Fatalf("return_submitted channel = %q, want %q", payload.Channel, channel)
	}
}

func TestF4fRefusesChannelNotAllowedAndLeavesStateUnchanged(t *testing.T) {
	t.Parallel()
	pack := f4fPackWithChannels(t, countrypack.ReturnChannelAPI, countrypack.ReturnChannelBulk)
	handler, st := f1iHandlerWithPack(t, pack)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f4fPrepareCleanDraft(t, handler, "ob-1")
	service := filing.NewReturnService(st, pack, f1iClock(), f1oTestOptions()...)
	before := f1lSnapshot(t, st)

	for _, channel := range []string{
		countrypack.ReturnChannelUpload, countrypack.ReturnChannelPortal,
		countrypack.ReturnChannelCounter, "ussd",
	} {
		_, err := service.SubmitOnChannel(t.Context(), f1eOwner1(), opened.Reference,
			channel, filing.ReturnSubmissionInput{})
		f4fAssertConflict(t, err, domain.ReasonChannelNotAllowed)
		if f1lSnapshot(t, st) != before {
			t.Fatalf("refused %s channel changed stored state", channel)
		}
	}

	view, err := service.SubmitOnChannel(t.Context(), f1eOwner1(), opened.Reference,
		countrypack.ReturnChannelBulk, filing.ReturnSubmissionInput{})
	if err != nil {
		t.Fatalf("submit on allowed bulk channel: %v", err)
	}
	if view.Channel != countrypack.ReturnChannelBulk ||
		view.State != filing.ReturnStateSubmitted {
		t.Fatalf("bulk submitted version = %+v", view)
	}
	f4fAssertStoredChannel(t, st, opened.Reference, countrypack.ReturnChannelBulk)
}

func TestF4fRefusesAPIChannelThroughHTTPWhenFormDisallowsIt(t *testing.T) {
	t.Parallel()
	pack := f4fPackWithChannels(t, countrypack.ReturnChannelBulk)
	handler, st := f1iHandlerWithPack(t, pack)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f4fPrepareCleanDraft(t, handler, "ob-1")
	before := f1lSnapshot(t, st)

	rec := f1lSubmit(t, handler, f1eOwner1(), opened.Reference, `{}`, "f4f-disallowed-api")
	f1iAssertProblem(t, rec, http.StatusConflict, "/channel",
		string(domain.ReasonChannelNotAllowed))
	if f1lSnapshot(t, st) != before {
		t.Fatal("refused API channel changed stored state")
	}
}

func TestF4fRecordsChannelOnEveryVersionAndEvent(t *testing.T) {
	t.Parallel()
	pack := f1iPack(t)
	handler, st := f1iHandlerWithPack(t, pack)
	f1iSeedRegistration(t, st, "typereg-1")
	service := filing.NewReturnService(st, pack, f1iClock(), f1oTestOptions()...)
	channels := []string{
		countrypack.ReturnChannelAPI, countrypack.ReturnChannelPortal,
		countrypack.ReturnChannelUpload, countrypack.ReturnChannelBulk,
		countrypack.ReturnChannelCounter,
	}
	var firstReference string
	for i, channel := range channels {
		obligation := fmt.Sprintf("ob-channel-%d", i)
		f1iSeedObligation(t, st, "typereg-1", obligation,
			fmt.Sprintf("2026-%02d-01", i+7), "2026-12-01", "open")
		opened := f4fPrepareCleanDraft(t, handler, obligation)
		if firstReference == "" {
			firstReference = opened.Reference
		}
		view, err := service.SubmitOnChannel(t.Context(), f1eOwner1(),
			opened.Reference, channel, filing.ReturnSubmissionInput{})
		if err != nil {
			t.Fatalf("submit on %s channel: %v", channel, err)
		}
		if view.Channel != channel || view.State != filing.ReturnStateSubmitted {
			t.Fatalf("%s submitted version = %+v", channel, view)
		}
		f4fAssertStoredChannel(t, st, opened.Reference, channel)
	}
	_, err := st.Exec(t.Context(),
		`INSERT INTO return_version
		 ("return", version_no, kind, prior_version, state, channel,
		  definition_code, definition_version, content, content_digest, nil,
		  reason, acknowledged_warnings, submitted_by, on_behalf_of, filed_at,
		  filed_on, revision)
		 SELECT "return", 2, kind, prior_version, 'withdrawn', 'fax',
		        definition_code, definition_version, content, content_digest, nil,
		        reason, acknowledged_warnings, submitted_by, on_behalf_of, filed_at,
		        filed_on, revision
		 FROM return_version WHERE "return" = $1`, firstReference)
	if err == nil || !strings.Contains(err.Error(), "return_version_channel_allowed") {
		t.Fatalf("database accepted an unknown channel or wrong error: %v", err)
	}
}

func TestF4fRefusesCounterForMandatoryElectronicSegment(t *testing.T) {
	t.Parallel()
	pack := f4fPackMandatoryLarge(t)
	handler, st := f1iHandlerWithPack(t, pack)
	f1iSeedRegistration(t, st, "typereg-large")
	if _, err := st.Exec(t.Context(),
		`UPDATE registration_view SET segment = $2 WHERE registration_reference = $1`,
		"typereg-large", countrypack.SizeLarge); err != nil {
		t.Fatalf("set large segment: %v", err)
	}
	f1iSeedObligation(t, st, "typereg-large", "ob-large", "2026-12-01", "2027-01-01", "open")
	opened := f4fPrepareCleanDraft(t, handler, "ob-large")
	service := filing.NewReturnService(st, pack, f1iClock(), f1oTestOptions()...)
	before := f1lSnapshot(t, st)

	_, err := service.SubmitOnChannel(t.Context(), f1eOwner1(), opened.Reference,
		countrypack.ReturnChannelCounter, filing.ReturnSubmissionInput{})
	f4fAssertConflict(t, err, domain.ReasonElectronicFilingRequired)
	if f1lSnapshot(t, st) != before {
		t.Fatal("refused counter filing changed stored state")
	}

	view, err := service.SubmitOnChannel(t.Context(), f1eOwner1(), opened.Reference,
		countrypack.ReturnChannelPortal, filing.ReturnSubmissionInput{})
	if err != nil {
		t.Fatalf("submit on allowed electronic portal channel: %v", err)
	}
	if view.Channel != countrypack.ReturnChannelPortal {
		t.Fatalf("portal submitted version = %+v", view)
	}

	f1iSeedRegistration(t, st, "typereg-small")
	f1iSeedObligation(t, st, "typereg-small", "ob-small", "2026-12-01", "2027-01-01", "open")
	smallOpened := f4fPrepareCleanDraft(t, handler, "ob-small")
	smallView, err := service.SubmitOnChannel(t.Context(), f1eOwner1(), smallOpened.Reference,
		countrypack.ReturnChannelCounter, filing.ReturnSubmissionInput{})
	if err != nil {
		t.Fatalf("counter filing for small segment: %v", err)
	}
	if smallView.Channel != countrypack.ReturnChannelCounter {
		t.Fatalf("small counter submitted version = %+v", smallView)
	}
}

func TestF4fCounterGateUsesSegmentOnFilingDay(t *testing.T) {
	t.Parallel()
	pack := f4fPackMandatoryLarge(t)
	st := openFilingTestStore(t)
	clock := &f1lMutableClock{at: time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)}
	handler := filing.NewReturnHandler(st, pack, clock, f1oTestOptions()...)
	service := filing.NewReturnService(st, pack, clock, f1oTestOptions()...)
	f1iSeedRegistration(t, st, "typereg-1")
	if _, err := st.Exec(t.Context(),
		`INSERT INTO registration_view_fact
		 (registration_reference, kind, effective_from, value, recorded_at, source_event)
		 VALUES
		 ('typereg-1', $1, '2026-12-15', '{"office":"A","segment":"small"}'::jsonb,
		  '2027-01-01T00:00:00Z', 'evt-old'),
		 ('typereg-1', $1, '2027-01-06', '{"office":"A","segment":"large"}'::jsonb,
		  '2027-01-01T00:00:00Z', 'evt-new')`,
		filing.FactAssignment); err != nil {
		t.Fatalf("seed assignment facts: %v", err)
	}
	f1iSeedObligation(t, st, "typereg-1", "ob-before", "2026-12-01", "2026-12-01", "open")
	f1iSeedObligation(t, st, "typereg-1", "ob-after", "2026-11-01", "2026-12-01", "open")
	before := f4fPrepareCleanDraft(t, handler, "ob-before")
	after := f4fPrepareCleanDraft(t, handler, "ob-after")

	first, err := service.SubmitOnChannel(t.Context(), f1eOwner1(), before.Reference,
		countrypack.ReturnChannelCounter, filing.ReturnSubmissionInput{})
	if err != nil {
		t.Fatalf("counter filing before segment change: %v", err)
	}
	if first.Channel != countrypack.ReturnChannelCounter {
		t.Fatalf("before-change counter version = %+v", first)
	}

	clock.at = time.Date(2027, 1, 6, 9, 0, 0, 0, time.UTC)
	snapshot := f1lSnapshot(t, st)
	_, err = service.SubmitOnChannel(t.Context(), f1eOwner1(), after.Reference,
		countrypack.ReturnChannelCounter, filing.ReturnSubmissionInput{})
	f4fAssertConflict(t, err, domain.ReasonElectronicFilingRequired)
	if f1lSnapshot(t, st) != snapshot {
		t.Fatal("refused counter filing after segment change changed stored state")
	}
}
