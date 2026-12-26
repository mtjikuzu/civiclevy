package paper

import (
	"encoding/json"
	"net/http"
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

func TestF7mFinalPassRollsBackIfObligationNoLongerAwaitsCapture(t *testing.T) {
	t.Parallel()
	env := f7jNewEnv(t, nil)
	document := f7jAllocatedDoc(t, env)
	f7jSave(t, env, f7iOfficer(f7iCaptureA, "A"), document, f7jFields())
	if _, err := env.st.Exec(t.Context(), `UPDATE obligation SET filed_return='already-filed'
		WHERE reference=(SELECT obligation FROM paper_document WHERE reference=$1)`, document); err != nil {
		t.Fatal(err)
	}
	before := f7jSnapshot(t, env)
	rec := f7jPost(t, env.handler, f7iOfficer(f7iCaptureB, "A"), document, f7jBody(t, f7jFields()))
	f7jAssertRefusal(t, env, before, rec, http.StatusConflict, "/obligation", "invalid_state")
	var count int
	if err := env.st.QueryRow(t.Context(), `SELECT count(*) FROM return_version`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("versions after refused capture = %d, want none: %v", count, err)
	}
}
