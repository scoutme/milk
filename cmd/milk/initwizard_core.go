package main

// Host-independent core of the /config init setup wizard: starting it, feeding
// it one answer per step, and committing the resulting config. All three
// drives share this state machine — the TUI's handleInitWizardKey (one answer
// per Enter), the ACP server's chat flow (one answer per session/prompt while
// acpSession.pendingInit is set), and the ACP server's elicitation form flow
// (one form dialog per step, see acp_initwizard.go) — so the prompts,
// validation and config write cannot drift apart. The step's structured
// description (initWizardFieldFor: choices, default, required, secret) is
// shared the same way, so form fields mirror the bracketed prompt defaults.

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/modelsdev"
)

// initWizardOpts selects the host-specific parts of one wizard step.
type initWizardOpts struct {
	// NumAgents is len(cfg.Agents) of the config being replaced: with one
	// agent or fewer there are no peer agents to expose as tools, so the
	// agent-tools step is skipped (as in the TUI).
	NumAgents int
	// AgentNames are the configured agent names, offered as the agent-tools
	// step's choices by hosts that can render a picker (the ACP form flow).
	AgentNames []string
	// OfferOpenEditor asks "open config in editor now? [y/N]" after the
	// config is written (the TUI does). ACP finishes right after the commit
	// instead: an ACP client is an editor — /config open hands the file to
	// the platform opener and always names the path as well.
	OfferOpenEditor bool
}

// initWizardResult is the outcome of feeding one answer to the wizard.
type initWizardResult struct {
	// Output is host-displayed text for this answer: mid-step notes, a
	// validation error, or the completion summary. Never includes the
	// answer itself — echoing it is host-specific (the TUI transcript shows
	// it, an ACP client already rendered the prompt the user sent) — and
	// never the next question, which lives in Prompt so a form-based host
	// can show Output while asking Prompt as a dialog.
	Output string
	// Prompt is the question to ask next ("" once the wizard is done).
	Prompt string
	// Done means the wizard is finished and pendingInit should be cleared.
	Done bool
	// Committed is non-nil when this answer wrote the config file; the host
	// applies it to its live session state (TUI: st.cfg/hasInferenceAgent,
	// ACP: acpSession.applyConfig rebuilds the session's runners).
	Committed *config.Config
	// OpenEditor is set when the user answered "yes" to the TUI's final
	// open-editor question; the caller runs /config open itself.
	OpenEditor bool
	// RunClaudeLogin asks the host to run Claude Code's browser login
	// (`claude auth login`) now: the TUI hands it the terminal, ACP runs it
	// headless. The wizard has already moved on to the next question.
	RunClaudeLogin bool
}

// initWizardStart starts the wizard: fresh state plus the banner, ready for
// the first question — initWizardPrompt(st). Hosts append that however they
// ask it: the TUI and ACP's chat fallback echo it as the next transcript
// line, ACP's form flow passes it as the first dialog's message. cwd is the
// directory the wizard resolves project-local config against — the host's
// currently selected directory (activeConfigDir); "" = the process cwd.
func initWizardStart(cwd string) (*initWizardState, string) {
	st := &initWizardState{step: initStepProvider, escCLI: true, cwd: cwd}
	st.found = initWizardDiscoverFn()
	// Credentials and MCP servers from other harnesses' configs (Claude Code
	// / Claude Desktop) join the scan: the credentials become findings like
	// any other, the servers are offered by the import step.
	creds, servers := harnessScanFn(cwd)
	st.imported = servers
	st.found = initWizardWithConfigured(initWizardConfiguredFn(cwd), foldCredentialFindings(st.found, creds))
	if len(st.found) > initWizardMaxFindings {
		st.found = st.found[:initWizardMaxFindings]
	}
	banner := ""
	if len(st.found) > 0 {
		st.step = initStepFound
	} else {
		banner = milkTag() + " " + yellow("nothing found on this machine yet") + "\n" +
			dim("         no API keys ("+initWizardSearchedNames()+"), no local model server, no Claude Code.") + "\n" +
			dim("         No problem — pick one below and I'll tell you where to get it.") + "\n"
	}
	return st, milkTag() + " setup wizard — a few questions and you're talking to an agent\n" +
		dim("  primary = your everyday AI (cheap, fast) · escalation = a stronger one for hard tasks\n"+
			"  saved where you choose: "+filepath.Join(config.LocalConfigDir, "config.json")+" (this project) or "+config.DirLabel()+"/config.json (everywhere) — applied at once · Enter takes the default · Esc cancels\n") + banner
}

// initWizardCancelWord reports whether a plain answer aborts the wizard. The
// TUI cancels with esc/ctrl+c; over ACP there is no key to press, so the
// wizard accepts an explicit cancel word as well (plus any slash command,
// which the ACP side handles before calling this — see acpSession.runTurn).
func initWizardCancelWord(answer string) bool {
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "cancel", "quit", "abort":
		return true
	}
	return false
}

// initWizardApply feeds one answer to the wizard's current step: validates and
// applies it (a rejected answer re-prompts the same step), advances the state
// machine, and commits the config when the flow reaches the end.
func initWizardApply(st *initWizardState, answer string, opts initWizardOpts) initWizardResult {
	res := initWizardApplyStep(st, answer, opts)
	if st.runLogin {
		st.runLogin = false
		res.RunClaudeLogin = true
	}
	return res
}

func initWizardApplyStep(st *initWizardState, answer string, opts initWizardOpts) initWizardResult {
	answer = strings.TrimSpace(answer)
	// 'default' (or '-', 'enter') stands in for the empty answer that means
	// "the step's default": the TUI can send an empty line, but ACP chat
	// clients refuse to send an empty prompt and some form renderers refuse
	// to submit an empty field. Mapping here — in the shared core — keeps
	// every input channel (TUI, ACP chat, ACP forms, ACP choice buttons)
	// honest at once.
	if initWizardDefaultWord(answer) {
		answer = ""
	}
	var out strings.Builder

	// The TUI's trailing question, asked only after OfferOpenEditor's commit:
	// its answer ends the wizard (optionally launching the editor).
	if st.step == initStepOpenConfig && opts.OfferOpenEditor {
		res := initWizardResult{Done: true}
		lower := strings.ToLower(answer)
		if lower == "y" || lower == "yes" {
			res.OpenEditor = true
		}
		return res
	}

	switch st.step {
	case initStepFound:
		if answer == "" {
			answer = "1"
		}
		if f, ok := initWizardNamed(st, answer); ok {
			out.WriteString(initWizardTake(st, f))
			if f.Provider == "local" && f.Agent == nil && len(f.Models) == 0 {
				out.WriteString(initWizardProbe(st))
			}
			break
		}
		n, err := strconv.Atoi(answer)
		if err != nil || n < 1 || n > len(st.found)+1 {
			out.WriteString(fmt.Sprintf("%s invalid choice — enter 1–%d or a service name\n", milkTag(), len(st.found)+1))
			return initWizardResult{Output: out.String(), Prompt: initWizardPrompt(st)}
		}
		if n <= len(st.found) {
			out.WriteString(initWizardTake(st, st.found[n-1]))
		}

	case initStepClaudeLogin:
		lower := strings.ToLower(answer)
		st.loginDone = true
		if lower == "" || lower == "y" || lower == "yes" {
			st.runLogin = true
		} else {
			out.WriteString(dim("  skipped — run `claude auth login` (or just `claude`) before your first prompt\n"))
		}

	case initStepProvider:
		if answer == "" {
			answer = "1"
		}
		provider := initWizardProviderFromAnswer(answer)
		if provider == "" {
			if f, ok := initWizardNamed(st, answer); ok {
				out.WriteString(initWizardTakeNamed(st, f))
				break
			}
			out.WriteString(milkTag() + " invalid choice — enter 1–6 or a service name (mistral, groq, ollama, …)\n")
			return initWizardResult{Output: out.String(), Prompt: initWizardPrompt(st)}
		}
		st.primary.Provider = provider
		st.primary.Name = initWizardProviderDefaultName(provider)

	case initStepURL:
		if f, ok := initWizardNamed(st, answer); ok {
			out.WriteString(initWizardTakeNamed(st, f))
			break
		}
		answer = initWizardPickURL(st.primary.Provider, answer)
		if answer == "" {
			out.WriteString(milkTag() + " URL is required\n")
			return initWizardResult{Output: out.String(), Prompt: initWizardPrompt(st)}
		}
		if !initWizardValidURL(answer) {
			out.WriteString(fmt.Sprintf("%s %q is not a service I know or an address — an address starts with http:// or https://\n", milkTag(), answer))
			return initWizardResult{Output: out.String(), Prompt: initWizardPrompt(st)}
		}
		answer = strings.TrimRight(answer, "/")
		// The standard chat path already starts with /v1, so a base URL that
		// ends in /v1 (what most provider dashboards show) would double it.
		if trimmed := strings.TrimSuffix(answer, "/v1"); trimmed != answer && !isCopilotURL(answer) && !isAzureURL(answer) {
			answer = trimmed
			out.WriteString(dim("  (dropped the trailing /v1 — milk adds /v1/chat/completions itself)\n"))
		}
		st.primary.URL = answer
		out.WriteString(initWizardProbe(st))
		out.WriteString(initWizardUseExportedKey(st))
		// GitHub Copilot: preset the standard headers automatically.
		if isCopilotURL(answer) {
			st.primary.Headers = map[string]string{
				"Copilot-Integration-Id": "vscode-chat",
				"Editor-Plugin-Version":  "copilot-chat/0.49.0",
				"Editor-Version":         "vscode/1.121.0",
				"X-GitHub-Api-Version":   "2026-01-09",
			}
			out.WriteString(dim("  (GitHub Copilot detected — headers preset automatically)\n"))
		} else if isAzureURL(answer) {
			out.WriteString(dim("  (Azure OpenAI detected — api-key header will be used)\n"))
		}

	case initStepModel:
		// A pick number is only ever read against the list being shown (the
		// narrowed one after a search): an out-of-range number must re-ask,
		// never become a model name or a substring search key.
		if n, err := strconv.Atoi(strings.TrimSpace(answer)); err == nil && len(st.modelChoices) > 0 && (n < 1 || n > len(st.modelChoices)) {
			out.WriteString(milkTag() + fmt.Sprintf(" no such choice — pick 1-%d or type a name\n", len(st.modelChoices)))
			return initWizardResult{Output: out.String(), Prompt: initWizardPrompt(st)}
		}
		answer = initWizardPickModel(st, answer)
		model, narrowed := initWizardSearchModels(st, answer)
		if narrowed {
			return initWizardResult{Prompt: initWizardPrompt(st)}
		}
		answer = model
		if answer == "" && initWizardNeedsModel(st.primary.Provider) {
			out.WriteString(milkTag() + " model name is required\n")
			return initWizardResult{Output: out.String(), Prompt: initWizardPrompt(st)}
		}
		if answer != st.primary.Model {
			st.primary.ContextWindowTokens = 0 // it described the previous model
		}
		st.primary.Model = answer

	case initStepAuth:
		// Azure: store key in headers["api-key"], not as a Bearer token.
		if answer != "" && isAzureURL(st.primary.URL) {
			if st.primary.Headers == nil {
				st.primary.Headers = map[string]string{}
			}
			st.primary.Headers["api-key"] = answer
		} else {
			st.primary.APIKey = answer
		}
		// blank → next step will be initStepTokenCmd (handled by nextStep logic)

	case initStepRunCmd:
		st.primary.RunCmd = answer // blank = not set (omitempty keeps config clean)

	case initStepTokenCmd:
		// blank → apply the suggested default shown in brackets
		if answer == "" && isCopilotURL(st.primary.URL) {
			host := copilotHostname(st.primary.URL)
			if host != "" {
				answer = "gh auth token --hostname " + host
			} else {
				answer = "gh auth token"
			}
		}
		st.primary.TokenCmd = answer

	case initStepAWSRegion:
		if answer == "" {
			out.WriteString(milkTag() + " AWS region is required for Bedrock\n")
			return initWizardResult{Output: out.String(), Prompt: initWizardPrompt(st)}
		}
		st.primary.AWSRegion = answer

	case initStepEscalation:
		if answer == "" {
			answer = initWizardEscalationDefault()
		}
		lower := strings.ToLower(answer)
		st.escCLI = lower != "n" && lower != "no"

	case initStepTuning:
		lower := strings.ToLower(answer)
		st.tuning = lower == "y" || lower == "yes"

	case initStepAgentTools:
		// answer is a comma-separated list of agent names to enable as tools.
		// Blank means skip. We record the choices; they will be applied in
		// the commit.
		if strings.TrimSpace(answer) != "" {
			st.toolAgentNames = splitCommaNames(answer)
		}

	case initStepScope:
		// y/local → project-local, n/global → global.
		switch strings.ToLower(answer) {
		case "":
			st.scope = initWizardDefaultScope(st)
		case "y", "yes", "local":
			st.scope = "local"
		case "n", "no", "global":
			st.scope = "global"
		default:
			out.WriteString(milkTag() + " invalid choice — enter y (local) or n (global)\n")
			return initWizardResult{Output: out.String(), Prompt: initWizardPrompt(st)}
		}

	case initStepImport:
		picked, errMsg := initWizardImportPick(st.imported, answer)
		if errMsg != "" {
			out.WriteString(milkTag() + " " + errMsg + "\n")
			return initWizardResult{Output: out.String(), Prompt: initWizardPrompt(st)}
		}
		st.importPicked = picked
		st.importDone = true
		switch len(picked) {
		case 0:
			out.WriteString(dim("  skipped — re-run /config init or use /mcp import any time\n"))
		case 1:
			out.WriteString(green("  ✓ importing "+picked[0].Name) + "\n")
		default:
			names := make([]string, 0, len(picked))
			for _, s := range picked {
				names = append(names, s.Name)
			}
			out.WriteString(green("  ✓ importing "+strings.Join(names, ", ")) + "\n")
		}

	case initStepLimits:
		v := 0
		if answer == "" {
			if catalogV, ok := modelsdev.Lookup(st.primary.Model); ok {
				v = catalogV
			}
		} else if n, err := strconv.Atoi(answer); err == nil && n > 0 {
			v = n
		}
		st.contextWindowTokens = v

	case initStepOpenConfig:
		// Reached with OfferOpenEditor=false only if something went out of
		// band — finish rather than loop on a question nobody will answer.
		return initWizardResult{Done: true}
	}

	st.step = initWizardNextStep(st)
	if st.step == initStepModel {
		out.WriteString(initWizardLoadModels(st))
	}
	// A claude-cli primary already is Claude Code: escalating to it again is
	// meaningless, so the question is not asked.
	// Neither is it asked when the config already has an escalation agent.
	if st.step == initStepEscalation && (st.primary.Provider == "claude-cli" || initWizardKeepsEscalation(st)) {
		st.escCLI = false
		st.step = initWizardNextStep(st)
	}
	// Skip the agent-tools step when the config has only one agent
	// (no peer agents to expose as tools yet).
	if st.step == initStepAgentTools && opts.NumAgents <= 1 {
		st.step = initStepScope
	}
	// A preselected scope (/config init local|global, `milk config init
	// --local|--global`) skips the question — the CLI flag's spelling of
	// skipping its own prompt.
	if st.step == initStepScope && st.scope != "" {
		st.step = initWizardNextStep(st)
	}

	var committed *config.Config
	if st.step == initStepOpenConfig {
		// Write config before asking about opening the editor.
		cfg, summary, err := commitInitWizardConfig(st)
		if err != nil {
			out.WriteString(fmt.Sprintf("%s error saving config: %v\n", milkTag(), err))
			if !opts.OfferOpenEditor {
				return initWizardResult{Output: out.String(), Done: true}
			}
			// TUI parity: the editor question follows even a failed save.
			return initWizardResult{Output: out.String(), Prompt: initWizardPrompt(st)}
		}
		committed = &cfg
		out.WriteString(summary)
		if !opts.OfferOpenEditor {
			st.step = initStepDone
			return initWizardResult{Output: out.String(), Done: true, Committed: committed}
		}
	}
	if st.step == initStepDone {
		return initWizardResult{Output: out.String(), Done: true, Committed: committed}
	}
	return initWizardResult{Output: out.String(), Prompt: initWizardPrompt(st), Committed: committed}
}

// commitInitWizardConfig builds the config from the wizard's answers and writes
// it (global or local scope, like every other config save — see
// saveLocalOrGlobal). Returns the saved config and the completion summary to
// display, or the save error.
//
// Two commit modes (ADR-0106). The default is additive: the answers merge
// into the existing config — the primary agent is upserted by name and made
// active, a chosen Claude Code escalation is set up, picked tool agents and
// imported MCP servers are appended — and everything else (MCP servers,
// routing rules, permissions, extra agents, …) is kept as it was. st.rebuild
// selects the destructive alternative: the config is rebuilt from the
// wizard's answers alone, resetting every field the wizard does not ask
// about (the pre-additive behaviour).
func commitInitWizardConfig(st *initWizardState) (config.Config, string, error) {
	var escalation *config.AgentConfig
	if st.escCLI {
		e := config.AgentConfig{Name: "claude", Provider: "claude-cli"}
		escalation = &e
	}
	// message_budget_chars/max_tool_iterations are auto-derived from
	// context_window_tokens by AgentMessageBudget/AgentContextWindowTokens —
	// no separate AgentLimits needed here.
	if st.contextWindowTokens > 0 {
		st.primary.ContextWindowTokens = st.contextWindowTokens
	}
	// Provider-specific chat path (Copilot, Azure) is derived, not asked; only a
	// non-standard one is stored, to keep the config minimal.
	if st.primary.Provider == "bearer" {
		if p := initWizardChatPathDefault(st.primary.URL, st.primary.Model); p != "/v1/chat/completions" {
			st.primary.ChatPath = p
		}
	}

	var (
		cfg       config.Config
		prev      config.Config
		prevOK    bool
		mergeNote string
	)
	if st.rebuild {
		// The previous config is only read to report what the rebuild reset.
		if p, err := config.LoadMergedIn(st.cwd); err == nil {
			prev, prevOK = p, true
		}
		cfg = config.InitConfig(st.primary, escalation)
		// Add tool-agent entries from wizard step.
		for _, name := range st.toolAgentNames {
			if strings.EqualFold(name, st.primary.Name) {
				continue // skip self-reference
			}
			cfg.AgentTools = append(cfg.AgentTools, config.AgentToolEntry{
				Agent:       name,
				Description: "Specialist agent. Describe its capabilities here.",
			})
		}
	} else {
		loaded, err := config.LoadMergedIn(st.cwd)
		var recovered *config.ErrConfigRecovered
		switch {
		case err == nil:
		case errors.As(err, &recovered):
			// The backup's content is usable — merge into it and say so.
			mergeNote = yellow("  " + recovered.Error() + "\n")
		default:
			return config.Config{}, "", fmt.Errorf("loading the existing config: %w (fix it with /config open, or run \"/config init rebuild\" to overwrite it)", err)
		}
		cfg, prev, prevOK = loaded, loaded, true
		mergeNote += mergeAgentAnswers(&cfg, st.primary, escalation, st.toolAgentNames)
	}
	added, skipped := applyImportedMCPServers(&cfg, st.importPicked)

	// The scope step decided where this setup lives (the same options as the
	// CLI's "Apply to local?" prompt); a preselected scope skips the question
	// but lands the same way.
	scope := st.scope
	if scope == "" {
		scope = preferredSaveScope(st.cwd)
	}
	// The rebuild is the explicit recovery path (#404): it writes even after a
	// failed load (forced save). The additive merge only ever writes a config
	// it just loaded, so it keeps the ordinary persist guard.
	var saveErr error
	if st.rebuild {
		saveErr = saveForcedScope(cfg, scope, st.cwd)
	} else {
		saveErr = saveScoped(cfg, st.cwd, scope)
	}
	if saveErr != nil {
		return cfg, "", saveErr
	}

	// The real path — honors the wizard's dir (st.cwd), --config-root and
	// $MILK_CONFIG_ROOT, so neither a sandboxed root nor a foreign session
	// dir is mislabeled as ~/.milk (or as ".milk" relative to nowhere).
	scopeLabel := filepath.Join(config.LocalConfigDir, "config.json")
	if st.cwd != "" {
		scopeLabel = filepath.Join(st.cwd, config.LocalConfigDir, "config.json")
	}
	if scope != "local" {
		if dir, err := config.Dir(); err == nil {
			scopeLabel = filepath.Join(dir, "config.json")
		} else {
			scopeLabel = "config.json"
		}
	}
	provider := st.primary.Provider
	if provider == "" {
		provider = "local"
	}

	var sb strings.Builder
	sb.WriteString("\n" + milkTag() + " config written to " + scopeLabel + "\n\n")
	if strings.ToLower(provider) == "claude-cli" {
		sb.WriteString(fmt.Sprintf("%s primary: %s  (%s)\n", milkTag(), bold(st.primary.Name), provider))
	} else {
		chatPath := st.primary.ChatPath
		if chatPath == "" {
			chatPath = "/v1/chat/completions"
		}
		sb.WriteString(fmt.Sprintf("%s primary: %s  (%s%s | %s | %s)\n",
			milkTag(), bold(st.primary.Name), st.primary.URL, chatPath, st.primary.Model, provider))
	}
	if escalation != nil {
		sb.WriteString(fmt.Sprintf("%s escalation: %s  (claude-cli)\n", milkTag(), bold(escalation.Name)))
	} else if cfg.EscalationAgent != "" {
		sb.WriteString(fmt.Sprintf("%s escalation: %s  (unchanged)\n", milkTag(), bold(cfg.EscalationAgent)))
	}
	if mergeNote != "" {
		sb.WriteString(mergeNote)
	}
	// What the mode did to everything the wizard does not ask about.
	if st.rebuild {
		sb.WriteString(initWizardResetNote(prev, prevOK, cfg, scope))
	} else {
		sb.WriteString(initWizardKeepNote(prev, prevOK))
	}
	if len(added) > 0 {
		targets := []string{cfg.Agent}
		if cfg.EscalationAgent != "" {
			targets = append(targets, cfg.EscalationAgent)
		}
		sb.WriteString(fmt.Sprintf("%s imported %d MCP server(s) (%s) — assigned to %s\n",
			milkTag(), len(added), strings.Join(added, ", "), strings.Join(targets, ", ")))
	}
	if len(skipped) > 0 {
		sb.WriteString(dim("  already configured (skipped): "+strings.Join(skipped, ", ")) + "\n")
	}
	// Post-completion hints for fields the wizard doesn't ask for.
	var hints []string
	if st.primary.Provider == "bedrock" {
		hints = append(hints, dim("  tip: if you use short-lived STS credentials, add aws_refresh_cmd to your agent config to auto-renew on 403"))
	}
	if isCopilotURL(st.primary.URL) || isAzureURL(st.primary.URL) {
		hints = append(hints, dim("  tip: set limits.message_budget_chars in your agent config to cap context size (e.g. 800000 for Copilot/Azure)"))
	}
	if len(hints) > 0 {
		sb.WriteString("\n")
		for _, h := range hints {
			sb.WriteString(h + "\n")
		}
	}
	return cfg, sb.String(), nil
}

// mergeAgentAnswers merges the wizard's answers into cfg (additive commit):
// the primary agent is upserted by name and made active, a chosen Claude Code
// escalation is set up, and picked tool agents are appended — existing
// entries with other names are never touched. A "no" to the escalation
// question means "don't set one up", not "remove the one I have". Returns a
// note when the escalation could not be set up because an agent with that
// name already exists with another provider.
func mergeAgentAnswers(cfg *config.Config, primary config.AgentConfig, escalation *config.AgentConfig, toolNames []string) string {
	replaced := false
	for i := range cfg.Agents {
		if strings.EqualFold(cfg.Agents[i].Name, primary.Name) {
			cfg.Agents[i] = primary
			replaced = true
			break
		}
	}
	if !replaced {
		cfg.Agents = append(cfg.Agents, primary)
	}
	cfg.Agent = primary.Name
	note := ""
	if escalation != nil {
		idx := findAgentIdx(*cfg, escalation.Name)
		switch {
		case idx < 0:
			cfg.Agents = append(cfg.Agents, *escalation)
			cfg.EscalationAgent = escalation.Name
		case strings.EqualFold(cfg.Agents[idx].Provider, "claude-cli"):
			cfg.EscalationAgent = escalation.Name
		default:
			note = fmt.Sprintf("%s an agent named %q already exists (%s) — escalation left unchanged; fix it with /agent\n",
				yellow("  note:"), escalation.Name, cfg.Agents[idx].Provider)
		}
	}
	for _, name := range toolNames {
		if strings.EqualFold(name, primary.Name) {
			continue // skip self-reference
		}
		found := false
		for _, te := range cfg.AgentTools {
			if strings.EqualFold(te.Agent, name) {
				found = true
				break
			}
		}
		if !found {
			cfg.AgentTools = append(cfg.AgentTools, config.AgentToolEntry{
				Agent:       name,
				Description: "Specialist agent. Describe its capabilities here.",
			})
		}
	}
	return note
}

// initWizardKeepNote reports what the additive commit preserved.
func initWizardKeepNote(prev config.Config, prevOK bool) string {
	if !prevOK || (len(prev.MCPServers) == 0 && len(prev.Agents) == 0) {
		return dim("  additive: nothing else was configured yet — re-running /config init keeps whatever you add in between\n")
	}
	return dim(fmt.Sprintf("  kept your existing settings (%d MCP server(s), %d agent(s), routing rules, permissions, …) — only what was answered changed\n",
		len(prev.MCPServers), len(prev.Agents)))
}

// initWizardResetNote warns what the rebuild commit reset: every previous
// entry the wizard's answers did not recreate is gone ("" when there was
// nothing to lose).
func initWizardResetNote(prev config.Config, prevOK bool, cfg config.Config, scope string) string {
	if !prevOK {
		return ""
	}
	var resetServers, resetAgents []string
	for _, s := range prev.MCPServers {
		if findMCPServerIdx(cfg.MCPServers, s.Name) < 0 {
			resetServers = append(resetServers, s.Name)
		}
	}
	for _, a := range prev.Agents {
		if findAgentIdx(cfg, a.Name) < 0 {
			resetAgents = append(resetAgents, a.Name)
		}
	}
	if len(resetServers) == 0 && len(resetAgents) == 0 {
		return ""
	}
	var parts []string
	if len(resetServers) > 0 {
		parts = append(parts, fmt.Sprintf("%d MCP server(s) (%s)", len(resetServers), strings.Join(resetServers, ", ")))
	}
	if len(resetAgents) > 0 {
		parts = append(parts, fmt.Sprintf("%d agent(s) (%s)", len(resetAgents), strings.Join(resetAgents, ", ")))
	}
	backup := "the local scope keeps no backup"
	if scope != "local" {
		backup = "the previous file is kept at config.json.bak"
	}
	return yellow(fmt.Sprintf("  note: rebuild rebuilt the config from your answers — reset %s, and everything the wizard doesn't ask about is back to defaults; %s\n",
		strings.Join(parts, " and "), backup))
}

// initWizardChatPathDefault is the chat-path default proposed for a URL:
// the provider-specific standard endpoint. model is the Azure deployment
// fallback for URLs without a /deployments/<name>/ segment (the prompt
// passes a "<deployment>" placeholder there, apply passes the model name
// once known).
func initWizardChatPathDefault(url, model string) string {
	if isCopilotURL(url) {
		return "/chat/completions"
	}
	if isAzureURL(url) {
		dep := azureDeployment(url)
		if dep == "" {
			dep = model
		}
		return "/deployments/" + dep + "/chat/completions"
	}
	return "/v1/chat/completions"
}

// initWizardChoice is one titled choice of a select/multiselect field.
type initWizardChoice struct{ Value, Label string }

// initWizardField describes one wizard step as a structured input field so
// hosts can offer more than a bare text prompt: ACP turns it into an
// elicitation form field (titled choices, pre-populated defaults — see
// acp_initwizard.go), and the Required/Default flags document exactly which
// steps accept a blank answer and what it becomes. Every Default mirrors the
// bracketed value initWizardPrompt shows and initWizardApply applies on a
// blank — one source, no drift.
type initWizardField struct {
	Name     string // stable form-field key ("agent_name", "provider", ...)
	Label    string // human-readable title
	Kind     string // "text" | "select" | "multiselect"
	Options  []initWizardChoice
	Default  string   // suggested default ("" = none)
	Required bool     // a blank answer is not accepted
	Secret   bool     // a credential — must not go through form channels
	Examples []string // one-click example answers (mirrors the prompt's "e.g." hints)
}

// initWizardFieldFor describes the wizard's current step.
func initWizardFieldFor(st *initWizardState, opts initWizardOpts) initWizardField {
	switch st.step {
	case initStepFound:
		f := initWizardField{Name: "found", Label: "use something I found", Kind: "select", Default: "1"}
		for i, fd := range st.found {
			f.Options = append(f.Options, initWizardChoice{fmt.Sprint(i + 1), fd.Label + " — " + fd.Detail})
		}
		f.Options = append(f.Options, initWizardChoice{fmt.Sprint(len(st.found) + 1), "None of these — let me choose"})
		return f
	case initStepClaudeLogin:
		return initWizardField{Name: "claude_login", Label: "sign in to Claude Code now (opens your browser)?",
			Kind: "select", Default: "y", Options: []initWizardChoice{{"y", "yes — open the browser"}, {"n", "no — I'll do it later"}}}
	case initStepProvider:
		return initWizardField{Name: "provider", Label: "which AI answers your everyday prompts", Kind: "select",
			Default: "local", Options: initWizardProviderChoices}
	case initStepURL:
		f := initWizardField{Name: "url", Label: "server URL", Kind: "text",
			Default: initWizardURLDefault(st.primary.Provider)}
		f.Required = f.Default == ""
		// Only directly-usable presets become one-click suggestions (the
		// default is its own button already).
		if ps := initWizardURLPresets(st.primary.Provider); len(ps) > 1 {
			for _, p := range ps[1:] {
				f.Examples = append(f.Examples, p.URL)
			}
		}
		return f
	case initStepRunCmd:
		return initWizardField{Name: "run_cmd", Label: "server start command (optional)", Kind: "text"}
	case initStepModel:
		f := initWizardField{Name: "model", Label: "model name", Kind: "text",
			Required: initWizardNeedsModel(st.primary.Provider)}
		// Models the server reported: the first is the default, the rest are
		// one-click examples.
		if len(st.modelChoices) > 0 {
			f.Default = st.modelChoices[0]
			f.Required = false
			f.Examples = st.modelChoices[1:]
			return f
		}
		if st.modelDefault != "" {
			f.Default = st.modelDefault
			f.Required = false
		}
		// One-click examples mirror the prompt's "e.g." hints (placeholders
		// like "<deployment>" stay text-only).
		switch {
		case isCopilotURL(st.primary.URL):
			f.Examples = []string{"claude-sonnet-4.6", "gpt-4o"}
		case isAzureURL(st.primary.URL):
			f.Examples = []string{"gpt-4.1"}
		case st.primary.Provider == "bearer":
			if strings.Contains(st.primary.URL, "openrouter.ai") {
				f.Examples = []string{"meta-llama/llama-3.1-8b-instruct"}
			}
		case st.primary.Provider == "aider-cli":
			f.Examples = []string{"gpt-4o"}
		case st.primary.Provider == "local":
			f.Examples = []string{"qwen2.5-coder"}
		}
		return f
	case initStepAuth:
		// A credential: elicitation form mode MUST NOT carry secrets (API
		// keys included), so the wizard asks this one as typed input (with
		// skip/type clicks first where the client has buttons) — see
		// acp_initwizard.go's runInitDialogs.
		return initWizardField{Name: "api_key", Label: "API key", Kind: "text", Secret: true}
	case initStepTokenCmd:
		f := initWizardField{Name: "token_cmd", Label: "token command", Kind: "text"}
		if isCopilotURL(st.primary.URL) {
			if host := copilotHostname(st.primary.URL); host != "" {
				f.Default = "gh auth token --hostname " + host
			} else {
				f.Default = "gh auth token"
			}
		} else {
			f.Examples = []string{"gh auth token", "op read op://vault/item/field"}
		}
		return f
	case initStepAWSRegion:
		return initWizardField{Name: "aws_region", Label: "AWS region", Kind: "text", Required: true,
			Examples: []string{"us-east-1", "eu-west-1"}}
	case initStepLimits:
		f := initWizardField{Name: "context_window_tokens", Label: "context window in tokens", Kind: "text"}
		if v, ok := modelsdev.Lookup(st.primary.Model); ok {
			f.Default = strconv.Itoa(v)
		}
		return f
	case initStepEscalation:
		return initWizardField{Name: "escalation", Label: "use Claude Code as escalation agent?",
			Kind: "select", Default: initWizardEscalationDefault(),
			Options: []initWizardChoice{{"y", "yes"}, {"n", "no"}}}
	case initStepTuning:
		return initWizardField{Name: "tuning", Label: "fine-tune optional settings now?",
			Kind: "select", Default: "n",
			Options: []initWizardChoice{{"n", "no — use sensible defaults"}, {"y", "yes — ask me"}}}
	case initStepAgentTools:
		f := initWizardField{Name: "agent_tools", Label: "agents to enable as tools", Kind: "multiselect"}
		for _, n := range opts.AgentNames {
			f.Options = append(f.Options, initWizardChoice{Value: n, Label: n})
		}
		return f
	case initStepScope:
		return initWizardField{Name: "scope", Label: "where should this config live?", Kind: "select", Default: initWizardDefaultScope(st),
			Options: []initWizardChoice{
				{"local", "local project — " + filepath.Join(config.LocalConfigDir, "config.json") + " (overrides global here)"},
				{"global", "global — " + config.DirLabel() + "/config.json (every project)"},
			}}
	case initStepImport:
		f := initWizardField{Name: "import", Label: "MCP servers found in other tools' configs — which should milk use?", Kind: "multiselect"}
		for _, s := range st.imported {
			f.Options = append(f.Options, initWizardChoice{Value: s.Name, Label: s.Name + " — " + s.Detail + " (" + s.Origin + ")"})
		}
		return f
	}
	return initWizardField{}
}

// initWizardPick is one clickable answer for a wizard step, offered by hosts
// that can render buttons (the ACP choice prompt): a discrete choice, a
// one-click example, or the step's blank answer ("use default" — the click
// that stands in for the empty turn ACP chat can't send). Custom marks the
// "type it myself" escape hatch, which hands the step to typed input.
type initWizardPick struct {
	Value  string // the answer fed to initWizardApply ("" = the blank answer)
	Label  string
	Custom bool
}

// initWizardPicks returns the clickable answers for a field. Selects are a
// closed set of titled choices (default marked); text fields offer the blank
// answer (the default, or skip) plus one-click examples; secrets never carry
// a value — only "skip" vs "type it". Every open-ended list ends with the
// Custom escape. A lone Custom entry means "nothing worth clicking" — hosts
// ask for typed input directly.
func initWizardPicks(f initWizardField) []initWizardPick {
	var picks []initWizardPick
	switch f.Kind {
	case "select":
		for _, o := range f.Options {
			label := o.Label
			if o.Value == f.Default {
				label += " (default)"
			}
			picks = append(picks, initWizardPick{Value: o.Value, Label: label})
		}
		return picks // closed set — no typed escape
	case "multiselect":
		picks = append(picks, initWizardPick{Label: "skip — none"})
		if len(f.Options) > 0 {
			var all []string
			for _, o := range f.Options {
				all = append(all, o.Value)
			}
			picks = append(picks, initWizardPick{Value: strings.Join(all, ","), Label: "enable all — " + strings.Join(all, ", ")})
		}
	default:
		switch {
		case f.Secret:
			picks = append(picks, initWizardPick{Label: "skip — no credential"})
		case f.Default != "":
			picks = append(picks, initWizardPick{Label: "use default — " + f.Default})
		case !f.Required:
			picks = append(picks, initWizardPick{Label: "skip"})
		}
		for _, ex := range f.Examples {
			picks = append(picks, initWizardPick{Value: ex, Label: ex})
		}
	}
	picks = append(picks, initWizardPick{Custom: true, Label: "type my own value…"})
	return picks
}

// initWizardDefaultWord reports whether a plain answer stands in for the
// empty answer that means "take the default" in the TUI. ACP chat clients
// generally refuse to send an empty message, so over ACP the words "default"
// and "-" play that role: they feed initWizardApply as blank, which applies
// the step's default where there is one and re-prompts where there isn't.
func initWizardDefaultWord(answer string) bool {
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "default", "-":
		return true
	}
	return false
}

// initWizardFieldValue extracts the answer string for one field from an
// accepted form's content (the elicitation spec's content values:
// string/number/boolean/string[]). A missing key means the untouched
// default was submitted — the empty answer initWizardApply already treats
// as "take the default".
func initWizardFieldValue(content map[string]any, f initWizardField) string {
	v, ok := content[f.Name]
	if !ok || v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case bool:
		if x {
			return "y"
		}
		return "n"
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case []any:
		parts := make([]string, 0, len(x))
		for _, e := range x {
			if s, ok := e.(string); ok && s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, ",")
	}
	return fmt.Sprintf("%v", v)
}
