package main

// Coverage top-up for the cmd/milk command layer: interactive.go slash
// handlers, completion.go tab-completion, dispatch.go session bookkeeping
// helpers and status.go rendering — all driven headless (no TUI, no network).

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/mcp"
	"github.com/scoutme/milk/internal/session"
	"github.com/scoutme/milk/internal/testutil"
)

// topupState builds a sandboxed interactiveState for the host-neutral
// handlers in interactive.go (they take *interactiveState, not a model).
func topupState(t *testing.T) *interactiveState {
	t.Helper()
	testutil.SandboxHome(t)
	dir := t.TempDir()
	sess, err := session.New(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	return &interactiveState{sess: sess, cwd: dir, notifier: nil, cfg: config.Config{}}
}

// --- interactive.go: handleSlashCommand ------------------------------------

func TestTopupC2HandleSlashCommand(t *testing.T) {
	m := newCmdTestModel(t)
	st := m.st

	// Exit verbs.
	if exit, _, out := handleSlashCommand("/exit", "", st); !exit || out != "" {
		t.Errorf("/exit = (%v, %q), want exit", exit, out)
	}
	if exit, _, _ := handleSlashCommand("/quit", "", st); !exit {
		t.Error("/quit must exit")
	}

	// /help with an attached prompt warns and drops the prompt; bare /help
	// renders the help text.
	_, dispatch, out := handleSlashCommand("/help", "extra text", st)
	if dispatch != "" || !strings.Contains(out, "does not accept a prompt") {
		t.Errorf("/help with prompt = (%q, %q), want the ignored-prompt warning", dispatch, out)
	}
	_, _, out = handleSlashCommand("/help", "", st)
	if !strings.Contains(out, "/help") || strings.Contains(out, "does not accept a prompt") {
		t.Errorf("/help bare = %q, want help text without warning", out)
	}

	// /paste probes the clipboard (never executed beyond the notice).
	_, _, out = handleSlashCommand(cmdPaste, "an image", st)
	if !strings.Contains(out, "probing clipboard") {
		t.Errorf("/paste = %q, want the probe notice", out)
	}

	// /learn: usage without a fact, no-store notice without a store.
	_, _, out = handleSlashCommand(cmdLearn, "", st)
	if !strings.Contains(out, "usage: /learn") {
		t.Errorf("/learn bare = %q, want usage", out)
	}
	_, _, out = handleSlashCommand(cmdLearn, "the sky is blue", st)
	if !strings.Contains(out, "memory store not available") {
		t.Errorf("/learn without store = %q, want the no-store notice", out)
	}

	// /otel subcommands (headless: trim/off/on/debug operate on files/config).
	for _, sub := range []string{"", "trim", "off", "on", "debug enable", "debug disable"} {
		_, _, out = handleSlashCommand(cmdOtel, sub, st)
		if strings.TrimSpace(out) == "" {
			t.Errorf("/otel %q produced no output", sub)
		}
	}

	// /usage and /metrics render from the (sandboxed) otel dir.
	_, _, out = handleSlashCommand(cmdUsage, "", st)
	if strings.TrimSpace(out) == "" {
		t.Error("/usage produced no output")
	}
	_, _, out = handleSlashCommand(cmdMetrics, "", st)
	if strings.TrimSpace(out) == "" {
		t.Error("/metrics produced no output")
	}

	// /memory without a store.
	_, _, out = handleSlashCommand(cmdMemory, "", st)
	if !strings.Contains(out, "memory store not available") {
		t.Errorf("/memory without store = %q, want the no-store notice", out)
	}

	// /export: json of the current session, and to a file.
	_, _, out = handleSlashCommand(cmdExport, "json", st)
	if !strings.Contains(out, `"`) {
		t.Errorf("/export json = %q, want JSON content", out)
	}
	exportPath := filepath.Join(t.TempDir(), "export.txt")
	_, _, out = handleSlashCommand(cmdExport, exportPath, st)
	if !strings.Contains(out, "session exported to") {
		t.Errorf("/export file = %q, want the export notice", out)
	}

	// /escalate: bare pin, fresh without/with a message, inline prompt.
	st.forceEscalate = false
	_, dispatch, out = handleSlashCommand(cmdEscalate, "", st)
	if !st.stickyEscalate || dispatch != "" || !strings.Contains(out, "pinned to") {
		t.Errorf("/escalate bare: sticky=%v dispatch=%q out=%q", st.stickyEscalate, dispatch, out)
	}
	st.stickyEscalate = false
	st.sess.ForceFreshEscalation = false
	_, dispatch, out = handleSlashCommand(cmdEscalate, "fresh", st)
	if !st.sess.ForceFreshEscalation || !st.stickyEscalate || dispatch != "" || !strings.Contains(out, "fresh escalation context") {
		t.Errorf("/escalate fresh: force=%v sticky=%v dispatch=%q out=%q",
			st.sess.ForceFreshEscalation, st.stickyEscalate, dispatch, out)
	}
	st.stickyEscalate = false
	_, dispatch, out = handleSlashCommand(cmdEscalate, "fresh do it", st)
	if dispatch != "do it" || !st.forceEscalate || !strings.Contains(out, "fresh escalation context for this turn") {
		t.Errorf("/escalate fresh msg: dispatch=%q force=%v out=%q", dispatch, st.forceEscalate, out)
	}
	st.forceEscalate = false
	_, dispatch, out = handleSlashCommand(cmdEscalate, "hello there", st)
	if dispatch != "hello there" || !st.forceEscalate {
		t.Errorf("/escalate inline: dispatch=%q force=%v", dispatch, st.forceEscalate)
	}

	// /primary: bare pin (also resetting an escalation-waiting session) and
	// inline single-turn override.
	st.sess.ForceState(session.StateEscalationWaiting)
	_, dispatch, out = handleSlashCommand(cmdPrimary, "", st)
	if !st.stickyPrimary || st.forcePrimary || dispatch != "" || !strings.Contains(out, "pinned to") {
		t.Errorf("/primary bare: sticky=%v force=%v dispatch=%q out=%q", st.stickyPrimary, st.forcePrimary, dispatch, out)
	}
	if st.sess.State == session.StateEscalationWaiting {
		t.Error("/primary must reset ESCALATION_WAITING")
	}
	st.stickyPrimary = false
	_, dispatch, out = handleSlashCommand(cmdPrimary, "do this now", st)
	if dispatch != "do this now" || !st.forcePrimary {
		t.Errorf("/primary inline: dispatch=%q force=%v", dispatch, st.forcePrimary)
	}

	// /skip-permissions: status line, then on/off toggles.
	_, _, out = handleSlashCommand(cmdSkipPerms, "", st)
	if !strings.Contains(out, "dangerously_skip_permissions is off") {
		t.Errorf("/skip-perms status = %q, want the status line", out)
	}
	st.skipPermissions.Store(false)
	_, _, out = handleSlashCommand(cmdSkipPerms, "on", st)
	if !st.skipPermissions.Load() || !strings.Contains(out, "ON") {
		t.Errorf("/skip-perms on = (%v, %q), want the flag set", st.skipPermissions.Load(), out)
	}
	_, _, out = handleSlashCommand(cmdSkipPerms, "off", st)
	if st.skipPermissions.Load() || !strings.Contains(out, "OFF") {
		t.Errorf("/skip-perms off = (%v, %q), want the flag cleared", st.skipPermissions.Load(), out)
	}

	// Unknown command falls through to the help hint.
	_, _, out = handleSlashCommand("/frobnicate", "", st)
	if !strings.Contains(out, `unknown command "/frobnicate"`) {
		t.Errorf("unknown command = %q, want the unknown-command notice", out)
	}
}

// --- interactive.go: execColorize ------------------------------------------

func TestTopupC2ExecColorize(t *testing.T) {
	st := topupState(t)

	out := execColorize("", st)
	if !strings.Contains(out, "colorization mode:") {
		t.Errorf("bare execColorize = %q, want the mode line", out)
	}
	out = execColorize("frobnicate", st)
	if !strings.Contains(out, `unknown mode "frobnicate"`) {
		t.Errorf("bad mode = %q, want the unknown-mode notice", out)
	}
	out = execColorize("fenced", st)
	if !strings.Contains(out, "colorization set to") || st.cfg.Colorization != "fenced" {
		t.Errorf("set mode = %q cfg=%q, want the set notice and saved mode", out, st.cfg.Colorization)
	}
}

// --- interactive.go: execAgent / agentLine ---------------------------------

func TestTopupC2AgentLine(t *testing.T) {
	cases := []struct {
		name string
		ac   config.AgentConfig
		want []string
	}{
		{"local", config.AgentConfig{Name: "loc"}, []string{"none (local / no-auth)", "url:"}},
		{"cli", config.AgentConfig{Name: "claude", Provider: "claude-cli"}, []string{"claude CLI subprocess"}},
		{"bedrock-defaults", config.AgentConfig{Name: "b", Provider: "bedrock"}, []string{"AWS SigV4 (region: (unset), service: bedrock)"}},
		{"bedrock-set", config.AgentConfig{Name: "b", Provider: "bedrock", AWSRegion: "us-east-1", AWSService: "nova"}, []string{"AWS SigV4 (region: us-east-1, service: nova)"}},
		{"bearer-key", config.AgentConfig{Name: "p", Provider: "openai", APIKey: "sk-x", Headers: map[string]string{"a": "b"}}, []string{"key set", "1 extra header(s)"}},
		{"bearer-nokey", config.AgentConfig{Name: "p", Provider: "openai"}, []string{"key NOT set"}},
		{"unnamed", config.AgentConfig{Provider: "openai", APIKey: "k"}, []string{"primary agent"}},
	}
	for _, tc := range cases {
		got := agentLine("primary", tc.ac)
		for _, w := range tc.want {
			if !strings.Contains(got, w) {
				t.Errorf("agentLine(%s) = %q, want %q", tc.name, got, w)
			}
		}
	}

	// Full /agent status through the dispatcher.
	st := topupState(t)
	st.cfg.Agents = []config.AgentConfig{{Name: "loc"}, {Name: "claude", Provider: "claude-cli"}}
	st.cfg.Agent = "loc"
	out := execAgent(st)
	if !strings.Contains(out, "primary agent:") || !strings.Contains(out, "escalation agent:") {
		t.Errorf("execAgent = %q, want both agent lines", out)
	}
}

// --- interactive.go: /agent tool family ------------------------------------

func toolTestState(t *testing.T) *interactiveState {
	t.Helper()
	st := topupState(t)
	// Tool-agent entries must reference known agent names: EffectiveToolAgents
	// silently drops entries whose agent is not in the config.
	st.cfg = config.Config{
		Agent:      "alpha",
		Agents:     []config.AgentConfig{{Name: "alpha"}, {Name: "beta"}, {Name: "coder"}, {Name: "globtool"}},
		AgentTools: nil,
	}
	return st
}

func TestTopupC2AgentToolFamily(t *testing.T) {
	st := toolTestState(t)

	// List paths: empty active scope, empty global scope, unknown verb.
	if out := execAgentTool("", st); !strings.Contains(out, `no tool-agents configured for "alpha"`) {
		t.Errorf("bare list = %q, want the empty-scope notice", out)
	}
	if out := execAgentTool("list global", st); !strings.Contains(out, "no global tool-agents configured") {
		t.Errorf("global list = %q, want the empty-global notice", out)
	}
	if out := execAgentTool("frobnicate", st); !strings.Contains(out, "unknown subcommand: /agent tool frobnicate") {
		t.Errorf("unknown verb = %q, want the unknown-subcommand notice", out)
	}

	// Usage guards for the four mutating verbs.
	for _, sub := range []string{"enable", "disable", "remove"} {
		if out := execAgentTool(sub, st); !strings.Contains(out, "usage: /agent tool "+sub) {
			t.Errorf("%s without name = %q, want usage", sub, out)
		}
	}
	if out := execAgentTool("add coder", st); !strings.Contains(out, "usage: /agent tool add") {
		t.Errorf("add without description = %q, want usage", out)
	}

	// execAgentToolApply drives the four mutation verbs directly.
	out := execAgentToolApply("add", "coder", "coding helper", "", st)
	if !strings.Contains(out, `tool-agent "coder" added for agent "alpha"`) {
		t.Errorf("add for alpha = %q, want the per-scope outcome", out)
	}
	out = execAgentToolApply("add", "globtool", "global helper", "global", st)
	if !strings.Contains(out, `tool-agent "globtool" added`) {
		t.Errorf("add global = %q, want the global outcome", out)
	}
	// Duplicate add is rejected all-or-nothing.
	out = execAgentToolApply("add", "globtool", "dup", "global", st)
	if !strings.Contains(out, "already exists in global list") || !strings.Contains(out, "nothing applied") {
		t.Errorf("dup add = %q, want the duplicate rejection", out)
	}

	// List now shows both scopes with badges.
	out = execAgentTool("list", st)
	if !strings.Contains(out, "tool-agents for") || !strings.Contains(out, "coder") || !strings.Contains(out, "globtool") {
		t.Errorf("list after adds = %q, want both entries", out)
	}
	out = execAgentTool("list global", st)
	if !strings.Contains(out, "global tool-agents:") {
		t.Errorf("global list = %q, want the global heading", out)
	}

	// enable/disable on the global entry.
	out = execAgentToolApply("enable", "globtool", "", "global", st)
	if !strings.Contains(out, `tool-agent "globtool" enabled`) {
		t.Errorf("enable global = %q, want the outcome", out)
	}
	out = execAgentToolApply("disable", "globtool", "", "global", st)
	if !strings.Contains(out, `tool-agent "globtool" disabled`) {
		t.Errorf("disable global = %q, want the outcome", out)
	}
	// enable for an agent with no local override yet: the override is
	// created from the global entry.
	out = execAgentToolApply("enable", "globtool", "", "alpha", st)
	if !strings.Contains(out, `enabled for agent "alpha"`) {
		t.Errorf("enable for alpha = %q, want the agent-scope outcome", out)
	}
	// enable of a tool that exists nowhere is rejected.
	out = execAgentToolApply("enable", "ghost-tool", "", "alpha", st)
	if !strings.Contains(out, "not found — use /agent tool add first") || !strings.Contains(out, "nothing applied") {
		t.Errorf("enable missing = %q, want the rejection", out)
	}
	// remove from the agent scope.
	out = execAgentToolApply("remove", "coder", "", "alpha", st)
	if !strings.Contains(out, `tool-agent "coder" removed for agent "alpha"`) {
		t.Errorf("remove from alpha = %q, want the outcome", out)
	}
	// remove of a tool that is not in the scope is rejected.
	out = execAgentToolApply("remove", "coder", "", "alpha", st)
	if !strings.Contains(out, "not found for agent") {
		t.Errorf("remove missing = %q, want the rejection", out)
	}

	// Multi-value scope validation: global mixed into a list, unknown agent,
	// and a valid two-agent list.
	out = execAgentTool("enable globtool for global,alpha", st)
	if !strings.Contains(out, "is a scope, not an agent name") || !strings.Contains(out, "nothing applied") {
		t.Errorf("global-in-list = %q, want the scope-in-list rejection", out)
	}
	out = execAgentTool("enable globtool for ghost", st)
	if !strings.Contains(out, `agent "ghost" not found`) {
		t.Errorf("unknown scope = %q, want the not-found rejection", out)
	}
	out = execAgentTool("enable globtool for alpha,beta", st)
	if !strings.Contains(out, `enabled for agent "alpha"`) || !strings.Contains(out, `enabled for agent "beta"`) {
		t.Errorf("multi enable = %q, want both agent outcomes", out)
	}
}

// --- interactive.go: /mcp family -------------------------------------------

func TestTopupC2MCPDispatch(t *testing.T) {
	m := newCmdTestModel(t)
	st := m.st
	st.cfg.Agents = []config.AgentConfig{{Name: "alpha"}, {Name: "beta"}}
	st.cfg.Agent = "alpha"
	st.cfg.MCPServers = nil

	// Empty list + usage guards + auth/unknown verbs.
	if out := execMCP("", st, nil); !strings.Contains(out, "no MCP servers configured") {
		t.Errorf("bare /mcp = %q, want the empty-list notice", out)
	}
	for _, sub := range []string{"remove", "enable", "disable"} {
		if out := execMCP(sub, st, nil); !strings.Contains(out, "usage: /mcp "+sub) {
			t.Errorf("/mcp %s without name = %q, want usage", sub, out)
		}
	}
	if out := execMCP("auth", st, nil); !strings.Contains(out, "usage: /mcp auth") {
		t.Errorf("/mcp auth = %q, want the auth usage", out)
	}
	if out := execMCP("frobnicate", st, nil); !strings.Contains(out, "unknown subcommand: /mcp frobnicate") {
		t.Errorf("unknown /mcp verb = %q, want the unknown-subcommand notice", out)
	}
	// The explicit save-scope flag is consumed before dispatch.
	if out := execMCP("--global list", st, nil); !strings.Contains(out, "no MCP servers configured") {
		t.Errorf("--global list = %q, want the list output", out)
	}
	if st.saveScope != "global" {
		t.Errorf("saveScope = %q, want global from the flag", st.saveScope)
	}
	st.saveScope = ""

	// add: usage guard, insert, and update-in-place.
	if out := execMCP("add name=s1", st, nil); !strings.Contains(out, "usage: /mcp add") {
		t.Errorf("add without url = %q, want usage", out)
	}
	out := execMCP("add name=s1 url=http://127.0.0.1:9", st, nil)
	if !strings.Contains(out, `MCP server "s1" added`) {
		t.Errorf("add s1 = %q, want the added notice", out)
	}
	out = execMCP("add name=s1 url=http://127.0.0.1:9 transport=http", st, nil)
	if !strings.Contains(out, `MCP server "s1" updated`) {
		t.Errorf("re-add s1 = %q, want the updated notice", out)
	}

	// list with and without an agent filter (toolSets nil → no runtime state).
	out = execMCP("list", st, nil)
	if !strings.Contains(out, "MCP servers (1):") || !strings.Contains(out, "s1") {
		t.Errorf("list = %q, want the one-server listing", out)
	}
	out = execMCP("list alpha", st, nil)
	if !strings.Contains(out, `no MCP servers configured for agent "alpha"`) {
		t.Errorf("list alpha (unassigned) = %q, want the empty-agent notice", out)
	}

	// tools: unknown server, disabled server, and no servers for the agent.
	if out := execMCP("tools ghost", st, nil); !strings.Contains(out, `MCP server "ghost" not found`) {
		t.Errorf("tools ghost = %q, want the not-found notice", out)
	}
	if out := execMCP("tools", st, nil); !strings.Contains(out, "no MCP servers configured for primary agent") {
		t.Errorf("tools (no servers) = %q, want the empty notice", out)
	}
	if out := execMCP("disable s1", st, nil); !strings.Contains(out, `MCP server "s1" disabled`) {
		t.Errorf("disable s1 = %q, want the disabled notice", out)
	}
	if out := execMCP("tools s1", st, nil); !strings.Contains(out, `MCP server "s1" is disabled`) {
		t.Errorf("tools s1 disabled = %q, want the disabled notice", out)
	}
	if out := execMCP("enable ghost", st, nil); !strings.Contains(out, `MCP server "ghost" not found`) {
		t.Errorf("enable ghost = %q, want the not-found notice", out)
	}
	if out := execMCP("enable s1", st, nil); !strings.Contains(out, `MCP server "s1" enabled`) {
		t.Errorf("enable s1 = %q, want the enabled notice", out)
	}

	// assign / unassign: usage, invalid names, success, noop, unassign paths.
	if out := execMCP("assign s1", st, nil); !strings.Contains(out, "usage: /mcp assign") {
		t.Errorf("assign without for = %q, want usage", out)
	}
	if out := execMCP("assign ghost for alpha", st, nil); !strings.Contains(out, `MCP server "ghost" not found`) {
		t.Errorf("assign ghost = %q, want the not-found rejection", out)
	}
	if out := execMCP("assign s1 for ghost", st, nil); !strings.Contains(out, `agent "ghost" not found`) {
		t.Errorf("assign for ghost = %q, want the not-found rejection", out)
	}
	out = execMCP("assign s1 for alpha,beta", st, nil)
	if !strings.Contains(out, `MCP server "s1" assigned to agents "alpha", "beta"`) {
		t.Errorf("assign multi = %q, want the multi-agent outcome", out)
	}
	out = execMCP("assign s1 for alpha", st, nil)
	if !strings.Contains(out, `already assigned to agent "alpha"`) {
		t.Errorf("assign noop = %q, want the already-assigned outcome", out)
	}
	// list with an agent filter now renders the assigned server.
	out = execMCP("list alpha", st, nil)
	if !strings.Contains(out, "MCP servers for") || !strings.Contains(out, "s1") {
		t.Errorf("list alpha = %q, want the assigned server listed", out)
	}
	out = execMCP("unassign s1 for alpha", st, nil)
	if !strings.Contains(out, `unassigned from agent "alpha"`) {
		t.Errorf("unassign = %q, want the unassigned outcome", out)
	}
	out = execMCP("unassign s1 for alpha", st, nil)
	if !strings.Contains(out, `not assigned to agent "alpha"`) {
		t.Errorf("unassign noop = %q, want the not-assigned outcome", out)
	}

	// remove: found and missing.
	out = execMCP("remove s1", st, nil)
	if !strings.Contains(out, `MCP server "s1" removed`) {
		t.Errorf("remove s1 = %q, want the removed notice", out)
	}
	out = execMCP("remove s1", st, nil)
	if !strings.Contains(out, `MCP server "s1" not found`) {
		t.Errorf("remove again = %q, want the not-found notice", out)
	}
}

func TestTopupC2MCPReconnectAndToolsNoServers(t *testing.T) {
	st := topupState(t)
	st.cfg.Agents = []config.AgentConfig{{Name: "alpha"}}
	st.cfg.Agent = "alpha"

	// No live toolsets at all.
	if out := execMCPReconnect("", st, nil); !strings.Contains(out, "no live MCP connections") {
		t.Errorf("reconnect nil = %q, want the no-connections notice", out)
	}

	// A live toolset holding one never-connected client: no dead servers, and
	// a named reset still misses.
	ts := mcp.NewToolSet([]*mcp.Client{mcp.New(config.MCPServerConfig{Name: "s1", Transport: "http"})})
	toolSets := map[string]*mcp.ToolSet{"alpha": ts}
	out := execMCPReconnect("", st, toolSets)
	if !strings.Contains(out, "reconnect") {
		t.Errorf("reconnect all = %q, want a reconnect outcome", out)
	}
	out = execMCPReconnect("s1", st, toolSets)
	if !strings.Contains(out, `MCP server "s1"`) {
		t.Errorf("reconnect s1 = %q, want a server outcome", out)
	}
	out = execMCPReconnect("ghost", st, toolSets)
	if !strings.Contains(out, `MCP server "ghost" not found in any active toolset`) {
		t.Errorf("reconnect ghost = %q, want the not-found notice", out)
	}

	// Listing with live toolsets renders the runtime column (disconnected →
	// the default marker) and the disabled config marker.
	st.cfg.MCPServers = []config.MCPServerConfig{
		{Name: "s1", URL: "http://127.0.0.1:9", Transport: "http"},
		{Name: "s2", URL: "http://127.0.0.1:9", Transport: "sse", Enabled: boolPtr(false), Origin: "~/.claude.json"},
	}
	out = execMCP("list", st, toolSets)
	if !strings.Contains(out, "s1") || !strings.Contains(out, "disabled") {
		t.Errorf("list with toolsets = %q, want server lines with the disabled marker", out)
	}
	// stdio transport renders the command as the endpoint.
	st.cfg.MCPServers = append(st.cfg.MCPServers, config.MCPServerConfig{
		Name: "s3", Transport: "stdio", Command: "npx", Args: []string{"-y", "pkg"},
	})
	out = execMCPList("", st, toolSets)
	if !strings.Contains(out, "npx -y pkg") {
		t.Errorf("stdio list = %q, want the command endpoint", out)
	}
	// mcpClientForConfig builds a client without connecting.
	if c := mcpClientForConfig(config.MCPServerConfig{Name: "x"}); c == nil {
		t.Error("mcpClientForConfig returned nil")
	}
}

func boolPtr(b bool) *bool { return &b }

func TestTopupC2MCPImport(t *testing.T) {
	st := topupState(t)
	st.cfg.Agents = []config.AgentConfig{{Name: "alpha"}}
	st.cfg.Agent = "alpha"

	orig := harnessScanFn
	t.Cleanup(func() { harnessScanFn = orig })

	// Nothing found.
	harnessScanFn = func(string) ([]importedCredential, []importedMCPServer) { return nil, nil }
	out := execMCPImport("", st)
	if !strings.Contains(out, "nothing to import") {
		t.Errorf("import empty scan = %q, want the nothing-to-import notice", out)
	}

	// One adoptable server: listing, bad pick, and the all-import commit.
	harnessScanFn = func(string) ([]importedCredential, []importedMCPServer) {
		return nil, []importedMCPServer{{
			Name:   "ext",
			Origin: "~/.claude.json",
			Detail: "http://127.0.0.1:9",
			Cfg:    config.MCPServerConfig{Name: "ext", URL: "http://127.0.0.1:9"},
		}}
	}
	out = execMCPImport("", st)
	if !strings.Contains(out, "MCP servers found") || !strings.Contains(out, "ext") {
		t.Errorf("import listing = %q, want the found-server listing", out)
	}
	out = execMCPImport("bogus", st)
	if !strings.Contains(out, "invalid choice") {
		t.Errorf("import bogus = %q, want the invalid-choice message", out)
	}
	out = execMCPImport("all", st)
	if !strings.Contains(out, "imported 1 MCP server") {
		t.Errorf("import all = %q, want the imported notice", out)
	}
	out = execMCPImport("all", st)
	if !strings.Contains(out, "already configured (skipped)") {
		t.Errorf("import all again = %q, want the skip notice", out)
	}
}

// --- interactive.go: /memory + /learn --------------------------------------

func TestTopupC2MemoryCmds(t *testing.T) {
	m := forgetTestModel(t)
	st := m.st

	// Bare listing and the filter modes.
	out := execMemory("", st)
	if !strings.Contains(out, "cache") {
		t.Errorf("/memory bare = %q, want the seeded percepts", out)
	}
	if out := execMemory("show", st); !strings.Contains(out, "usage: /memory show") {
		t.Errorf("/memory show = %q, want usage", out)
	}
	if out := execMemory("show cache", st); !strings.Contains(out, "cache") {
		t.Errorf("/memory show cache = %q, want the verbose listing", out)
	}
	if out := execMemory("show #nope1234", st); !strings.Contains(out, "no percepts match") {
		t.Errorf("/memory show #id = %q, want the no-match notice", out)
	}
	if out := execMemory("global", st); !strings.Contains(out, "cache") {
		t.Errorf("/memory global = %q, want the global listing", out)
	}
	if out := execMemory("session", st); !strings.Contains(out, "no percepts found") {
		t.Errorf("/memory session = %q, want the empty-session notice", out)
	}
	if out := execMemory("zzz-no-such", st); !strings.Contains(out, "no percepts found") {
		t.Errorf("/memory pattern = %q, want the empty notice", out)
	}
	if out := execMemory("stale", st); strings.TrimSpace(out) == "" {
		t.Error("/memory stale produced no output")
	}
	if out := execMemory("archive", st); !strings.Contains(out, "archive is empty") {
		t.Errorf("/memory archive = %q, want the empty-archive notice", out)
	}
	if out := execMemory("restore", st); !strings.Contains(out, "usage: /memory restore") {
		t.Errorf("/memory restore = %q, want usage", out)
	}
	if out := execMemory("restore #nope1234", st); !strings.Contains(out, "cannot restore") {
		t.Errorf("/memory restore missing = %q, want the cannot-restore notice", out)
	}

	// /learn: store-less, fresh fact, reinforcement of a known fact.
	bare := newCmdTestModel(t)
	if out := execLearn("anything", bare.st); !strings.Contains(out, "memory store not available") {
		t.Errorf("/learn without store = %q, want the no-store notice", out)
	}
	if out := execLearn("   ", st); !strings.Contains(out, "usage: /learn") {
		t.Errorf("/learn blank = %q, want usage", out)
	}
	out = execLearn("the moon is made of green cheese", st)
	if !strings.Contains(out, "learned:") {
		t.Errorf("/learn fresh = %q, want the learned notice", out)
	}
	out = execLearn("the moon is made of green cheese", st)
	if !strings.Contains(out, "already known — reinforced") {
		t.Errorf("/learn repeat = %q, want the reinforced notice", out)
	}
}

// --- interactive.go: argument parsers --------------------------------------

func TestTopupC2KVAndNameParsers(t *testing.T) {
	// NOTE: a token without '=' ("bare") aborts parsing of everything after
	// it, despite the doc comment claiming such tokens are "skipped" — pinned
	// here as observed behaviour.
	got := parseKVArgs(`name=s1 url="http://x/y z" transport=http timeout=`)
	if got["name"] != "s1" || got["url"] != "http://x/y z" || got["transport"] != "http" {
		t.Errorf("parseKVArgs = %#v, want quoted/unquoted values parsed", got)
	}
	if v, ok := got["timeout"]; !ok || v != "" {
		t.Errorf("timeout = %q (present=%v), want an empty value for key=", v, ok)
	}
	// A token without '=' does not abort parsing: everything up to the next
	// '=' becomes the key (spaces included) — pinned as observed behaviour,
	// which differs from the doc comment's "unrecognised tokens are skipped".
	if v := parseKVArgs("bare timeout=s"); v["bare timeout"] != "s" || len(v) != 1 {
		t.Errorf("parseKVArgs bare token = %#v, want {bare timeout: s}", v)
	}
	if len(parseKVArgs("no-equals-here")) != 0 {
		t.Errorf("parseKVArgs without = must skip the token: %#v", parseKVArgs("no-equals-here"))
	}
	if len(parseKVArgs("  ")) != 0 {
		t.Error("parseKVArgs of whitespace must be empty")
	}
	if v := parseKVArgs(`key=` + `"unclosed`); v["key"] != "unclosed" {
		t.Errorf("unclosed quote = %#v, want the rest of the string", v)
	}

	names := splitCommaNames(" alpha , ,beta,  ")
	if len(names) != 2 || names[0] != "alpha" || names[1] != "beta" {
		t.Errorf("splitCommaNames = %#v, want [alpha beta]", names)
	}
	if got := quotedNames([]string{"a", "b"}); got != `"a", "b"` {
		t.Errorf("quotedNames = %q", got)
	}
	if got := agentTargetList([]string{"x"}); got != `agent "x"` {
		t.Errorf("agentTargetList singular = %q", got)
	}
	if got := agentTargetList([]string{"x", "y"}); got != `agents "x", "y"` {
		t.Errorf("agentTargetList plural = %q", got)
	}
	if s, a, ok := parseMCPAssignArgs("srv for agent"); !ok || s != "srv" || a != "agent" {
		t.Errorf("parseMCPAssignArgs = (%q,%q,%v)", s, a, ok)
	}
	if _, _, ok := parseMCPAssignArgs("srv agent"); ok {
		t.Error("parseMCPAssignArgs without ' for ' must fail")
	}
	if _, _, ok := parseMCPAssignArgs(" for agent"); ok {
		t.Error("parseMCPAssignArgs with empty server must fail")
	}
}
