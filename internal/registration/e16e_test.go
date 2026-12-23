package registration

import (
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestE16eBackdatedMembershipIncludesRecordingInstant(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	tax := startPolicy(t, s, countrypack.TaxTypeIncome)
	tax.IncomeStart, tax.BackdateDays = countrypack.IncomeCommencement, 183
	recorded := time.Date(2026, time.April, 16, 12, 0, 0, 0, time.UTC)
	clk.Set(recorded.AddDate(0, -2, 0))
	app := e7bApproveOrganisation(t, s, validOrganisation())
	tin := app.Taxpayer.TIN
	clk.Set(recorded)
	const day = "2026-03-01"
	reg := activateTypes(t, s, tin, day, "income_tax")["income_tax"]
	if reg.EffectiveStart != day {
		t.Fatal(reg.EffectiveStart)
	}
	for _, tc := range []struct {
		cutoff string
		count  int
	}{
		{"2026-04-15T12:00:00Z", 0}, {"2026-04-16T11:59:59.999999Z", 0}, {"2026-04-16T12:00:00Z", 1},
	} {
		members, view := registryAt(t, s, tin, day, tc.cutoff)
		if len(members) != tc.count || len(view.Permissions) != tc.count {
			t.Errorf("cutoff %s got %d memberships and %d permissions", tc.cutoff, len(members), len(view.Permissions))
		}
	}
	// Stored outcome: the activation was recorded at exactly the instant the cutoff test used, the stored
	// membership starts on the backdated day, and each of the three cutoff reads left an audit and a history row.
	wantRecordedAt(t, s, "type_registration_activated", recorded)
	wantRows(t, "stored backdated start", scalarInt(t, s.store, `SELECT count(*) FROM type_registration WHERE reference = $1 AND state = 'active' AND effective_start = $2::date`, reg.Reference, day), 1)
	wantRegistryReads(t, s, 3)
}

func registryAt(t *testing.T, s *testServer, tin, day, cutoff string) ([]TypeRegistration, EffectivePermissionsView) {
	t.Helper()
	query := "?date=" + day + "&recorded_at=" + cutoff
	m := s.request(t, tokenCheckerA, http.MethodGet, laterTaxTypesPath(tin)+"/membership"+query, "", "")
	assertStatus(t, m, http.StatusOK)
	p := s.request(t, tokenCheckerA, http.MethodGet, taxpayerPermissionsPath(tin)+query, "", "")
	assertStatus(t, p, http.StatusOK)
	return decodeTypeRegistrations(t, m), decodeEffectivePermissions(t, p)
}

func TestE16eSameDayClosureExcludesMembershipAndPermission(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	app := approveBusiness(t, s, "000000096", "Xena", "Xray", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	day := fixedInstant.Format(time.DateOnly)
	reg := activateTypes(t, s, tin, day, "income_tax")["income_tax"]
	clk.Set(fixedInstant.Add(time.Hour))
	proposeAndApproveStatus(t, s, tin, reg.Reference, TypeStatusProposalClose, "same day cessation", map[string]any{"supporting_reference": "CEASE-SAME-DAY", "event_date": day})
	before := fixedInstant.Format(time.RFC3339)
	m, p := registryAt(t, s, tin, day, before)
	if len(m) != 1 || m[0].EffectiveEnd != "" || m[0].Archived || m[0].RetentionUntil != "" || len(m[0].StatusRequests) != 0 || len(p.Permissions) != 1 || !p.Permissions[0].Allowed {
		t.Error("closure affected earlier view")
	}
	m, p = registryAt(t, s, tin, day, clk.Now().Format(time.RFC3339))
	if len(m) != 0 || len(p.Permissions) != 0 {
		t.Error("closed membership or permission on closure day")
	}
	// Stored outcome: activation and same-day closure are both recorded, an hour apart, and the closed
	// membership ends on the activation day; both reads of both views are audited.
	wantRecordedAt(t, s, "type_registration_activated", fixedInstant)
	wantRecordedAt(t, s, "type_registration_closed", fixedInstant.Add(time.Hour))
	wantRows(t, "stored closure", scalarInt(t, s.store, `SELECT count(*) FROM type_registration WHERE reference = $1 AND state = 'closed' AND effective_start = $2::date AND effective_end = $2::date`, reg.Reference, day), 1)
	wantRegistryReads(t, s, 2)
}

func TestE16eCutoffCannotRestoreFormerOfficeAccess(t *testing.T) {
	t.Parallel()
	fx, c := e5cFixture(t)
	clk := useMutableClock(t, fx.s)
	clk.Set(fixedInstant.Add(time.Hour))
	assertStatus(t, fx.s.request(t, tokenSupervisorB, http.MethodPost, e5cAcceptPath(c.Reference), "", ""), http.StatusOK)
	for i, suffix := range []string{"/memberships", "/effective-permissions"} {
		path := dossierURL + fx.tin + suffix + "?recorded_at=" + fixedInstant.Format(time.RFC3339)
		id := []string{"former-office-members", "former-office-permissions"}[i]
		rec := r13aRequest(t, fx.s, tokenCheckerA, http.MethodGet, path, "", id)
		assertStatus(t, rec, http.StatusNotFound)
		if r13aEvent(t, fx.s, id).action != "refusal" {
			t.Fatal("missing current access refusal")
		}
		assertStatus(t, fx.s.request(t, tokenCheckerB, http.MethodGet, path, "", ""), http.StatusOK)
	}
}

func TestE16eParentSuspensionAndAliasesShareCutoff(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	app := approveBusiness(t, s, "000000096", "Xena", "Xray", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	day := fixedInstant.Format(time.DateOnly)
	activateTypes(t, s, tin, day, "income_tax")
	clk.Set(fixedInstant.Add(time.Hour))
	suspendParent(t, s, tin, "pending investigation")
	base := dossierURL + tin
	for _, suffix := range []string{"/memberships", "/membership", "/memberships/" + day, "/tax-types", "/tax-types/membership", "/permissions", "/effective-permissions"} {
		path := base + suffix + "?recorded_at="
		assertStatus(t, s.request(t, tokenCheckerA, http.MethodGet, path+"invalid", "", ""), http.StatusUnprocessableEntity)
		rec := s.request(t, tokenCheckerA, http.MethodGet, path+"2026-12-15T14:00:00.123456789%2B02:00", "", "")
		assertStatus(t, rec, http.StatusOK)
		const resolved = "2026-12-15T12:00:00.123456Z"
		if suffix == "/permissions" || suffix == "/effective-permissions" {
			p := decodeEffectivePermissions(t, rec)
			if p.Date != day || p.Cutoff.Format(time.RFC3339Nano) != resolved || p.ParentState != TaxpayerStatusActive || len(p.Permissions) != 1 || !p.Permissions[0].Allowed {
				t.Errorf("%s: %+v", suffix, p)
			}
			continue
		}
		members := decodeTypeRegistrations(t, rec)
		if rec.Header().Get("Registry-Date") != day || rec.Header().Get("Registry-Cutoff") != resolved || len(members) != 1 || members[0].ParentState != TaxpayerStatusActive || members[0].EffectiveState != TypeRegistrationStateActive {
			t.Errorf("unexpected membership for %s", suffix)
		}
	}
	m, p := registryAt(t, s, tin, day, clk.Now().Format(time.RFC3339))
	if len(m) != 1 || m[0].ParentState != TaxpayerStatusSuspended || len(p.Permissions) != 1 || p.Permissions[0].Allowed {
		t.Error("suspension missing at inclusive cutoff")
	}
	// Every valid cutoff read is audited: five membership aliases plus the final read give six membership
	// reads, two permission aliases plus the final read give three; the invalid-cutoff requests were refused
	// before any read was recorded.
	wantRows(t, "membership read audits", scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE action = 'protected_read' AND reason = 'type_membership_read'`), 6)
	wantRows(t, "permission read audits", scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE action = 'protected_read' AND reason = 'effective_permissions_read'`), 3)
}

func TestE16eLaterDetailApprovalDoesNotShortenEarlierVersion(t *testing.T) {
	t.Parallel()
	s, clk, tin, path := januaryPayroll(t)
	before := clk.Now()
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, path, juneChange, ""), http.StatusOK)
	clk.Set(before.Add(time.Hour))
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path+"/approve", approveJune, ""), http.StatusOK)
	members, _ := registryAt(t, s, tin, "2027-06-01", before.Format(time.RFC3339))
	assertPayrollTotal(t, members, 15)
	if members[0].DetailsEnd != "" {
		t.Fatal("later approval revealed a future end")
	}
	members, _ = registryAt(t, s, tin, "2027-06-01", clk.Now().Format(time.RFC3339))
	assertPayrollTotal(t, members, 17)
	// Stored outcome: the approval was recorded an hour after the proposal, after the earlier cutoff, and
	// the stored January version was closed by it; both cutoff reads are audited.
	wantRecordedAt(t, s, "details_approved", before.Add(time.Hour))
	wantRows(t, "closed January version", scalarInt(t, s.store, `SELECT count(*) FROM type_registration_details WHERE version = 1 AND effective_end = '2027-05-31'`), 1)
	wantRegistryReads(t, s, 2)
}

func TestE16eBeforeParentWasRecordedCannotUseCurrentState(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	before := fixedInstant.Add(-time.Microsecond)
	members, p := registryAt(t, s, app.Taxpayer.TIN, fixedInstant.Format(time.DateOnly), before.Format(time.RFC3339Nano))
	if p.ParentState != "unknown" || p.ParentRestriction != RestrictionParentInactive || len(members) != 0 || len(p.Permissions) != 0 {
		t.Fatal("current parent state leaked into earlier snapshot")
	}
	// The pre-recording read is still an audited read of both views, and no membership exists to disclose.
	wantRegistryReads(t, s, 1)
	wantRows(t, "stored memberships", scalarInt(t, s.store, `SELECT count(*) FROM type_registration`), 0)
}
