package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/statistics"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

const applicationSeed = `
INSERT INTO party_application(reference,kind,purpose,state,source,maker,office,pack_version,revision,created_at,updated_at,lineage)
VALUES ('private-app','individual','full','draft','assisted','private-maker','A','v',1,now(),now(),'private-lineage');
`

func TestE11fBothExportsReconcileAnonymousBandsAndExcludeQuarantineFromActiveShare(t *testing.T) {
	t.Parallel()
	assertExports(t, applicationSeed+`
 INSERT INTO taxpayer(reference,party,tin,registered_on,status,created_at)
 SELECT 'private-taxpayer'||n,'private-party'||n,'private-tin'||n,current_date,
 CASE n WHEN 9 THEN 'dormant' WHEN 10 THEN 'deregistered' ELSE 'active' END,now() FROM generate_series(1,10) n;
 INSERT INTO quarantine_record(reference,tin,draft_reference,state,created_at,updated_at)
 SELECT 'private-q'||n,'private-q-tin'||n,'private-app','quarantined',now(),now() FROM generate_series(1,2) n;
 INSERT INTO party(reference,application,kind,office,pack_version,revision,display_name,created_at,updated_at)
 VALUES ('private-party1','private-app','individual','A','v',1,'private-name',now(),now());
 INSERT INTO party_profile_version(party,revision,profile,recorded_at)
 VALUES ('private-party1',1,jsonb_build_object(
 'birth_date', (current_date - interval '40 years')::date, 'gender','female',
 'primary_sector','4690','residence_status','resident'),now());
 INSERT INTO segmentation_decision(party,profile_revision,pack_version,outcome,size,rule_id,recorded_at)
 VALUES ('private-party1',1,'v','classified','medium','rule',now());
 INSERT INTO type_registration(revision,reference,taxpayer,type,state,requested_start,requester,requested_at,pack_version,created_at,updated_at)
 SELECT 1,'private-'||code,'private-taxpayer1',code,'active',current_date,'private-maker',now(),'v',now(),now()
 FROM unnest(array['income_tax','vat']) code;`, `{
 "status":{"active":8,"dormant":1,"deregistered":1},"quarantined":2,
 "by_segment":{"medium":{"active":1},"unknown":{"active":7,"dormant":1,"deregistered":1}},
 "by_activity":{"4690":{"active":1},"unknown":{"active":7,"dormant":1,"deregistered":1}},
 "by_tax_type":{"income_tax":{"active":1},"vat":{"active":1},"unknown":{"active":7,"dormant":1,"deregistered":1}},
 "by_residence":{"resident":{"active":1},"unknown":{"active":7,"dormant":1,"deregistered":1}},
 "by_gender":{"female":{"active":1},"unknown":{"active":7,"dormant":1,"deregistered":1}},
 "by_age_band":{"35-44":{"active":1},"unknown":{"active":7,"dormant":1,"deregistered":1}},
 "tadat_poa_1":{"active_share":{"count":8,"total":10,"percent":80},
 "duplicates_cleared":{"count":0,"total":0,"percent":null},"duplicates_confirmed":0,"duplicates_open":0,
 "third_party_matched":{"count":0,"total":0,"percent":null}}}`)
}

func TestStatisticsDuplicateClearanceAndThirdPartyMatchRates(t *testing.T) {
	t.Parallel()
	url := migratedDatabaseURL(t, applicationSeed+`
 INSERT INTO identity_record(reference,kind,issuer,document_kind,number,application,revision,lineage,office,state,pack_version,created_at,updated_at)
 VALUES ('private-id','individual','issuer','doc','private-number','private-other',1,'lineage','A','pending','v',now(),now());
 INSERT INTO review_candidate(application,revision,candidate_reference,candidate_kind,candidate_application,criterion,reason,office,pack_version,created_at)
 SELECT 'private-app',n,'private-id','pending','private-other','name','private-reason','A','v',now() FROM generate_series(1,5) n;
 INSERT INTO verification_check(application,revision,provider,cycle,attempt,outcome,attempted_at,updated_at)
 SELECT 'private-app',n,'provider',1,1,
 CASE n WHEN 10 THEN 'failed' WHEN 11 THEN 'pending' WHEN 12 THEN 'timeout' ELSE 'passed' END,now(),now()
 FROM generate_series(1,12) n;`)
	seedSignedResolutions(t, url)
	assertRegisterReport(t, url, "statistics", "maker-a", "register-statistics", `{
 "status":{},"quarantined":0,"by_segment":{},"by_activity":{},"by_tax_type":{},"by_residence":{},"by_gender":{},"by_age_band":{},
 "tadat_poa_1":{"active_share":{"count":0,"total":0,"percent":null},
 "duplicates_cleared":{"count":3,"total":4,"percent":75},"duplicates_confirmed":1,"duplicates_open":1,
 "third_party_matched":{"count":9,"total":10,"percent":90}}}`)
}

func seedSignedResolutions(t *testing.T, url string) {
	t.Helper()
	st, err := store.New(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := clock.RealClock{}
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	svc := duplicate.NewService(st, pack, nil, c)
	actor := auth.Principal{ID: "private-reviewer", Office: "A", Offices: []auth.Office{"A"}, Roles: []auth.Role{auth.RoleChecker}}
	for i, resolution := range []string{duplicate.ResolutionDistinct, duplicate.ResolutionDistinct, duplicate.ResolutionDistinct, duplicate.ResolutionConfirmed} {
		_, err := svc.Resolve(t.Context(), duplicate.ResolveCommand{Application: "private-app", Revision: i + 1, CandidateReference: "private-id",
			Actor: actor, Reason: "reason", Resolution: resolution, RequestID: "statistics-test"})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func assertExports(t *testing.T, seed, expected string) {
	t.Helper()
	assertRegisterReport(t, migratedDatabaseURL(t, seed), "statistics", "maker-a", "register-statistics", expected)
}

func assertRegisterReport(t *testing.T, url, path, token, command, expected string) {
	t.Helper()
	getenv := func(k string) string {
		return map[string]string{"DATABASE_URL": url, "CIVICLEVY_SYNTHETIC_PRINCIPALS": "enabled"}[k]
	}
	ctx, cancel := context.WithCancel(t.Context())
	l := listenLocal(t)
	done := make(chan error, 1)
	go func() { done <- runWithListener(ctx, getenv, io.Discard, l) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	endpoint := "http://" + l.Addr().String() + "/api/v1/register/" + path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Synthetic-Principal", token)
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := readRegisterReport(client, req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("API %d %s %v", resp.StatusCode, data, err)
	}
	var out bytes.Buffer
	if command != "" && (start(ctx, getenv, &out, command) != 0 || !bytes.Equal(out.Bytes(), data)) {
		t.Fatalf("CLI %s API %s", out.String(), data)
	}
	var got, want map[string]any
	if err = json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal([]byte(expected), &want); err != nil {
		t.Fatal(err)
	}
	if path == "statistics" {
		cutoff, _ := got["cutoff"].(string)
		if _, err := time.Parse(time.RFC3339Nano, cutoff); err != nil {
			t.Fatal(err)
		}
		delete(got, "cutoff")
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected export %s", data)
	}
}

func TestStatisticsCommandRequiresMigratedDatabase(t *testing.T) {
	t.Parallel()
	for _, url := range []string{"", "://bad", storetest.URL(t)} {
		var out bytes.Buffer
		if start(t.Context(), func(string) string { return url }, &out, "register-statistics") != 1 || out.Len() != 0 {
			t.Fatalf("unexpected success or partial report %q", out.String())
		}
	}
}

// The first publication happens asynchronously after startup.
func readRegisterReport(client *http.Client, req *http.Request) (*http.Response, error) {
	deadline := time.NewTimer(client.Timeout)
	defer deadline.Stop()
	for {
		resp, err := client.Do(req)
		if err != nil || resp.StatusCode != http.StatusServiceUnavailable || req.URL.Path != statistics.Path {
			return resp, err
		}
		select {
		case <-deadline.C:
			return resp, nil
		case <-time.After(20 * time.Millisecond):
			resp.Body.Close()
		}
	}
}
