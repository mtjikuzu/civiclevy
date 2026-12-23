package registration

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestE10fGoingConcernKeepsBothNamesAndAccountAfterRename(t *testing.T) {
	t.Parallel()
	profile := validOrganisation()
	profile["trading_names"] = []any{"Exco Retail"}
	f := successionFixtureWithProfile(t, "acquisition", profile)
	fin := loadTypeRegistrationByRef(t, f.testServer, f.old.Taxpayer.TIN, f.registration).FIN
	if fin == "" {
		t.Fatal("missing VAT FIN")
	}
	f.body = strings.Replace(f.body, "{", `{"going_concern":true,`, 1)
	f.record(t)
	body := f.amendment(t, tokenOwner, "trading_names", []any{"New Trade"}, http.StatusCreated)
	var draft struct{ Reference string }
	if err := json.Unmarshal([]byte(body), &draft); err != nil {
		t.Fatal(err)
	}
	e2mForceReview(f.testServer)
	submitted := f.request(t, tokenOwner, http.MethodPost, submitPath(draft.Reference), mustJSON(t, map[string]any{"revision": 1, "step_up_proof": "step-up-proof-123", "evidence_references": []string{"EVIDENCE12345"}}), "")
	assertStatus(t, submitted, http.StatusOK)
	assertStatus(t, f.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), ""), http.StatusOK)
	if got := scalarString(t, f.store, `SELECT profile->'trading_names'->>0 FROM party_profile_version WHERE party=$1 AND revision=2`, f.old.Party); got != "New Trade" {
		t.Fatal(got)
	}
	rec := f.request(t, tokenCheckerA, http.MethodPost, f.path+"/"+f.ref+"/approve", `{"revision":1}`, "")
	assertStatus(t, rec, http.StatusOK)
	var got succession
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.PredecessorTradingNames, []string{"Exco Retail"}) ||
		got.PredecessorName != "Example Holdings Ltd" || stringValue(got.PredecessorTradingName) != "Exco" ||
		stringValue(got.PredecessorFIN) != fin || got.GoingConcern == nil || !*got.GoingConcern || got.TypeReference != f.registration {
		t.Fatalf("snapshot = %v", got)
	}
	// The stored snapshot keeps both names, the account identifier and the
	// going-concern flag although the live profile has since been renamed.
	requireRows(t, f.testServer, "stored snapshot", 1, `SELECT count(*) FROM business_succession WHERE reference=$1 AND kind='acquisition' AND predecessor_name='Example Holdings Ltd' AND predecessor_trading_name='Exco' AND predecessor_trading_names=ARRAY['Exco Retail'] AND predecessor_fin=$2 AND going_concern AND revision=2 AND decided_by='principal-checker-a'`, f.ref, fin)
	requireRows(t, f.testServer, "renamed live trading name", 1, `SELECT count(*) FROM party_profile_version WHERE party=$1 AND revision=2 AND profile->'trading_names'->>0='New Trade'`, f.old.Party)
	requireRows(t, f.testServer, "succession history", 2, `SELECT count(*) FROM history_record WHERE target=$1 AND action IN ('succession_recorded','succession_approved')`, f.ref)
	requireRows(t, f.testServer, "succession event", 1, `SELECT count(*) FROM domain_events_outbox WHERE event_type='io.civiclevy.registry.succession_approved' AND subject=$1`, f.ref)
}

func TestE10fSoleTraderIncorporationAndInheritanceKeepTransferDetails(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"incorporation", "inheritance"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			old := e7aApproveSoleTrader(t, s, e7aSoleTraderProfile([]any{"Ada Consulting"}))
			tin := old.Taxpayer.TIN
			reg := activateTypes(t, s, tin, "2026-12-15", "income_tax")["income_tax"]
			seedZeroBalances(t, s, reg.Reference)
			var buyer Application
			if kind == "incorporation" {
				buyer = e7dApproveCompany(t, s, "00009001", "Amber Ventures Ltd", nil)
			} else {
				buyer = e8efApproveIndividual(t, s, tokenOwner, "000000022", "Grace", "Hopper")
			}
			body := mustJSON(t, map[string]any{"kind": kind, "going_concern": false, "successor_tin": buyer.Taxpayer.TIN, "type_reference": reg.Reference, "transaction_date": "2026-05-01", "value": "7500.00", "supporting_reference": "TRANSFER-01"})
			path := "/api/v1/taxpayers/" + tin + "/successions"
			rec := s.request(t, tokenMakerA, http.MethodPost, path, body, "")
			assertStatus(t, rec, http.StatusOK)
			var recorded struct{ Reference string }
			if err := json.Unmarshal(rec.Body.Bytes(), &recorded); err != nil {
				t.Fatal(err)
			}
			rec = s.request(t, tokenCheckerA, http.MethodPost, path+"/"+recorded.Reference+"/approve", `{"revision":1}`, "")
			assertStatus(t, rec, http.StatusOK)
			var got succession
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.Kind != kind || got.PredecessorTIN != tin || got.Value != "7500.00" ||
				got.TransactionDate != "2026-05-01" || got.GoingConcern == nil || *got.GoingConcern ||
				got.PredecessorFIN != nil || !slices.Equal(got.PredecessorTradingNames, []string{"Ada Consulting"}) {
				t.Fatalf("snapshot = %v", got)
			}
			requireRows(t, s, "stored succession", 1, `SELECT count(*) FROM business_succession WHERE reference=$1 AND kind=$2 AND predecessor_tin=$3 AND value=7500 AND transaction_date='2026-05-01' AND NOT going_concern AND predecessor_fin IS NULL AND predecessor_trading_names=ARRAY['Ada Consulting'] AND revision=2 AND decided_by='principal-checker-a'`, recorded.Reference, kind, tin)
			requireRows(t, s, "succession history", 2, `SELECT count(*) FROM history_record WHERE target=$1 AND action IN ('succession_recorded','succession_approved')`, recorded.Reference)
		})
	}
}

func TestE10fDemergerAndInvalidKinds(t *testing.T) {
	t.Parallel()
	f := newSuccessionFixture(t, "demerger")
	for kind, status := range map[string]int{"inheritance": http.StatusConflict, "incorporation": http.StatusConflict, "other": http.StatusUnprocessableEntity} {
		assertStatus(t, f.request(t, tokenMakerA, http.MethodPost, f.path, strings.Replace(f.body, "demerger", kind, 1), ""), status)
	}
	f.record(t)
	f.approve(t, tokenCheckerA, http.StatusOK)
	// The three refused kinds stored nothing, and the one demerger is approved.
	requireRows(t, f.testServer, "stored successions", 1, `SELECT count(*) FROM business_succession WHERE kind='demerger' AND revision=2`)
	requireRows(t, f.testServer, "succession history", 2, `SELECT count(*) FROM history_record WHERE action IN ('succession_recorded','succession_approved')`)
	requireRows(t, f.testServer, "refusal history", 3, `SELECT count(*) FROM history_record WHERE action='refusal' AND actor='principal-maker-a'`)
}
