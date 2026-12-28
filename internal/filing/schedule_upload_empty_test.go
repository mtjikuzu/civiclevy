package filing

import "testing"

func TestInsertStagedUploadRowsEmptyIsNoOp(t *testing.T) {
	t.Parallel()
	if err := insertStagedUploadRows(t.Context(), nil, "upload-empty", nil); err != nil {
		t.Fatalf("insertStagedUploadRows with no rows = %v, want nil", err)
	}
}
