package statistics

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestOnlyKnownCodesReachBreakdowns(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	pack, err := countrypack.Default(clock.RealClock{})
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(NewService(st, pack))
	_, err = st.Exec(t.Context(), `
 INSERT INTO party_application(reference,kind,purpose,state,source,maker,office,pack_version,revision,created_at,updated_at,lineage)
 VALUES ('app','individual','full','draft','assisted','maker','A','v',1,now(),now(),'lineage');
 INSERT INTO taxpayer(reference,party,tin,registered_on,status,created_at)
 VALUES ('taxpayer','party','private-tin',current_date,'active',now());
 INSERT INTO party(reference,application,kind,office,pack_version,revision,display_name,created_at,updated_at)
 VALUES ('party','app','individual','A','v',1,'private-name',now(),now());
 INSERT INTO party_profile_version(party,revision,profile,recorded_at)
 VALUES ('party',1,'{"primary_sector":"private-sector","residence_status":"private-residence"}',now());
 INSERT INTO segmentation_decision(party,profile_revision,pack_version,outcome,size,rule_id,recorded_at)
 VALUES ('party',1,'v','classified','private-size','rule',now());
 INSERT INTO type_registration(revision,reference,taxpayer,type,state,requested_start,requester,requested_at,pack_version,created_at,updated_at)
 VALUES (1,'reg','taxpayer','private-type','closed',current_date,'maker',now(),'v',now(),now());
 INSERT INTO verification_check(application,revision,provider,cycle,attempt,outcome,attempted_at,updated_at)
 VALUES ('app',1,'provider',1,1,'failed',now(),now());`)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, Path, nil))
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "private") {
		t.Fatal(w.Body.String())
	}
	var r Report
	if err = json.Unmarshal(w.Body.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	for _, group := range []Breakdown{r.Segment, r.Activity, r.Residence, r.TaxType} {
		if group["unknown"]["active"] != 1 {
			t.Errorf("unexpected breakdown %v", group)
		}
	}
	matched := r.Diagnostics.ThirdPartyMatched
	if matched.Percent == nil || *matched.Percent != 0 || r.Diagnostics.DuplicatesCleared.Percent != nil {
		t.Fatalf("unexpected rates %+v", r.Diagnostics)
	}
}

func TestStatisticsProblems(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	st.Close()
	h := NewHandler(NewService(st, &countrypack.Pack{}))
	for method, status := range map[string]int{http.MethodGet: http.StatusInternalServerError, http.MethodPost: http.StatusMethodNotAllowed} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, Path, nil))
		if w.Code != status || w.Header().Get("Content-Type") != "application/problem+json" || strings.Contains(w.Body.String(), "closed") {
			t.Errorf("%s: %d %s", method, w.Code, w.Body.String())
		}
	}
}
