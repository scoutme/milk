//go:build windows

package shell

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fakeExe(t *testing.T, elem ...string) string {
	t.Helper()
	p := filepath.Join(elem...)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// fakeProbes marks every candidate native: the fixtures are empty files, so
// the real spawn-based probe would reject them all. Dedicated tests below
// exercise the probe decision itself.
func fakeProbes(t *testing.T, verdict bool, count *int) {
	t.Helper()
	prev := probeNative
	probeNative = func(string) bool {
		if count != nil {
			*count++
		}
		return verdict
	}
	t.Cleanup(func() { probeNative = prev })
}

func TestCommand_Windows(t *testing.T) {
	fakeProbes(t, true, nil)
	root := t.TempDir()
	t.Setenv("SystemRoot", filepath.Join(root, "Windows"))
	wsl := filepath.Dir(fakeExe(t, root, "Windows", "System32", "bash.exe"))
	store := filepath.Dir(fakeExe(t, root, "Microsoft", "WindowsApps", "bash.exe"))
	msys := fakeExe(t, root, "msys64", "usr", "bin", "bash.exe")
	gitCmd := filepath.Dir(fakeExe(t, root, "Git", "cmd", "git.exe"))
	gitBash := fakeExe(t, root, "Git", "bin", "bash.exe")

	for name, tc := range map[string]struct {
		path []string
		want string
	}{
		"real bash behind the WSL launchers":    {[]string{wsl, store, filepath.Dir(msys)}, msys},
		"Git for Windows with only git on PATH": {[]string{wsl, gitCmd}, gitBash},
		"only the WSL launchers":                {[]string{wsl, store}, "powershell.exe"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("PATH", strings.Join(tc.path, ";"))
			cmd := Command(context.Background(), "echo hi")
			if cmd.Args[0] != tc.want || cmd.Args[len(cmd.Args)-1] != "echo hi" {
				t.Fatalf("got %v, want shell %q", cmd.Args, tc.want)
			}
			// Restored from the pre-#619 shellexec test: a bash invocation
			// must carry -c before the script.
			if tc.want != "powershell.exe" && cmd.Args[len(cmd.Args)-2] != "-c" {
				t.Fatalf("bash invocation must carry -c: %v", cmd.Args)
			}
			if fallback := tc.want == "powershell.exe"; (Note() != "") != fallback {
				t.Fatalf("Note() = %q, fallback = %v", Note(), fallback)
			}
		})
	}
}

// Restored from the pre-#619 shellexec test: a lookup miss must be "".
func TestOnPath_MissingBinary(t *testing.T) {
	if got := onPath("definitely-not-a-real-binary-xyz"); got != "" {
		t.Errorf("onPath(missing) = %q, want empty", got)
	}
}

// The Git-bash ancestor walk is capped at two levels: a stray bash further
// up the tree (an unrelated <root>\bin\bash.exe) must not be adopted.
func TestPosixShell_WalkDepthCap(t *testing.T) {
	fakeProbes(t, true, nil)
	root := t.TempDir()
	t.Setenv("SystemRoot", filepath.Join(root, "Windows"))
	fakeExe(t, root, "bin", "bash.exe") // four levels above git — out of reach
	gitCmd := filepath.Dir(fakeExe(t, root, "deep", "deeper", "cmd", "git.exe"))
	t.Setenv("PATH", gitCmd)
	if p := posixShell(); p != "" {
		t.Errorf("posixShell = %q, want empty (the only bash is out of walk reach)", p)
	}
}

// A walk candidate that is a Windows-provided stub is skipped, exactly like
// a PATH hit would be.
func TestPosixShell_WalkSkipsStub(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SystemRoot", filepath.Join(root, "bin")) // the stray shim sits under it
	fakeExe(t, root, "bin", "bash.exe")
	gitCmd := filepath.Dir(fakeExe(t, root, "Git", "cmd", "git.exe"))
	t.Setenv("PATH", gitCmd)
	if p := posixShell(); p != "" {
		t.Errorf("posixShell = %q, want empty (the only bash is a stub)", p)
	}
}

// The behavioral probe is what catches a shim the path heuristic cannot see
// (or a lost SystemRoot): a candidate the probe rejects is skipped and the
// scan continues to the next one.
func TestOnPath_ProbeRejectsContinues(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SystemRoot", filepath.Join(root, "Windows"))
	a := filepath.Dir(fakeExe(t, root, "aa", "bash.exe"))
	b := filepath.Dir(fakeExe(t, root, "bb", "bash.exe"))
	t.Setenv("PATH", a+";"+b)

	probed := 0
	prev := probeNative
	probeNative = func(p string) bool {
		probed++
		return filepath.Dir(p) == b // the first candidate fails the probe
	}
	t.Cleanup(func() { probeNative = prev })

	if got := onPath("bash.exe"); got != filepath.Join(b, "bash.exe") {
		t.Fatalf("probe-rejected candidate must fall through to the next, got %q", got)
	}
	if probed != 2 {
		t.Fatalf("probed %d candidates, want 2", probed)
	}

	probeNative = func(string) bool { return false }
	if got := onPath("bash.exe"); got != "" {
		t.Fatalf("both candidates probe-rejected, got %q", got)
	}
}

// The known stubs are filtered by path BEFORE any spawn: asking the WSL
// launcher anything at all would run it.
func TestOnPath_StubsAreNeverProbed(t *testing.T) {
	probed := 0
	fakeProbes(t, true, &probed)
	root := t.TempDir()
	t.Setenv("SystemRoot", filepath.Join(root, "Windows"))
	wsl := filepath.Dir(fakeExe(t, root, "Windows", "System32", "bash.exe"))
	store := filepath.Dir(fakeExe(t, root, "Microsoft", "WindowsApps", "bash.exe"))
	t.Setenv("PATH", wsl+";"+store)
	if got := onPath("bash.exe"); got != "" {
		t.Fatalf("stub-only PATH must find nothing, got %q", got)
	}
	if probed != 0 {
		t.Fatalf("stub candidates were spawned %d times, want 0", probed)
	}
}

// Describe names the shell the pane picked.
func TestDescribe(t *testing.T) {
	fakeProbes(t, true, nil)
	root := t.TempDir()
	t.Setenv("SystemRoot", filepath.Join(root, "Windows"))
	msys := fakeExe(t, root, "msys64", "usr", "bin", "bash.exe")
	t.Setenv("PATH", filepath.Dir(msys))
	if d := Describe(); d != "MSYS2 bash ("+msys+")" {
		t.Errorf("Describe() = %q", d)
	}
	t.Setenv("PATH", filepath.Join(root, "none"))
	if d := Describe(); d == "" || d[:10] != "PowerShell" {
		t.Errorf("Describe() without a POSIX shell = %q, want PowerShell…", d)
	}
}
