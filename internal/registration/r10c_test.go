package registration

import (
	"net/http"
	"testing"
)

func conversionBody(t *testing.T, revision int, profile map[string]any) string {
	t.Helper()
	return mustJSON(t, map[string]any{"revision": revision, "kind": "individual", "profile": profile, "selections": []any{
		map[string]any{"type": "customs_excise", "requested_start": "on_completion"},
		map[string]any{"type": "income_tax", "requested_start": "on_completion"},
	}})
}

func conversionPath(app Application) string {
	return "/api/v1/registrations/" + app.Reference + "/pass/convert"
}

func submitConversion(t *testing.T, s *testServer, app Application) Application {
	t.Helper()
	rec := s.request(t, tokenOwner, http.MethodPost, conversionPath(app), conversionBody(t, app.Pass.Revision, validIndividual()), "")
	assertStatus(t, rec, http.StatusOK)
	pending := decodeApp(t, rec)
	if pending.State != StateSubmitted || pending.Party != app.Party || pending.Reference == app.Reference {
		t.Fatalf("conversion submission: %+v", pending)
	}
	return pending
}

func TestR10cConvertCustomsPending(t *testing.T) {
	t.Parallel()
	for _, state := range []string{passLive, passExpired, "before job"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			c := useMutableClock(t, s)
			app := marchPass(t, s, c)
			path := "/api/v1/registrations/" + app.Reference
			app = r10cPrepareState(t, s, c, app, path, state)
			pending := submitConversion(t, s, app)
			competing := submitConversion(t, s, app)
			assertStatus(t, s.request(t, tokenOwner, http.MethodPost, approvePath(pending.Reference), approveBody(t, 1), ""), http.StatusForbidden)
			rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(pending.Reference), approveBody(t, 1), "convert")
			assertStatus(t, rec, http.StatusOK)
			done := decodeApp(t, rec)
			if done.State != StateCompleted || done.Party != app.Party || done.Taxpayer == nil || done.Taxpayer.Party != app.Party || !s.pack.TINRule().ValidTIN(done.Taxpayer.TIN) {
				t.Fatalf("completion: %+v", done)
			}
			retired := readMarchPass(t, s, tokenAuditorA, path, "converted")
			r10cAssertRetiredPass(t, retired, done, app)
			assertStatus(t, s.request(t, tokenOwner, http.MethodPost, path+passUsePath, actionBody(t, retired.Pass.Revision, "use"), ""), http.StatusConflict)
			assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(pending.Reference), approveBody(t, 1), "convert"), http.StatusOK)
			for _, ref := range []string{pending.Reference, competing.Reference} {
				assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), approveBody(t, 1), ""), http.StatusConflict)
			}
			assertStatus(t, s.request(t, tokenOwner, http.MethodPost, conversionPath(app), conversionBody(t, retired.Pass.Revision, validIndividual()), ""), http.StatusConflict)
			assertConvertedLinks(t, s, done)
		})
	}
}

func r10cPrepareState(t *testing.T, s *testServer, c *mutableClock, app Application, path, state string) Application {
	t.Helper()
	if state != passLive {
		c.Set(fixedInstant)
	}
	if state == passExpired {
		r9bRunDailyHTTP(t, s)
		app = readMarchPass(t, s, tokenOwner, path, passExpired)
	}
	return app
}

func r10cAssertRetiredPass(t *testing.T, retired, done, app Application) {
	t.Helper()
	if retired.Pass.Successor != done.TaxpayerRef || retired.Pass.Ends != app.Pass.Ends || retired.Pass.Revision != app.Pass.Revision+1 || retired.PassHistory[len(retired.PassHistory)-1].Action != "pass_converted" {
		t.Fatalf("retired: %+v", retired.Pass)
	}
}

func assertConvertedLinks(t *testing.T, s *testServer, done Application) {
	t.Helper()
	for _, table := range []string{"party", "taxpayer", "identity_record", "segmentation_decision"} {
		if scalarInt(t, s.store, `SELECT count(*) FROM `+table) != 1 {
			t.Fatalf("expected one %s", table)
		}
	}
	if scalarInt(t, s.store, `SELECT count(*) FROM party p JOIN trading_pass b ON b.party=p.reference
 JOIN taxpayer x ON x.party=p.reference AND b.successor=x.reference
 JOIN segmentation_decision d ON d.party=p.reference AND d.profile_revision=p.revision
 JOIN type_registration r ON r.taxpayer=x.reference AND r.source_application=d.application
 WHERE p.reference=$1 AND p.application=$3 AND p.revision=2 AND x.tin=$2 AND d.application=$3 AND d.outcome='classified'
 AND r.type IN ('customs_excise','income_tax') AND r.state='pending' AND r.effective_start IS NULL`, done.Party, done.Taxpayer.TIN, done.Reference) != 2 {
		t.Fatal("missing same-party segment or pending types")
	}
}

func conversionSnapshot(t *testing.T, s *testServer) string {
	t.Helper()
	return scalarString(t, s.store, `SELECT jsonb_build_array((SELECT jsonb_agg(p) FROM party p),(SELECT jsonb_agg(b) FROM trading_pass b),
 (SELECT jsonb_agg(a ORDER BY reference) FROM party_application a),(SELECT jsonb_agg(i) FROM identity_record i),
 (SELECT jsonb_agg(v) FROM party_profile_version v),(SELECT jsonb_agg(x) FROM taxpayer x),
 (SELECT jsonb_agg(d) FROM segmentation_decision d),(SELECT jsonb_agg(r) FROM type_registration r),
 (SELECT next_serial FROM tin_sequence),(SELECT count(*) FROM history_record WHERE action NOT IN ('protected_read', 'refusal')))::text`)
}

func TestR10cMissingPartialOrWrongOwnerEvidenceLeavesPassUnchanged(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := marchPass(t, s, useMutableClock(t, s))
	before := conversionSnapshot(t, s)
	missing := validIndividual()
	delete(missing, "evidence")
	wrong := validIndividual()
	wrong["evidence"] = map[string]any{"reference": "OTHER12345"}
	for _, tc := range []struct {
		actor   string
		profile map[string]any
		status  int
	}{
		{tokenOwner, nil, 422}, {tokenOwner, missing, 422}, {tokenOwner, lightEntry()["profile"].(map[string]any), 422},
		{tokenOwner, wrong, 422}, {tokenOwner, individualWith("000000002", "Ada", "Lovelace"), 422},
		{tokenOther, validIndividual(), 404}, {tokenMakerA, validIndividual(), 403},
	} {
		assertStatus(t, s.request(t, tc.actor, http.MethodPost, conversionPath(app), conversionBody(t, 1, tc.profile), ""), tc.status)
		if conversionSnapshot(t, s) != before {
			t.Fatal("refusal changed business state")
		}
	}
}

func TestR10cFailedCommitRollsBackConversion(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := marchPass(t, s, useMutableClock(t, s))
	pending := submitConversion(t, s, app)
	before := conversionSnapshot(t, s)
	if _, err := s.store.Exec(t.Context(), `CREATE FUNCTION refuse_conversion() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'commit failure'; END $$;
 CREATE CONSTRAINT TRIGGER fail_conversion AFTER UPDATE ON trading_pass DEFERRABLE INITIALLY DEFERRED
 FOR EACH ROW WHEN (NEW.state='converted') EXECUTE FUNCTION refuse_conversion()`); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(pending.Reference), approveBody(t, 1), ""), http.StatusInternalServerError)
	if conversionSnapshot(t, s) != before {
		t.Fatal("failed commit leaked changes")
	}
}
