package filing

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing/formula"
)

func TestF5gAutoCorrectionContentHelpersRefuseImpossibleInput(t *testing.T) {
	t.Parallel()
	pack := &countrypack.Pack{
		Currency: "example", FractionalDigits: 2, Rounding: domain.HalfUp,
	}
	def := countrypack.ReturnDefinition{
		Fields: []countrypack.ReturnField{
			{ID: "a", Type: countrypack.FieldTypeMoney},
			{ID: "b", Type: countrypack.FieldTypeMoney},
		},
	}
	record := assessmentVersionRecord{returnRef: "return-1", versionNo: 1}
	content := ReturnVersionContent{
		Fields: map[string]json.RawMessage{
			"a": json.RawMessage("bad"),
			"b": json.RawMessage(`"1.00"`),
		},
	}
	empty, err := assessmentCorrectionContent(def, pack, content, nil, record)
	if err != nil || empty != nil {
		t.Fatalf("auto correction content without corrections = %v, %v; want nil", empty, err)
	}
	money, err := domain.NewMoney("example", 2, 100)
	if err != nil {
		t.Fatalf("NewMoney: %v", err)
	}
	_, err = assessmentCorrectionContent(def, pack, content,
		[]formula.Correction{{Target: "b", Corrected: money}}, record)
	if err == nil || !strings.Contains(err.Error(), "canonicalise auto corrected content") {
		t.Fatalf("auto correction content error = %v, want canonicalise refusal", err)
	}
	if _, err := replaceWithAutoCorrection(t.Context(), nil, record,
		assessmentInput{}, time.Time{}); err == nil ||
		!strings.Contains(err.Error(), "no corrected content") {
		t.Fatalf("auto correction without content error = %v, want refusal", err)
	}
}

func TestF5gAutoCorrectionQueryErrorsAreWrapped(t *testing.T) {
	t.Parallel()
	st := openF3cInternalFilingStore(t)
	now := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	record := assessmentVersionRecord{returnRef: "return-missing", versionNo: 1}
	canceled := func(t *testing.T, ctx context.Context) context.Context {
		t.Helper()
		child, cancel := context.WithCancel(ctx)
		cancel()
		return child
	}
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		checks := map[string]error{
			"move replaced": moveVersionToReplaced(canceled(t, ctx), tx, record, now),
			"move rows":     moveVersionToReplaced(ctx, tx, record, now),
			"append history": appendReturnVersionTransition(canceled(t, ctx), tx,
				returnVersionTransition{
					returnRef: "return-missing", versionNo: 1,
					toState: ReturnStateSubmitted, cause: "cause", actor: "actor", now: now,
				}),
			"insert items": insertCorrectionItems(canceled(t, ctx), tx, "return-missing",
				1, []formula.Correction{{Pointer: "/fields/a"}}),
			"insert version": func() error {
				_, err := insertAutoCorrectionVersion(canceled(t, ctx), tx, record,
					assessmentInput{
						corrected:   &autoCorrectionContent{content: []byte(`{}`), digest: "digest"},
						corrections: []formula.Correction{{Pointer: "/fields/a"}},
					}, now)
				return err
			}(),
		}
		for name, err := range checks {
			if err == nil {
				t.Fatalf("%s returned nil error", name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("run auto correction query errors: %v", err)
	}
}

func TestF5gComputeAssessmentRefusesCorrectionAboveTolerance(t *testing.T) {
	t.Parallel()
	pack := &countrypack.Pack{
		Edition: "TEST-1", Timezone: "UTC", Currency: "example",
		FractionalDigits: 2, Rounding: domain.HalfUp,
	}
	def := countrypack.ReturnDefinition{
		ReturnType: "auto", Version: 1, Edition: "Auto 1",
		EffectiveFrom: "2026-01-01", TaxDueField: "amount",
		Fields: []countrypack.ReturnField{
			{ID: "amount", Type: countrypack.FieldTypeMoney, Required: true},
			{ID: "computed", Type: countrypack.FieldTypeMoney},
		},
		Computations: []countrypack.Computation{{
			Target: "computed", Kind: countrypack.FormulaKindSum,
			Inputs: []string{"amount"},
		}},
		Validations: []countrypack.ValidationRule{{
			Kind: countrypack.ValidationKindEqualsComputed,
			Mode: countrypack.ValidationModeAutoCorrect,
			Tier: countrypack.ValidationTierBlocking, Reason: "total_mismatch",
			Pointer: "/fields/computed", Target: "computed", Tolerance: 100,
		}},
	}
	record := assessmentVersionRecord{
		returnRef: "return-1", versionNo: 1, definitionCode: "auto",
		definitionVersion: 1, content: json.RawMessage(
			`{"fields":{"amount":10000,"computed":9800},"nil":false}`),
		filedOn: "2027-01-05", periodStart: "2026-12-01",
		effectiveDueDate: "2027-02-20", registrationReference: "typereg-1",
		subjectRevision: 1,
	}
	service := NewAssessmentService(nil, pack, nil)
	_, err := service.computeAssessment(def, record,
		time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC))
	if err == nil || !strings.Contains(err.Error(), "auto corrections") ||
		!strings.Contains(err.Error(), "above tolerance") {
		t.Fatalf("computeAssessment error = %v, want auto correction refusal", err)
	}
}
