package countrypack

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/approval"
)

func TestF2gReferencePackDeclaresExtensionApprovalChain(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	review, err := pack.FilingApproval("extension")
	if err != nil {
		t.Fatalf("extension approval: %v", err)
	}
	review.Maker = "applicant"
	if len(review.Schedule.Chain) != 1 || review.Schedule.Chain[0].Role != "checker" ||
		review.Schedule.Chain[0].Minimum != 1 {
		t.Fatalf("extension chain = %+v, want one checker", review.Schedule.Chain)
	}
	got, err := review.Evaluate([]approval.Vote{{Signer: "checker", Role: "checker"}})
	if err != nil || !got.Complete {
		t.Fatalf("checker vote = %+v, %v, want complete", got, err)
	}
	if roles := pack.ApprovalRoles(); len(roles) == 0 {
		t.Fatal("approval roles are empty")
	}
	override, err := pack.FilingApproval("extension_override")
	if err != nil {
		t.Fatalf("extension override approval: %v", err)
	}
	if len(override.Schedule.Chain) != 2 ||
		override.Schedule.Chain[0].Role != "supervisor" ||
		override.Schedule.Chain[1].Role != "commissioner" {
		t.Fatalf("extension override chain = %+v, want supervisor then commissioner",
			override.Schedule.Chain)
	}
	if _, err := pack.FilingApproval("missing"); err == nil {
		t.Fatal("unknown filing approval kind accepted")
	}
	waiver, err := pack.FilingApproval("waiver")
	if err != nil {
		t.Fatalf("waiver approval: %v", err)
	}
	if len(waiver.Schedule.Chain) != 1 || waiver.Schedule.Chain[0].Role != "checker" ||
		waiver.Schedule.Chain[0].Minimum != 1 {
		t.Fatalf("waiver chain = %+v, want one checker", waiver.Schedule.Chain)
	}
}

func TestF7nReferencePackDeclaresIntakeCorrectionApprovalChain(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	correction, err := pack.FilingApproval("intake_correction")
	if err != nil {
		t.Fatalf("intake correction approval: %v", err)
	}
	if len(correction.Schedule.Chain) != 1 ||
		correction.Schedule.Chain[0].Role != "supervisor" ||
		correction.Schedule.Chain[0].Minimum != 1 {
		t.Fatalf("intake correction chain = %+v, want one supervisor",
			correction.Schedule.Chain)
	}
}

func TestF5kReferencePackDeclaresGroupExtensionApprovalChain(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	review, err := pack.FilingApproval("group_extension")
	if err != nil {
		t.Fatalf("group extension approval: %v", err)
	}
	review.Maker = "maker"
	if len(review.Schedule.Chain) != 1 || review.Schedule.Chain[0].Role != "supervisor" ||
		review.Schedule.Chain[0].Minimum != 1 {
		t.Fatalf("group extension chain = %+v, want one supervisor", review.Schedule.Chain)
	}
	got, err := review.Evaluate([]approval.Vote{{Signer: "supervisor", Role: "supervisor"}})
	if err != nil || !got.Complete {
		t.Fatalf("supervisor vote = %+v, %v, want complete", got, err)
	}
}

func TestF2gInvalidFilingApprovalRefusesLoad(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{name: "unknown role", mutate: func(m map[string]any) {
			chain := []any{map[string]any{"role": "unknown", "minimum": 1}}
			set(obj(obj(obj(m, "filing"), "approvals"), "extension"), "chain", chain)
		}},
		{name: "missing quorum", mutate: func(m map[string]any) {
			chain := []any{map[string]any{"role": "checker"}}
			set(obj(obj(obj(m, "filing"), "approvals"), "extension"), "chain", chain)
		}},
		{name: "bands", mutate: func(m map[string]any) {
			approvals := obj(obj(m, "filing"), "approvals")
			set(approvals, "extension", map[string]any{
				"bands": []any{map[string]any{
					"from":  "0",
					"chain": []any{map[string]any{"role": "checker", "minimum": 1}},
				}},
			})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, "filing.approvals", "")
		})
	}
}

func TestF5eReferencePackDeclaresCancellationApprovalChain(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	cancellation, err := pack.FilingApproval("cancellation")
	if err != nil {
		t.Fatalf("cancellation approval: %v", err)
	}
	if len(cancellation.Schedule.Chain) != 1 ||
		cancellation.Schedule.Chain[0].Role != "checker" ||
		cancellation.Schedule.Chain[0].Minimum != 1 {
		t.Fatalf("cancellation chain = %+v, want one checker", cancellation.Schedule.Chain)
	}
}

func TestF7qReferencePackDeclaresElectronicFilingWaiverApprovalChain(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	review, err := pack.FilingApproval("electronic_filing_waiver")
	if err != nil {
		t.Fatalf("electronic filing waiver approval: %v", err)
	}
	review.Maker = "maker"
	if len(review.Schedule.Chain) != 1 || review.Schedule.Chain[0].Role != "supervisor" ||
		review.Schedule.Chain[0].Minimum != 1 {
		t.Fatalf("electronic filing waiver chain = %+v, want one supervisor",
			review.Schedule.Chain)
	}
	got, err := review.Evaluate([]approval.Vote{{Signer: "supervisor", Role: "supervisor"}})
	if err != nil || !got.Complete {
		t.Fatalf("supervisor vote = %+v, %v, want complete", got, err)
	}
}

func TestF5cReferencePackDeclaresOfficerRevisionApprovalChain(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	revision, err := pack.FilingApproval("officer_revision")
	if err != nil {
		t.Fatalf("officer revision approval: %v", err)
	}
	if len(revision.Schedule.Chain) != 1 ||
		revision.Schedule.Chain[0].Role != "checker" ||
		revision.Schedule.Chain[0].Minimum != 1 {
		t.Fatalf("officer revision chain = %+v, want one checker", revision.Schedule.Chain)
	}
}

func TestF5iReferencePackDeclaresReattributionApprovalChain(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	reattribution, err := pack.FilingApproval("reattribution")
	if err != nil {
		t.Fatalf("reattribution approval: %v", err)
	}
	if len(reattribution.Schedule.Chain) != 1 ||
		reattribution.Schedule.Chain[0].Role != "checker" ||
		reattribution.Schedule.Chain[0].Minimum != 1 {
		t.Fatalf("reattribution chain = %+v, want one checker", reattribution.Schedule.Chain)
	}
}
