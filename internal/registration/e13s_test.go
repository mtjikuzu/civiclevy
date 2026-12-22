package registration

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/outbound"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func startPolicy(t *testing.T, s *testServer, code string) *countrypack.TaxType {
	t.Helper()
	for i, tax := range s.pack.Taxes.Types {
		if tax.Code == code {
			return &s.pack.Taxes.Types[i]
		}
	}
	t.Fatal(code)
	return nil
}

func TestE13sIncomeCommencementOrApprovalDeterminesFilingYear(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ rule, start, fiscal string }{
		{"commencement", "2026-06-15", "2025-07-01"},
		{"approval", "2026-12-15", "2026-07-01"},
	} {
		t.Run(tc.rule, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			tax := startPolicy(t, s, countrypack.TaxTypeIncome)
			tax.IncomeStart, tax.BackdateDays = tc.rule, 183
			profile := validOrganisation()
			profile["financial_year_end"] = "06-30"
			tin := e7bApproveOrganisation(t, s, profile).Taxpayer.TIN
			rec := s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(tin), requestTaxTypesBody(t, []any{map[string]any{"type": "income_tax", "requested_start": "2026-06-15"}}), "")
			assertStatus(t, rec, 200)
			ref := decodeTypeBatch(t, rec).Registrations[0].Reference
			approved := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, ref, "approve"), approveBody(t, 1), "")
			assertStatus(t, approved, 200)
			if reg := decodeTypeRegistration(t, approved); reg.State != TypeRegistrationStateActive || reg.EffectiveStart != tc.start {
				t.Fatal(reg)
			}
			event := e6aLoadEvent(t, s, outbox.ActionFilingRegistrationStart)
			consumer := NewFilingRegistrationConsumer(s.store, clock.NewFixedClock(fixedInstant))
			if err := consumer.Receive(t.Context(), outbound.DestinationFiling, event); err != nil {
				t.Fatal(err)
			}
			got, err := consumer.Instructions(t.Context())
			if err != nil || len(got) != 1 || got[0].EffectiveDate != tc.start || got[0].FiscalYearStart != tc.fiscal {
				t.Fatal(got, err)
			}
		})
	}
}

func TestE13sLaterIncomeDefaultAndExplicitAlignment(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	useMutableClock(t, s).Set(time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC))
	startPolicy(t, s, countrypack.TaxTypeIncome).StartAlignment = "first_of_month"
	tin := e7bApproveOrganisation(t, s, validOrganisation()).Taxpayer.TIN
	choice := map[string]any{"type": "income_tax", "requested_start": "2026-06-18"}
	request := func() string { return requestTaxTypesBody(t, []any{choice}) }
	rec := s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(tin), request(), "")
	assertStatus(t, rec, 422)
	if !strings.Contains(rec.Body.String(), `"reason":"start_not_aligned"`) {
		t.Fatal(rec.Body)
	}
	delete(choice, "requested_start")
	rec = s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(tin), request(), "")
	assertStatus(t, rec, 200)
	if got := decodeTypeBatch(t, rec).Registrations[0].RequestedStart; got != "2026-07-01" {
		t.Fatal(got)
	}
}

func TestE13sVATOwnHorizonAndPayrollSharedHorizon(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	horizon := 30
	startPolicy(t, s, countrypack.TaxTypeVAT).StartHorizonDays = &horizon
	tin := approveBusiness(t, s, "000000983", "Jo", "Hill", "500000.00", []any{}).Taxpayer.TIN
	for _, tc := range []struct {
		code   string
		status int
	}{{"vat", 422}, {"paye", 200}} {
		choice := map[string]any{"type": tc.code, "requested_start": fixedInstant.AddDate(0, 0, 45).Format(time.DateOnly)}
		rec := s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(tin), requestTaxTypesBody(t, []any{choice}), "")
		assertStatus(t, rec, tc.status)
		if tc.status == 422 && !strings.Contains(rec.Body.String(), `"reason":"beyond_start_horizon"`) {
			t.Fatal(rec.Body)
		}
	}
}

func TestE13sOneDayBeyondCeilingRequiresVerifiedAuthority(t *testing.T) {
	t.Parallel()
	for _, token := range []string{tokenSupervisor, commissionerToken} {
		t.Run(token, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			tax := startPolicy(t, s, countrypack.TaxTypeIncome)
			tax.IncomeStart, tax.BackdateDays = countrypack.IncomeCommencement, 30
			d := createDraft(t, s, tokenOwner, "organisation", "full", validOrganisation())
			const proof = "ORDER12345"
			uploadProof(t, s, tokenOwner, d.Reference, 1, proof, samplePDF)
			assertStatus(t, submitDraft(t, s, tokenOwner, d.Reference, 1, ""), 200)
			rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(d.Reference), reviewApproveBody(t, 1), "")
			assertStatus(t, rec, 200)
			tin := decodeApp(t, rec).Taxpayer.TIN
			day := fixedInstant.AddDate(0, 0, -31).Format(time.DateOnly)
			body := map[string]any{"selections": []any{map[string]any{"type": "income_tax", "requested_start": day}}}
			for _, tc := range []struct {
				who, ref string
				status   int
			}{{tokenOwner, "", 422}, {tokenOwner, proof, 403}, {tokenMakerA, proof, 403}, {tokenSupervisorB, proof, 404}, {token, "MISSING01", 422}, {token, proof, 200}} {
				body["backdate_evidence"] = tc.ref
				rec = s.request(t, tc.who, http.MethodPost, laterTaxTypesPath(tin), mustJSON(t, body), "")
				assertStatus(t, rec, tc.status)
			}
			reg := decodeTypeBatch(t, rec).Registrations[0]
			got := scalarString(t, s.store, "SELECT approver || '/' || evidence FROM type_backdate_authority WHERE registration=$1", reg.Reference)
			if got != reg.Requester+"/"+proof || reg.Requester == "" {
				t.Fatal(got)
			}
			approved := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, reg.Reference, "approve"), approveBody(t, 1), "")
			assertStatus(t, approved, 200)
			if active := decodeTypeRegistration(t, approved); active.EffectiveStart != day {
				t.Fatal(active)
			}
		})
	}
}

func TestE13sCompulsoryIncomeRetainsStatutoryStart(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	startPolicy(t, s, countrypack.TaxTypeIncome).StartAlignment = "first_of_month"
	tin := e7bApproveOrganisation(t, s, validOrganisation()).Taxpayer.TIN
	const statutory = "2026-04-18"
	body := mustJSON(t, map[string]any{"selections": []any{map[string]any{"type": "income_tax"}}, "compulsory": e6aCompulsory(e6aEvidence, statutory)})
	rec := s.request(t, tokenMakerA, http.MethodPost, laterTaxTypesPath(tin), body, "")
	assertStatus(t, rec, 200)
	ref := decodeTypeBatch(t, rec).Registrations[0].Reference
	rec = s.request(t, tokenSupervisor, http.MethodPost, typeActionPath(tin, ref, "approve"), approveBody(t, 1), "")
	assertStatus(t, rec, 200)
	if got := decodeTypeRegistration(t, rec); got.EffectiveStart != statutory {
		t.Fatal(got)
	}
	event := e6aLoadEvent(t, s, outbox.ActionFilingRegistrationStart)
	if event.Data.EffectiveDate != statutory || event.Data.FiscalYearStart != "2026-01-01" || e6aOutboxCount(t, s, outbox.ActionFilingRegistrationStart) != 1 {
		t.Fatal(event)
	}
}

func TestE13sAuthorityCannotCoverFutureOrMultipleSelections(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	tin := e7bApproveOrganisation(t, s, validOrganisation()).Taxpayer.TIN
	for _, choices := range [][]map[string]string{
		{{"type": "income_tax", "requested_start": "2027-01-01"}},
		{{"type": "income_tax", "requested_start": "2026-11-01"}, {"type": "vat", "requested_start": "2026-10-01"}},
	} {
		body := mustJSON(t, map[string]any{"backdate_evidence": "ORDER12345", "selections": choices})
		rec := s.request(t, tokenSupervisor, http.MethodPost, laterTaxTypesPath(tin), body, "")
		assertStatus(t, rec, http.StatusForbidden)
	}
	if scalarInt(t, s.store, "SELECT count(*) FROM type_registration") != 0 {
		t.Fatal("refused override created a registration")
	}
}
