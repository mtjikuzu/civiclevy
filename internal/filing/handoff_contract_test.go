package filing_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

const (
	handoffReturnReference = "RET-000001"
	handoffPostReference   = "RET-000001/v1/post/1"
	handoffFixtureDir      = "testdata/fixtures"
)

func readHandoffFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(handoffFixtureDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func firstPostingInput() filing.HandoffRequestInput {
	return filing.HandoffRequestInput{
		HandoffReference:      "HND-000001",
		RegistrationReference: "CLREG-0000000000000001",
		TaxpayerReference:     "TP-000001",
		TaxType:               "vat",
		ReturnReference:       handoffReturnReference,
		ReturnType:            "vat_return",
		PeriodStart:           "2026-12-01",
		PeriodEnd:             "2027-01-01",
		Cause:                 filing.HandoffCauseFirstPosting,
		Entries: []filing.HandoffEntryInput{{
			Kind:      filing.HandoffEntryPost,
			VersionNo: 1,
			Sequence:  1,
			Amount:    "15000.00",
			Currency:  "example",
		}},
		DueDate:          "2027-01-20",
		StatutoryDueDate: "2027-01-20",
		FiledAt:          time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC),
		FiledOn:          "2027-01-05",
		FirstFiledOn:     "2027-01-05",
	}
}

func supersedeInput() filing.HandoffRequestInput {
	in := firstPostingInput()
	in.HandoffReference = "HND-000002"
	in.Cause = filing.HandoffCauseSupersede
	in.FiledAt = time.Date(2027, 1, 6, 10, 0, 0, 0, time.UTC)
	in.FiledOn = "2027-01-06"
	in.Entries = []filing.HandoffEntryInput{
		{
			Kind:      filing.HandoffEntryReverse,
			VersionNo: 1,
			Sequence:  1,
			Amount:    "15000.00",
			Currency:  "example",
			Reverses:  handoffPostReference,
		},
		{
			Kind:      filing.HandoffEntryPost,
			VersionNo: 2,
			Sequence:  1,
			Amount:    "16500.00",
			Currency:  "example",
		},
	}
	return in
}

func TestLiabilityHandoffFirstPostingBuilderAndReaderAgreeWithFixture(t *testing.T) {
	t.Parallel()
	fixture, err := filing.ReadLiabilityHandoffRequested(
		readHandoffFixture(t, "liability_handoff_requested_first_posting.json"))
	if err != nil {
		t.Fatalf("read first posting fixture: %v", err)
	}
	built, err := filing.BuildLiabilityHandoffRequested(firstPostingInput())
	if err != nil {
		t.Fatalf("build first posting: %v", err)
	}
	if !reflect.DeepEqual(built, fixture) {
		t.Fatalf("built first posting field by field = %+v, fixture = %+v", built, fixture)
	}
	if built.Entries[0].BusinessReference != handoffPostReference {
		t.Fatalf("business reference = %q, want %q", built.Entries[0].BusinessReference, handoffPostReference)
	}

	event, err := filing.NewEvent("evt-handoff-1", filing.ActionLiabilityHandoffRequested,
		built.RegistrationReference, 1, 1, built.FiledAt, built)
	if err != nil {
		t.Fatalf("NewEvent(handoff): %v", err)
	}
	if event.Action() != filing.ActionLiabilityHandoffRequested {
		t.Fatalf("event action = %q", event.Action())
	}
	readBack, err := filing.ReadLiabilityHandoffRequested(event.Data)
	if err != nil {
		t.Fatalf("read event data: %v", err)
	}
	if !reflect.DeepEqual(readBack, built) {
		t.Fatalf("event data round trip = %+v, want %+v", readBack, built)
	}
}

func TestLiabilityHandoffSupersedeBuilderAndReaderAgreeWithFixture(t *testing.T) {
	t.Parallel()
	fixture, err := filing.ReadLiabilityHandoffRequested(
		readHandoffFixture(t, "liability_handoff_requested_supersede.json"))
	if err != nil {
		t.Fatalf("read supersede fixture: %v", err)
	}
	built, err := filing.BuildLiabilityHandoffRequested(supersedeInput())
	if err != nil {
		t.Fatalf("build supersede: %v", err)
	}
	if !reflect.DeepEqual(built, fixture) {
		t.Fatalf("built supersede field by field = %+v, fixture = %+v", built, fixture)
	}
	wantReferences := []string{"RET-000001/v1/reverse/1", "RET-000001/v2/post/1"}
	for index, want := range wantReferences {
		if built.Entries[index].BusinessReference != want {
			t.Fatalf("entry %d business reference = %q, want %q", index, built.Entries[index].BusinessReference, want)
		}
	}
}

func TestLiabilityHandoffAcknowledgementAndRefusalFixturesBuildAndRead(t *testing.T) {
	t.Parallel()
	ackFixture, err := filing.ReadLiabilityHandoffAcknowledged(
		readHandoffFixture(t, "liability_handoff_acknowledged.json"))
	if err != nil {
		t.Fatalf("read acknowledgement fixture: %v", err)
	}
	ackAt := time.Date(2027, 1, 5, 9, 0, 5, 0, time.UTC)
	ackBuilt, err := filing.BuildLiabilityHandoffAcknowledged(
		"HND-000001", []string{handoffPostReference}, "JRN-000001", ackAt)
	if err != nil {
		t.Fatalf("build acknowledgement: %v", err)
	}
	if !reflect.DeepEqual(ackBuilt, ackFixture) {
		t.Fatalf("built acknowledgement field by field = %+v, fixture = %+v", ackBuilt, ackFixture)
	}

	refusedFixture, err := filing.ReadLiabilityHandoffRefused(
		readHandoffFixture(t, "liability_handoff_refused.json"))
	if err != nil {
		t.Fatalf("read refusal fixture: %v", err)
	}
	refusedBuilt, err := filing.BuildLiabilityHandoffRefused("HND-000001", "account_not_found")
	if err != nil {
		t.Fatalf("build refusal: %v", err)
	}
	if !reflect.DeepEqual(refusedBuilt, refusedFixture) {
		t.Fatalf("built refusal field by field = %+v, fixture = %+v", refusedBuilt, refusedFixture)
	}
}

func TestLiabilityHandoffReverseWithoutEarlierReferenceIsMalformed(t *testing.T) {
	t.Parallel()
	_, err := filing.ReadLiabilityHandoffRequested(
		readHandoffFixture(t, "liability_handoff_requested_reverse_without_reference.json"))
	if !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("read reverse without reference = %v, want %v", err, domain.ErrMalformedPayload)
	}

	in := firstPostingInput()
	in.Cause = filing.HandoffCauseCancel
	in.Entries = []filing.HandoffEntryInput{{
		Kind:      filing.HandoffEntryReverse,
		VersionNo: 1,
		Sequence:  1,
		Amount:    "15000.00",
		Currency:  "example",
	}}
	if _, err := filing.BuildLiabilityHandoffRequested(in); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("build reverse without reference = %v, want %v", err, domain.ErrMalformedPayload)
	}
}

func TestLiabilityHandoffAcknowledgementVersion99IsUnknownVersion(t *testing.T) {
	t.Parallel()
	_, err := filing.ReadLiabilityHandoffAcknowledged(
		readHandoffFixture(t, "liability_handoff_acknowledged_version_99.json"))
	if !errors.Is(err, domain.ErrUnknownVersion) {
		t.Fatalf("read version 99 acknowledgement = %v, want %v", err, domain.ErrUnknownVersion)
	}
}

func TestBusinessReferenceFollowsThePublishedRule(t *testing.T) {
	t.Parallel()
	reference, err := filing.BusinessReference(handoffReturnReference, 1, filing.HandoffEntryPost, 1)
	if err != nil || reference != handoffPostReference {
		t.Fatalf("BusinessReference = %q, %v, want %q", reference, err, handoffPostReference)
	}
	parts, err := filing.ParseBusinessReference(reference)
	if err != nil || parts.ReturnReference != handoffReturnReference || parts.VersionNo != 1 ||
		parts.Kind != filing.HandoffEntryPost || parts.Sequence != 1 {
		t.Fatalf("ParseBusinessReference(%q) = %+v, %v", reference, parts, err)
	}
	reverse, err := filing.BusinessReference(handoffReturnReference, 2, filing.HandoffEntryReverse, 3)
	if err != nil || reverse != "RET-000001/v2/reverse/3" {
		t.Fatalf("reverse BusinessReference = %q, %v", reverse, err)
	}

	badBuilds := []struct {
		returnRef string
		version   int
		kind      string
		sequence  int
	}{
		{"", 1, filing.HandoffEntryPost, 1},
		{"RET/1", 1, filing.HandoffEntryPost, 1},
		{"RET 1", 1, filing.HandoffEntryPost, 1},
		{handoffReturnReference, 0, filing.HandoffEntryPost, 1},
		{handoffReturnReference, 1, "POST", 1},
		{handoffReturnReference, 1, filing.HandoffEntryPost, 0},
	}
	for _, tc := range badBuilds {
		if got, err := filing.BusinessReference(tc.returnRef, tc.version, tc.kind, tc.sequence); err == nil {
			t.Errorf("BusinessReference(%q, %d, %q, %d) = %q, want error",
				tc.returnRef, tc.version, tc.kind, tc.sequence, got)
		}
	}

	badReferences := []string{
		"", "RET-000001", "RET-000001/v0/post/1", "RET-000001/v01/post/1",
		"RET-000001/v1/POST/1", "RET-000001/v1/post/0", "RET-000001/v1/post/01",
		"RET-000001/v3/post/2/extra", "BAD/REF/v1/post/1",
	}
	for _, reference := range badReferences {
		if parts, err := filing.ParseBusinessReference(reference); err == nil {
			t.Errorf("ParseBusinessReference(%q) = %+v, want error", reference, parts)
		}
	}
}

func TestLiabilityHandoffBuilderRefusesInvalidHandoffInput(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*filing.HandoffRequestInput)
	}{
		{"missing handoff", func(in *filing.HandoffRequestInput) { in.HandoffReference = "" }},
		{"missing registration", func(in *filing.HandoffRequestInput) { in.RegistrationReference = "" }},
		{"missing taxpayer", func(in *filing.HandoffRequestInput) { in.TaxpayerReference = "" }},
		{"missing tax type", func(in *filing.HandoffRequestInput) { in.TaxType = "" }},
		{"missing return", func(in *filing.HandoffRequestInput) { in.ReturnReference = "" }},
		{"missing return type", func(in *filing.HandoffRequestInput) { in.ReturnType = "" }},
		{"bad period start", func(in *filing.HandoffRequestInput) { in.PeriodStart = "2026-02-30" }},
		{"period end before start", func(in *filing.HandoffRequestInput) { in.PeriodEnd = in.PeriodStart }},
		{"unknown cause", func(in *filing.HandoffRequestInput) { in.Cause = "other" }},
		{"bad due date", func(in *filing.HandoffRequestInput) { in.DueDate = "20-01-2027" }},
		{"bad statutory date", func(in *filing.HandoffRequestInput) { in.StatutoryDueDate = "" }},
		{"bad filed on", func(in *filing.HandoffRequestInput) { in.FiledOn = "2027-1-5" }},
		{"bad first filed on", func(in *filing.HandoffRequestInput) { in.FirstFiledOn = "2027-02-30" }},
		{"zero filed at", func(in *filing.HandoffRequestInput) { in.FiledAt = time.Time{} }},
		{"negative days late", func(in *filing.HandoffRequestInput) { in.Lateness.DaysLate = -1 }},
		{"negative lookback", func(in *filing.HandoffRequestInput) { in.Lateness.LateFilingsInLookback = -1 }},
		{"no entries", func(in *filing.HandoffRequestInput) { in.Entries = nil }},
		{"unknown entry kind", func(in *filing.HandoffRequestInput) { in.Entries[0].Kind = "credit" }},
		{"invalid entry version", func(in *filing.HandoffRequestInput) { in.Entries[0].VersionNo = 0 }},
		{"invalid entry sequence", func(in *filing.HandoffRequestInput) { in.Entries[0].Sequence = 0 }},
		{"non decimal amount", func(in *filing.HandoffRequestInput) { in.Entries[0].Amount = "abc" }},
		{"grouped amount", func(in *filing.HandoffRequestInput) { in.Entries[0].Amount = "15,000.00" }},
		{"excess precision", func(in *filing.HandoffRequestInput) { in.Entries[0].Amount = "1.1234567890" }},
		{"missing currency", func(in *filing.HandoffRequestInput) { in.Entries[0].Currency = "" }},
		{"post names reverse", func(in *filing.HandoffRequestInput) {
			in.Entries[0].Reverses = "RET-000001/v0/reverse/1"
		}},
		{"reverse names invalid post", func(in *filing.HandoffRequestInput) {
			in.Entries[0] = filing.HandoffEntryInput{Kind: filing.HandoffEntryReverse, VersionNo: 1,
				Sequence: 1, Amount: "15000.00", Currency: "example", Reverses: "RET-000001/v1/reverse/1"}
		}},
		{"reverse names other return", func(in *filing.HandoffRequestInput) {
			in.Entries[0] = filing.HandoffEntryInput{Kind: filing.HandoffEntryReverse, VersionNo: 1,
				Sequence: 1, Amount: "15000.00", Currency: "example", Reverses: "RET-000002/v1/post/1"}
		}},
		{"reverse names other version", func(in *filing.HandoffRequestInput) {
			in.Entries[0] = filing.HandoffEntryInput{Kind: filing.HandoffEntryReverse, VersionNo: 1,
				Sequence: 1, Amount: "15000.00", Currency: "example", Reverses: "RET-000001/v2/post/1"}
		}},
		{"duplicate business reference", func(in *filing.HandoffRequestInput) {
			in.Entries = append(in.Entries, in.Entries[0])
		}},
		{"reverse same posting twice", func(in *filing.HandoffRequestInput) {
			first := filing.HandoffEntryInput{Kind: filing.HandoffEntryReverse, VersionNo: 1,
				Sequence: 1, Amount: "15000.00", Currency: "example", Reverses: handoffPostReference}
			second := first
			second.Sequence = 2
			in.Entries = []filing.HandoffEntryInput{first, second}
		}},
		{"reverse names later posting", func(in *filing.HandoffRequestInput) {
			in.Cause = filing.HandoffCauseSupersede
			in.Entries = []filing.HandoffEntryInput{
				{Kind: filing.HandoffEntryReverse, VersionNo: 1, Sequence: 1, Amount: "15000.00",
					Currency: "example", Reverses: handoffPostReference},
				{Kind: filing.HandoffEntryPost, VersionNo: 1, Sequence: 1, Amount: "15000.00",
					Currency: "example"},
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := firstPostingInput()
			tc.mutate(&in)
			if got, err := filing.BuildLiabilityHandoffRequested(in); !errors.Is(err, domain.ErrMalformedPayload) {
				t.Fatalf("BuildLiabilityHandoffRequested = %+v, %v, want %v", got, err, domain.ErrMalformedPayload)
			}
		})
	}
}

func TestLiabilityHandoffBuilderAllowsZeroAndCreditAmounts(t *testing.T) {
	t.Parallel()
	for _, amount := range []string{"0.00", "-20000.00"} {
		in := firstPostingInput()
		in.Entries[0].Amount = amount
		built, err := filing.BuildLiabilityHandoffRequested(in)
		if err != nil || built.Entries[0].Amount != amount {
			t.Fatalf("amount %q build = %+v, %v", amount, built, err)
		}
	}
}

func TestLiabilityHandoffValidationRefusesTamperedPayload(t *testing.T) {
	t.Parallel()
	valid, err := filing.BuildLiabilityHandoffRequested(firstPostingInput())
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		change func(*filing.LiabilityHandoffRequested)
		want   error
	}{
		{"wrong schema id", func(p *filing.LiabilityHandoffRequested) { p.SchemaID = "Other" }, domain.ErrMalformedPayload},
		{"missing schema version", func(p *filing.LiabilityHandoffRequested) { p.SchemaVersion = 0 }, domain.ErrMalformedPayload},
		{"unknown schema version", func(p *filing.LiabilityHandoffRequested) { p.SchemaVersion = 2 }, domain.ErrUnknownVersion},
		{"non UTC filed at", func(p *filing.LiabilityHandoffRequested) {
			p.FiledAt = p.FiledAt.In(time.FixedZone("ahead", 2*60*60))
		}, domain.ErrMalformedPayload},
		{"reference other return", func(p *filing.LiabilityHandoffRequested) {
			p.Entries[0].BusinessReference = "RET-000002/v1/post/1"
		}, domain.ErrMalformedPayload},
		{"reference other version", func(p *filing.LiabilityHandoffRequested) {
			p.Entries[0].BusinessReference = "RET-000001/v2/post/1"
		}, domain.ErrMalformedPayload},
		{"reference other kind", func(p *filing.LiabilityHandoffRequested) {
			p.Entries[0].BusinessReference = "RET-000001/v1/reverse/1"
		}, domain.ErrMalformedPayload},
		{"invalid business reference", func(p *filing.LiabilityHandoffRequested) {
			p.Entries[0].BusinessReference = "not-a-handoff-reference"
		}, domain.ErrMalformedPayload},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			payload := valid
			payload.Entries = append([]filing.LiabilityHandoffEntry(nil), valid.Entries...)
			tc.change(&payload)
			if err := payload.Validate(); !errors.Is(err, tc.want) {
				t.Fatalf("Validate = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestLiabilityHandoffReadersRefuseMalformedBodies(t *testing.T) {
	t.Parallel()
	requested := string(readHandoffFixture(t, "liability_handoff_requested_first_posting.json"))
	acknowledged := string(readHandoffFixture(t, "liability_handoff_acknowledged.json"))
	refused := string(readHandoffFixture(t, "liability_handoff_refused.json"))

	cases := []struct {
		name string
		read func([]byte) error
		body string
		want error
	}{
		{"requested not object", readRequested, `[]`, domain.ErrMalformedPayload},
		{"requested not json", readRequested, `{`, domain.ErrMalformedPayload},
		{"requested missing marker", readRequested, `{"handoff_reference":"H"}`, domain.ErrMalformedPayload},
		{"requested wrong schema", readRequested, replaceFixture(t, requested, "LiabilityHandoffRequested", "Other"), domain.ErrMalformedPayload},
		{"requested missing version", readRequested, removeJSONField(t, requested, "schema_version"), domain.ErrMalformedPayload},
		{"requested string version", readRequested, replaceJSONValue(t, requested, "schema_version", `"1"`), domain.ErrMalformedPayload},
		{"requested version two", readRequested, replaceJSONValue(t, requested, "schema_version", `2`), domain.ErrUnknownVersion},
		{"requested missing handoff", readRequested, removeJSONField(t, requested, "handoff_reference"), domain.ErrMalformedPayload},
		{"requested missing entries", readRequested, removeJSONField(t, requested, "entries"), domain.ErrMalformedPayload},
		{"requested null hold flag", readRequested, replaceJSONValue(t, requested, "refund_verify_hold", `null`), domain.ErrMalformedPayload},
		{"requested missing hold flag", readRequested, removeJSONField(t, requested, "refund_verify_hold"), domain.ErrMalformedPayload},
		{"requested missing lateness field", readRequested, removeNestedField(t, requested, "lateness", "deemed"), domain.ErrMalformedPayload},
		{"requested lateness not object", readRequested, replaceJSONValue(t, requested, "lateness", `[]`), domain.ErrMalformedPayload},
		{"acknowledged missing marker", readAcknowledged, `{"handoff_reference":"H"}`, domain.ErrMalformedPayload},
		{"acknowledged wrong schema", readAcknowledged, replaceFixture(t, acknowledged, "LiabilityHandoffAcknowledged", "LiabilityHandoffRefused"), domain.ErrMalformedPayload},
		{"acknowledged version two", readAcknowledged, replaceJSONValue(t, acknowledged, "schema_version", `2`), domain.ErrUnknownVersion},
		{"acknowledged empty refs", readAcknowledged, replaceJSONValue(t, acknowledged, "business_references", `[]`), domain.ErrMalformedPayload},
		{"acknowledged invalid ref", readAcknowledged, replaceJSONValue(t, acknowledged, "business_references", `["bad"]`), domain.ErrMalformedPayload},
		{"acknowledged duplicate ref", readAcknowledged, replaceJSONValue(t, acknowledged, "business_references", `["`+handoffPostReference+`","`+handoffPostReference+`"]`), domain.ErrMalformedPayload},
		{"acknowledged missing journal", readAcknowledged, removeJSONField(t, acknowledged, "journal_reference"), domain.ErrMalformedPayload},
		{"acknowledged missing time", readAcknowledged, removeJSONField(t, acknowledged, "acknowledged_at"), domain.ErrMalformedPayload},
		{"refused missing marker", readRefused, `{"handoff_reference":"H"}`, domain.ErrMalformedPayload},
		{"refused wrong schema", readRefused, replaceFixture(t, refused, "LiabilityHandoffRefused", "LiabilityHandoffAcknowledged"), domain.ErrMalformedPayload},
		{"refused version two", readRefused, replaceJSONValue(t, refused, "schema_version", `2`), domain.ErrUnknownVersion},
		{"refused missing handoff", readRefused, removeJSONField(t, refused, "handoff_reference"), domain.ErrMalformedPayload},
		{"refused missing reason", readRefused, removeJSONField(t, refused, "reason"), domain.ErrMalformedPayload},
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

func TestLiabilityHandoffInboundBuildersRefuseInvalidInput(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 5, 9, 0, 5, 0, time.UTC)
	ackCases := []struct {
		name    string
		handoff string
		refs    []string
		journal string
		when    time.Time
	}{
		{"missing handoff", "", []string{handoffPostReference}, "JRN-1", at},
		{"empty refs", "HND-1", nil, "JRN-1", at},
		{"invalid ref", "HND-1", []string{"bad"}, "JRN-1", at},
		{"duplicate ref", "HND-1", []string{handoffPostReference, handoffPostReference}, "JRN-1", at},
		{"missing journal", "HND-1", []string{handoffPostReference}, "", at},
		{"missing time", "HND-1", []string{handoffPostReference}, "JRN-1", time.Time{}},
	}
	for _, tc := range ackCases {
		t.Run("ack "+tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := filing.BuildLiabilityHandoffAcknowledged(tc.handoff, tc.refs, tc.journal, tc.when); !errors.Is(err, domain.ErrMalformedPayload) {
				t.Fatalf("BuildLiabilityHandoffAcknowledged = %v, want %v", err, domain.ErrMalformedPayload)
			}
		})
	}
	refusedCases := []struct{ handoff, reason string }{
		{"", "reason"}, {"HND-1", ""},
	}
	for _, tc := range refusedCases {
		if _, err := filing.BuildLiabilityHandoffRefused(tc.handoff, tc.reason); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("BuildLiabilityHandoffRefused(%q, %q) = %v, want %v",
				tc.handoff, tc.reason, err, domain.ErrMalformedPayload)
		}
	}
}

func readRequested(raw []byte) error {
	_, err := filing.ReadLiabilityHandoffRequested(raw)
	return err
}

func readAcknowledged(raw []byte) error {
	_, err := filing.ReadLiabilityHandoffAcknowledged(raw)
	return err
}

func readRefused(raw []byte) error {
	_, err := filing.ReadLiabilityHandoffRefused(raw)
	return err
}

func replaceFixture(t *testing.T, raw, from, to string) string {
	t.Helper()
	if !strings.Contains(raw, `"`+from+`"`) {
		t.Fatalf("fixture does not contain %q", from)
	}
	return strings.Replace(raw, `"`+from+`"`, `"`+to+`"`, 1)
}

func decodeFixtureObject(t *testing.T, raw string) map[string]any {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal([]byte(raw), &object); err != nil {
		t.Fatal(err)
	}
	return object
}

func removeJSONField(t *testing.T, raw, field string) string {
	t.Helper()
	object := decodeFixtureObject(t, raw)
	delete(object, field)
	encoded, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func removeNestedField(t *testing.T, raw, parent, field string) string {
	t.Helper()
	object := decodeFixtureObject(t, raw)
	nested, ok := object[parent].(map[string]any)
	if !ok {
		t.Fatalf("fixture parent %q is not an object", parent)
	}
	delete(nested, field)
	encoded, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func replaceJSONValue(t *testing.T, raw, field, value string) string {
	t.Helper()
	object := decodeFixtureObject(t, raw)
	if _, present := object[field]; !present {
		t.Fatalf("fixture does not have field %q", field)
	}
	object[field] = json.RawMessage(value)
	encoded, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}
