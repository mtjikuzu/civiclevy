package quality

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func testPack(t *testing.T) *countrypack.Pack {
	t.Helper()
	pack, err := testpack.Default(clock.RealClock{})
	if err != nil {
		t.Fatal(err)
	}
	return pack
}

func TestMissingActiveTINAndRepeatedInvalidChecksum(t *testing.T) {
	t.Parallel()
	rule := testPack(t).TINRule()
	p := newProfile(true)
	for _, r := range []record{
		{reference: "a", status: "active", tin: " "},
		{reference: "b", status: "dormant"},
		{reference: "c", tin: "000000013"},
		{reference: "d", tin: "000000013"},
		{reference: "e", tin: "000000013"},
	} {
		p.examine(r, rule)
	}
	report := p.finish()
	want := map[string]map[string]int{
		"completeness": {"name": 5, "contact": 5, "address": 5, "tin": 1},
		"validity":     {"tin": 3}, "uniqueness": {"tin": 1},
	}
	if !reflect.DeepEqual(report.Counts, want) || !reflect.DeepEqual(report.Findings[len(report.Findings)-1].References, []string{"c", "d", "e"}) {
		t.Fatalf("unexpected profile %+v", report)
	}
}

func TestCurrentProfilesMixProtectedAndLegacyEmailAtExactCap(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	ctx := t.Context()
	_, err := st.Exec(ctx, `
 INSERT INTO party_application(reference,kind,purpose,state,source,maker,office,pack_version,revision,created_at,updated_at,lineage)
 SELECT 'app'||n,'individual','full','draft','assisted','maker','A','v',1,now(),now(),'line'||n FROM generate_series(1,2) n;
 INSERT INTO party(reference,application,kind,office,pack_version,revision,display_name,created_at,updated_at)
 SELECT 'p'||n,'app'||n,'individual','A','v',2,'Name'||n,now(),now() FROM generate_series(1,2) n;
 INSERT INTO party_profile_version(party,revision,profile,recorded_at)
 VALUES ('p1',1,'{}',now()),('p1',2,'{"identity":{"document_number":"a-1 2"},"contact":{"email":" Mixed@Example.TEST "}}',now());
 INSERT INTO taxpayer(reference,party,tin,registered_on,status,created_at)
 VALUES ('a','p0','bad',current_date,'deceased',now()),('b','p1','000000012',current_date,'dormant',now()),
 ('c','p2','000000061',current_date,'suspended',now()),('d','p3','other',current_date,'deregistered',now());`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Exec(ctx, `INSERT INTO party_profile_version(party,revision,profile,recorded_at)
 VALUES ('p2',2,jsonb_build_object('identity',jsonb_build_object('document_number','A12'),'channels',jsonb_build_object('email',$1::text)),now())`, store.ProfileKey(st).BlindIndex("email", "mixed@example.test"))
	if err != nil {
		t.Fatal(err)
	}
	pack := testPack(t)
	pack.QualityRecordCap = 2
	report, err := NewService(st, pack, audit.NewWriter(clock.RealClock{})).Export(ctx)
	want := map[string]map[string]int{"completeness": {"address": 2}, "uniqueness": {"identity": 1, "email": 1}}
	if err != nil || report.Examined != 2 || report.Truncated || len(report.Findings) != 0 || !reflect.DeepEqual(report.Counts, want) {
		t.Fatalf("profile %+v, err %v", report, err)
	}
}

func TestDetailsRequireScopedStaffAndAuditAccess(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	handler := NewHandler(NewService(st, testPack(t), audit.NewWriter(clock.RealClock{})))
	for _, tc := range []struct {
		role            auth.Role
		office          auth.Office
		method, details string
		status          int
	}{
		{auth.RoleApplicant, "A", "GET", "true", 403},
		{auth.RoleMaker, "B", "GET", "true", 403},
		{auth.RoleChecker, "", "GET", "true", 403},
		{auth.RoleAuditor, "A", "GET", "true", 200},
		{auth.RoleMaker, "A", "GET", "bad", 422},
		{auth.RoleMaker, "A", "POST", "true", 405},
	} {
		ctx := auth.WithPrincipal(api.WithRequestID(t.Context(), "request"), auth.Principal{ID: "actor", Roles: []auth.Role{tc.role}, Office: tc.office, Offices: []auth.Office{"A"}})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequestWithContext(ctx, tc.method, Path+"?details="+tc.details, http.NoBody))
		if w.Code != tc.status {
			t.Errorf("%+v got %d %s", tc, w.Code, w.Body.String())
		}
	}
	var reads, denials int
	err := st.QueryRow(t.Context(), `SELECT count(*) FILTER(WHERE action=$1),count(*) FILTER(WHERE action=$2) FROM audit_record WHERE target='register_quality' AND actor='actor' AND request_id='request'`, audit.ActionProtectedRead, audit.ActionRefusal).Scan(&reads, &denials)
	if err != nil || reads != 1 || denials != 3 {
		t.Fatalf("reads %d denials %d error %v", reads, denials, err)
	}
}
