package filing

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func f5cRevisionInput() OfficerRevisionRequestInput {
	return OfficerRevisionRequestInput{
		Reason: "Fix it",
		Fields: map[string]json.RawMessage{
			"box_01_std_sales": json.RawMessage(`"1.00"`),
		},
	}
}

func TestF5cOfficerRevisionServiceUnavailable(t *testing.T) {
	t.Parallel()
	actor := auth.Principal{ID: "principal-maker-a", Roles: []auth.Role{auth.RoleMaker}}
	in := f5cRevisionInput()
	if _, err := (&RequestService{}).CreateOfficerRevisionRequest(t.Context(),
		actor, "return-1", in); err == nil {
		t.Fatal("nil store accepted an officer revision request")
	}
	noPack := &RequestService{store: &store.Store{}}
	if _, err := noPack.CreateOfficerRevisionRequest(t.Context(), actor,
		"return-1", in); err == nil {
		t.Fatal("nil pack accepted an officer revision request")
	}
}

func TestF5cRevisionContentMergeHelpers(t *testing.T) {
	t.Parallel()
	if got := mergeRevisionFields(nil, nil); got != nil {
		t.Fatalf("empty field merge = %v, want nil", got)
	}
	fields := mergeRevisionFields(
		map[string]json.RawMessage{"a": json.RawMessage(`"one"`)},
		map[string]json.RawMessage{
			"a": json.RawMessage(`"three"`), "b": json.RawMessage(`"two"`),
		})
	if string(fields["a"]) != `"three"` || string(fields["b"]) != `"two"` {
		t.Fatalf("merged fields = %v, want proposed a and added b", fields)
	}
	if got := mergeRevisionSchedules(nil, nil); got != nil {
		t.Fatalf("empty schedule merge = %v, want nil", got)
	}
	row := map[string]json.RawMessage{"k": json.RawMessage(`"v"`)}
	schedules := mergeRevisionSchedules(
		map[string][]map[string]json.RawMessage{"s": {row}},
		map[string][]map[string]json.RawMessage{"t": {}})
	if len(schedules) != 2 || len(schedules["s"]) != 1 || len(schedules["t"]) != 0 {
		t.Fatalf("merged schedules = %v", schedules)
	}
}

func TestF5cRevisionDefinitionAndContentErrors(t *testing.T) {
	t.Parallel()
	pack, err := countrypack.Default(clock.NewFixedClock(
		time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	definition, err := revisionDefinition(pack, revisionStandingVersion{
		definitionCode: "vat_monthly", definitionVersion: 1,
	})
	if err != nil || definition.ReturnType != "vat_monthly" {
		t.Fatalf("revision definition = %+v, %v", definition, err)
	}
	if _, err := revisionDefinition(pack, revisionStandingVersion{
		definitionCode: "missing", definitionVersion: 1,
	}); err == nil {
		t.Fatal("missing return definition accepted")
	}
	proposal := officerRevisionProposal{fields: f5cRevisionInput().Fields}
	if _, err := validateRevisionContent(definition, pack,
		json.RawMessage(`{`), proposal); err == nil {
		t.Fatal("malformed standing content accepted")
	}
}
