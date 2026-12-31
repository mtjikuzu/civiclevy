package payments

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestValidatePlanRequestRequiresTermsAndSimulation(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	input, err := validatePlanRequest(pack, PlanRequest{
		Track: countrypack.PlanTrackStandard, Instalments: 10,
		Method: PlanMethodAnnuity, DownPayment: "0.00", AcceptedTerms: true,
	})
	if err != nil || input.Instalments != 10 || input.Method != PlanMethodAnnuity {
		t.Fatalf("valid request = %+v, %v", input, err)
	}
	_, err = validatePlanRequest(pack, PlanRequest{
		Track: countrypack.PlanTrackStandard, Instalments: 10,
		Method: PlanMethodAnnuity, DownPayment: "0.00",
	})
	if got, ok := planValidationIssue(err); !ok || got != (apiIssue{
		Pointer: planAcceptedTermsPointer, Reason: planReasonTermsRequired,
	}) {
		t.Fatalf("terms refusal = %v", err)
	}
	_, err = validatePlanRequest(pack, PlanRequest{
		Track: countrypack.PlanTrackStandard, Instalments: 13,
		Method: PlanMethodAnnuity, DownPayment: "0.00",
	})
	var validation *planValidationError
	if !errors.As(err, &validation) || len(validation.Issues) != 2 {
		t.Fatalf("combined issues = %#v", validation)
	}
}

func TestValidatePlanRequestOfficerEvidenceRules(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	evidence := strings.Repeat("a", 64)
	cases := []struct {
		name       string
		officer    bool
		req        PlanRequest
		wantIssue  *apiIssue
		wantChosen string
	}{
		{"self service without evidence", false, PlanRequest{
			Track: countrypack.PlanTrackStandard, Instalments: 10,
			Method: PlanMethodAnnuity, DownPayment: "0.00", AcceptedTerms: true,
		}, nil, ""},
		{"self service with evidence", false, PlanRequest{
			Track: countrypack.PlanTrackStandard, Instalments: 10,
			Method: PlanMethodAnnuity, DownPayment: "0.00", AcceptedTerms: true,
			AcceptanceEvidenceSHA256: "  " + strings.ToUpper(evidence) + "  ",
		}, nil, evidence},
		{"self service refuses malformed evidence", false, PlanRequest{
			Track: countrypack.PlanTrackStandard, Instalments: 10,
			Method: PlanMethodAnnuity, DownPayment: "0.00", AcceptedTerms: true,
			AcceptanceEvidenceSHA256: "short",
		}, &apiIssue{Pointer: planAcceptanceEvidencePointer, Reason: planReasonEvidenceRequired}, ""},
		{"officer requires evidence", true, PlanRequest{
			Track: countrypack.PlanTrackStandard, Instalments: 10,
			Method: PlanMethodAnnuity, DownPayment: "0.00",
		}, &apiIssue{Pointer: planAcceptanceEvidencePointer, Reason: planReasonEvidenceRequired}, ""},
		{"officer refuses malformed evidence", true, PlanRequest{
			Track: countrypack.PlanTrackStandard, Instalments: 10,
			Method: PlanMethodAnnuity, DownPayment: "0.00", AcceptanceEvidenceSHA256: "bad",
		}, &apiIssue{Pointer: planAcceptanceEvidencePointer, Reason: planReasonEvidenceRequired}, ""},
		{"officer evidence without terms flag", true, PlanRequest{
			Track: countrypack.PlanTrackStandard, Instalments: 10,
			Method: PlanMethodAnnuity, DownPayment: "0.00",
			AcceptanceEvidenceSHA256: strings.ToUpper(evidence),
		}, nil, evidence},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := validatePlanRequestFor(pack, tc.req, tc.officer)
			if tc.wantIssue != nil {
				issue, ok := planValidationIssue(err)
				if !ok || issue != *tc.wantIssue {
					t.Fatalf("issue = %v, %v; want %+v", issue, err, *tc.wantIssue)
				}
				return
			}
			if err != nil || got.acceptanceEvidenceSHA256 != tc.wantChosen ||
				got.input.Instalments != tc.req.Instalments {
				t.Fatalf("validated = %+v, %v; want evidence %q", got, err, tc.wantChosen)
			}
		})
	}
}

func TestPlanRequiresReviewForHardshipAndOfficerRequests(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		track    string
		evidence string
		want     bool
	}{
		{"standard self service", countrypack.PlanTrackStandard, "", false},
		{"standard with officer evidence", countrypack.PlanTrackStandard, strings.Repeat("a", 64), true},
		{"hardship self service", countrypack.PlanTrackHardship, "", true},
		{"hardship with officer evidence", countrypack.PlanTrackHardship, strings.Repeat("a", 64), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := planRequiresReview(tc.track, tc.evidence); got != tc.want {
				t.Fatalf("planRequiresReview(%q, %q) = %t, want %t",
					tc.track, tc.evidence, got, tc.want)
			}
		})
	}
}

func TestPlanSelfServiceBandBoundsArrearsAndTerm(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		arrears    int64
		term       int
		wantInside bool
	}{
		{"inside", 500000, 10, true},
		{"on limit", 1000000, 12, true},
		{"above arrears", 1000001, 10, false},
		{"above term", 500000, 13, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pack, _ := planTestPack(t)
			inside, err := planSelfServiceBand(pack, tc.arrears, tc.term)
			if err != nil || inside != tc.wantInside {
				t.Fatalf("band = %t, %v; want %t", inside, err, tc.wantInside)
			}
		})
	}
}

func TestPlanSelfServiceBandRejectsInvalidLimit(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	pack.Payments.Plans.SelfService.MaxArrears = "bad"
	if _, err := planSelfServiceBand(pack, 500000, 10); err == nil {
		t.Fatal("invalid pack limit accepted")
	}
}

func TestPlanAllocateCoverOrdersOldestDueFirstAndSharesDownPayment(t *testing.T) {
	t.Parallel()
	covered := []PlanCoveredLiability{
		{LiabilityReference: "LI-2", DueDate: "2026-03-01", Amount: "1200.00",
			OpenByComponent: map[string]string{"TAXLB": "1200.00"}},
		{LiabilityReference: "LI-3", DueDate: "2026-01-01", Amount: "500.00",
			OpenByComponent: map[string]string{"TAXLB": "500.00"}},
		{LiabilityReference: "LI-1", DueDate: "2026-02-01", Amount: "300.00",
			OpenByComponent: map[string]string{"TAXLB": "300.00"}},
	}
	got, err := planAllocateCover(covered, 60000, 2)
	if err != nil || len(got) != 3 {
		t.Fatalf("allocate = %+v, %v", got, err)
	}
	if got[0].liabilityReference != "LI-3" || got[0].downPaymentMinor != 50000 ||
		got[1].liabilityReference != "LI-1" || got[1].downPaymentMinor != 10000 ||
		got[2].liabilityReference != "LI-2" || got[2].downPaymentMinor != 0 {
		t.Fatalf("allocated order = %+v", got)
	}
	if got[0].openByComponent["TAXLB"] != "500.00" {
		t.Fatalf("components = %+v", got[0].openByComponent)
	}
}

func TestPlanAllocateCoverTieBreaksReferenceAndRefusesExcess(t *testing.T) {
	t.Parallel()
	covered := []PlanCoveredLiability{
		{LiabilityReference: "LI-B", DueDate: "2026-02-01", Amount: "100.00",
			OpenByComponent: map[string]string{"TAXLB": "100.00"}},
		{LiabilityReference: "LI-A", DueDate: "2026-02-01", Amount: "100.00",
			OpenByComponent: map[string]string{"TAXLB": "100.00"}},
	}
	got, err := planAllocateCover(covered, 15000, 2)
	if err != nil || got[0].liabilityReference != "LI-A" || got[0].downPaymentMinor != 10000 ||
		got[1].downPaymentMinor != 5000 {
		t.Fatalf("tie break = %+v, %v", got, err)
	}
	if _, err := planAllocateCover(covered, 20001, 2); err == nil {
		t.Fatal("down payment above arrears accepted")
	}
	bad := []PlanCoveredLiability{{LiabilityReference: "LI-BAD", DueDate: "2026-02-01",
		Amount: "bad", OpenByComponent: nil}}
	if _, err := planAllocateCover(bad, 0, 2); err == nil {
		t.Fatal("malformed cover amount accepted")
	}
}

func TestPlanTermsDigestTracksTerms(t *testing.T) {
	t.Parallel()
	terms := planTerms{Track: "standard", Instalments: 10, Method: PlanMethodAnnuity,
		Arrears: "5000.00", DownPayment: "0.00", NotYetDue: "0.00",
		CoveredLiabilities: []PlanCover{{LiabilityReference: "LI-1", DueDate: "2026-02-01",
			Amount: "5000.00", DownPayment: "0.00",
			OpenByComponent: map[string]string{"TAXLB": "5000.00"}}}}
	first, err := planTermsDigest(terms)
	if err != nil || len(first) != 64 {
		t.Fatalf("digest = %q, %v", first, err)
	}
	again, err := planTermsDigest(terms)
	if err != nil || again != first {
		t.Fatalf("repeated digest = %q, %v", again, err)
	}
	terms.DownPayment = "100.00"
	changed, err := planTermsDigest(terms)
	if err != nil || changed == first {
		t.Fatalf("changed digest = %q, %v", changed, err)
	}
}

func TestPlanStateTransitionsFollowAllowedMoves(t *testing.T) {
	t.Parallel()
	cases := []struct {
		state  string
		action string
		want   string
	}{
		{PlanStateDraft, planActionSubmitted, PlanStatePendingApproval},
		{PlanStateDraft, planActionWithdrawn, PlanStateWithdrawn},
		{PlanStatePendingApproval, planActionWithdrawn, PlanStateWithdrawn},
		{PlanStatePendingApproval, planActionApproved, PlanStateApproved},
		{PlanStatePendingApproval, planActionRejected, PlanStateRejected},
		{PlanStateApproved, planActionAwaitingDownPayment, PlanStateAwaitingDownPayment},
		{PlanStateApproved, planActionActivating, PlanStateActivating},
		{PlanStateApproved, planActionWithdrawn, ""},
		{PlanStateAwaitingDownPayment, planActionDownPaymentCleared, PlanStateActivating},
		{PlanStateAwaitingDownPayment, planActionLapsed, PlanStateLapsed},
		{PlanStateAwaitingDownPayment, planActionWithdrawn, ""},
		{PlanStateLapsed, planActionActivating, ""},
		{PlanStateActivating, planActionActivated, PlanStateActive},
		{PlanStateActivating, planActionFailed, PlanStateDraft},
		{PlanStateActivating, planActionWithdrawn, ""},
		{PlanStateActive, planActionCompleted, PlanStateCompleted},
		{PlanStateInGrace, planActionCompleted, PlanStateCompleted},
		{PlanStateCompleted, planActionCompleted, ""},
		{PlanStateDraft, planActionCompleted, ""},
		{PlanStateActive, planActionFailed, ""},
		{PlanStateActive, planActionInGrace, PlanStateInGrace},
		{PlanStateInGrace, planActionGraceCleared, PlanStateActive},
		{PlanStateInGrace, planActionActivated, ""},
		{PlanStateActivating, planActionInGrace, ""},
		{PlanStateDraft, planActionGraceCleared, ""},
		{PlanStateDraft, planActionActivated, ""},
		{PlanStateRejected, planActionApproved, ""},
		{PlanStateWithdrawn, planActionSubmitted, ""},
		{PlanStateDraft, planActionApproved, ""},
	}
	for _, tc := range cases {
		got, err := planStateTransition(tc.state, tc.action)
		if tc.want == "" {
			if planConflictReason(err) != domain.ReasonInvalidState || got != "" {
				t.Fatalf("%s -> %s = %q, %v; want invalid state", tc.state, tc.action, got, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Fatalf("%s -> %s = %q, %v; want %q", tc.state, tc.action, got, err, tc.want)
		}
	}
	if got, err := planStateTransition(PlanStateDraft, "unknown"); got != "" || err == nil {
		t.Fatalf("unknown action = %q, %v", got, err)
	}
}

func TestPlanDecisionIssueValidatesDecisionAndReason(t *testing.T) {
	t.Parallel()
	echo := "Echo"
	cases := []struct {
		name    string
		req     PlanDecisionRequest
		pointer string
		reason  string
	}{
		{"approve", PlanDecisionRequest{Decision: PlanDecisionApprove}, "", ""},
		{"reject with reason", PlanDecisionRequest{Decision: PlanDecisionReject, Reason: echo}, "", ""},
		{"reject missing reason", PlanDecisionRequest{Decision: PlanDecisionReject},
			planReasonPointer, planReasonRequired},
		{"unknown decision", PlanDecisionRequest{Decision: "maybe"},
			planDecisionPointer, planReasonField},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := planDecisionIssue(tc.req)
			if tc.pointer == "" {
				if err != nil {
					t.Fatalf("issue = %v", err)
				}
				return
			}
			if got, ok := planValidationIssue(err); !ok ||
				got != (apiIssue{Pointer: tc.pointer, Reason: tc.reason}) {
				t.Fatalf("issue = %v", err)
			}
		})
	}
}

func TestPlanPayloadsCarryVersionedContracts(t *testing.T) {
	t.Parallel()
	plan := Plan{Reference: "plan-1", AccountReference: "ACC-1",
		RegistrationReference: "REG-1", TaxpayerReference: "TP-1", TaxType: "vat",
		Currency: "example", Track: "standard", Instalments: 10, Method: PlanMethodAnnuity,
		Arrears: "5000.00", DownPayment: "0.00", TermsSHA256: strings.Repeat("a", 64),
		RejectionReason:    "Not eligible",
		CoveredLiabilities: []PlanCover{{LiabilityReference: "LI-1"}},
		Schedule:           []PlanInstalment{{Number: 1}}}
	approved := planApprovedPayload(plan)
	if approved.SchemaID != SchemaPlanApproved || approved.SchemaVersion != 1 ||
		approved.Reference != plan.Reference || len(approved.Schedule) != 1 ||
		len(approved.CoveredLiabilities) != 1 || approved.TermsSHA256 != plan.TermsSHA256 {
		t.Fatalf("approved payload = %+v", approved)
	}
	rejected := planRejectedPayload(plan)
	if rejected.SchemaID != SchemaPlanRejected || rejected.SchemaVersion != 1 ||
		rejected.Reason != "Not eligible" || rejected.TaxpayerReference != "TP-1" {
		t.Fatalf("rejected payload = %+v", rejected)
	}
	completed := planCompletedPayload(plan)
	if completed.SchemaID != SchemaPlanCompleted || completed.SchemaVersion != 1 ||
		completed.Reference != plan.Reference || completed.AccountReference != plan.AccountReference ||
		completed.RegistrationReference != plan.RegistrationReference ||
		completed.TaxpayerReference != plan.TaxpayerReference || completed.TaxType != plan.TaxType ||
		completed.Currency != plan.Currency {
		t.Fatalf("completed payload = %+v", completed)
	}
	plan.CoveredLiabilities = []PlanCover{{LiabilityReference: "LI-1", Amount: "5000.00",
		DownPayment: "1000.00"}}
	plan.Schedule = []PlanInstalment{{Number: 1, DueDate: "2027-01-01",
		Capital: "4000.00", Interest: "10.00"}}
	activated, err := planActivatedPayload(plan, 2)
	if err != nil || activated.Marker() == nil || activated.SchemaID != SchemaPlanActivated ||
		activated.SchemaVersion != 1 || activated.PlanReference != plan.Reference ||
		activated.AccountReference != plan.AccountReference ||
		len(activated.CoveredLiabilities) != 1 ||
		activated.CoveredLiabilities[0].Amount != "4000.00" ||
		len(activated.Instalments) != 1 || activated.Instalments[0].Capital != "4000.00" {
		t.Fatalf("activated payload = %+v, %v", activated, err)
	}
	plan.CoveredLiabilities[0].DownPayment = ""
	blankDown, err := planActivatedPayload(plan, 2)
	if err != nil || blankDown.CoveredLiabilities[0].Amount != "5000.00" {
		t.Fatalf("blank down payment payload = %+v, %v", blankDown, err)
	}
	plan.CoveredLiabilities[0].Amount = "bad"
	if _, err := planActivatedPayload(plan, 2); err == nil {
		t.Fatal("malformed cover amount accepted")
	}
	plan.CoveredLiabilities[0].Amount = "5000.00"
	plan.CoveredLiabilities[0].DownPayment = "6000.00"
	if _, err := planActivatedPayload(plan, 2); err == nil {
		t.Fatal("down payment above cover accepted")
	}
}

func TestPlanRevisionErrorsCarryPointerAndStatus(t *testing.T) {
	t.Parallel()
	validation := planRevisionValidation()
	if got, ok := planValidationIssue(validation); !ok || got != (apiIssue{
		Pointer: planRevisionPointer, Reason: planReasonField,
	}) {
		t.Fatalf("revision validation = %v", validation)
	}
	conflict := planRevisionConflict()
	if planConflictReason(conflict) != domain.ReasonRevisionConflict ||
		api.Status(conflict) != http.StatusConflict {
		t.Fatalf("revision conflict = %v", conflict)
	}
}

func TestPlanViewsConvertStoredRows(t *testing.T) {
	t.Parallel()
	evidence := strings.Repeat("b", 64)
	row := storedPlan{Reference: "plan-1", Currency: "example", FractionalDigits: 2,
		AcceptanceEvidenceSHA256: evidence}
	covers := []storedPlanCover{{PlanReference: "plan-1", Ordinal: 1,
		LiabilityReference: "LI-1", DueDate: "2026-12-01", AmountMinor: 120000,
		DownPaymentMinor: 10000, OpenByComponent: []byte(`{"TAXLB":"1200.00"}`)}}
	instalments := []storedPlanInstalment{{PlanReference: "plan-1", Number: 1,
		DueDate: "2027-01-01", CapitalMinor: 100000, InterestMinor: 10000}}
	view, err := planView(row, covers, instalments)
	if err != nil || len(view.CoveredLiabilities) != 1 || view.CoveredLiabilities[0].Amount != "1200.00" ||
		view.CoveredLiabilities[0].DownPayment != "100.00" ||
		view.Schedule[0].Capital != "1000.00" || view.Schedule[0].Interest != "100.00" ||
		view.AcceptanceEvidenceSHA256 != evidence {
		t.Fatalf("view = %+v, %v", view, err)
	}
	covers[0].OpenByComponent = []byte("{")
	if _, err := planCoversView(row, covers); err == nil {
		t.Fatal("malformed cover components accepted")
	}
	row.Currency = ""
	if _, err := planView(row, []storedPlanCover{}, nil); err == nil {
		t.Fatal("blank currency accepted")
	}
}

func TestPlanCoversViewUsesEmptyComponentsWhenNull(t *testing.T) {
	t.Parallel()
	row := storedPlan{Currency: "example", FractionalDigits: 2}
	covers := []storedPlanCover{{LiabilityReference: "LI-1", DueDate: "2026-12-01",
		AmountMinor: 100, DownPaymentMinor: 0, OpenByComponent: []byte(`null`)}}
	out, err := planCoversView(row, covers)
	if err != nil || len(out) != 1 || out[0].OpenByComponent == nil ||
		len(out[0].OpenByComponent) != 0 {
		t.Fatalf("null components = %+v, %v", out, err)
	}
}
