package filing_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

const (
	nonFilerRequestReference = "NFR-000001"
	nonFilerObligationRef    = "OBL-000001"
	reliefHoldReference      = "HOLD-000001"
)

func nonFilerCaseInput() filing.NonFilerCaseRequestInput {
	return filing.NonFilerCaseRequestInput{
		RequestReference:         nonFilerRequestReference,
		TaxpayerReference:        "TP-000001",
		RegistrationReference:    "CLREG-0000000000000001",
		TaxType:                  "vat",
		CollectionActionsBlocked: true,
		RequestedOn:              "2027-05-24",
		Obligations: []filing.NonFilerCaseObligation{{
			Reference:   nonFilerObligationRef,
			PeriodStart: "2027-01-01",
			PeriodEnd:   "2027-02-01",
			DueDate:     "2027-02-22",
			DaysOverdue: 91,
		}},
	}
}

func placedReliefHoldInput() filing.ReliefHoldInput {
	return filing.ReliefHoldInput{
		HoldReference:         reliefHoldReference,
		RegistrationReference: "CLREG-0000000000000001",
		EffectiveAt:           time.Date(2027, 5, 20, 8, 0, 0, 0, time.UTC),
	}
}

func liftedReliefHoldInput() filing.ReliefHoldInput {
	return filing.ReliefHoldInput{
		HoldReference:     reliefHoldReference,
		TaxpayerReference: "TP-000001",
		TaxType:           "vat",
		EffectiveAt:       time.Date(2027, 6, 1, 8, 0, 0, 0, time.UTC),
	}
}

func TestNonFilerCaseRequestedBuilderAndReaderAgreeWithFixture(t *testing.T) {
	t.Parallel()
	fixture, err := filing.ReadNonFilerCaseRequested(
		readHandoffFixture(t, "non_filer_case_requested.json"))
	if err != nil {
		t.Fatalf("read non-filer case fixture: %v", err)
	}
	built, err := filing.BuildNonFilerCaseRequested(nonFilerCaseInput())
	if err != nil {
		t.Fatalf("build non-filer case request: %v", err)
	}
	if !reflect.DeepEqual(built, fixture) {
		t.Fatalf("built non-filer case request field by field = %+v, fixture = %+v", built, fixture)
	}
	if built.Obligations[0].Reference != nonFilerObligationRef || built.Obligations[0].DaysOverdue != 91 {
		t.Fatalf("obligations = %+v", built.Obligations)
	}

	event, err := filing.NewEvent("evt-non-filer-1", filing.ActionNonFilerCaseRequested,
		built.RegistrationReference, 1, 1,
		time.Date(2027, 5, 24, 9, 0, 0, 0, time.UTC), built)
	if err != nil {
		t.Fatalf("NewEvent(non-filer case): %v", err)
	}
	if event.Action() != filing.ActionNonFilerCaseRequested {
		t.Fatalf("event action = %q", event.Action())
	}
	readBack, err := filing.ReadNonFilerCaseRequested(event.Data)
	if err != nil {
		t.Fatalf("read event data: %v", err)
	}
	if !reflect.DeepEqual(readBack, built) {
		t.Fatalf("event data round trip = %+v, want %+v", readBack, built)
	}
}

func TestReliefHoldBuildersAndReadersAgreeWithFixtures(t *testing.T) {
	t.Parallel()
	placedFixture, err := filing.ReadReliefHoldPlaced(readHandoffFixture(t, "relief_hold_placed.json"))
	if err != nil {
		t.Fatalf("read placed hold fixture: %v", err)
	}
	placedBuilt, err := filing.BuildReliefHoldPlaced(placedReliefHoldInput())
	if err != nil {
		t.Fatalf("build placed hold: %v", err)
	}
	if !reflect.DeepEqual(placedBuilt, placedFixture) {
		t.Fatalf("built placed hold field by field = %+v, fixture = %+v", placedBuilt, placedFixture)
	}
	if placedBuilt.RegistrationReference != "CLREG-0000000000000001" ||
		placedBuilt.TaxpayerReference != "" || placedBuilt.TaxType != "" ||
		!placedBuilt.EffectiveAt.Equal(time.Date(2027, 5, 20, 8, 0, 0, 0, time.UTC)) {
		t.Fatalf("placed hold = %+v", placedBuilt)
	}

	liftedFixture, err := filing.ReadReliefHoldLifted(readHandoffFixture(t, "relief_hold_lifted.json"))
	if err != nil {
		t.Fatalf("read lifted hold fixture: %v", err)
	}
	liftedBuilt, err := filing.BuildReliefHoldLifted(liftedReliefHoldInput())
	if err != nil {
		t.Fatalf("build lifted hold: %v", err)
	}
	if !reflect.DeepEqual(liftedBuilt, liftedFixture) {
		t.Fatalf("built lifted hold field by field = %+v, fixture = %+v", liftedBuilt, liftedFixture)
	}
	if liftedBuilt.RegistrationReference != "" || liftedBuilt.TaxpayerReference != "TP-000001" ||
		liftedBuilt.TaxType != "vat" ||
		!liftedBuilt.EffectiveAt.Equal(time.Date(2027, 6, 1, 8, 0, 0, 0, time.UTC)) {
		t.Fatalf("lifted hold = %+v", liftedBuilt)
	}
}

func TestReliefHoldVersion99IsUnknownVersion(t *testing.T) {
	t.Parallel()
	_, err := filing.ReadReliefHoldPlaced(readHandoffFixture(t, "relief_hold_placed_version_99.json"))
	if !errors.Is(err, domain.ErrUnknownVersion) {
		t.Fatalf("read version 99 placed hold = %v, want %v", err, domain.ErrUnknownVersion)
	}
	lifted := string(readHandoffFixture(t, "relief_hold_lifted.json"))
	_, err = filing.ReadReliefHoldLifted([]byte(replaceJSONValue(t, lifted, "schema_version", `99`)))
	if !errors.Is(err, domain.ErrUnknownVersion) {
		t.Fatalf("read version 99 lifted hold = %v, want %v", err, domain.ErrUnknownVersion)
	}
}

func TestReliefHoldBuildersNormalizeUTCAndRefuseInvalidInput(t *testing.T) {
	t.Parallel()
	placed := placedReliefHoldInput()
	placed.EffectiveAt = time.Date(2027, 5, 20, 10, 0, 0, 0, time.FixedZone("ahead", 2*60*60))
	built, err := filing.BuildReliefHoldPlaced(placed)
	if err != nil || !built.EffectiveAt.Equal(time.Date(2027, 5, 20, 8, 0, 0, 0, time.UTC)) {
		t.Fatalf("BuildReliefHoldPlaced non-UTC input = %+v, %v", built, err)
	}
	cases := []struct {
		name   string
		mutate func(*filing.ReliefHoldInput)
	}{
		{"missing hold", func(in *filing.ReliefHoldInput) { in.HoldReference = "" }},
		{"no scope", func(in *filing.ReliefHoldInput) { in.RegistrationReference = "" }},
		{"both scopes", func(in *filing.ReliefHoldInput) {
			in.TaxpayerReference = "TP-000001"
			in.TaxType = "vat"
		}},
		{"taxpayer without tax type", func(in *filing.ReliefHoldInput) {
			in.RegistrationReference = ""
			in.TaxpayerReference = "TP-000001"
		}},
		{"missing taxpayer", func(in *filing.ReliefHoldInput) {
			in.RegistrationReference = ""
			in.TaxType = "vat"
		}},
		{"zero effective time", func(in *filing.ReliefHoldInput) { in.EffectiveAt = time.Time{} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := placedReliefHoldInput()
			tc.mutate(&in)
			if got, err := filing.BuildReliefHoldPlaced(in); !errors.Is(err, domain.ErrMalformedPayload) {
				t.Fatalf("BuildReliefHoldPlaced = %+v, %v, want malformed", got, err)
			}
			if got, err := filing.BuildReliefHoldLifted(in); !errors.Is(err, domain.ErrMalformedPayload) {
				t.Fatalf("BuildReliefHoldLifted = %+v, %v, want malformed", got, err)
			}
		})
	}
}

func TestNonFilerCaseBuilderRefusesInvalidInput(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*filing.NonFilerCaseRequestInput)
	}{
		{"missing request", func(in *filing.NonFilerCaseRequestInput) { in.RequestReference = "" }},
		{"missing taxpayer", func(in *filing.NonFilerCaseRequestInput) { in.TaxpayerReference = "" }},
		{"missing registration", func(in *filing.NonFilerCaseRequestInput) { in.RegistrationReference = "" }},
		{"missing tax type", func(in *filing.NonFilerCaseRequestInput) { in.TaxType = "" }},
		{"missing requested on", func(in *filing.NonFilerCaseRequestInput) { in.RequestedOn = "" }},
		{"invalid requested on", func(in *filing.NonFilerCaseRequestInput) { in.RequestedOn = "2027-5-24" }},
		{"no obligations", func(in *filing.NonFilerCaseRequestInput) { in.Obligations = nil }},
		{"missing obligation ref", func(in *filing.NonFilerCaseRequestInput) { in.Obligations[0].Reference = "" }},
		{"bad period start", func(in *filing.NonFilerCaseRequestInput) { in.Obligations[0].PeriodStart = "2027-02-30" }},
		{"bad period end", func(in *filing.NonFilerCaseRequestInput) { in.Obligations[0].PeriodEnd = "2027-02-30" }},
		{"period end before start", func(in *filing.NonFilerCaseRequestInput) {
			in.Obligations[0].PeriodEnd = in.Obligations[0].PeriodStart
		}},
		{"bad due date", func(in *filing.NonFilerCaseRequestInput) { in.Obligations[0].DueDate = "" }},
		{"zero days overdue", func(in *filing.NonFilerCaseRequestInput) { in.Obligations[0].DaysOverdue = 0 }},
		{"negative days overdue", func(in *filing.NonFilerCaseRequestInput) { in.Obligations[0].DaysOverdue = -1 }},
		{"duplicate obligation", func(in *filing.NonFilerCaseRequestInput) {
			in.Obligations = append(in.Obligations, in.Obligations[0])
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := nonFilerCaseInput()
			in.Obligations = append([]filing.NonFilerCaseObligation(nil), in.Obligations...)
			tc.mutate(&in)
			if got, err := filing.BuildNonFilerCaseRequested(in); !errors.Is(err, domain.ErrMalformedPayload) {
				t.Fatalf("BuildNonFilerCaseRequested = %+v, %v, want %v", got, err, domain.ErrMalformedPayload)
			}
		})
	}
}

func TestEnforcementPayloadValidationRefusesTamperedPayload(t *testing.T) {
	t.Parallel()
	validCase, err := filing.BuildNonFilerCaseRequested(nonFilerCaseInput())
	if err != nil {
		t.Fatal(err)
	}
	validPlaced, err := filing.BuildReliefHoldPlaced(placedReliefHoldInput())
	if err != nil {
		t.Fatal(err)
	}
	validLifted, err := filing.BuildReliefHoldLifted(liftedReliefHoldInput())
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		check func() error
		want  error
	}{
		{"case wrong schema", func() error {
			p := validCase
			p.SchemaID = "Other"
			return p.Validate()
		}, domain.ErrMalformedPayload},
		{"case missing version", func() error {
			p := validCase
			p.SchemaVersion = 0
			return p.Validate()
		}, domain.ErrMalformedPayload},
		{"case unknown version", func() error {
			p := validCase
			p.SchemaVersion = 2
			return p.Validate()
		}, domain.ErrUnknownVersion},
		{"placed wrong schema", func() error {
			p := validPlaced
			p.SchemaID = filing.SchemaReliefHoldLifted
			return p.Validate()
		}, domain.ErrMalformedPayload},
		{"placed unknown version", func() error {
			p := validPlaced
			p.SchemaVersion = 2
			return p.Validate()
		}, domain.ErrUnknownVersion},
		{"placed non UTC time", func() error {
			p := validPlaced
			p.EffectiveAt = p.EffectiveAt.In(time.FixedZone("ahead", 2*60*60))
			return p.Validate()
		}, domain.ErrMalformedPayload},
		{"lifted missing hold", func() error {
			p := validLifted
			p.HoldReference = ""
			return p.Validate()
		}, domain.ErrMalformedPayload},
		{"lifted unknown version", func() error {
			p := validLifted
			p.SchemaVersion = 2
			return p.Validate()
		}, domain.ErrUnknownVersion},
		{"lifted both scopes", func() error {
			p := validLifted
			p.RegistrationReference = "CLREG-0000000000000001"
			return p.Validate()
		}, domain.ErrMalformedPayload},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := tc.check(); !errors.Is(err, tc.want) {
				t.Fatalf("Validate = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestEnforcementReadersRefuseMalformedBodies(t *testing.T) {
	t.Parallel()
	requested := string(readHandoffFixture(t, "non_filer_case_requested.json"))
	placed := string(readHandoffFixture(t, "relief_hold_placed.json"))
	lifted := string(readHandoffFixture(t, "relief_hold_lifted.json"))
	cases := []struct {
		name string
		read func([]byte) error
		body string
		want error
	}{
		{"case not object", readNonFilerCase, `[]`, domain.ErrMalformedPayload},
		{"case not json", readNonFilerCase, `{`, domain.ErrMalformedPayload},
		{"case missing marker", readNonFilerCase, `{"request_reference":"NFR-1"}`, domain.ErrMalformedPayload},
		{"case wrong schema", readNonFilerCase,
			replaceFixture(t, requested, "NonFilerCaseRequested", "Other"), domain.ErrMalformedPayload},
		{"case missing version", readNonFilerCase,
			removeJSONField(t, requested, "schema_version"), domain.ErrMalformedPayload},
		{"case string version", readNonFilerCase,
			replaceJSONValue(t, requested, "schema_version", `"1"`), domain.ErrMalformedPayload},
		{"case version two", readNonFilerCase,
			replaceJSONValue(t, requested, "schema_version", `2`), domain.ErrUnknownVersion},
		{"case missing request", readNonFilerCase,
			removeJSONField(t, requested, "request_reference"), domain.ErrMalformedPayload},
		{"case missing obligations", readNonFilerCase,
			removeJSONField(t, requested, "obligations"), domain.ErrMalformedPayload},
		{"case null blocked flag", readNonFilerCase,
			replaceJSONValue(t, requested, "collection_actions_blocked", `null`), domain.ErrMalformedPayload},
		{"case missing blocked flag", readNonFilerCase,
			removeJSONField(t, requested, "collection_actions_blocked"), domain.ErrMalformedPayload},
		{"case obligations not array", readNonFilerCase,
			replaceJSONValue(t, requested, "obligations", `{}`), domain.ErrMalformedPayload},
		{"case obligations empty", readNonFilerCase,
			replaceJSONValue(t, requested, "obligations", `[]`), domain.ErrMalformedPayload},
		{"case obligation not object", readNonFilerCase,
			replaceJSONValue(t, requested, "obligations", `[1]`), domain.ErrMalformedPayload},
		{"case obligation missing ref", readNonFilerCase,
			removeArrayItemField(t, requested, "obligations", 0, "reference"), domain.ErrMalformedPayload},
		{"case obligation null days", readNonFilerCase,
			replaceArrayItemField(t, requested, "obligations", 0, "days_overdue", `null`), domain.ErrMalformedPayload},
		{"placed not object", readPlaced, `[]`, domain.ErrMalformedPayload},
		{"placed wrong schema", readPlaced,
			replaceFixture(t, placed, "ReliefHoldPlaced", "ReliefHoldLifted"), domain.ErrMalformedPayload},
		{"placed version two", readPlaced,
			replaceJSONValue(t, placed, "schema_version", `2`), domain.ErrUnknownVersion},
		{"placed missing hold", readPlaced,
			removeJSONField(t, placed, "hold_reference"), domain.ErrMalformedPayload},
		{"placed missing time", readPlaced,
			removeJSONField(t, placed, "effective_at"), domain.ErrMalformedPayload},
		{"placed null scope", readPlaced,
			replaceJSONValue(t, placed, "registration_reference", `null`), domain.ErrMalformedPayload},
		{"placed no scope", readPlaced,
			removeJSONField(t, placed, "registration_reference"), domain.ErrMalformedPayload},
		{"placed non UTC", readPlaced,
			replaceJSONValue(t, placed, "effective_at", `"2027-05-20T08:00:00+02:00"`), domain.ErrMalformedPayload},
		{"lifted missing marker", readLifted, `{"hold_reference":"HOLD-1"}`, domain.ErrMalformedPayload},
		{"lifted wrong schema", readLifted,
			replaceFixture(t, lifted, "ReliefHoldLifted", "ReliefHoldPlaced"), domain.ErrMalformedPayload},
		{"lifted version two", readLifted,
			replaceJSONValue(t, lifted, "schema_version", `2`), domain.ErrUnknownVersion},
		{"lifted missing tax type", readLifted,
			removeJSONField(t, lifted, "tax_type"), domain.ErrMalformedPayload},
		{"lifted missing time", readLifted,
			removeJSONField(t, lifted, "effective_at"), domain.ErrMalformedPayload},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := tc.read([]byte(tc.body)); !errors.Is(err, tc.want) {
				t.Fatalf("read = %v, want %v", err, tc.want)
			}
		})
	}
}

func readNonFilerCase(raw []byte) error {
	_, err := filing.ReadNonFilerCaseRequested(raw)
	return err
}

func readPlaced(raw []byte) error {
	_, err := filing.ReadReliefHoldPlaced(raw)
	return err
}

func readLifted(raw []byte) error {
	_, err := filing.ReadReliefHoldLifted(raw)
	return err
}

func removeArrayItemField(t *testing.T, raw, parent string, index int, field string) string {
	t.Helper()
	object := decodeFixtureObject(t, raw)
	items, ok := object[parent].([]any)
	if !ok || index >= len(items) {
		t.Fatalf("fixture %q is not an array with item %d", parent, index)
	}
	item, ok := items[index].(map[string]any)
	if !ok {
		t.Fatalf("fixture item %s[%d] is not an object", parent, index)
	}
	delete(item, field)
	encoded, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func replaceArrayItemField(t *testing.T, raw, parent string, index int, field, value string) string {
	t.Helper()
	object := decodeFixtureObject(t, raw)
	items, ok := object[parent].([]any)
	if !ok || index >= len(items) {
		t.Fatalf("fixture %q is not an array with item %d", parent, index)
	}
	item, ok := items[index].(map[string]any)
	if !ok {
		t.Fatalf("fixture item %s[%d] is not an object", parent, index)
	}
	item[field] = json.RawMessage(value)
	encoded, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}
