package shell

// Host-independent pieces of the shell picker: the identity naming, the
// behavioral probe's verdict, and the resolve memo. The Windows side that
// spawns the probe lives in shell_windows.go.

import (
	"errors"
	"testing"
)

func TestDisplayName(t *testing.T) {
	for path, want := range map[string]string{
		`C:\Program Files\Git\bin\bash.exe`:                         "Git Bash",
		`C:\msys64\usr\bin\bash.exe`:                                "MSYS2 bash",
		`C:\cygwin64\bin\bash.exe`:                                  "Cygwin bash",
		`C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`: "PowerShell",
		`/usr/bin/sh`:       "sh",
		`C:\tools\bash.exe`: "bash",
	} {
		if got := displayName(path); got != want {
			t.Errorf("displayName(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestProbeVerdict(t *testing.T) {
	if !probeVerdict([]byte("native\n"), nil) {
		t.Error("a native shell prints 'native' and must be accepted")
	}
	for name, tc := range map[string]struct {
		out []byte
		err error
	}{
		"WSL launcher answers with the distro name": {[]byte("Ubuntu"), nil},
		"the shim prints help":                      {[]byte("Usage: bash [options]"), nil},
		"the spawn failed":                          {nil, errors.New("exec: not found")},
		"empty output":                              {[]byte("  "), nil},
	} {
		if probeVerdict(tc.out, tc.err) {
			t.Errorf("%s: must be rejected", name)
		}
	}
}

func TestResolvedMemo(t *testing.T) {
	defer func(old func() (string, []string)) { resolveFn = old }(resolveFn)
	calls := 0
	resolveFn = func() (string, []string) {
		calls++
		return "fake-shell", []string{"-c"}
	}
	t.Setenv("PATH", "/one")
	t.Setenv("SystemRoot", "")
	for i := 0; i < 3; i++ {
		name, _ := resolved()
		if name != "fake-shell" {
			t.Fatalf("got %q", name)
		}
	}
	if calls != 1 {
		t.Fatalf("resolve called %d times for one environment, want 1", calls)
	}
	t.Setenv("PATH", "/two") // the suite (and users) change PATH — re-resolve
	resolved()
	if calls != 2 {
		t.Fatalf("PATH change must re-resolve: %d calls, want 2", calls)
	}
}
