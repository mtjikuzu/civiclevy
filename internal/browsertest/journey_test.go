package browsertest

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestJourneyRecoversFromBridgeBindRaceBeforeRunningScript(t *testing.T) {
	t.Parallel()
	var calls []string
	var boundPort string
	Run(t, "example", "script", func(env []string, input string, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		port := driverPort(env)
		if len(calls) == 1 {
			return []byte("Bridge for session exited with code 48 before becoming ready on port " + port), errors.New("exit status 1")
		}
		if boundPort == "" {
			boundPort = port
		}
		if port == "" || port != boundPort {
			t.Fatalf("driver switched from %s to %s", boundPort, port)
		}
		if args[0] == "run" && !strings.HasSuffix(input, "\nscript") {
			t.Fatalf("unexpected script %q", input)
		}
		return []byte("journey passed"), nil
	})
	want := []string{"start", "start", "pages", "selectpage 1", "resize 320 720", "run", "stop"}
	if !slices.Equal(calls, want) {
		t.Fatalf("commands = %v, want %v", calls, want)
	}
}

func TestBindConflictRejectsOtherFailures(t *testing.T) {
	t.Parallel()
	failed := errors.New("driver failed")
	collision := []byte("exited with code 48 before becoming ready on port 12345")
	if bindConflict("start", []byte("exited with code 1"), failed) ||
		bindConflict("start", collision, nil) || bindConflict("run", collision, failed) {
		t.Fatal("only a failed bridge bind can be retried")
	}
}

func driverPort(env []string) string {
	for _, setting := range slices.Backward(env) {
		if port, ok := strings.CutPrefix(setting, "CHROME_DEVTOOLS_AXI_PORT="); ok {
			return port
		}
	}
	return ""
}

func TestDriverCommandUsesIsolatedSession(t *testing.T) {
	t.Parallel()
	env := driverEnv("example", "12345")
	for _, setting := range []string{
		"CHROME_DEVTOOLS_AXI_SESSION=example",
		"CHROME_DEVTOOLS_AXI_PORT=12345",
		"CHROME_DEVTOOLS_AXI_IDLE_TIMEOUT_MS=60000",
	} {
		if !slices.Contains(env, setting) {
			t.Errorf("missing driver setting %q", setting)
		}
	}
}
