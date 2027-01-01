package mcpauth

import (
	"os/exec"
	"runtime"
)

// execCommand is exec.Command behind a seam so tests can assert the opener
// command that would run without ever spawning a real browser — the old
// test launched the genuine platform opener and popped an about:blank tab
// on every desktop test run (Windows, macOS and Linux alike).
var execCommand = exec.Command

// openURLCommand returns the platform opener (name, args) for goos. It is
// split out of OpenURL so tests can cover every platform's command on any
// host, not just the one running the test. The nouns are a table keyed by
// GOOS with a "" default entry (the cmd/milk/goos_defaults.go convention);
// url is appended as the final argument on every platform.
var openURLCommands = map[string]struct {
	name string
	args []string
}{
	"":        {name: "xdg-open"},
	"darwin":  {name: "open"},
	"windows": {name: "cmd", args: []string{"/c", "start", ""}},
}

func openURLCommand(goos, url string) (string, []string) {
	c, ok := openURLCommands[goos]
	if !ok {
		c = openURLCommands[""]
	}
	return c.name, append(append([]string(nil), c.args...), url)
}

// OpenURL best-effort opens url in the system's default browser. It never
// blocks the caller — the launched process is not waited on — and errors
// (e.g. no display, missing opener binary) are returned but expected to be
// non-fatal: the caller should also print the URL for manual use.
func OpenURL(url string) error {
	name, args := openURLCommand(runtime.GOOS, url)
	return execCommand(name, args...).Start()
}
