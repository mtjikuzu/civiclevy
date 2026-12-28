package outbound

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

var testTime = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

func TestRequestKeyDeterministicAndDistinct(t *testing.T) {
	t.Parallel()
	first := RequestKey("app-1", KindYearEndChange)
	if again := RequestKey("app-1", KindYearEndChange); again != first {
		t.Fatalf("RequestKey replay = %q, want %q", again, first)
	}
	if first == "" {
		t.Fatal("RequestKey returned empty key")
	}
	others := []string{
		RequestKey("app-2", KindYearEndChange),
		RequestKey("app-1", KindSectorTransfer),
		RequestKey("app-1|certificate_replacement", KindYearEndChange),
		RequestKey("app-1", "other_kind"),
	}
	if RequestKey("a|b", "c") == RequestKey("a", "b|c") {
		t.Fatal("RequestKey does not separate length-prefixed fields")
	}
	for _, other := range others {
		if other == first {
			t.Fatalf("RequestKey collision: %q", other)
		}
	}
}

func TestRequestConstructorsAndPayloads(t *testing.T) {
	t.Parallel()
	yearEnd := YearEndChangeRequest("app-1", "party-1", "taxpayer-1", "02-28", "12-31", testTime)
	assertRequestBasics(t, yearEnd, KindYearEndChange, DestinationFiling, ActionYearEndChange)
	if yearEnd.PreviousYearEnd != "02-28" || yearEnd.NewYearEnd != "12-31" {
		t.Fatalf("year end request = %+v", yearEnd)
	}
	assertPayload(t, yearEnd, map[string]any{
		"previous_year_end": "02-28",
		"new_year_end":      "12-31",
	})

	transfer := SectorTransferRequest("app-1", "party-1", "taxpayer-1", "6201", "4690", testTime)
	assertRequestBasics(t, transfer, KindSectorTransfer, DestinationSectorTransfer, ActionSectorTransfer)
	assertPayload(t, transfer, map[string]any{
		"previous_sector": "6201",
		"new_sector":      "4690",
	})

	certificate := CertificateReplacementRequest("app-1", "party-1", "taxpayer-1",
		[]string{"/profile/addresses/0/first_line"}, testTime)
	assertRequestBasics(t, certificate, KindCertificateReplacement, DestinationCertificate, ActionCertificateReplacement)
	if len(certificate.ChangedFields) != 1 {
		t.Fatalf("certificate changed fields = %v", certificate.ChangedFields)
	}
	assertPayload(t, certificate, map[string]any{
		"changed_fields": []any{"/profile/addresses/0/first_line"},
	})

	emptyCertificate := CertificateReplacementRequest("app-1", "party-1", "taxpayer-1", nil, testTime)
	assertPayload(t, emptyCertificate, map[string]any{"changed_fields": []any{}})
}

func assertRequestBasics(t *testing.T, req Request, kind, destination, action string) {
	t.Helper()
	if req.Key != RequestKey(req.Amendment, kind) {
		t.Fatalf("key = %q, want deterministic key for %s/%s", req.Key, req.Amendment, kind)
	}
	if req.Kind != kind || req.Destination != destination || req.Action != action {
		t.Fatalf("request routing = %+v", req)
	}
	if req.Amendment != "app-1" || req.Party != "party-1" || req.Taxpayer != "taxpayer-1" ||
		!req.CreatedAt.Equal(testTime) {
		t.Fatalf("request identity = %+v", req)
	}
}

func assertPayload(t *testing.T, req Request, want map[string]any) {
	t.Helper()
	data, err := req.payload()
	if err != nil {
		t.Fatalf("payload error = %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("decode payload %s: %v", data, err)
	}
	if len(got) != len(want) {
		t.Fatalf("payload = %v, want %v", got, want)
	}
	for key, wantValue := range want {
		gotJSON, _ := json.Marshal(got[key])
		wantJSON, _ := json.Marshal(wantValue)
		if string(gotJSON) != string(wantJSON) {
			t.Fatalf("payload[%s] = %s, want %s", key, gotJSON, wantJSON)
		}
	}
}

func TestRequestValidation(t *testing.T) {
	t.Parallel()
	valid := YearEndChangeRequest("app-1", "party-1", "taxpayer-1", "02-28", "12-31", testTime)
	if err := valid.valid(); err != nil {
		t.Fatalf("valid request error = %v", err)
	}
	invalid := []Request{
		{},
		{Key: "k", Amendment: "a", Party: "p", Kind: KindYearEndChange, Destination: "d", Action: "a"},
		{Key: "k", Amendment: "a", Party: "p", Kind: "unknown", Destination: "d", Action: "a", CreatedAt: testTime},
	}
	for i, req := range invalid {
		if err := req.valid(); err == nil {
			t.Fatalf("invalid request %d accepted", i)
		}
	}
}

func TestEnqueueTxIdempotentAndListed(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistryAdmin(t)
	seedPartyApplication(t, st)
	ctx := t.Context()

	request := YearEndChangeRequest("app-1", "party-1", "taxpayer-1", "02-28", "12-31", testTime)

	created, err := enqueueInTx(t, st, request)
	if err != nil || !created {
		t.Fatalf("first enqueue = %v/%v, want created", created, err)
	}
	created, err = enqueueInTx(t, st, request)
	if err != nil || created {
		t.Fatalf("replayed enqueue = %v/%v, want existing", created, err)
	}
	second := SectorTransferRequest("app-1", "party-1", "taxpayer-1", "6201", "4690", testTime)
	created, err = enqueueInTx(t, st, second)
	if err != nil || !created {
		t.Fatalf("second kind enqueue = %v/%v, want created", created, err)
	}

	requests, err := ListByAmendment(ctx, st, "app-1")
	if err != nil {
		t.Fatalf("ListByAmendment error = %v", err)
	}
	if len(requests) != 2 {
		t.Fatalf("listed requests = %d, want 2", len(requests))
	}
	if requests[0].Kind != KindYearEndChange || requests[0].PreviousYearEnd != "02-28" ||
		requests[0].NewYearEnd != "12-31" || requests[0].Key != request.Key {
		t.Fatalf("first listed request = %+v", requests[0])
	}
	var payload map[string]string
	if err := json.Unmarshal(requests[0].Payload, &payload); err != nil {
		t.Fatalf("decode stored payload: %v", err)
	}
	if payload["previous_year_end"] != "02-28" || payload["new_year_end"] != "12-31" {
		t.Fatalf("stored payload = %v", payload)
	}
	if requests[1].Kind != KindSectorTransfer || requests[1].NewSector != "4690" {
		t.Fatalf("second listed request = %+v", requests[1])
	}
}

func TestEnqueueTxRejectsInvalidInput(t *testing.T) {
	t.Parallel()
	if _, err := EnqueueTx(t.Context(), nil, Request{}); err == nil {
		t.Fatal("EnqueueTx nil tx = nil, want error")
	}
	st := storetest.NewRegistryAdmin(t)
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, enqueueErr := EnqueueTx(ctx, tx, Request{})
		return enqueueErr
	})
	if err == nil {
		t.Fatal("EnqueueTx invalid request = nil, want error")
	}
}

func TestListByAmendmentRejectsMissingInputsAndReportsQueryError(t *testing.T) {
	t.Parallel()
	if _, err := ListByAmendment(t.Context(), nil, "app-1"); err == nil {
		t.Fatal("ListByAmendment nil db = nil, want error")
	}
	st := storetest.NewRegistryAdmin(t)
	if _, err := ListByAmendment(t.Context(), st, ""); err == nil {
		t.Fatal("ListByAmendment empty amendment = nil, want error")
	}
	if _, err := st.Exec(t.Context(), `DROP TABLE outbound_request`); err != nil {
		t.Fatalf("drop outbound_request: %v", err)
	}
	if _, err := ListByAmendment(t.Context(), st, "app-1"); err == nil {
		t.Fatal("ListByAmendment missing table = nil, want error")
	}
}

func TestEnqueueTxReportsDatabaseFailure(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistryAdmin(t)
	seedPartyApplication(t, st)
	if _, err := st.Exec(t.Context(), `DROP TABLE outbound_request`); err != nil {
		t.Fatalf("drop outbound_request: %v", err)
	}
	request := YearEndChangeRequest("app-1", "party-1", "taxpayer-1", "02-28", "12-31", testTime)
	if _, err := enqueueInTx(t, st, request); err == nil {
		t.Fatal("EnqueueTx missing table = nil, want error")
	}
}

func enqueueInTx(t *testing.T, st *store.Store, req Request) (bool, error) {
	t.Helper()
	var created bool
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var enqueueErr error
		created, enqueueErr = EnqueueTx(ctx, tx, req)
		return enqueueErr
	})
	return created, err
}

func seedPartyApplication(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := t.Context()
	_, err := st.Exec(ctx,
		`INSERT INTO party_application
		 (reference, kind, purpose, state, owner, source, maker, office, pack_version,
		  revision, created_at, updated_at, lineage)
		 VALUES ('app-1', 'organisation', 'full', 'completed', 'owner', 'self_service',
		         'maker', 'A', 'EXAMPLE-1', 1, $1, $1, 'app-1')`, testTime,
	)
	if err != nil {
		t.Fatalf("insert party_application: %v", err)
	}
	_, err = st.Exec(ctx,
		`INSERT INTO party
		 (reference, application, kind, owner, office, pack_version, revision,
		  display_name, created_at, updated_at)
		 VALUES ('party-1', 'app-1', 'organisation', 'owner', 'A', 'EXAMPLE-1', 1,
		         'Example', $1, $1)`, testTime,
	)
	if err != nil {
		t.Fatalf("insert party: %v", err)
	}
}

func TestListByKindFiltersAndRejectsMissingInputs(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistryAdmin(t)
	seedPartyApplication(t, st)
	ctx := t.Context()
	yearEnd := YearEndChangeRequest("app-1", "party-1", "taxpayer-1", "02-28", "12-31", testTime)
	transfer := SectorTransferRequest("app-1", "party-1", "taxpayer-1", "6201", "4690", testTime)
	if _, err := enqueueInTx(t, st, yearEnd); err != nil {
		t.Fatalf("enqueue year end: %v", err)
	}
	if _, err := enqueueInTx(t, st, transfer); err != nil {
		t.Fatalf("enqueue sector transfer: %v", err)
	}
	transfers, err := ListByKind(ctx, st, KindSectorTransfer)
	if err != nil {
		t.Fatalf("ListByKind sector transfer error = %v", err)
	}
	if len(transfers) != 1 || transfers[0].Key != transfer.Key || transfers[0].NewSector != "4690" {
		t.Fatalf("ListByKind sector transfer = %+v", transfers)
	}
	yearEnds, err := ListByKind(ctx, st, KindYearEndChange)
	if err != nil {
		t.Fatalf("ListByKind year end error = %v", err)
	}
	if len(yearEnds) != 1 || yearEnds[0].Key != yearEnd.Key {
		t.Fatalf("ListByKind year end = %+v", yearEnds)
	}
	if _, err := ListByKind(ctx, nil, KindSectorTransfer); err == nil {
		t.Fatal("ListByKind nil db = nil, want error")
	}
	if _, err := ListByKind(ctx, st, ""); err == nil {
		t.Fatal("ListByKind empty kind = nil, want error")
	}
	if _, err := st.Exec(ctx, `DROP TABLE outbound_request`); err != nil {
		t.Fatalf("drop outbound_request: %v", err)
	}
	if _, err := ListByKind(ctx, st, KindSectorTransfer); err == nil {
		t.Fatal("ListByKind missing table = nil, want error")
	}
}
