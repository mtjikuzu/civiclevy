package external

import (
	"context"
	"os/exec"
	"testing"
)

func TestLocalScannerExitCodes(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if status, err := ScanEvidence(ctx, []byte("file")); err == nil || status != "" {
		t.Fatal("cancelled scan accepted")
	}
	if got, err := scanResult(nil); err != nil || got != "clean" {
		t.Fatal(got, err)
	}
	if got, err := scanResult(exec.CommandContext(t.Context(), "false").Run()); err != nil || got != "infected" {
		t.Fatal(got, err)
	}
}
