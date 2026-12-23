package registration

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/outbound"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

// e5JourneyState is the durable state the journey checks after every step:
// the case's state and revision, the acceptance task states, the dossier
// grants, the reservation count, the home office, and what office B's maker
// and office A's checker get when they read the dossier through the route.
type e5JourneyState struct {
	caseState    string
	tasks        string
	grants       int64
	reservations int64
	homeOffice   string
	makerB       int
	checkerA     int
}

// TestE5TransferJourneyThroughHTTP follows one relocation from office A to
// office B through the routes production mounts and nothing else. The owner
// opens it; an open case and then an unposted return each block approval and
// name themselves; once both clear, an independent supervisor in A hands it
// over; B's supervisor sees one acceptance task and accepts it, replayed with
// the same key; the verified address becomes the profile's physical address;
// B records the paper archive barcode twice; and A loses search, detail and
// as-of access. The open-case and unposted-return sources are the simulated
// adapters production ships, seeded by the test.
func TestE5TransferJourneyThroughHTTP(t *testing.T) {
	t.Parallel()
	pack, err := countrypack.Default(clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	pack.PhysicalArchive.Enabled = true
	open := NewLocalOpenCasesAdapter()
	filing := NewLocalSuspensionFilingAdapter()
	s := newTestServerWithPack(t, pack, WithOpenCasesPort(open), WithSuspensionFilingPort(filing))
	app := approveIndividual(t, s)
	deliverCredential(t, s, ActionCompleted, app.Reference)
	clk := useMutableClock(t, s)
	tin := app.Taxpayer.TIN
	destination := relocationAddress("HOME")
	profileRevision := scalarInt(t, s.store, `SELECT revision FROM party WHERE reference = $1`, app.Party)
	var c TransferCase

	snapshot := func(t *testing.T) e5JourneyState {
		t.Helper()
		return e5JourneyState{
			caseState: scalarString(t, s.store,
				`SELECT COALESCE(string_agg(state || '@' || revision, ','), '') FROM transfer_case WHERE taxpayer = $1`, app.TaxpayerRef),
			tasks: scalarString(t, s.store,
				`SELECT COALESCE(string_agg(state, ','), '') FROM transfer_acceptance_task WHERE taxpayer = $1`, app.TaxpayerRef),
			grants:       scalarInt(t, s.store, `SELECT count(*) FROM transfer_dossier_grant WHERE taxpayer = $1`, app.TaxpayerRef),
			reservations: transferReservationCount(t, s, app.TaxpayerRef),
			homeOffice:   e5HomeOffice(t, s, app),
			makerB:       s.request(t, tokenMakerB, http.MethodGet, e5DossierPath(tin), "", "").Code,
			checkerA:     s.request(t, tokenCheckerA, http.MethodGet, e5DossierPath(tin), "", "").Code,
		}
	}
	approve := func(t *testing.T, key string) *httptest.ResponseRecorder {
		t.Helper()
		return s.request(t, tokenSupervisor, http.MethodPost, e5ApprovePath(c.Reference), e5ApproveBody(t, 1), key)
	}
	var replacementKey string
	pending := e5JourneyState{TransferStatePending + "@1", "", 0, 1, "A", http.StatusNotFound, http.StatusOK}
	transferred := e5JourneyState{TransferStateTransferred + "@2", TransferAcceptanceStatePending, 1, 1, "A", http.StatusOK, http.StatusOK}
	accepted := e5JourneyState{TransferStateAccepted + "@3", TransferAcceptanceStateAccepted, 1, 0, "B", http.StatusOK, http.StatusNotFound}

	steps := []struct {
		name string
		act  func(t *testing.T)
		want e5JourneyState
	}{
		{"the owner opens a relocation to HOME South", func(t *testing.T) {
			t.Helper()
			rec := s.request(t, tokenOwner, http.MethodPost, e5RelocationPath(tin),
				mustJSON(t, RelocationRequest{Address: destination, Reason: "Moved south"}), "journey-open")
			assertStatus(t, rec, http.StatusOK)
			c = decodeTransferCase(t, rec)
			requireEqual(t, "route", c.FromOffice+">"+c.ToOffice, "A>B")
			requireEqual(t, "requested by", c.RequestedBy, "principal-owner")
		}, pending},
		{"the destination supervisor cannot accept a pending case", func(t *testing.T) {
			t.Helper()
			before := lifecycleCounts(t, s)
			assertStatus(t, e5Accept(t, s, tokenSupervisorB, c.Reference, ""), http.StatusConflict)
			requireEqual(t, "history and outbox rows", lifecycleCounts(t, s), before)
		}, pending},
		{"an open case blocks approval and names itself", func(t *testing.T) {
			t.Helper()
			open.SeedOpenCase(OpenCase{Reference: "audit-case-1", TaxType: "vat", Kind: "audit", State: "open"})
			open.SeedOpenCase(OpenCase{Reference: "audit-case-1", TaxType: "vat", Kind: "audit", State: "open"})
			open.SeedOpenCase(OpenCase{Reference: "closed-case", TaxType: "vat", Kind: "audit", State: TypeRegistrationStateClosed})
			e5AssertBlocked(t, approve(t, ""), api.FieldError{Pointer: "/open_cases", Reason: "open_case", Detail: "audit-case-1"})
		}, pending},
		{"an unposted return blocks approval and names itself", func(t *testing.T) {
			t.Helper()
			open.CloseOpenCase("vat", "audit-case-1")
			filing.SeedUnpostedReturn(app.TaxpayerRef, "vat", UnpostedReturn{Obligation: "vat-2026-11", TaxType: "vat", UnpostedAt: fixedInstant})
			filing.SeedUnpostedReturn(app.TaxpayerRef, "vat", UnpostedReturn{Obligation: "vat-2026-10", TaxType: "vat", Processed: true})
			e5AssertBlocked(t, approve(t, ""), api.FieldError{Pointer: "/unposted_returns", Reason: "unposted_return", Detail: "vat-2026-11"})
		}, pending},
		{"once cleared, an independent supervisor in A hands it over", func(t *testing.T) {
			t.Helper()
			filing.MarkPosted(app.TaxpayerRef, "vat", "vat-2026-11")
			first := approve(t, "journey-approve")
			assertStatus(t, first, http.StatusOK)
			handed := decodeTransferCase(t, first)
			requireEqual(t, "approved by", handed.ApprovedBy, "principal-supervisor-a")
			requireTrue(t, "evidence handed over", containsEvidence(handed.EvidenceReferences, "PROOF12345"))
			replay := approve(t, "journey-approve")
			assertStatus(t, replay, http.StatusOK)
			requireEqual(t, "replayed approval", replay.Body.String(), first.Body.String())
			e5AssertApprovalAudit(t, s, c.Reference)

			tasks := e5AcceptanceTasks(t, s, tokenSupervisorB)
			requireEqual(t, "B's acceptance tasks", len(tasks), 1)
			requireEqual(t, "B's task", tasks[0].Transfer+":"+tasks[0].Office+":"+tasks[0].State,
				c.Reference+":B:"+TransferAcceptanceStatePending)
			requireEqual(t, "B's task evidence", mustJSON(t, tasks[0].EvidenceReferences), mustJSON(t, handed.EvidenceReferences))
			requireEqual(t, "A's acceptance tasks", len(e5AcceptanceTasks(t, s, tokenSupervisor)), 0)
			view := e5DossierView(t, s, tokenMakerB, tin)
			requireTrue(t, "B reads the handed-over evidence", view.Profile.Evidence != nil &&
				view.Profile.Evidence.Reference != nil && *view.Profile.Evidence.Reference == "PROOF12345")
		}, transferred},
		{"the sending supervisor cannot accept it, nor can a GET", func(t *testing.T) {
			t.Helper()
			assertStatus(t, e5Accept(t, s, tokenSupervisor, c.Reference, ""), http.StatusNotFound)
			rec := s.request(t, tokenSupervisorB, http.MethodGet, e5cAcceptPath(c.Reference), "", "")
			assertStatus(t, rec, http.StatusMethodNotAllowed)
			requireEqual(t, "Allow header", rec.Header().Get("Allow"), http.MethodPost)
		}, transferred},
		{"the destination supervisor accepts it, replayed with the same key", func(t *testing.T) {
			t.Helper()
			clk.Set(fixedInstant.Add(time.Hour))
			first := e5Accept(t, s, tokenSupervisorB, c.Reference, "journey-accept")
			assertStatus(t, first, http.StatusOK)
			replay := e5Accept(t, s, tokenSupervisorB, c.Reference, "journey-accept")
			assertStatus(t, replay, http.StatusOK)
			requireEqual(t, "replayed acceptance", replay.Body.String(), first.Body.String())
			requireEqual(t, "taxpayer status", scalarString(t, s.store,
				`SELECT status FROM taxpayer WHERE reference = $1`, app.TaxpayerRef), TaxpayerStatusActive)
			for _, action := range []string{ActionTransferHandedOver, ActionTransferAccepted} {
				requireEqual(t, action+" history", scalarInt(t, s.store,
					`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`, c.Reference, action), int64(1))
			}
			requireEqual(t, "acceptance keeps the prior office", scalarInt(t, s.store,
				`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2 AND metadata->>'from_office' = 'A'`,
				c.Reference, ActionTransferAccepted), int64(1))

			view := e5DossierView(t, s, tokenCheckerB, tin)
			requireEqual(t, "home office in the dossier", view.Office, "B")
			requireEqual(t, "profile revision", int64(view.Revision), profileRevision+1)
			requireEqual(t, "physical address is the verified destination",
				mustJSON(t, e5PhysicalAddress(t, view)), mustJSON(t, destination))
			requests, err := outbound.ListByKind(t.Context(), s.store, outbound.KindCertificateReplacement)
			if err != nil {
				t.Fatalf("list certificate replacements: %v", err)
			}
			requireEqual(t, "certificate replacements", len(requests), 1)
			requireEqual(t, "replacement for the transfer", requests[0].Transfer, c.Reference)
			replacementKey = requests[0].Key
		}, accepted},
		{"the destination supervisor records the paper archive barcode twice", func(t *testing.T) {
			t.Helper()
			body := mustJSON(t, map[string]any{"barcode": "ar-12345678"})
			path := "/api/v1/transfers/" + c.Reference + "/archive-receipt"
			var receipts []PhysicalArchiveReceipt
			for range 2 {
				rec := s.request(t, tokenSupervisorB, http.MethodPost, path, body, "")
				assertStatus(t, rec, http.StatusOK)
				var receipt PhysicalArchiveReceipt
				if err := json.Unmarshal(rec.Body.Bytes(), &receipt); err != nil {
					t.Fatalf("decode archive receipt: %v", err)
				}
				receipts = append(receipts, receipt)
			}
			requireEqual(t, "same receipt", receipts[1].Reference, receipts[0].Reference)
			requireEqual(t, "receipt", receipts[0].Barcode+":"+receipts[0].Office+":"+receipts[0].ReceivedBy,
				"AR12345678:B:principal-supervisor-b")
			requireEqual(t, "stored receipts", scalarInt(t, s.store,
				`SELECT count(*) FROM physical_archive_receipt WHERE transfer = $1`, c.Reference), int64(1))
			requireEqual(t, "receipt history", scalarInt(t, s.store,
				`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`, c.Reference, ActionArchiveReceiptRecorded), int64(1))
		}, accepted},
		{"the former office loses search, detail and as-of access", func(t *testing.T) {
			t.Helper()
			assertStatus(t, s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/registrations/"+app.Reference, "", ""), http.StatusNotFound)
			for _, suffix := range []string{"/memberships", "/effective-permissions"} {
				path := e5DossierPath(tin) + suffix + "?recorded_at=" + fixedInstant.Format(time.RFC3339)
				id := "former-office-" + suffix[1:]
				assertStatus(t, r13aRequest(t, s, tokenCheckerA, http.MethodGet, path, "", id), http.StatusNotFound)
				requireEqual(t, suffix+" refusal recorded", r13aEvent(t, s, id).action, "refusal")
				assertStatus(t, s.request(t, tokenCheckerB, http.MethodGet, path, "", ""), http.StatusOK)
			}
		}, accepted},
		{"the replacement certificate shows the verified address", func(t *testing.T) {
			t.Helper()
			deliverCredential(t, s, outbox.ActionCertificateReplacement, replacementKey)
			assertReplacement(t, s, app.TaxpayerRef)
			pdf := e9dDownload(t, s)
			requireTrue(t, "certificate prints the verified address",
				bytes.Contains(pdf, []byte("9 South Road, Town, SOUTH, 54321, HOME")))
			e9dCheckLink(t, s, e9dTextLink(t, pdf), true)
		}, accepted},
	}
	for _, step := range steps {
		t.Logf("%s", step.name)
		step.act(t)
		requireEqual(t, step.name, snapshot(t), step.want)
	}

	for i, action := range []string{ActionTransferCaseOpened, ActionTransferHandedOver, ActionTransferAccepted} {
		event := e9aEvent(t, s, action, c.Reference)
		requireEqual(t, action+" event revision", event.Data.Revision, i+1)
	}
	assertLifecycleRoutes(t, s, []lifecycleRoute{
		{transferTarget, c.Reference, ActionTransferCaseOpened, "unassigned", TransferStatePending},
		{transferTarget, c.Reference, ActionTransferHandedOver, TransferStatePending, TransferStateTransferred},
		{transferTarget, c.Reference, ActionTransferAccepted, TransferStateTransferred, TransferStateAccepted},
	})
}

// e5AssertBlocked checks a 409 whose problem names exactly the given blocker.
func e5AssertBlocked(t *testing.T, rec *httptest.ResponseRecorder, want api.FieldError) {
	t.Helper()
	assertStatus(t, rec, http.StatusConflict)
	errs := decodeProblem(t, rec).Errors
	requireEqual(t, "named blockers", len(errs), 1)
	requireEqual(t, "blocker", errs[0], want)
}

// e5AssertApprovalAudit checks the handover's mutation audit: the supervisor,
// the staff channel and client address from the request, and both the
// previous and the new case version.
func e5AssertApprovalAudit(t *testing.T, s *testServer, reference string) {
	t.Helper()
	entries, err := audit.ReadMutationAudit(t.Context(), s.store, reference)
	if err != nil {
		t.Fatalf("read transfer mutation audit: %v", err)
	}
	requireEqual(t, "mutation audit entries", len(entries), 2)
	e := entries[1]
	requireTrue(t, "approval recorded time", e.RecordedAt.Equal(fixedInstant))
	requireEqual(t, "approval audit", e.Actor+"|"+string(e.Channel)+"|"+e.IPAddress+"|"+e.Reason+"|"+e.Role,
		"principal-supervisor-a|"+string(audit.ChannelStaff)+"|192.0.2.1|transfer_handover|"+string(auth.RoleSupervisor))
	requireEqual(t, "approval versions", e.PreviousVersionReference+">"+e.VersionReference, reference+"@1>"+reference+"@2")
	requireEqual(t, "approval states", e.PreviousState+">"+e.NextState, TransferStatePending+">"+TransferStateTransferred)
}

func e5DossierView(t *testing.T, s *testServer, token, tin string) ProfileView {
	t.Helper()
	rec := s.request(t, token, http.MethodGet, e5DossierPath(tin), "", "")
	assertStatus(t, rec, http.StatusOK)
	var view ProfileView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode dossier %q: %v", rec.Body.String(), err)
	}
	return view
}

func e5PhysicalAddress(t *testing.T, view ProfileView) any {
	t.Helper()
	for _, address := range view.Profile.Addresses {
		if stringValue(address.Use) == addressPhysicalUse {
			return address
		}
	}
	t.Fatalf("dossier has no physical address: %+v", view.Profile.Addresses)
	return nil
}
