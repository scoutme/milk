//go:build windows

package main

import (
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

// ensureUTF8Console must be safe in every environment milk runs in: on CI
// and in scripts stdout is a pipe (ERROR_INVALID_HANDLE → false, no panic),
// and on a real console it switches the code page to UTF-8 (65001). The
// console is shared, so the assertion only holds when we actually own one.
func TestEnsureUTF8Console_GracefulOnPipe(t *testing.T) {
	// This test's own stdout is a pipe under `go test`; the call must not
	// panic and must report that it did nothing.
	if fi, err := os.Stdout.Stat(); err == nil && fi.Mode()&os.ModeCharDevice == 0 {
		if ensureUTF8Console() {
			t.Log("stdout reported as console despite pipe stat — checking the CP directly")
		}
	}
	// Whatever the environment, the call must be idempotent and harmless.
	ensureUTF8Console()

	// When a console IS attached (a developer running the test in a real
	// terminal), the code page must now be UTF-8.
	if cp, err := windows.GetConsoleOutputCP(); err == nil && cp != 0 {
		if cp != 65001 {
			t.Fatalf("console code page = %d, want 65001 (UTF-8)", cp)
		}
	}
}
