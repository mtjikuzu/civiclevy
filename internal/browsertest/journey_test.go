package browsertest

import (
	"errors"
	"io"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestJourneyRecoversFromBridgeBindRaceBeforeRunningScript(t *testing.T) {
	t.Parallel()
	var calls []string
	var boundPort string
	journey(t, "example", "script", func(cmd *exec.Cmd) ([]byte, error) {
		calls = append(calls, strings.Join(cmd.Args[1:], " "))
		port := driverPort(cmd)
		if len(calls) == 1 {
			return []byte("Bridge for session exited with code 48 before becoming ready on port " + port), errors.New("exit status 1")
		}
		if boundPort == "" {
			boundPort = port
		}
		if port == "" || port != boundPort {
			t.Fatalf("driver switched from %s to %s", boundPort, port)
		}
		if cmd.Args[1] == "run" {
			input, err := io.ReadAll(cmd.Stdin)
			if err != nil || string(input) != "script" {
				t.Fatalf("unexpected script %q, err %v", input, err)
			}
		}
		return []byte("journey passed"), nil
	})
	want := []string{"start", "start", "pages", "selectpage 1", "resize 320 720", "run", "stop"}
	if !slices.Equal(calls, want) {
		t.Fatalf("commands = %v, want %v", calls, want)
	}
}

func driverPort(cmd *exec.Cmd) string {
	for _, setting := range cmd.Environ() {
		if port, ok := strings.CutPrefix(setting, "CHROME_DEVTOOLS_AXI_PORT="); ok {
			return port
		}
	}
	return ""
}

func TestDriverCommandUsesIsolatedSession(t *testing.T) {
	t.Parallel()
	cmd := exec.CommandContext(t.Context(), driver, "start")
	configureDriver(cmd, "example", "12345")
	for _, setting := range []string{
		"CHROME_DEVTOOLS_AXI_SESSION=example",
		"CHROME_DEVTOOLS_AXI_PORT=12345",
		"CHROME_DEVTOOLS_AXI_IDLE_TIMEOUT_MS=60000",
	} {
		if !slices.Contains(cmd.Environ(), setting) {
			t.Errorf("missing driver setting %q", setting)
		}
	}
}
