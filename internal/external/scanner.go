package external

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"time"
)

// ScanEvidence streams one attachment to local ClamAV without staging a file.
func ScanEvidence(ctx context.Context, data []byte) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/clamscan", "--no-summary", "--alert-exceeds-max=yes", "-")
	cmd.Stdin = bytes.NewReader(data)
	return scanResult(cmd.Run())
}

func scanResult(err error) (string, error) {
	var exit *exec.ExitError
	switch {
	case err == nil:
		return "clean", nil
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return "infected", nil
	default:
		return "", err
	}
}
