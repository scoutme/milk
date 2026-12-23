package aider

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/config"
)

func requireSh(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available for token_cmd / fake binary tests")
	}
}

func TestResolveAPIKey(t *testing.T) {
	requireSh(t)
	cases := []struct {
		name string
		ac   config.AgentConfig
		want string
	}{
		{"literal key, no cmd", config.AgentConfig{APIKey: "sk-lit"}, "sk-lit"},
		// printf, not `echo -n`: POSIX leaves echo's -n handling
		// implementation-defined — macOS sh (bash in POSIX mode) prints the
		// literal "-n", which failed TestResolveAPIKey on the macos runner.
		{"token_cmd wins", config.AgentConfig{APIKey: "sk-lit", TokenCmd: "printf from-cmd"}, "from-cmd"},
		{"token_cmd failure falls back", config.AgentConfig{APIKey: "sk-lit", TokenCmd: "exit 3"}, "sk-lit"},
		{"token_cmd empty output falls back", config.AgentConfig{APIKey: "sk-lit", TokenCmd: "printf ''"}, "sk-lit"},
		{"no key at all", config.AgentConfig{}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := resolveAPIKey(c.ac); got != c.want {
				t.Errorf("resolveAPIKey = %q, want %q", got, c.want)
			}
		})
	}
}

func TestNewArgBuilderDefaults(t *testing.T) {
	b := newArgBuilder(config.AgentConfig{})
	if b.bin != "aider" {
		t.Errorf("default bin = %q, want aider", b.bin)
	}
	b = newArgBuilder(config.AgentConfig{Bin: "/opt/aider", Model: "gpt-x", URL: "http://v1", ExtraArgs: []string{"--foo"}})
	if b.bin != "/opt/aider" || b.model != "gpt-x" || b.apiBase != "http://v1" {
		t.Errorf("builder = %+v", b)
	}
	if len(b.extraArgs) != 1 {
		t.Errorf("extraArgs = %v", b.extraArgs)
	}
}

func TestBaseArgs(t *testing.T) {
	inRepo := inGitRepo() // the test cwd may or may not be a git repo
	b := &argBuilder{
		bin:       "aider",
		model:     "m1",
		apiBase:   "http://base",
		extraArgs: []string{"--foo bar", "--baz"},
	}
	args := b.BaseArgs()
	joined := strings.Join(args, " ")
	for _, want := range []string{"--yes-always", "--no-pretty", "--no-auto-commits", "--edit-format", "diff",
		"--model m1", "--openai-api-base http://base", "--map-tokens 2048", "--max-chat-history-tokens 4096",
		"--map-refresh files", "--no-show-model-warnings", "--foo bar", "--baz"} {
		if !strings.Contains(joined, want) {
			t.Errorf("BaseArgs missing %q in %q", want, joined)
		}
	}
	if strings.Contains(joined, "--no-git") == inRepo {
		t.Errorf("--no-git presence = %v (cwd inGitRepo=%v)", !inRepo, inRepo)
	}
	// saneDefaults must precede extra args so user config can override them.
	if strings.Index(joined, "--map-tokens") > strings.Index(joined, "--foo") {
		t.Errorf("saneDefaults applied after extraArgs: %q", joined)
	}

	// Minimal builder: no model/apiBase → those flags omitted.
	small := (&argBuilder{bin: "aider"}).BaseArgs()
	sj := strings.Join(small, " ")
	if strings.Contains(sj, "--model") || strings.Contains(sj, "--openai-api-base") {
		t.Errorf("unexpected flags in minimal BaseArgs: %q", sj)
	}
}

func TestExtractFilePaths(t *testing.T) {
	// The path regex anchors on a word boundary, so matches are cwd-relative;
	// chdir into the temp dir to make relative paths stat-able.
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.MkdirAll("src", 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"src/alpha.go", "src/beta.go"} {
		if err := os.WriteFile(p, []byte("package x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	text := "edit src/alpha.go and src/alpha.go and src/beta.go:42 plus src/ghost.go and plainwords"
	got := extractFilePaths(text)
	joined := strings.Join(got, ",")
	if !strings.Contains(joined, "src/alpha.go") || !strings.Contains(joined, "src/beta.go") {
		t.Errorf("paths = %v, want the two existing files", got)
	}
	// Dedup: alpha.go mentioned twice (once with a line suffix).
	if len(got) != 2 {
		t.Errorf("paths = %v, want exactly 2 unique existing files", got)
	}
	// Nonexistent paths filtered out.
	for _, p := range got {
		if strings.Contains(p, "ghost") {
			t.Errorf("nonexistent path leaked: %s", p)
		}
	}
}

func TestFirstAndResumeArgs(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.MkdirAll("src", 0o755); err != nil {
		t.Fatal(err)
	}
	target := "src/main.go"
	if err := os.WriteFile(target, []byte("package main"), 0o644); err != nil {
		t.Fatal(err)
	}
	b := &argBuilder{bin: "aider"}
	ctxFile := filepath.Join(dir, "ctx.txt")
	prompt := "update " + target + " please"

	args := b.FirstArgs("sid1", prompt, []string{ctxFile})
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--read "+ctxFile) {
		t.Errorf("missing --read context file: %q", joined)
	}
	if !strings.Contains(joined, "--file "+target) {
		t.Errorf("missing --file for prompt path: %q", joined)
	}
	if args[len(args)-2] != "--message" || args[len(args)-1] != prompt {
		t.Errorf("prompt must be last via --message: %v", args)
	}
	// ResumeArgs is identical (aider is stateless per-turn).
	res := b.ResumeArgs("sid1", prompt, []string{ctxFile})
	if strings.Join(res, "|") != strings.Join(args, "|") {
		t.Errorf("ResumeArgs = %v, want same as FirstArgs", res)
	}
}

func TestEnvStrip(t *testing.T) {
	got := (&argBuilder{}).EnvStrip()
	want := map[string]bool{"ANTHROPIC_API_KEY": true, "OPENAI_API_KEY": true}
	if len(got) != len(want) {
		t.Fatalf("EnvStrip = %v", got)
	}
	for _, k := range got {
		if !want[k] {
			t.Errorf("unexpected strip %q", k)
		}
	}
}

func TestPing(t *testing.T) {
	requireSh(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "aider")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := (&argBuilder{bin: bin}).Ping(); err != nil {
		t.Errorf("Ping(fake aider) = %v, want nil", err)
	}
	bad := &argBuilder{bin: filepath.Join(dir, "nope")}
	err := bad.Ping()
	if err == nil || !strings.Contains(err.Error(), "not available") {
		t.Errorf("Ping(missing) = %v, want 'not available'", err)
	}
}

func TestNewAgent(t *testing.T) {
	// With and without an API key — New only branches on the key being set.
	a := New(config.AgentConfig{APIKey: "sk-x"})
	if a == nil || a.SupportsNativeMCP() {
		t.Errorf("aider agent must exist and have no native MCP")
	}
	b := New(config.AgentConfig{})
	if b == nil {
		t.Fatal("New returned nil")
	}
}
