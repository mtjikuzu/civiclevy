// Package browsertest drives keyboard journeys in isolated Chrome sessions.
package browsertest

import (
	"crypto/rand"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Run checks a journey at a narrow viewport using the real browser.
func Run(t *testing.T, script string) {
	t.Helper()
	if _, err := exec.LookPath("chrome-devtools-axi"); err != nil {
		if os.Getenv("CI") == "true" {
			t.Fatal(err)
		}
		t.Skip("Install chrome-devtools-axi to run the browser journeys locally")
		return
	}
	session := "CHROME_DEVTOOLS_AXI_SESSION=" + rand.Text()
	browser := func(t *testing.T, cmd *exec.Cmd) string {
		t.Helper()
		cmd.Env = append(os.Environ(), session, "CHROME_DEVTOOLS_AXI_IDLE_TIMEOUT_MS=60000")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("browser %v: %v %s", cmd.Args, err, out)
		}
		return string(out)
	}
	const driver = "chrome-devtools-axi"
	ctx := t.Context()
	browser(t, exec.CommandContext(ctx, driver, "pages"))
	defer browser(t, exec.CommandContext(ctx, driver, "stop"))
	browser(t, exec.CommandContext(ctx, driver, "selectpage", "1"))
	browser(t, exec.CommandContext(ctx, driver, "resize", "320", "720"))
	journey := exec.CommandContext(ctx, driver, "run")
	journey.Stdin = strings.NewReader(script)
	if out := browser(t, journey); !strings.Contains(out, "journey passed") {
		t.Fatal(out)
	}
}
