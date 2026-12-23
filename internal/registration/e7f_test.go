package registration

import (
	"encoding/json"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"
)

func investigatorGraph(t *testing.T, s *testServer) (Application, Application) {
	t.Helper()
	parent := e7dApproveCompany(t, s, "00009081", "Investigation Parent Ltd", nil)
	e7dDeclare(t, s, parent.Taxpayer.TIN, []any{
		map[string]any{"role": "shareholder", "full_name": "Example Holder", "ownership_percent": "60"},
	})
	sub := e7dApproveCompany(t, s, "00009082", "Investigation Subsidiary Ltd", []any{
		map[string]any{"kind": "parent", "country": "HOME", "tin": parent.Taxpayer.TIN, "ownership_percent": "50", "effective_start": "2026-01-01"},
	})
	return parent, sub
}

func grantGraph(t *testing.T, s *testServer, app Application, kind string, start time.Time) {
	t.Helper()
	_, err := s.store.Exec(t.Context(), `INSERT INTO ownership_authority
		(actor, taxpayer, kind, reference, valid_from, valid_until)
		VALUES ('investigator',$1,$2,'scope-1',$3,$4)`,
		app.Taxpayer.Reference, kind, start, start.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
}

func TestE7fScopedInvestigatorSeesThirtyPercentAbovePackThreshold(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	_, sub := investigatorGraph(t, s)
	grantGraph(t, s, sub, "warrant", s.clock.Now())
	rec := s.request(t, "fiu", http.MethodGet, e7dEffectiveOwnershipPath(sub.Taxpayer.TIN)+"?date=2026-05-01", "", "")
	assertStatus(t, rec, http.StatusOK)
	out := decodeEffectiveOwnership(t, rec)
	if len(out.Owners) != 1 || out.Owners[0].EffectivePercent != "30" || !out.Owners[0].Qualified || len(out.Owners[0].Paths) != 1 || len(out.Owners[0].Paths[0].Links) != 2 {
		t.Fatalf("unexpected graph %s", rec.Body.String())
	}
	assertInvestigatorAudit(t, s, "protected_read", 1)
	assertInvestigatorAudit(t, s, "refusal", 0)
	requireRows(t, s, "read audit naming the queried taxpayer", 1, `SELECT count(*) FROM audit_record WHERE actor='investigator' AND action='protected_read' AND purpose=$1 AND outcome='success' AND reason='effective_ownership' AND target=$2`, purposeOwnershipRead, sub.Party)
}

func TestE7fOutsideWarrantReturnsNoRelationshipsAndRecordsRefusal(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	parent, sub := investigatorGraph(t, s)
	grantGraph(t, s, parent, "warrant", s.clock.Now())
	for _, path := range []string{e7dEffectiveOwnershipPath(sub.Taxpayer.TIN), "/api/v1/taxpayers/" + sub.Taxpayer.TIN + "/ownership-export"} {
		rec := s.request(t, "fiu", http.MethodGet, path, "", "")
		assertStatus(t, rec, http.StatusNotFound)
		if strings.Contains(rec.Body.String(), parent.Taxpayer.TIN) || strings.Contains(rec.Body.String(), "Example Holder") || strings.Contains(rec.Body.String(), "relationships") {
			t.Fatal("refusal disclosed graph")
		}
	}
	assertInvestigatorAudit(t, s, "refusal", 2)
	assertInvestigatorAudit(t, s, "protected_read", 0)
	requireRows(t, s, "denied refusal audit rows", 2, `SELECT count(*) FROM audit_record WHERE actor='investigator' AND action='refusal' AND outcome='denied' AND reason='not_found' AND purpose=$1`, purposeOwnershipRead)
	requireRows(t, s, "audit rows naming either party", 0, `SELECT count(*) FROM audit_record WHERE actor='investigator' AND target IN ($1,$2)`, parent.Party, sub.Party)
}

func TestE7fAgreementExportsBODSAndExpiredWarrantCannotBeBackdated(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	parent, sub := investigatorGraph(t, s)
	grantGraph(t, s, parent, "agreement", s.clock.Now())
	grantGraph(t, s, sub, "warrant", s.clock.Now().Add(-time.Hour))
	rec := s.request(t, "fiu", http.MethodGet, "/api/v1/taxpayers/"+parent.Taxpayer.TIN+"/ownership-export", "", "")
	assertStatus(t, rec, http.StatusOK)
	var out BODSExport
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Version != "0.4" || len(out.Relationships) == 0 || !out.Relationships[0].Qualified {
		t.Fatalf("BODS = %s", rec.Body.String())
	}
	rec = s.request(t, "fiu", http.MethodGet, e7dEffectiveOwnershipPath(sub.Taxpayer.TIN)+"?date=2026-05-01", "", "")
	assertStatus(t, rec, http.StatusNotFound)
	assertInvestigatorAudit(t, s, "protected_read", 1)
	assertInvestigatorAudit(t, s, "refusal", 1)
	requireRows(t, s, "export audit naming the parent", 1, `SELECT count(*) FROM audit_record WHERE actor='investigator' AND action='protected_read' AND outcome='success' AND target=$1`, parent.Party)
	requireRows(t, s, "expired warrant refusal", 1, `SELECT count(*) FROM audit_record WHERE actor='investigator' AND action='refusal' AND outcome='denied' AND reason='not_found' AND target<>$1`, sub.Party)
}

func assertInvestigatorAudit(t *testing.T, s *testServer, action string, want int64) {
	t.Helper()
	if n := scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE actor='investigator' AND action=$1 AND purpose=$2`, action, purposeOwnershipRead); n != want {
		t.Fatalf("%s count = %d, want %d", action, n, want)
	}
}

func TestE7fQualifiesOnlyAggregateNaturalPersonStakes(t *testing.T) {
	t.Parallel()
	totals := newOwnerAggregation()
	person := ownerKey{value: "A"}
	totals.add("Holder", "A", person, OwnershipPath{}, big.NewRat(125, 10))
	totals.add("Holder", "A", person, OwnershipPath{}, big.NewRat(145, 10))
	totals.add("A", "", ownerKey{value: "A", unresolved: true}, OwnershipPath{}, big.NewRat(50, 1))
	totals.add("Other", "B", ownerKey{value: "B"}, OwnershipPath{}, big.NewRat(269999, 10000))
	owners := totals.sorted(27)
	if len(owners) != 3 || owners[0].EffectivePercent != "27" || !owners[0].Qualified || owners[1].Qualified || owners[2].Qualified {
		t.Fatalf("qualification at 27%% = %+v", owners)
	}
	if totals.sorted(28)[0].Qualified {
		t.Fatal("higher threshold should exclude holder")
	}
}

func TestE7fGraphFailsClosedWithoutAuditOrAuthorityStore(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	_, sub := investigatorGraph(t, s)
	grantGraph(t, s, sub, "agreement", s.clock.Now())
	path := e7dEffectiveOwnershipPath(sub.Taxpayer.TIN)
	checkFailure := func() {
		rec := s.request(t, "fiu", http.MethodGet, path, "", "")
		assertStatus(t, rec, http.StatusInternalServerError)
		if strings.Contains(rec.Body.String(), "Example Holder") {
			t.Fatal("failed request returned owner")
		}
	}
	withTriggerFailure(t, s, "fail_investigator_read", "audit_record", "protected_read", checkFailure)
	if _, err := s.store.Exec(t.Context(), "ALTER TABLE ownership_authority RENAME TO inaccessible_authority"); err != nil {
		t.Fatal(err)
	}
	checkFailure()
}
