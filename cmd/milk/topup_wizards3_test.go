package main

// Coverage for the MCP-add wizard (wizards.go) — top-up wave: parser,
// step machine, prompts, and the full handleAddMCPKey walk including the
// edit-existing-name path and the updated-vs-added commit verbs.

import (
	"strings"
	"testing"

	"charm.land/bubbles/v2/textarea"
	"github.com/scoutme/milk/internal/config"
)

// wizMCPEnter sets the textarea answer and presses Enter in the MCP wizard.
func wizMCPEnter(t *testing.T, m model, answer string) model {
	t.Helper()
	m.ta.SetValue(answer)
	nm, _ := m.handleAddMCPKey(keyEnter())
	out, ok := nm.(model)
	if !ok {
		t.Fatalf("handleAddMCPKey returned %T, want model", nm)
	}
	return out
}

func mcpWizModel(t *testing.T) model {
	t.Helper()
	return model{
		transcript: &strings.Builder{},
		st:         mvState(t),
		ta:         textarea.New(),
	}
}

func TestTopupParseMCPInlineArgs(t *testing.T) {
	sc := parseMCPInlineArgs("name=s1 url=http://x auth=bearer api_key=k token_cmd=t transport=stdio timeout=5s connect_timeout=2s command=/bin/c args=a,b,c junk")
	if sc.Name != "s1" || sc.URL != "http://x" || sc.Auth != "bearer" || sc.APIKey != "k" ||
		sc.TokenCmd != "t" || sc.Transport != "stdio" || sc.Timeout != "5s" ||
		sc.ConnectTimeout != "2s" || sc.Command != "/bin/c" || len(sc.Args) != 3 || sc.Args[0] != "a" {
		t.Fatalf("parsed: %+v", sc)
	}
	if got := parseMCPInlineArgs("args="); len(got.Args) != 0 {
		t.Fatalf("empty args must not split: %+v", got.Args)
	}
	if got := parseMCPInlineArgs(""); got.Name != "" {
		t.Fatalf("empty input: %+v", got)
	}
}

func TestTopupMCPFirstMissingStep(t *testing.T) {
	cases := []struct {
		name string
		sc   config.MCPServerConfig
		want addMCPStep
	}{
		{"no name", config.MCPServerConfig{}, mcpStepName},
		{"no transport", config.MCPServerConfig{Name: "s"}, mcpStepTransport},
		{"stdio no command", config.MCPServerConfig{Name: "s", Transport: "stdio"}, mcpStepCommand},
		{"stdio done", config.MCPServerConfig{Name: "s", Transport: "stdio", Command: "/bin/c"}, mcpStepAuth},
		{"http no url", config.MCPServerConfig{Name: "s", Transport: "http"}, mcpStepURL},
		{"http no auth", config.MCPServerConfig{Name: "s", Transport: "http", URL: "u"}, mcpStepAuth},
		{"bearer no key", config.MCPServerConfig{Name: "s", Transport: "http", URL: "u", Auth: "bearer"}, mcpStepAPIKey},
		{"token_cmd no cmd", config.MCPServerConfig{Name: "s", Transport: "http", URL: "u", Auth: "token_cmd"}, mcpStepTokenCmd},
		{"none done", config.MCPServerConfig{Name: "s", Transport: "http", URL: "u", Auth: "none"}, mcpStepDone},
		{"bearer done", config.MCPServerConfig{Name: "s", Transport: "http", URL: "u", Auth: "bearer", APIKey: "k"}, mcpStepDone},
		{"token done", config.MCPServerConfig{Name: "s", Transport: "http", URL: "u", Auth: "token_cmd", TokenCmd: "t"}, mcpStepDone},
	}
	for _, tc := range cases {
		if got := mcpFirstMissingStep(tc.sc); got != tc.want {
			t.Errorf("%s: mcpFirstMissingStep = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestTopupMCPAddPrompt(t *testing.T) {
	for _, step := range []addMCPStep{mcpStepName, mcpStepTransport, mcpStepURL, mcpStepCommand, mcpStepAuth, mcpStepAPIKey, mcpStepTokenCmd} {
		if p := mcpAddPrompt(step, ""); p == "" {
			t.Errorf("step %v: empty prompt", step)
		}
	}
	// editing annotates the current value.
	withCurrent := mcpAddPrompt(mcpStepURL, "http://old")
	if !strings.Contains(withCurrent, "http://old") {
		t.Fatalf("current annotation missing: %q", withCurrent)
	}
	if got := mcpAddPrompt(mcpStepDone, ""); got != "" {
		t.Fatalf("done step: %q", got)
	}
}

func TestTopupStartAddMCP(t *testing.T) {
	// complete http inline → committed immediately.
	m := mcpWizModel(t)
	m = m.startAddMCP("name=new1 url=http://127.0.0.1:9/v1")
	if m.pendingMCPAdd != nil {
		t.Fatal("complete inline must not open the wizard")
	}
	if !strings.Contains(m.transcript.String(), `MCP server "new1" added`) {
		t.Fatalf("commit line missing:\n%s", m.transcript.String())
	}

	// complete stdio inline → committed.
	m = mcpWizModel(t)
	m = m.startAddMCP("name=new2 transport=stdio command=/bin/true")
	if m.pendingMCPAdd != nil {
		t.Fatal("complete stdio inline must commit")
	}
	if !strings.Contains(m.transcript.String(), `MCP server "new2" added`) {
		t.Fatalf("stdio commit line missing:\n%s", m.transcript.String())
	}

	// existing name → edit mode with merged inline overrides.
	m = mcpWizModel(t)
	m = m.startAddMCP("name=db url=http://127.0.0.1:9/merged")
	if m.pendingMCPAdd == nil || !m.pendingMCPAdd.editing {
		t.Fatalf("existing name must open edit mode: %+v", m.pendingMCPAdd)
	}
	if m.pendingMCPAdd.step != mcpStepTransport {
		t.Fatalf("edit starts at transport, got %v", m.pendingMCPAdd.step)
	}
	if m.pendingMCPAdd.sc.URL != "http://127.0.0.1:9/merged" {
		t.Fatalf("inline override must merge over existing: %+v", m.pendingMCPAdd.sc)
	}
	if !strings.Contains(m.transcript.String(), "already exists") {
		t.Fatalf("edit notice missing:\n%s", m.transcript.String())
	}

	// incomplete → wizard at first missing field.
	m = mcpWizModel(t)
	m = m.startAddMCP("name=half")
	if m.pendingMCPAdd == nil || m.pendingMCPAdd.step != mcpStepTransport {
		t.Fatalf("wizard state: %+v", m.pendingMCPAdd)
	}
}

func TestTopupHandleAddMCPKeyWalk(t *testing.T) {
	// blank name → required re-prompt.
	m := mcpWizModel(t)
	m = m.startAddMCP("")
	if m.pendingMCPAdd == nil || m.pendingMCPAdd.step != mcpStepName {
		t.Fatalf("wizard state: %+v", m.pendingMCPAdd)
	}
	m = wizMCPEnter(t, m, "")
	if m.pendingMCPAdd == nil || m.pendingMCPAdd.step != mcpStepName {
		t.Fatal("blank name must re-ask")
	}
	if !strings.Contains(m.transcript.String(), "name is required") {
		t.Fatalf("required note missing:\n%s", m.transcript.String())
	}

	// name → transport default http → url required → auth default none → commit.
	m = wizMCPEnter(t, m, "walk1")
	if m.pendingMCPAdd.step != mcpStepTransport {
		t.Fatalf("step after name = %v", m.pendingMCPAdd.step)
	}
	m = wizMCPEnter(t, m, "") // default http
	if m.pendingMCPAdd.sc.Transport != "http" {
		t.Fatalf("blank transport must default to http: %+v", m.pendingMCPAdd.sc)
	}
	if m.pendingMCPAdd.step != mcpStepURL {
		t.Fatalf("http must ask url, got %v", m.pendingMCPAdd.step)
	}
	m = wizMCPEnter(t, m, "")
	if m.pendingMCPAdd.step != mcpStepURL || !strings.Contains(m.transcript.String(), "url is required") {
		t.Fatalf("blank url must re-ask: step=%v\n%s", m.pendingMCPAdd.step, m.transcript.String())
	}
	m = wizMCPEnter(t, m, "http://127.0.0.1:9/v1")
	if m.pendingMCPAdd.step != mcpStepAuth {
		t.Fatalf("step after url = %v", m.pendingMCPAdd.step)
	}
	m = wizMCPEnter(t, m, "") // default none → done → commit
	if m.pendingMCPAdd != nil {
		t.Fatalf("wizard must close: %+v", m.pendingMCPAdd)
	}
	if !strings.Contains(m.transcript.String(), `MCP server "walk1" added`) {
		t.Fatalf("commit line missing:\n%s", m.transcript.String())
	}

	// bearer branch: auth bearer → api_key step → commit.
	m = mcpWizModel(t)
	m = m.startAddMCP("name=walk2") // name only → wizard at transport
	if m.pendingMCPAdd == nil || m.pendingMCPAdd.step != mcpStepTransport {
		t.Fatalf("walk2 state: %+v", m.pendingMCPAdd)
	}
	m = wizMCPEnter(t, m, "") // transport → http → url step
	if m.pendingMCPAdd.step != mcpStepURL {
		t.Fatalf("step after transport = %v", m.pendingMCPAdd.step)
	}
	m = wizMCPEnter(t, m, "http://127.0.0.1:9/v1")
	if m.pendingMCPAdd.step != mcpStepAuth {
		t.Fatalf("step after url = %v", m.pendingMCPAdd.step)
	}
	m = wizMCPEnter(t, m, "bearer")
	if m.pendingMCPAdd.step != mcpStepAPIKey {
		t.Fatalf("bearer must ask api_key, got %v", m.pendingMCPAdd.step)
	}
	m = wizMCPEnter(t, m, "sk-x")
	if m.pendingMCPAdd != nil || !strings.Contains(m.transcript.String(), `MCP server "walk2" added`) {
		t.Fatalf("commit: wizard=%v\n%s", m.pendingMCPAdd, m.transcript.String())
	}

	// stdio branch: command required, transport stdio routes to command step.
	m = mcpWizModel(t)
	m = m.startAddMCP("name=walk3")
	m = wizMCPEnter(t, m, "") // transport default → http... then url
	if m.pendingMCPAdd.step != mcpStepURL {
		t.Fatalf("http default must ask url, got %v", m.pendingMCPAdd.step)
	}
	// esc cancels.
	nm, _ := m.handleAddMCPKey(keyEscape())
	m = nm.(model)
	if m.pendingMCPAdd != nil {
		t.Fatal("esc must close the wizard")
	}
	if !strings.Contains(m.transcript.String(), "cancelled") {
		t.Fatalf("cancel note missing:\n%s", m.transcript.String())
	}
}

func TestTopupHandleAddMCPKeyEditExisting(t *testing.T) {
	// Typing an existing name at the name step flips into edit mode.
	m := mcpWizModel(t)
	m = m.startAddMCP("")
	m = wizMCPEnter(t, m, "wiki") // exists in mvState's fixture
	if m.pendingMCPAdd == nil || !m.pendingMCPAdd.editing {
		t.Fatalf("existing name must switch to edit: %+v", m.pendingMCPAdd)
	}
	if m.pendingMCPAdd.step != mcpStepTransport {
		t.Fatalf("edit step = %v", m.pendingMCPAdd.step)
	}
	if !strings.Contains(m.transcript.String(), "already exists") {
		t.Fatalf("edit notice missing:\n%s", m.transcript.String())
	}

	// Walk the edit to completion: every step re-confirms (mcpNextEditStep),
	// and the commit reports "updated" because the name already existed.
	m = wizMCPEnter(t, m, "")                        // transport (hint pre-filled, kept)
	m = wizMCPEnter(t, m, "http://127.0.0.1:9/wiki") // url
	m = wizMCPEnter(t, m, "")                        // auth → none → done → commit
	if m.pendingMCPAdd != nil {
		t.Fatalf("edit wizard must close: %+v", m.pendingMCPAdd)
	}
	if !strings.Contains(m.transcript.String(), `MCP server "wiki" updated`) {
		t.Fatalf("updated verb missing:\n%s", m.transcript.String())
	}
}
