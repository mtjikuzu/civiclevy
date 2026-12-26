package filing

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestF5iDecodeReattributionPayloadRefusesMissingPins(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		payload string
	}{
		{"malformed", `{`},
		{"missing version", `{"version_revision":4,"target_obligation":"ob-jun"}`},
		{"blank target", `{"version":1,"version_revision":4,"target_obligation":" "}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := Request{Reference: "request-1", Payload: []byte(tc.payload)}
			if _, err := decodeReattributionPayload(req); err == nil {
				t.Fatalf("decodeReattributionPayload(%s) accepted", tc.payload)
			}
		})
	}
	valid := Request{Reference: "request-1",
		Payload: []byte(`{"version":1,"version_revision":4,"target_obligation":"ob-jun"}`)}
	payload, err := decodeReattributionPayload(valid)
	if err != nil || payload.Version != 1 || payload.VersionRevision != 4 ||
		payload.TargetObligation != "ob-jun" {
		t.Fatalf("decodeReattributionPayload = %+v, %v", payload, err)
	}
}

func TestF5iReattributionRequiresCancellationSubjectAndDefinition(t *testing.T) {
	t.Parallel()
	svc := &RequestService{}
	d := decisionContext{req: Request{Reference: "request-1"}}
	if _, err := svc.applyReattributionDecision(t.Context(), nil, &d,
		reattributionSubject{}); err == nil {
		t.Fatal("applyReattributionDecision without cancellation subject accepted")
	}
	pack, err := countrypack.Default(clock.NewFixedClock(f1sInternalNow))
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	svc = &RequestService{pack: pack}
	err = svc.insertReattributionCopy(t.Context(), nil, reattributionCopy{
		target: obligationRecord{Obligation: Obligation{
			Reference: "ob-target", ReturnType: "missing_form", PeriodStart: "2026-06-01",
		}},
		targetReturnRef: "return-copy",
	})
	if err == nil {
		t.Fatal("insertReattributionCopy without a target definition accepted")
	}
}
