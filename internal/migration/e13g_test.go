package migration

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestE13gDeceasedTINRejectedAtPreviewAndImport(t *testing.T) {
	t.Parallel()
	const forbidden = "ERR_TIN_REUSE_FORBIDDEN"
	for _, tc := range []struct{ name, previewReason string }{
		{"reserved before preview", forbidden},
		{"death after preview", ReasonAlreadyRegistered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newTestEnv(t)
			rows := e.inputs(t, 1)
			tin := *rows[0].TIN
			seedRegisteredTIN(t, e.store, tin)
			const death = "UPDATE taxpayer SET status='deceased', archived_at=now()"
			if tc.previewReason == forbidden {
				e.executeSQL(t, death)
			}
			preview := e.postBatch(t, stageURL, tokenMakerA, jsonBatch(t, rows), 200)
			assertTINPreview(t, preview, tc.previewReason)
			if tc.previewReason == ReasonAlreadyRegistered {
				e.executeSQL(t, death)
			}
			commit := e.postBatch(t, importURL, tokenMakerA, commitBody, 200)
			assertTINImportRefused(t, commit, forbidden)
			assertTINPrivacy(t, preview+commit, tin)
			e.checkSQL(t, "SELECT count(*)=1 AND bool_and(party='secret-party' AND status='deceased') FROM taxpayer")
			e.checkSQL(t, "SELECT count(*)=0 FROM identity_record")
		})
	}
}

func assertTINPreview(t *testing.T, preview, reason string) {
	t.Helper()
	var result PreviewResult
	if err := json.Unmarshal([]byte(preview), &result); err != nil {
		t.Fatal(err)
	}
	if result.Failed != 1 || len(result.Issues) != 1 || result.Issues[0].Reason != reason || result.Issues[0].Field != FieldTIN {
		t.Errorf("unexpected preview: %s", preview)
	}

}
func assertTINImportRefused(t *testing.T, commit, forbidden string) {
	t.Helper()
	var out ImportResult
	if err := json.Unmarshal([]byte(commit), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Rows) != 1 || out.Rows[0].Status != StatusFailed || out.Rows[0].Reference != "" {
		t.Fatalf("unexpected import status: %s", commit)
	}
	issues := out.Rows[0].Issues
	if len(issues) != 1 || issues[0].Reason != forbidden || issues[0].Row != 1 || issues[0].Field != FieldTIN {
		t.Errorf("unexpected import: %s", commit)
	}

}
func assertTINPrivacy(t *testing.T, response, tin string) {
	t.Helper()
	for _, private := range []string{"secret", tin, "deceased"} {
		if strings.Contains(response, private) {
			t.Error("response exposed reserved record")
		}
	}

}
