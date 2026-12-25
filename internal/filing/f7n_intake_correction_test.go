package filing_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type f7nFakeApplier struct {
	called   bool
	received filing.Request
	payload  filing.IntakeCorrectionPayload
	actor    auth.Principal
	now      time.Time
	day      string
	result   string
	err      error
}

func (a *f7nFakeApplier) ApplyIntakeCorrection(_ context.Context, _ pgx.Tx,
	req filing.Request, payload filing.IntakeCorrectionPayload, actor auth.Principal,
	now time.Time, day string,
) (string, error) {
	a.called = true
	a.received = req
	a.payload = payload
	a.actor = actor
	a.now = now
	a.day = day
	return a.result, a.err
}

func f7nFixtureWithApplier(t *testing.T, applier filing.IntakeCorrectionApplier) *f2fFixture {
	t.Helper()
	f := newF2fFixture(t)
	if applier == nil {
		return f
	}
	f.handler = filing.NewRequestHandler(f.st, f.pack, f.clock,
		filing.WithIntakeCorrectionApplier(applier))
	return f
}

func f7nSeedPaperDocument(t *testing.T, st *store.Store, reference string) {
	t.Helper()
	digest := strings.Repeat("a", 64)
	if _, err := st.Exec(t.Context(),
		`INSERT INTO filing_receipt
		 (kind, serial, digest, issued_at, credential_reference, credential)
		 VALUES ('fact_of_filing', $1, $2, $3, $4, 'credential')`,
		"CLFACTOF-"+reference, digest, f2fStart,
		"cred-"+reference); err != nil {
		t.Fatalf("insert fact receipt %s: %v", reference, err)
	}
	if _, err := st.Exec(t.Context(),
		`INSERT INTO paper_document
		 (reference, receipt, registration_reference, return_type, obligation,
		  stamp_date, office, capture_mode, state, received_by, revision)
		 VALUES ($1, 'receipt-000001', 'typereg-a', 'vat_monthly', 'ob-dec',
		         '2027-01-05', 'A', 'double', 'received', 'principal-intake-a', 1)`,
		reference); err != nil {
		t.Fatalf("insert paper document %s: %v", reference, err)
	}
}

func f7nStringPtr(value string) *string { return &value }

func f7nProposalPayload() filing.IntakeCorrectionPayload {
	attachments := []filing.IntakeCorrectionAttachment{{
		Code: "AUDITED", EvidenceReference: "EVID-1", Digest: strings.Repeat("b", 64),
	}}
	return filing.IntakeCorrectionPayload{
		ReturnType: "vat_monthly", PeriodStart: f7nStringPtr("2027-01-01"),
		BranchReference: f7nStringPtr("BR2"), Attachments: &attachments,
	}
}

func f7nSeedCorrection(t *testing.T, f *f2fFixture, document string,
	revision int,
) filing.RequestView {
	t.Helper()
	var proposed filing.RequestView
	err := f.st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var proposeErr error
		proposed, proposeErr = filing.ProposeIntakeCorrectionRequest(ctx, tx, f.pack,
			filing.IntakeCorrectionProposal{
				Document: document, SubjectRevision: revision, Office: "A",
				Reason: "Wrong header", ActorID: "principal-intake-a",
				Payload: f7nProposalPayload(), Now: f2fStart,
			})
		return proposeErr
	})
	if err != nil {
		t.Fatalf("seed correction request: %v", err)
	}
	return proposed
}

func TestF7nIntakeCorrectionRequestDecisionThroughSharedHandler(t *testing.T) {
	t.Parallel()
	applier := &f7nFakeApplier{result: "paper-replacement"}
	f := f7nFixtureWithApplier(t, applier)
	f.seedObligation(f2fOpenObligation())
	f7nSeedPaperDocument(t, f.st, "paper-original")
	proposed := f7nSeedCorrection(t, f, "paper-original", 1)
	f7nAssertSharedProposedView(t, proposed)
	duplicate := f.st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := filing.ProposeIntakeCorrectionRequest(ctx, tx, f.pack,
			filing.IntakeCorrectionProposal{
				Document: "paper-original", SubjectRevision: 1, Office: "A",
				Reason: "Twice", ActorID: "principal-intake-a",
				Payload: f7nProposalPayload(), Now: f2fStart,
			})
		return err
	})
	fields, ok := api.ConflictFields(duplicate)
	if !ok || len(fields) != 1 || fields[0].Pointer != "/document" ||
		fields[0].Reason != "request_already_open" {
		t.Fatalf("duplicate open correction error = %v (%v)", duplicate, fields)
	}
	rec := f2fCall(t, f.handler, f2gSupervisorA(), http.MethodPost,
		"/api/v1/filing-requests/"+proposed.Reference+"/decision",
		`{"decision":"approve"}`)
	approved := decodeF2fView(t, rec, http.StatusOK)
	if approved.State != filing.RequestStateApproved || approved.Revision != 2 ||
		approved.ResultingDocument != "paper-replacement" ||
		len(approved.History) != 2 {
		t.Fatalf("approved request = %+v", approved)
	}
	f7nAssertApplierCalled(t, applier, proposed.Reference)
	f7nAssertStoredResult(t, f.st, proposed.Reference)
}

func f7nAssertSharedProposedView(t *testing.T, view filing.RequestView) {
	t.Helper()
	if view.Kind != filing.RequestKindIntakeCorrection ||
		view.SubjectKind != filing.RequestSubjectPaperDocument ||
		view.SubjectReference != "paper-original" || view.SubjectRevision != 1 ||
		view.ReturnType != "vat_monthly" || view.PeriodStart != "2027-01-01" ||
		view.BranchReference != "BR2" || view.Reason != "Wrong header" ||
		view.State != filing.RequestStateProposed || len(view.History) != 1 {
		t.Fatalf("proposed shared request = %+v", view)
	}
}

func f7nAssertApplierCalled(t *testing.T, applier *f7nFakeApplier, requestRef string) {
	t.Helper()
	if !applier.called || applier.received.Reference != requestRef ||
		applier.actor.ID != "principal-supervisor-a" ||
		applier.payload.ReturnType != "vat_monthly" ||
		applier.payload.PeriodStart == nil || *applier.payload.PeriodStart != "2027-01-01" ||
		applier.payload.BranchReference == nil || *applier.payload.BranchReference != "BR2" ||
		applier.payload.Attachments == nil || len(*applier.payload.Attachments) != 1 ||
		!applier.now.Equal(f2fStart) || applier.day == "" {
		t.Fatalf("applier called=%v request=%s actor=%+v payload=%+v now=%s day=%q",
			applier.called, applier.received.Reference, applier.actor,
			applier.payload, applier.now, applier.day)
	}
}

func f7nAssertStoredResult(t *testing.T, st *store.Store, requestRef string) {
	t.Helper()
	var raw []byte
	if err := st.QueryRow(t.Context(),
		`SELECT payload FROM request WHERE reference = $1`, requestRef).Scan(&raw); err != nil {
		t.Fatalf("read stored correction payload: %v", err)
	}
	var payload filing.IntakeCorrectionPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode stored correction payload: %v", err)
	}
	if payload.ResultingDocument != "paper-replacement" ||
		payload.PeriodStart == nil || *payload.PeriodStart != "2027-01-01" ||
		payload.BranchReference == nil || *payload.BranchReference != "BR2" {
		t.Fatalf("stored correction payload = %+v", payload)
	}
}

func f7nCorrectionSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(),
		`SELECT COALESCE((SELECT string_agg(to_jsonb(r)::text, ',' ORDER BY r.reference)
		                  FROM request r), '') || '|' ||
		        COALESCE((SELECT string_agg(to_jsonb(v)::text, ',' ORDER BY v.id)
		                  FROM request_vote v), '') || '|' ||
		        COALESCE((SELECT string_agg(to_jsonb(d)::text, ',' ORDER BY d.reference)
		                  FROM paper_document d), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("read correction snapshot: %v", err)
	}
	return snapshot
}

func f7nNewCorrectionFixture(t *testing.T, applier filing.IntakeCorrectionApplier,
) (*f2fFixture, filing.RequestView,
) {
	t.Helper()
	f := f7nFixtureWithApplier(t, applier)
	f.seedObligation(f2fOpenObligation())
	f7nSeedPaperDocument(t, f.st, "paper-original")
	return f, f7nSeedCorrection(t, f, "paper-original", 1)
}

func TestF7nIntakeCorrectionDecisionCaptureAndRevisionRefusals(t *testing.T) {
	t.Parallel()
	t.Run("capture started", func(t *testing.T) {
		t.Parallel()
		applier := &f7nFakeApplier{result: "paper-replacement"}
		f, proposed := f7nNewCorrectionFixture(t, applier)
		if _, err := f.st.Exec(t.Context(),
			`UPDATE paper_document SET state = 'in_capture'
			 WHERE reference = 'paper-original'`); err != nil {
			t.Fatalf("capture paper document: %v", err)
		}
		before := f7nCorrectionSnapshot(t, f.st)
		rec := f2fCall(t, f.handler, f2gSupervisorA(), http.MethodPost,
			"/api/v1/filing-requests/"+proposed.Reference+"/decision",
			`{"decision":"approve"}`)
		decodeF2fProblem(t, rec, http.StatusConflict, "/state", "capture_started")
		if applier.called {
			t.Fatal("applier called after capture started")
		}
		if got := f7nCorrectionSnapshot(t, f.st); got != before {
			t.Fatalf("capture refusal changed state: before=%s after=%s", before, got)
		}
	})
	t.Run("subject revision changed", func(t *testing.T) {
		t.Parallel()
		applier := &f7nFakeApplier{result: "paper-replacement"}
		f, proposed := f7nNewCorrectionFixture(t, applier)
		if _, err := f.st.Exec(t.Context(),
			`UPDATE paper_document SET revision = 2 WHERE reference = 'paper-original'`); err != nil {
			t.Fatalf("change paper revision: %v", err)
		}
		before := f7nCorrectionSnapshot(t, f.st)
		rec := f2fCall(t, f.handler, f2gSupervisorA(), http.MethodPost,
			"/api/v1/filing-requests/"+proposed.Reference+"/decision",
			`{"decision":"approve"}`)
		decodeF2fProblem(t, rec, http.StatusConflict, "/document", "request_changed")
		if applier.called {
			t.Fatal("applier called after revision changed")
		}
		if got := f7nCorrectionSnapshot(t, f.st); got != before {
			t.Fatalf("revision refusal changed state: before=%s after=%s", before, got)
		}
	})
	t.Run("bootstrapping view", func(t *testing.T) {
		t.Parallel()
		f, proposed := f7nNewCorrectionFixture(t, &f7nFakeApplier{result: "paper-x"})
		if _, err := f.st.Exec(t.Context(),
			`UPDATE registration_view SET view_state = 'bootstrapping'
			 WHERE registration_reference = 'typereg-a'`); err != nil {
			t.Fatalf("mark view bootstrapping: %v", err)
		}
		before := f7nCorrectionSnapshot(t, f.st)
		rec := f2fCall(t, f.handler, f2gSupervisorA(), http.MethodPost,
			"/api/v1/filing-requests/"+proposed.Reference+"/decision",
			`{"decision":"approve"}`)
		decodeF2fProblem(t, rec, http.StatusConflict,
			"/registration_reference", "registration_view_not_ready")
		if got := f7nCorrectionSnapshot(t, f.st); got != before {
			t.Fatalf("bootstrapping refusal changed state: before=%s after=%s", before, got)
		}
	})
	t.Run("missing document", func(t *testing.T) {
		t.Parallel()
		applier := &f7nFakeApplier{result: "paper-x"}
		f, _ := f7nNewCorrectionFixture(t, applier)
		if _, err := f.st.Exec(t.Context(),
			`UPDATE request SET subject_reference = 'paper-missing'`); err != nil {
			t.Fatalf("point request at missing document: %v", err)
		}
		var ref string
		if err := f.st.QueryRow(t.Context(),
			`SELECT reference FROM request LIMIT 1`).Scan(&ref); err != nil {
			t.Fatalf("read request reference: %v", err)
		}
		before := f7nCorrectionSnapshot(t, f.st)
		rec := f2fCall(t, f.handler, f2gSupervisorA(), http.MethodPost,
			"/api/v1/filing-requests/"+ref+"/decision",
			`{"decision":"approve"}`)
		decodeF2fProblem(t, rec, http.StatusNotFound, "", "")
		if got := f7nCorrectionSnapshot(t, f.st); got != before {
			t.Fatalf("missing document refusal changed state: before=%s after=%s", before, got)
		}
	})
}

func TestF7nIntakeCorrectionApplierFailuresRollBack(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		applier filing.IntakeCorrectionApplier
		mutate  func(t *testing.T, st *store.Store)
	}{
		{"applier error", &f7nFakeApplier{err: errors.New("boom")}, nil},
		{"missing applier", nil, nil},
		{"malformed payload", &f7nFakeApplier{result: "paper-x"}, f7nSetMalformedPayload},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, proposed := f7nNewCorrectionFixture(t, tc.applier)
			if tc.mutate != nil {
				tc.mutate(t, f.st)
			}
			before := f7nCorrectionSnapshot(t, f.st)
			rec := f2fCall(t, f.handler, f2gSupervisorA(), http.MethodPost,
				"/api/v1/filing-requests/"+proposed.Reference+"/decision",
				`{"decision":"approve"}`)
			decodeF2fProblem(t, rec, http.StatusInternalServerError, "", "")
			if got := f7nCorrectionSnapshot(t, f.st); got != before {
				t.Fatalf("failure changed state: before=%s after=%s", before, got)
			}
		})
	}
}

func f7nSetMalformedPayload(t *testing.T, st *store.Store) {
	t.Helper()
	if _, err := st.Exec(t.Context(),
		`UPDATE request SET payload = '{"period_start": 123}'::jsonb`); err != nil {
		t.Fatalf("set malformed payload: %v", err)
	}
}

func TestF7nProposeRequestRefusesMissingPack(t *testing.T) {
	t.Parallel()
	f := newF2fFixture(t)
	f.seedObligation(f2fOpenObligation())
	err := f.st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := filing.ProposeIntakeCorrectionRequest(ctx, tx, nil,
			filing.IntakeCorrectionProposal{
				Document: "paper-original", SubjectRevision: 1, Office: "A",
				Reason: "No pack", ActorID: "principal-intake-a",
				Payload: f7nProposalPayload(), Now: f2fStart,
			})
		return err
	})
	if err == nil {
		t.Fatal("ProposeIntakeCorrectionRequest without pack succeeded, want error")
	}
}
