package paper

import (
	"encoding/json"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
)

func TestF7mResolveSecondPassOnlyCellsAndEscapedPointers(t *testing.T) {
	t.Parallel()
	var content filing.ReturnDraftContent
	const pointer = "/schedules/a~1b/rows/2/t~0x"
	value := json.RawMessage(`"30.00"`)
	if err := applyCaptureChoice(&content, pointer, value); err != nil {
		t.Fatal(err)
	}
	rows := content.Schedules["a/b"]
	if len(rows) != 2 || rows[0] != nil || string(rows[1]["t~x"]) != string(value) {
		t.Fatalf("second pass row = %v", rows)
	}
	if err := applyCaptureChoice(&content, pointer, json.RawMessage(jsonNull)); err != nil || rows[1] != nil {
		t.Fatalf("blank choice = %v, %v", rows, err)
	}
	for _, invalid := range []string{"/unknown", "/schedules/items/rows/0/code"} {
		if err := applyCaptureChoice(&content, invalid, value); err == nil || len(content.Schedules) != 1 || rows[1] != nil {
			t.Fatalf("invalid pointer %s: %v, %v", invalid, content, err)
		}
	}
}
