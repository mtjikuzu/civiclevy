package registration

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

func TestR7cTypeStoreHelperErrors(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()

	if _, err := parseDay("bad-day"); err == nil {
		t.Fatal("parseDay with bad value = nil, want error")
	}
	if _, found, err := loadTypeRegistrationByReference(ctx, s.store, "missing", false); err != nil || found {
		t.Fatalf("loadTypeRegistrationByReference missing = %v, %v", found, err)
	}
	if _, found, err := loadTypeRegistrationForTaxpayer(ctx, s.store, "taxpayer", "missing", false); err != nil || found {
		t.Fatalf("loadTypeRegistrationForTaxpayer missing = %v, %v", found, err)
	}
	if _, err := approveTypeRegistration(ctx, s.store, "missing", 1, "bad-day", fixedInstant); err == nil {
		t.Fatal("approveTypeRegistration with bad day = nil, want error")
	}
	if _, err := transitionTypeRegistrationState(ctx, s.store, "missing", 1, "pending", "approved", fixedInstant); err != nil {
		t.Fatalf("transitionTypeRegistrationState missing = %v, want nil error", err)
	}
	if _, err := activateTypeRegistrationRow(ctx, s.store, "missing", 1, "bad-day", "", "", fixedInstant); err == nil {
		t.Fatal("activateTypeRegistrationRow with bad start = nil, want error")
	}
	if _, err := activateTypeRegistrationRow(ctx, s.store, "missing", 1, "2026-12-15", "", "bad-day", fixedInstant); err == nil {
		t.Fatal("activateTypeRegistrationRow with bad period = nil, want error")
	}
	if _, err := activateTypeRegistrationRow(ctx, s.store, "missing", 1, "2026-12-15", "", "", fixedInstant); err != nil {
		t.Fatalf("activateTypeRegistrationRow missing = %v, want nil error", err)
	}
	if _, err := approveTypeRegistration(ctx, s.store, "missing", 1, "2026-12-15", fixedInstant); err != nil {
		t.Fatalf("approveTypeRegistration missing = %v, want nil error", err)
	}
	if _, err := loadDueApprovedRegistrations(ctx, s.store, "bad-day"); err == nil {
		t.Fatal("loadDueApprovedRegistrations with bad day = nil, want error")
	}
	if _, err := loadDatedMemberships(ctx, s.store, "taxpayer", "bad-day"); err == nil {
		t.Fatal("loadDatedMemberships with bad day = nil, want error")
	}
	if _, err := insertActivationBlockIfNew(ctx, s.store, "missing", "bad-day", "reason", fixedInstant); err == nil {
		t.Fatal("insertActivationBlockIfNew with bad day = nil, want error")
	}

	app := approveBusiness(t, s, "000000091", "Uma", "Uniform", "500000.00", []any{})
	ref := createLaterTypeBatch(t, s, tokenOwner, app.Taxpayer.TIN,
		map[string]any{"type": "vat"}).Registrations[0].Reference
	installR7bTriggerFailure(t, s, "fail_r7c_shared_decision", "registration_decision", DecisionApproved)
	err := insertTypeRegistrationDecision(ctx, s.store, Decision{
		Target: ref, Revision: 1, Action: DecisionApproved, Actor: "actor", Office: "A",
		Reason: "", RecordedAt: fixedInstant, PackVersion: "EXAMPLE-1",
	})
	if err == nil {
		t.Fatal("insertTypeRegistrationDecision with failing shared insert = nil, want error")
	}

	s.store.Close()
	if _, _, err := loadTypeRegistrationByReference(ctx, s.store, "x", false); err == nil {
		t.Fatal("loadTypeRegistrationByReference on closed store = nil, want error")
	}
	if _, _, err := loadTypeRegistrationForTaxpayer(ctx, s.store, "t", "x", false); err == nil {
		t.Fatal("loadTypeRegistrationForTaxpayer on closed store = nil, want error")
	}
	if _, err := approveTypeRegistration(ctx, s.store, "x", 1, "2026-12-15", fixedInstant); err == nil {
		t.Fatal("approveTypeRegistration on closed store = nil, want error")
	}
	if _, err := transitionTypeRegistrationState(ctx, s.store, "x", 1, "pending", "approved", fixedInstant); err == nil {
		t.Fatal("transitionTypeRegistrationState on closed store = nil, want error")
	}
	if _, err := activateTypeRegistrationRow(ctx, s.store, "x", 1, "2026-12-15", "", "", fixedInstant); err == nil {
		t.Fatal("activateTypeRegistrationRow on closed store = nil, want error")
	}
	if _, err := loadDueApprovedRegistrations(ctx, s.store, "2026-12-15"); err == nil {
		t.Fatal("loadDueApprovedRegistrations on closed store = nil, want error")
	}
	if _, err := loadDatedMemberships(ctx, s.store, "t", "2026-12-15"); err == nil {
		t.Fatal("loadDatedMemberships on closed store = nil, want error")
	}
	if err := insertTypeRegistrationDecision(ctx, s.store, Decision{
		Target: "x", Revision: 1, Action: DecisionApproved, Actor: "actor", Office: "A",
		RecordedAt: fixedInstant, PackVersion: "EXAMPLE-1",
	}); err == nil {
		t.Fatal("insertTypeRegistrationDecision on closed store = nil, want error")
	}
	if _, err := loadTypeRegistrationDecisions(ctx, s.store, "x"); err == nil {
		t.Fatal("loadTypeRegistrationDecisions on closed store = nil, want error")
	}
	if _, err := insertActivationBlockIfNew(ctx, s.store, "x", "2026-12-15", "reason", fixedInstant); err == nil {
		t.Fatal("insertActivationBlockIfNew on closed store = nil, want error")
	}
}

func TestR7cActionWrapperErrors(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()

	if _, err := s.svc.executeTypeRegistrationAction(ctx, auth.Principal{}, "req-wrapper-plain",
		func(context.Context, pgx.Tx) (TypeRegistration, error) {
			return TypeRegistration{}, errors.New("plain failure")
		}); err == nil {
		t.Fatal("executeTypeRegistrationAction with plain error = nil, want error")
	}

	installR7bTriggerFailure(t, s, "fail_r7c_wrapper_refusal", "audit_record", "refusal")
	if _, err := s.svc.executeTypeRegistrationAction(ctx, auth.Principal{}, "req-wrapper-refusal",
		func(context.Context, pgx.Tx) (TypeRegistration, error) {
			return TypeRegistration{}, refuse("target", "A", domain.ErrConflict)
		}); err == nil {
		t.Fatal("executeTypeRegistrationAction with failing refusal audit = nil, want error")
	}

	execR7bSQL(t, s, `ALTER TABLE history_record RENAME TO history_record_moved`)
	if _, err := s.svc.executeTypeRegistrationAction(ctx, auth.Principal{}, "req-wrapper-hydrate",
		func(context.Context, pgx.Tx) (TypeRegistration, error) {
			return TypeRegistration{Reference: "missing"}, nil
		}); err == nil {
		t.Fatal("executeTypeRegistrationAction with failing hydrate = nil, want error")
	}
}

func TestR7cHandlerEarlyReturnsAndDateError(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000092", "Vera", "Victor", "500000.00", []any{})
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet,
		laterTaxTypesPath(app.Taxpayer.TIN)+"?date=not-a-day", "", ""), http.StatusUnprocessableEntity)

	ctx := t.Context()
	approveRec := httptest.NewRecorder()
	approveReq := httptest.NewRequestWithContext(ctx, http.MethodPost,
		typeActionPath("t", "r", "approve"), nil)
	handler{svc: s.svc}.handleTypeApprove(approveRec, approveReq)
	assertStatus(t, approveRec, http.StatusUnauthorized)

	rejectRec := httptest.NewRecorder()
	rejectReq := httptest.NewRequestWithContext(ctx, http.MethodPost,
		typeActionPath("t", "r", "reject"), nil)
	handler{svc: s.svc}.handleTypeReject(rejectRec, rejectReq)
	assertStatus(t, rejectRec, http.StatusUnauthorized)

	withdrawRec := httptest.NewRecorder()
	withdrawReq := httptest.NewRequestWithContext(ctx, http.MethodPost,
		typeActionPath("t", "r", "withdraw"), nil)
	handler{svc: s.svc}.handleTypeWithdraw(withdrawRec, withdrawReq)
	assertStatus(t, withdrawRec, http.StatusUnauthorized)

	membershipRec := httptest.NewRecorder()
	membershipReq := httptest.NewRequestWithContext(ctx, http.MethodGet,
		"/api/v1/taxpayers/000000001/membership?date=2026-12-15", nil)
	handler{svc: s.svc}.handleMembership(membershipRec, membershipReq)
	assertStatus(t, membershipRec, http.StatusUnauthorized)
}

func TestR7cActionContextLoadErrors(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()
	app := approveBusiness(t, s, "000000093", "Walt", "Whiskey", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	ref := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "vat"}).Registrations[0].Reference
	approve := approveBody(t, 1)
	reason := actionBody(t, 1, "because")

	execR7bSQL(t, s, `ALTER TABLE type_registration RENAME TO type_registration_moved`)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(tin, ref, "approve"), approve, ""), http.StatusInternalServerError)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		"/api/v1/type-registrations/"+ref+"/approve", approve, ""), http.StatusInternalServerError)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(tin, ref, "reject"), reason, ""), http.StatusInternalServerError)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost,
		typeActionPath(tin, ref, "withdraw"), reason, ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `ALTER TABLE type_registration_moved RENAME TO type_registration`)

	execR7bSQL(t, s, `ALTER TABLE party RENAME TO party_moved`)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(tin, ref, "approve"), approve, ""), http.StatusInternalServerError)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		"/api/v1/type-registrations/"+ref+"/approve", approve, ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `ALTER TABLE party_moved RENAME TO party`)

	execR7bSQL(t, s, `ALTER TABLE taxpayer RENAME TO taxpayer_moved`)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		"/api/v1/type-registrations/"+ref+"/approve", approve, ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `ALTER TABLE taxpayer_moved RENAME TO taxpayer`)

	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(tin, "typereg-missing", "approve"), approve, ""), http.StatusNotFound)

	execR7bSQL(t, s, `ALTER TABLE type_registration_contributor RENAME TO type_registration_contributor_moved`)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(tin, ref, "approve"), approve, ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `ALTER TABLE type_registration_contributor_moved RENAME TO type_registration_contributor`)

	for _, call := range []func() error{
		func() error {
			_, err := s.svc.ApproveTypeRegistration(ctx, auth.Principal{}, "req-empty-approve", tin, ref, ApproveRequest{})
			return err
		},
		func() error {
			_, err := s.svc.RejectTypeRegistration(ctx, auth.Principal{}, "req-empty-reject", tin, ref, ReasonRequest{})
			return err
		},
		func() error {
			_, err := s.svc.WithdrawTypeRegistration(ctx, auth.Principal{}, "req-empty-withdraw", tin, ref, ReasonRequest{})
			return err
		},
		func() error {
			_, err := s.svc.ActivateTypeRegistration(ctx, auth.Principal{}, "req-empty-activate", tin, ref, ApproveRequest{})
			return err
		},
	} {
		if err := call(); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("empty actor type action error = %v, want forbidden", err)
		}
	}

	if _, err := parseTypeActionRequest(nil, nil, true, TypeRegistration{Revision: 1}); err == nil {
		t.Fatal("parseTypeActionRequest with required missing reason = nil, want error")
	}
}

func TestR7cApproveActionErrorBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000094", "Xena", "Xray", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	future := fixedInstant.AddDate(0, 0, 15).Format("2006-01-02")
	batch := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "vat", "requested_start": future},
		map[string]any{"type": "paye", "requested_start": today})
	vatRef := batch.Registrations[0].Reference
	payeRef := batch.Registrations[1].Reference
	approve := approveBody(t, 1)

	execR7bSQL(t, s, `CREATE FUNCTION fail_r7c_approve_update() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		RAISE EXCEPTION 'forced approve update failure';
	END; $$`)
	execR7bSQL(t, s, `CREATE TRIGGER fail_r7c_approve_update BEFORE UPDATE ON type_registration
	FOR EACH ROW EXECUTE FUNCTION fail_r7c_approve_update()`)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(tin, vatRef, "approve"), approve, ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `DROP TRIGGER fail_r7c_approve_update ON type_registration`)

	installR7bTriggerFailure(t, s, "fail_r7c_approve_history", "history_record", ActionTypeRegistrationApproved)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(tin, vatRef, "approve"), approve, ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `DROP TRIGGER fail_r7c_approve_history ON history_record`)

	installR7bTriggerFailure(t, s, "fail_r7c_approve_decision", "type_registration_decision", DecisionApproved)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(tin, vatRef, "approve"), approve, ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `DROP TRIGGER fail_r7c_approve_decision ON type_registration_decision`)

	execR7bSQL(t, s, `ALTER TABLE party_profile_version RENAME TO party_profile_version_moved`)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(tin, vatRef, "approve"), approve, ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `ALTER TABLE party_profile_version_moved RENAME TO party_profile_version`)

	execR7bSQL(t, s, `CREATE FUNCTION fail_r7c_active_update() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		IF NEW.state = 'active' THEN
			RAISE EXCEPTION 'forced active update failure';
		END IF;
		RETURN NEW;
	END; $$`)
	execR7bSQL(t, s, `CREATE TRIGGER fail_r7c_active_update BEFORE UPDATE ON type_registration
	FOR EACH ROW EXECUTE FUNCTION fail_r7c_active_update()`)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(tin, payeRef, "approve"), approve, ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `DROP TRIGGER fail_r7c_active_update ON type_registration`)
}

func TestR7cRejectActionErrorBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000095", "Yara", "Yankee", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	future := fixedInstant.AddDate(0, 0, 12).Format("2006-01-02")
	ref := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "vat", "requested_start": future}).Registrations[0].Reference
	reason := actionBody(t, 1, "missing evidence")

	execR7bSQL(t, s, `CREATE FUNCTION fail_r7c_reject_update() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		RAISE EXCEPTION 'forced reject update failure';
	END; $$`)
	execR7bSQL(t, s, `CREATE TRIGGER fail_r7c_reject_update BEFORE UPDATE ON type_registration
	FOR EACH ROW EXECUTE FUNCTION fail_r7c_reject_update()`)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(tin, ref, "reject"), reason, ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `DROP TRIGGER fail_r7c_reject_update ON type_registration`)

	installR7bTriggerFailure(t, s, "fail_r7c_reject_history", "history_record", ActionTypeRegistrationRejected)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(tin, ref, "reject"), reason, ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `DROP TRIGGER fail_r7c_reject_history ON history_record`)

	installR7bTriggerFailure(t, s, "fail_r7c_reject_decision", "type_registration_decision", DecisionRejected)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(tin, ref, "reject"), reason, ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `DROP TRIGGER fail_r7c_reject_decision ON type_registration_decision`)
}

func TestR7cWithdrawActionErrorBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000096", "Zane", "Zulu", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	future := fixedInstant.AddDate(0, 0, 12).Format("2006-01-02")
	ref := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "vat", "requested_start": future}).Registrations[0].Reference
	reason := actionBody(t, 1, "changed mind")

	execR7bSQL(t, s, `CREATE FUNCTION fail_r7c_withdraw_update() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		RAISE EXCEPTION 'forced withdraw update failure';
	END; $$`)
	execR7bSQL(t, s, `CREATE TRIGGER fail_r7c_withdraw_update BEFORE UPDATE ON type_registration
	FOR EACH ROW EXECUTE FUNCTION fail_r7c_withdraw_update()`)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost,
		typeActionPath(tin, ref, "withdraw"), reason, ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `DROP TRIGGER fail_r7c_withdraw_update ON type_registration`)

	installR7bTriggerFailure(t, s, "fail_r7c_withdraw_history", "history_record", ActionTypeRegistrationWithdrawn)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost,
		typeActionPath(tin, ref, "withdraw"), reason, ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `DROP TRIGGER fail_r7c_withdraw_history ON history_record`)

	installR7bTriggerFailure(t, s, "fail_r7c_withdraw_decision", "type_registration_decision", DecisionWithdrawn)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost,
		typeActionPath(tin, ref, "withdraw"), reason, ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `DROP TRIGGER fail_r7c_withdraw_decision ON type_registration_decision`)
}

func TestR7cActivateActionBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000097", "Amy", "Alpha", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	future := fixedInstant.AddDate(0, 0, 12).Format("2006-01-02")
	batch := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "vat", "requested_start": future},
		map[string]any{"type": "paye", "requested_start": future})
	vatRef := batch.Registrations[0].Reference
	payeRef := batch.Registrations[1].Reference

	assertStatus(t, s.request(t, tokenOwner, http.MethodPost,
		typeActionPath(tin, vatRef, "activate"), "", ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(tin, vatRef, "activate"), actionBody(t, 0, ""), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(tin, vatRef, "activate"), actionBody(t, 99, ""), ""), http.StatusConflict)

	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(tin, vatRef, "approve"), approveBody(t, 1), ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(tin, vatRef, "activate"), "", ""), http.StatusConflict)

	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(tin, payeRef, "approve"), approveBody(t, 1), ""), http.StatusOK)
	execR7bSQL(t, s, `UPDATE type_registration SET effective_start = $2::date WHERE reference = $1`, payeRef, today)
	execR7bSQL(t, s, `CREATE FUNCTION fail_r7c_activate_update() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		IF NEW.state = 'active' THEN
			RAISE EXCEPTION 'forced activate update failure';
		END IF;
		RETURN NEW;
	END; $$`)
	execR7bSQL(t, s, `CREATE TRIGGER fail_r7c_activate_update BEFORE UPDATE ON type_registration
	FOR EACH ROW EXECUTE FUNCTION fail_r7c_activate_update()`)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(tin, payeRef, "activate"), "", ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `DROP TRIGGER fail_r7c_activate_update ON type_registration`)

	execR7bSQL(t, s, `UPDATE party_profile_version
		SET profile = jsonb_set(profile, '{employee_count}', '0'::jsonb)
		WHERE party = $1 AND revision = 1`, app.Party)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(tin, payeRef, "activate"), "", ""), http.StatusConflict)
}

func TestR7cEligibilityAndOperatorBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()
	app := approveBusiness(t, s, "000000098", "Bella", "Bravo", "500000.00", []any{})
	today := fixedInstant.Format("2006-01-02")
	reg := createLaterTypeBatch(t, s, tokenOwner, app.Taxpayer.TIN,
		map[string]any{"type": "vat", "requested_start": today}).Registrations[0]
	withTx := func(fn func(context.Context, pgx.Tx) error) error {
		return s.store.WithTx(ctx, fn)
	}

	if err := withTx(func(ctx context.Context, tx pgx.Tx) error {
		issues, err := s.svc.typeEligibilityIssues(ctx, tx, reg, today)
		if err != nil || len(issues) != 0 {
			t.Errorf("eligible type issues = %+v, %v", issues, err)
		}
		if _, err := s.svc.typeEligibilityIssues(ctx, tx,
			TypeRegistration{Taxpayer: "missing-taxpayer", Type: "vat", RequestedStart: today}, today); !errors.Is(err, domain.ErrConflict) {
			t.Errorf("missing taxpayer eligibility error = %v, want conflict", err)
		}
		if err := s.svc.recordTypeDecision(ctx, tx, TypeRegistration{
			Reference: reg.Reference, Revision: 1, Type: "vat", PackVersion: "",
		}, "A", DecisionApproved, "actor", "reason", fixedInstant); err != nil {
			t.Errorf("recordTypeDecision fallback version = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("eligibility setup tx: %v", err)
	}

	execR7bSQL(t, s, `ALTER TABLE taxpayer DROP CONSTRAINT taxpayer_status_check`)
	execR7bSQL(t, s, `UPDATE taxpayer SET status = 'dormant' WHERE reference = $1`, app.TaxpayerRef)
	if err := withTx(func(ctx context.Context, tx pgx.Tx) error {
		issues, err := s.svc.typeEligibilityIssues(ctx, tx, reg, today)
		if err != nil || len(issues) == 0 || issues[0].Reason != "inactive" {
			t.Errorf("inactive taxpayer eligibility = %+v, %v", issues, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("inactive eligibility tx: %v", err)
	}
	execR7bSQL(t, s, `UPDATE taxpayer SET status = 'active' WHERE reference = $1`, app.TaxpayerRef)

	execR7bSQL(t, s, `ALTER TABLE party RENAME TO party_moved`)
	if err := withTx(func(ctx context.Context, tx pgx.Tx) error {
		_, err := s.svc.typeEligibilityIssues(ctx, tx, reg, today)
		return err
	}); err == nil {
		t.Error("typeEligibilityIssues with missing party table = nil, want error")
	}
	execR7bSQL(t, s, `ALTER TABLE party_moved RENAME TO party`)

	execR7bSQL(t, s, `ALTER TABLE party_profile_version RENAME TO party_profile_version_moved`)
	if err := withTx(func(ctx context.Context, tx pgx.Tx) error {
		_, err := s.svc.typeEligibilityIssues(ctx, tx, reg, today)
		return err
	}); err == nil {
		t.Error("typeEligibilityIssues with missing profile table = nil, want error")
	}
	execR7bSQL(t, s, `ALTER TABLE party_profile_version_moved RENAME TO party_profile_version`)

	execR7bSQL(t, s, `DELETE FROM party_profile_version WHERE party = $1`, app.Party)
	if err := withTx(func(ctx context.Context, tx pgx.Tx) error {
		if _, err := s.svc.typeEligibilityIssues(ctx, tx, reg, today); !errors.Is(err, domain.ErrConflict) {
			t.Errorf("typeEligibilityIssues without profile = %v, want conflict", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("deleted profile eligibility tx: %v", err)
	}

	if err := withTx(func(ctx context.Context, tx pgx.Tx) error {
		if err := s.svc.authorizeTypeOperator(ctx, tx, auth.Principal{}, partyRecord{}, reg.Reference); !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("empty operator authorization = %v, want forbidden", err)
		}
		badOffice := auth.Principal{
			ID: domain.PrincipalID("principal-service"), Roles: []auth.Role{auth.RoleService},
			Office: auth.Office("Z"), Offices: []auth.Office{"A"},
		}
		if err := s.svc.authorizeTypeOperator(ctx, tx, badOffice, partyRecord{}, reg.Reference); !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("out-of-scope operator authorization = %v, want forbidden", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("operator authorization tx: %v", err)
	}

	if got := activationBlockReason([]party.FieldIssue{{Pointer: "/taxpayer"}}); got != "activation_blocked" {
		t.Fatalf("activationBlockReason with no reason = %q, want activation_blocked", got)
	}
}

func TestR7cMembershipErrorBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()
	app := approveBusiness(t, s, "000000099", "Cara", "Charlie", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	batch := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "vat", "requested_start": today})
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(tin, batch.Registrations[0].Reference, "approve"), approveBody(t, 1), ""), http.StatusOK)
	owner := auth.Principal{ID: domain.PrincipalID("principal-owner"), Roles: []auth.Role{auth.RoleApplicant}}

	members, err := s.svc.MembershipAsOf(ctx, owner, "req-membership-default", tin, "")
	if err != nil || len(members) != 1 {
		t.Fatalf("MembershipAsOf default day = %+v, %v", members, err)
	}

	execR7bSQL(t, s, `ALTER TABLE party RENAME TO party_moved`)
	if _, err := s.svc.MembershipAsOf(ctx, owner, "req-membership-party-error", tin, today); err == nil {
		t.Fatal("MembershipAsOf with missing party table = nil, want error")
	}
	execR7bSQL(t, s, `ALTER TABLE party_moved RENAME TO party`)

	execR7bSQL(t, s, `ALTER TABLE type_registration RENAME TO type_registration_moved`)
	if _, err := s.svc.MembershipAsOf(ctx, owner, "req-membership-load-error", tin, today); err == nil {
		t.Fatal("MembershipAsOf with missing type registration table = nil, want error")
	}
	execR7bSQL(t, s, `ALTER TABLE type_registration_moved RENAME TO type_registration`)

	execR7bSQL(t, s, `ALTER TABLE type_registration_contributor RENAME TO type_registration_contributor_moved`)
	if _, err := s.svc.MembershipAsOf(ctx, owner, "req-membership-hydrate-error", tin, today); err == nil {
		t.Fatal("MembershipAsOf with missing contributor table = nil, want error")
	}
	execR7bSQL(t, s, `ALTER TABLE type_registration_contributor_moved RENAME TO type_registration_contributor`)

	installR7bTriggerFailure(t, s, "fail_r7c_membership_read", "audit_record", "protected_read")
	if _, err := s.svc.MembershipAsOf(ctx, owner, "req-membership-read-error", tin, today); err == nil {
		t.Fatal("MembershipAsOf with failing protected read audit = nil, want error")
	}
	execR7bSQL(t, s, `DROP TRIGGER fail_r7c_membership_read ON audit_record`)

	installR7bTriggerFailure(t, s, "fail_r7c_membership_refusal", "audit_record", "refusal")
	if _, err := s.svc.MembershipAsOf(ctx, owner, "req-membership-refusal-error", "123", today); err == nil {
		t.Fatal("MembershipAsOf with failing refusal audit = nil, want error")
	}
}

func TestR7cDueWorkBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()
	app := approveBusiness(t, s, "000000100", "Dora", "Delta", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	servicePrincipal := auth.Principal{
		ID: domain.PrincipalID("principal-service"), Roles: []auth.Role{auth.RoleService},
		Office: auth.Office("A"), Offices: []auth.Office{"A"},
	}
	future := fixedInstant.AddDate(0, 0, 10).Format("2006-01-02")
	batch := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "paye", "requested_start": future})
	ref := batch.Registrations[0].Reference
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(tin, ref, "approve"), approveBody(t, 1), ""), http.StatusOK)
	execR7bSQL(t, s, `UPDATE type_registration SET effective_start = $2::date WHERE reference = $1`, ref, today)
	dueBody := mustJSON(t, map[string]any{"date": today})

	execR7bSQL(t, s, `ALTER TABLE type_registration RENAME TO type_registration_moved`)
	assertStatus(t, s.request(t, tokenService, http.MethodPost, "/api/v1/due-work", dueBody, ""),
		http.StatusInternalServerError)
	execR7bSQL(t, s, `ALTER TABLE type_registration_moved RENAME TO type_registration`)

	execR7bSQL(t, s, `ALTER TABLE taxpayer RENAME TO taxpayer_moved`)
	assertStatus(t, s.request(t, tokenService, http.MethodPost, "/api/v1/due-work", dueBody, ""),
		http.StatusInternalServerError)
	execR7bSQL(t, s, `ALTER TABLE taxpayer_moved RENAME TO taxpayer`)

	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, "/api/v1/due-work",
		mustJSON(t, map[string]any{"date": "2026-12-01"}), ""), http.StatusOK)

	installR7bTriggerFailure(t, s, "fail_r7c_due_refusal", "audit_record", "refusal")
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, "/api/v1/due-work", dueBody, ""),
		http.StatusInternalServerError)
	execR7bSQL(t, s, `DROP TRIGGER fail_r7c_due_refusal ON audit_record`)

	if err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, found, err := s.svc.partyForTypeRegistration(ctx, tx, TypeRegistration{Taxpayer: "missing"}); err != nil || found {
			t.Errorf("partyForTypeRegistration missing taxpayer = %v, %v", found, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("partyFor missing taxpayer tx: %v", err)
	}
	execR7bSQL(t, s, `ALTER TABLE party RENAME TO party_moved`)
	if err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := s.svc.partyForTypeRegistration(ctx, tx, TypeRegistration{Taxpayer: app.TaxpayerRef})
		return err
	}); err == nil {
		t.Error("partyForTypeRegistration with missing party table = nil, want error")
	}
	execR7bSQL(t, s, `ALTER TABLE party_moved RENAME TO party`)

	execR7bSQL(t, s, `CREATE FUNCTION fail_r7c_due_active() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		IF NEW.state = 'active' THEN
			RAISE EXCEPTION 'forced due active update failure';
		END IF;
		RETURN NEW;
	END; $$`)
	execR7bSQL(t, s, `CREATE TRIGGER fail_r7c_due_active BEFORE UPDATE ON type_registration
	FOR EACH ROW EXECUTE FUNCTION fail_r7c_due_active()`)
	assertStatus(t, s.request(t, tokenService, http.MethodPost, "/api/v1/due-work", dueBody, ""),
		http.StatusInternalServerError)
	execR7bSQL(t, s, `DROP TRIGGER fail_r7c_due_active ON type_registration`)

	installR7bTriggerFailure(t, s, "fail_r7c_due_history", "history_record", ActionTypeRegistrationActivated)
	assertStatus(t, s.request(t, tokenService, http.MethodPost, "/api/v1/due-work", dueBody, ""),
		http.StatusInternalServerError)
	execR7bSQL(t, s, `DROP TRIGGER fail_r7c_due_history ON history_record`)

	execR7bSQL(t, s, `ALTER TABLE type_registration_contributor RENAME TO type_registration_contributor_moved`)
	assertStatus(t, s.request(t, tokenService, http.MethodPost, "/api/v1/due-work", dueBody, ""),
		http.StatusInternalServerError)
	execR7bSQL(t, s, `ALTER TABLE type_registration_contributor_moved RENAME TO type_registration_contributor`)

	execR7bSQL(t, s, `UPDATE party_profile_version
		SET profile = jsonb_set(profile, '{employee_count}', '0'::jsonb)
		WHERE party = $1 AND revision = 1`, app.Party)
	execR7bSQL(t, s, `CREATE FUNCTION fail_r7c_block_insert() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		RAISE EXCEPTION 'forced activation block insert failure';
	END; $$`)
	execR7bSQL(t, s, `CREATE TRIGGER fail_r7c_block_insert BEFORE INSERT ON type_registration_activation_block
	FOR EACH ROW EXECUTE FUNCTION fail_r7c_block_insert()`)
	assertStatus(t, s.request(t, tokenService, http.MethodPost, "/api/v1/due-work", dueBody, ""),
		http.StatusInternalServerError)
	execR7bSQL(t, s, `DROP TRIGGER fail_r7c_block_insert ON type_registration_activation_block`)

	installR7bTriggerFailure(t, s, "fail_r7c_block_history", "history_record", ActionTypeRegistrationActivationBlocked)
	assertStatus(t, s.request(t, tokenService, http.MethodPost, "/api/v1/due-work", dueBody, ""),
		http.StatusInternalServerError)
	execR7bSQL(t, s, `DROP TRIGGER fail_r7c_block_history ON history_record`)

	installR7bTriggerFailure(t, s, "fail_r7c_block_decision", "type_registration_decision", DecisionBlocked)
	assertStatus(t, s.request(t, tokenService, http.MethodPost, "/api/v1/due-work", dueBody, ""),
		http.StatusInternalServerError)
	execR7bSQL(t, s, `DROP TRIGGER fail_r7c_block_decision ON type_registration_decision`)

	execR7bSQL(t, s, `UPDATE party_profile_version
		SET profile = jsonb_set(profile, '{employee_count}', '3'::jsonb)
		WHERE party = $1 AND revision = 1`, app.Party)
	if err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		reg, _, err := loadTypeRegistrationByReference(ctx, tx, ref, false)
		if err != nil {
			return err
		}
		missing := reg
		missing.Taxpayer = "missing-taxpayer"
		activated, err := s.svc.activateTypeRegistrationTx(ctx, tx, &missing, servicePrincipal.ID,
			app.Office, channelStaff, today, fixedInstant, "req-direct-missing")
		if err != nil || activated {
			t.Errorf("activateTypeRegistrationTx missing taxpayer = %v, %v", activated, err)
		}
		stale := reg
		stale.Revision = 999
		if _, err := s.svc.activateTypeRegistrationTx(ctx, tx, &stale, servicePrincipal.ID,
			app.Office, channelStaff, today, fixedInstant, "req-direct-stale"); !errors.Is(err, ErrStateConflict) {
			t.Errorf("activateTypeRegistrationTx stale revision = %v, want state conflict", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("direct activation tx: %v", err)
	}
}
