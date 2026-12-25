package countrypack

import (
	"slices"
	"testing"
)

func TestF7aReferencePackDeclaresPaperRolesCaptureModesAndLimits(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	assertF7aReferenceRoles(t, pack)
	assertF7aReferenceCaptureModes(t, pack)
	assertF7aReferencePaperLimits(t, pack.Filing.Paper)
}

func assertF7aReferenceRoles(t *testing.T, pack *Pack) {
	t.Helper()
	roleCounts := make(map[string]int, len(pack.Roles))
	for _, role := range pack.Roles {
		roleCounts[role.Code]++
		if role.Label == "" {
			t.Fatalf("role %q has no label", role.Code)
		}
	}
	for _, code := range []string{
		"intake_officer", "dispatch_officer", "capture_officer", "capture_supervisor",
	} {
		if roleCounts[code] != 1 {
			t.Fatalf("role %s count = %d, want 1", code, roleCounts[code])
		}
	}
}

func assertF7aReferenceCaptureModes(t *testing.T, pack *Pack) {
	t.Helper()
	vat, ok := pack.ReturnType("vat_monthly")
	if !ok || vat.CaptureMode != CaptureModeDouble {
		t.Fatalf("vat_monthly capture mode = %q (found=%v), want %q", vat.CaptureMode, ok, CaptureModeDouble)
	}
	otherFront := 0
	for _, rt := range pack.Filing.ReturnTypes {
		if rt.Code == "vat_monthly" || rt.CaptureMode != CaptureModeFront {
			continue
		}
		otherFront++
	}
	if otherFront != 1 {
		t.Fatalf("return types other than vat_monthly in front mode = %d, want 1", otherFront)
	}
}

func assertF7aReferencePaperLimits(t *testing.T, paper FilingPaper) {
	t.Helper()
	if paper.MaxBatchSize != 20 || paper.StampBackdateDays != 30 ||
		paper.IncompleteAttachments != IncompleteAttachmentsRefuse {
		t.Fatalf("reference paper limits = %+v", paper)
	}
	if !slices.Equal(paper.MandatoryElectronicSegments, []string{SizeLarge}) {
		t.Fatalf("mandatory electronic segments = %v, want [%s]",
			paper.MandatoryElectronicSegments, SizeLarge)
	}
}

func TestF7aReturnTypeCaptureModes(t *testing.T) {
	t.Parallel()
	for _, code := range []string{"income_annual", "vat_monthly", "vat_quarterly"} {
		t.Run("missing for counter "+code, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) {
				delete(filingReturnType(m, code), "captureMode")
			})
			assertNamedFailure(t, err, "filing.returnTypes."+code+".captureMode", "")
		})
	}

	t.Run("not required when no form allows the counter", func(t *testing.T) {
		t.Parallel()
		_, err := f1fLoad(t, func(pack map[string]any, definitions map[string]map[string]any) {
			delete(filingReturnType(pack, f1fVATType), "captureMode")
			def := definitions[f1fVATFileOne]
			channels := arr(def, "channels")
			set(def, "channels", slices.DeleteFunc(channels, func(raw any) bool {
				return raw == ReturnChannelCounter
			}))
		})
		if err != nil {
			t.Fatalf("load pack without counter channel: %v", err)
		}
	})

	t.Run("not required when the return type has no form", func(t *testing.T) {
		t.Parallel()
		if _, err := loadMutated(t, func(m map[string]any) {
			rt := filingReturnType(m, "paye_monthly")
			delete(rt, "captureMode")
			delete(rt, "definitionFiles")
		}); err != nil {
			t.Fatalf("load return type without form or capture mode: %v", err)
		}
	})

	for _, mode := range []string{CaptureModeFront, CaptureModeSingle, CaptureModeDouble, CaptureModeBarcode} {
		t.Run("accepts "+mode, func(t *testing.T) {
			t.Parallel()
			loaded, err := loadMutated(t, func(m map[string]any) {
				set(filingReturnType(m, "vat_monthly"), "captureMode", mode)
			})
			if err != nil {
				t.Fatalf("load capture mode %s: %v", mode, err)
			}
			rt, ok := loaded.ReturnType("vat_monthly")
			if !ok || rt.CaptureMode != mode {
				t.Fatalf("loaded capture mode = %q, want %q", rt.CaptureMode, mode)
			}
		})
	}

	for _, mode := range []string{"triple", "FRONT"} {
		t.Run("rejects "+mode, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) {
				set(filingReturnType(m, "vat_monthly"), "captureMode", mode)
			})
			assertNamedFailure(t, err, "filing.returnTypes.vat_monthly.captureMode", "")
		})
	}
}

func TestF7aPaperLimits(t *testing.T) {
	t.Parallel()
	t.Run("accepts boundaries and record mode", func(t *testing.T) {
		t.Parallel()
		loaded, err := loadMutated(t, func(m map[string]any) {
			paper := obj(obj(m, "filing"), "paper")
			set(paper, "maxBatchSize", 1)
			set(paper, "stampBackdateDays", 0)
			set(paper, "incompleteAttachments", IncompleteAttachmentsRecord)
		})
		if err != nil {
			t.Fatalf("load paper boundaries: %v", err)
		}
		paper := loaded.Filing.Paper
		if paper.MaxBatchSize != 1 || paper.StampBackdateDays != 0 ||
			paper.IncompleteAttachments != IncompleteAttachmentsRecord {
			t.Fatalf("loaded paper limits = %+v", paper)
		}
	})

	for _, tc := range []struct {
		name    string
		setting string
		field   string
		value   any
	}{
		{name: "zero batch size", setting: "filing.paper.maxBatchSize", field: "maxBatchSize", value: 0},
		{name: "negative batch size", setting: "filing.paper.maxBatchSize", field: "maxBatchSize", value: -1},
		{name: "negative backdate", setting: "filing.paper.stampBackdateDays", field: "stampBackdateDays", value: -1},
		{name: "missing incomplete mode", setting: "filing.paper.incompleteAttachments", field: "incompleteAttachments", value: ""},
		{name: "unknown incomplete mode", setting: "filing.paper.incompleteAttachments", field: "incompleteAttachments", value: "ignore"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) {
				set(obj(obj(m, "filing"), "paper"), tc.field, tc.value)
			})
			assertNamedFailure(t, err, tc.setting, "")
		})
	}
}
