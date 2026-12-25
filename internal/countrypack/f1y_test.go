package countrypack

import (
	"testing"
)

func TestF1yReferencePackDeclaresNilPolicy(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	for _, rt := range pack.Filing.ReturnTypes {
		if !rt.Nil.Allowed || rt.Nil.ChronicThreshold != 6 || !pack.NilAllowed(rt.Code) {
			t.Fatalf("return type %s nil policy = %+v, allowed %v", rt.Code, rt.Nil,
				pack.NilAllowed(rt.Code))
		}
	}
	if pack.NilAllowed("unknown") || (*Pack)(nil).NilAllowed("vat_monthly") {
		t.Fatal("unknown or nil pack allowed a nil return")
	}
}

func TestF1yNegativeNilChronicThresholdRejected(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		rt := filingReturnType(m, "vat_monthly")
		set(obj(rt, "nil"), "chronicThreshold", -1)
	})
	assertNamedFailure(t, err, "filing.returnTypes.vat_monthly.nil.chronicThreshold", "")
}
