package filing

import (
	"encoding/json"
	"testing"
)

func TestReturnContentFieldsParsesAndRejectsMalformedContent(t *testing.T) {
	t.Parallel()
	fields, err := returnContentFields([]byte(`{"fields":{"box_01_std_sales":1000000}}`))
	if err != nil || fields["box_01_std_sales"].String() != "1000000" {
		t.Fatalf("return content fields = %+v, %v", fields, err)
	}
	for _, content := range [][]byte{nil, []byte(`not-json`), []byte(`{"fields":{"box_01_std_sales":"text"}}`)} {
		if _, err := returnContentFields(content); err == nil {
			t.Fatalf("return content %q parsed", content)
		}
	}
	missing, err := returnMinorField(map[string]json.Number{}, returnTurnoverField)
	if err != nil || missing != nil {
		t.Fatalf("missing field = %v, %v", missing, err)
	}
	if _, err := returnMinorField(map[string]json.Number{
		returnTurnoverField: json.Number(`"text"`),
	}, returnTurnoverField); err == nil {
		t.Fatal("non-numeric return field parsed")
	}
}
