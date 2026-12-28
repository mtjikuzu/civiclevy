package statistics

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func TestOnlyKnownCodesReachBreakdowns(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistryAdmin(t)
	pack, err := testpack.Default(clock.RealClock{})
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(st, pack, clock.RealClock{})
	h := NewHandler(svc)
	_, err = st.Exec(t.Context(), `
 INSERT INTO party_application(reference,kind,purpose,state,source,maker,office,pack_version,revision,created_at,updated_at,lineage)
 VALUES ('app','individual','full','draft','assisted','maker','A','v',1,now(),now(),'lineage');
 INSERT INTO taxpayer(reference,party,tin,registered_on,status,created_at)
 VALUES ('taxpayer','party','private-tin',current_date,'active',now());
 INSERT INTO party(reference,application,kind,office,pack_version,revision,display_name,created_at,updated_at)
 VALUES ('party','app','individual','A','v',1,'private-name',now(),now());
 INSERT INTO party_profile_version(party,revision,profile,recorded_at)
 VALUES ('party',1,'{"primary_sector":"private-sector","residence_status":"private-residence","gender":"private-gender","birth_date":"2001-02-29"}',now());
 INSERT INTO segmentation_decision(party,profile_revision,pack_version,outcome,size,rule_id,recorded_at)
 VALUES ('party',1,'v','classified','private-size','rule',now());
 INSERT INTO type_registration(revision,reference,taxpayer,type,state,requested_start,requester,requested_at,pack_version,created_at,updated_at)
 VALUES (1,'reg','taxpayer','private-type','closed',current_date,'maker',now(),'v',now(),now());
 INSERT INTO verification_check(application,revision,provider,cycle,attempt,outcome,attempted_at,updated_at)
 VALUES ('app',1,'provider',1,1,'failed',now(),now());`)
	if err != nil {
		t.Fatal(err)
	}
	if err = svc.Refresh(t.Context()); err != nil {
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
	for _, group := range []Breakdown{r.Segment, r.Activity, r.Residence, r.TaxType, r.Gender, r.AgeBand} {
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
	st := storetest.NewRegistryAdmin(t)
	st.Close()
	h := NewHandler(NewService(st, &countrypack.Pack{}, clock.RealClock{}))
	for method, status := range map[string]int{http.MethodGet: http.StatusInternalServerError, http.MethodPost: http.StatusMethodNotAllowed} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, Path, nil))
		if w.Code != status || w.Header().Get("Content-Type") != "application/problem+json" || strings.Contains(w.Body.String(), "closed") {
			t.Errorf("%s: %d %s", method, w.Code, w.Body.String())
		}
	}
}

func TestE11fAgeBandsUseCompletedYearsAndPackStarts(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistryAdmin(t)
	c := clock.NewFixedClock(time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	pack.AgeBandStarts = []int{0, 30}
	_, err = st.Exec(t.Context(), `
 INSERT INTO party_application(reference,kind,purpose,state,source,maker,office,pack_version,revision,created_at,updated_at,lineage)
 SELECT 'a'||n, CASE WHEN n=5 THEN 'organisation' ELSE 'individual' END,
 'full','draft','assisted','maker','A','v',1,now(),now(),'l'||n FROM generate_series(1,5) n;
 INSERT INTO party(reference,application,kind,office,pack_version,revision,display_name,created_at,updated_at)
 SELECT reference,reference,kind,'A','v',1,'name',now(),now() FROM party_application;
 INSERT INTO taxpayer(reference,party,tin,registered_on,status,created_at)
 SELECT reference,reference,'tin'||reference,current_date,'active',now() FROM party;
 INSERT INTO party_profile_version(party,revision,profile,recorded_at)
 SELECT 'a'||n,1,jsonb_build_object('gender','male','birth_date',dob),now()
 FROM unnest(array['1996-06-15','1996-06-16','2026-06-16','1905-06-15','1990-01-01'])
 WITH ORDINALITY AS dates(dob,n);`)
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(st, pack, c)
	if err = svc.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	r, err := svc.Export(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if r.AgeBand["0-29"]["active"] != 1 || r.AgeBand["30+"]["active"] != 1 || r.AgeBand["unknown"]["active"] != 3 {
		t.Errorf("age bands: %v", r.AgeBand)
	}
	if r.Gender["male"]["active"] != 4 || r.Gender["unknown"]["active"] != 1 {
		t.Errorf("gender: %v", r.Gender)
	}
}

func TestE11iMissingSnapshotUnavailable(t *testing.T) {
	t.Parallel()
	c := clock.RealClock{}
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(NewService(storetest.NewRegistryAdmin(t), pack, c))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, Path, nil))
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Content-Type") != "application/problem+json" {
		t.Fatalf("missing snapshot: %d %s", w.Code, w.Body.String())
	}
}

func TestE11iOlderWindowCannotReplaceNewerSnapshotAndExpiryIsExclusive(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistryAdmin(t)
	cutoff := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	pack, err := testpack.Default(clock.NewFixedClock(cutoff))
	if err != nil {
		t.Fatal(err)
	}
	pack.Scheduling.StatisticsMaxAgeMinutes = 20
	at := func(delta time.Duration) *Service {
		return NewService(st, pack, clock.NewFixedClock(cutoff.Add(delta)))
	}
	ctx := t.Context()
	if err = at(0).Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = st.Exec(ctx, `INSERT INTO taxpayer(reference,party,tin,registered_on,status,created_at)
 VALUES ('new','party','private-tin',current_date,'active',now())`); err != nil {
		t.Fatal(err)
	}
	for _, delta := range []time.Duration{0, -10 * time.Minute} {
		if err = at(delta).Refresh(ctx); err != nil {
			t.Fatal(err)
		}
	}
	r, err := at(20*time.Minute - time.Nanosecond).Export(ctx)
	if err != nil || !r.Cutoff.Equal(cutoff) || len(r.Status) != 0 {
		t.Fatalf("snapshot changed: %+v %v", r, err)
	}
	for _, delta := range []time.Duration{-time.Nanosecond, 20 * time.Minute} {
		if _, err = at(delta).Export(ctx); !errors.Is(err, ErrUnavailable) {
			t.Errorf("age %s: %v", delta, err)
		}
	}
	if _, err = st.Exec(ctx, `ALTER TABLE verification_check RENAME TO unavailable_checks`); err != nil {
		t.Fatal(err)
	}
	if err = at(25 * time.Minute).Refresh(ctx); err == nil {
		t.Fatal("missing source should fail refresh")
	}
	if _, err = at(25 * time.Minute).Export(ctx); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("failed refresh extended freshness: %v", err)
	}
}
