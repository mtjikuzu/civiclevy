package filing

import (
	"encoding/json"
	"testing"
)

func TestF7kCheckResolvedBoxAndScheduleValues(t *testing.T) {
	t.Parallel()
	def, pack := f4iInternalDef(), f4iInternalPack()
	for _, tc := range []struct{ pointer, value, reason string }{
		{"/fields/total", `"30.00"`, ""},
		{"/fields/total", `"30.001"`, reasonFieldExcessPrecision},
		{"/fields/other", "false", reasonFieldUnknown},
		{"/schedules/rows/rows/1/flag", "false", ""},
		{"/schedules/rows/rows/2/status", `"invalid"`, reasonFieldNotAChoice},
		{"/schedules/rows/rows/2/other", "0", reasonFieldUnknown},
	} {
		value, issue := NormalizeImportedValue(def, pack, tc.pointer, json.RawMessage(tc.value))
		if tc.reason == "" {
			if issue != nil || string(value) != tc.value {
				t.Fatalf("%s got %s, %v", tc.pointer, value, issue)
			}
		} else if issue == nil || issue.Pointer != tc.pointer || issue.Reason != tc.reason || issue.Detail == "" {
			t.Fatalf("%s got %v, want %s", tc.pointer, issue, tc.reason)
		}
	}
	issues := ValidateImportedSchedules(def, pack, map[string]json.RawMessage{"rows": json.RawMessage(`[{"flag":1}]`)})
	if len(issues) != 1 || issues[0].Pointer != "/schedules/rows/rows/1/flag" || issues[0].Reason != reasonFieldWrongType {
		t.Fatalf("bad schedule = %+v", issues)
	}
}
