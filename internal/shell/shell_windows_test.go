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

func TestCommand_Windows(t *testing.T) {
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
