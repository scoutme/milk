package local

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"

	"go.opentelemetry.io/otel/attribute"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/obs"
	"github.com/scoutme/milk/internal/session"
)

// tool_search — deferred tool schemas with on-demand loading (issue #480,
// design/tool-search:docs/internal/design/tool-search-design.md §3).
//
// Wire shape (config tool_search: "auto"): the tools array becomes three
// layers and never changes within a session —
//
//  1. pinned tools keep their full schemas (subject to tool_description_tier):
//     the core coding surface plus every tool the prompt rules mandate;
//  2. the tool_search tool ({query, limit?}) searches deferred tool metadata
//     (BM25) and returns full schemas as tool-result text;
//  3. deferred tools get a small stub (name + first description sentence +
//     "deferred: run tool_search('<name>') …") — the first N of them only
//     (stub cap); past the cap a deferred tool is discoverable via
//     tool_search only.
//
// Loading a tool never changes the wire: the schema is delivered inside a
// tool result (message tail, cache-friendly) and the model may call the tool
// immediately — milk validates emitted args against the real schema at
// dispatch time. Deferred tools called without loading run under a guess-
// safe policy (read-only tools execute on valid args; state-changing tools
// are refused), and every validation failure echoes the full schema as the
// canonical corrective path.

const (
	toolSearchToolName     = "tool_search"
	toolSearchDefaultLimit = 5
	toolSearchMaxLimit     = 20
	// toolSearchStubDescMax is the budget for the auto-generated stub
	// excerpt (the first description sentence, truncated at a word
	// boundary with "…"). The full stub description also carries the
	// fixed "— deferred: run tool_search(…)" directive; the full stub
	// ENTRY (wire envelope + name + description + open schema) is capped
	// at toolSearchStubEntryMax bytes. "<120 B per stub" cannot hold as a
	// total: the wire envelope alone is ~130 B (issue #480 resolution 1).
	toolSearchStubDescMax  = 120
	toolSearchStubEntryMax = 320
)

// toolSearchDescription is the fixed tool_search description (design §3.1 —
// fixed so it does not change while deferred tools register).
const toolSearchDescription = "Searches deferred tool metadata (BM25) and returns full schemas for the matches. Some tools — MCP servers, plugins, rarely used built-ins — are deferred; search before calling them. For MCP tool discovery always use tool_search."

// toolSearchSchema is the tool_search wire schema: {query: string,
// limit?: int} — default 5, cap 20.
func toolSearchSchema() map[string]any {
	return map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        toolSearchToolName,
			"description": toolSearchDescription,
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "Search query for deferred tools."},
					"limit": map[string]any{"type": "integer", "description": fmt.Sprintf("Maximum number of tools to return (default %d, cap %d).", toolSearchDefaultLimit, toolSearchMaxLimit)},
				},
				"required": []string{"query"},
			},
		},
	}
}

// corePinnedTools is the core coding surface (issue #480's core 10): always
// pinned, always callable with full schemas.
var corePinnedTools = []string{
	"bash", "bash_output", "find_files", "grep", "read_file",
	"write_file", "edit_file", "multiedit", "list_dir", "project_map",
}

// rulePinnedTools are the tools the prompt rules mandate (plus the ones the
// rule-text scan in TestPinDriftGuard picks up — see that test): a rule must
// never reference a tool the model cannot call immediately. Keep in sync
// with the rule constants in local.go / boardtools.go — the guard test fails
// the build when a rule starts referencing a tool missing from this list.
var rulePinnedTools = []string{
	"record_memory", "get_memory", "list_memory", "forget_memory",
	"get_metrics", "create_task", "update_task", "list_tasks", "complete_task",
	"current_need", "get_session_context", "spawn_background_agent",
	"board_get", "board_claim", "board_update", "board_post",
	"status_background_agent", "wait_background_agent", "cancel_background_agent",
	// Referenced by the git-provenance / config-write rules:
	"escalate", "milk_config_help",
}

// memoryPinnedTools stay pinned under the small context profile even where
// no rule text names them: cross-session memory is the feature a small model
// most needs and least discovers on its own (ADR-0113).
var memoryPinnedTools = []string{"record_memory", "get_memory", "list_memory", "forget_memory"}

// slimPinSet is the small context profile's pin set (ADR-0113): the core
// coding tools, the memory tools, and every tool on the wire that ruleText —
// the rules this turn's prompt will carry — names as a word, so no rule ever
// mandates a tool the model must search for first. Config pins add to it;
// config unpins remove non-core entries, as in toolSearchPinSetWith.
func slimPinSet(wireNames []string, ruleText string, extra, unpin []string) map[string]bool {
	pin := make(map[string]bool, len(corePinnedTools)+len(memoryPinnedTools))
	core := make(map[string]bool, len(corePinnedTools))
	for _, n := range corePinnedTools {
		pin[n], core[n] = true, true
	}
	for _, n := range memoryPinnedTools {
		pin[n] = true
	}
	for _, n := range wireNames {
		if !pin[n] && namesWord(ruleText, n) {
			pin[n] = true
		}
	}
	for _, n := range unpin {
		if n = strings.TrimSpace(n); n != "" && !core[n] {
			delete(pin, n)
		}
	}
	for _, n := range extra {
		if n = strings.TrimSpace(n); n != "" {
			pin[n] = true
		}
	}
	return pin
}

// namesWord reports whether text contains name delimited by non-identifier
// characters (tool names are [a-z0-9_]).
func namesWord(text, name string) bool {
	isIdent := func(b byte) bool {
		return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
	}
	for i := 0; ; {
		j := strings.Index(text[i:], name)
		if j < 0 {
			return false
		}
		j += i
		end := j + len(name)
		if (j == 0 || !isIdent(text[j-1])) && (end == len(text) || !isIdent(text[end])) {
			return true
		}
		i = j + 1
	}
}

// slimRuleText is the rule text the small profile scans for tool names: the
// system prompt this agent renders at its tier (role text, project
// instructions included) plus every guidance block and reminder that can
// accompany it. Over-inclusion only over-pins, which is safe. "" outside the
// small profile.
func (a *Agent) slimRuleText(sess *session.Session) string {
	if !a.smallContext {
		return ""
	}
	cwd := ""
	if sess != nil {
		cwd = sess.CWD
	}
	var b strings.Builder
	b.WriteString(buildSystemPromptOpts(cwd, a.selfName, a.escalationName, a.workflowRole, a.systemPromptTier,
		a.disableProjectInstructions, 0, a.ownsConversationFromStart(sess), a.soloPrimary()))
	b.WriteString(memoryToolGuidance)
	b.WriteString(projectMapGuidance)
	if a.smallContextLeanRules() {
		b.WriteString(currentNeedGuidanceLean)
	}
	if includeFamilyGuidance(a.systemPromptTier) {
		for _, g := range []string{backgroundAgentGuidance, backgroundPeerGuidance, taskToolGuidance, boardToolGuidance} {
			b.WriteString(g)
		}
	}
	if a.taskStore != nil {
		b.WriteString(openTasksReminder(a.taskStore))
	}
	b.WriteString(a.customPrompt)
	return b.String()
}

// toolSearchPinSet is the implicit pin set (core + rule-mandated) plus the
// agent's config extras (AgentConfig.ToolSearchPin).
func toolSearchPinSet(extra []string) map[string]bool {
	return toolSearchPinSetWith(extra, nil)
}

// toolSearchPinSetWith additionally removes the config's unpin entries
// (AgentConfig.ToolSearchUnpin) — except the core coding tools, which stay
// pinned whatever the config says. An explicit pin entry wins over an unpin
// entry for the same name.
func toolSearchPinSetWith(extra, unpin []string) map[string]bool {
	pin := make(map[string]bool, len(corePinnedTools)+len(rulePinnedTools)+len(extra))
	for _, n := range corePinnedTools {
		pin[n] = true
	}
	for _, n := range rulePinnedTools {
		pin[n] = true
	}
	core := make(map[string]bool, len(corePinnedTools))
	for _, n := range corePinnedTools {
		core[n] = true
	}
	for _, n := range unpin {
		if n = strings.TrimSpace(n); n != "" && !core[n] {
			delete(pin, n)
		}
	}
	for _, n := range extra {
		if n = strings.TrimSpace(n); n != "" {
			pin[n] = true
		}
	}
	return pin
}

// toolSearchDeferred classifies one registered name: deferred unless pinned.
// Dynamic-prefix tools (mcp_<server>_<tool>, agent_<name>) are deferred by
// default — a config tool_search_pin entry pins them explicitly.
func toolSearchDeferred(name string, pin map[string]bool) bool {
	return !pin[name]
}

// guessSafeTools are the read-only tools a deferred call may execute without
// a prior tool_search when the args validate against the real schema (design
// §3.2). Everything else is treated as state-changing and refused until
// loaded — a guessed destructive call that happens to validate is worse than
// any token cost. Static classification, never inferred at runtime.
var guessSafeTools = map[string]bool{
	"bash_output": true, "find_files": true, "grep": true, "read_file": true,
	"list_dir": true, "project_map": true, "get_session_context": true,
	"http_request": true, "web_fetch": true, "http_get": true, // http_get: deprecated alias of web_fetch
	"open_file": true, "get_memory": true, "list_memory": true,
	"search_signals": true, "get_metrics": true, "get_context_stats": true,
	"milk_config_help": true, "board_get": true,
	"status_background_agent": true, "wait_background_agent": true,
	"skill": true, // skill loads read-only procedure text
}

// toolSearchStore is the session-wide tool_search state on the Agent: the
// loaded set (mutex-map pointer, the toolUseTracker pattern — see
// reduction.go), the wire-side counts, and the prompt line. Shared across
// With*/cloneForBackground shallow copies; nil-safe like toolUseTracker.
type toolSearchStore struct {
	mu     sync.Mutex
	loaded map[string]bool
	loads  int // total tools marked loaded (metric)
	line   string
	stubs  int // stubs on the wire (metric)
	// corrections counts corrective results delivered per call key
	// (tool name + raw args / search query) so a repeated identical call
	// gets escalating, varied wording instead of byte-identical results.
	corrections map[string]int
	// engage is the session's engagement decision (threshold, see
	// decideEngage). It is re-evaluated only when the deferred tool set
	// changes while not engaged, and is one-way: once engaged, a session
	// stays engaged (its history carries tool_search results).
	engageDecided bool
	engaged       bool
	engageSaving  int
	engageSig     string // identity of the deferred set the decision was made for
}

// decideEngage returns whether tool_search engages for this session. The
// estimated net saving (computed lazily by saving) is compared with min.
//
// The decision is stable while the deferred tool set is unchanged: the same
// set always gives the same answer, so the wire is byte-constant between
// turns. It is re-made when sig (the deferred set's identity) changes and the
// session is not yet engaged — e.g. an MCP server connected mid-session. That
// is safe for the prompt cache because the tools array already changes on such
// a turn (new schemas or new stubs), which invalidates the cached prefix
// either way; refusing to engage would only keep every new full schema on the
// wire for the rest of the session. The flip is one-way: an engaged session
// never disengages. changed reports that this call made (or changed) the
// decision, for logging.
func (s *toolSearchStore) decideEngage(min int, sig string, saving func() int) (engaged bool, est int, changed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.engaged {
		return true, s.engageSaving, false
	}
	if !s.engageDecided || s.engageSig != sig {
		s.engageSaving = saving()
		s.engaged = min < 0 || s.engageSaving >= min
		s.engageDecided = true
		s.engageSig = sig
		changed = true
	}
	return s.engaged, s.engageSaving, changed
}

func newToolSearchStore() *toolSearchStore {
	return &toolSearchStore{loaded: map[string]bool{}, corrections: map[string]int{}}
}

// markLoaded records tools as loaded (schema delivered or valid guess-safe
// call). Nil-safe.
func (s *toolSearchStore) markLoaded(names ...string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loaded == nil {
		s.loaded = map[string]bool{}
	}
	for _, n := range names {
		if !s.loaded[n] {
			s.loaded[n] = true
			s.loads++
		}
	}
}

func (s *toolSearchStore) has(name string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loaded[name]
}

// noteCorrective records that a corrective result was delivered for a call
// (keyed by tool name + raw args, or search query) and returns how many times
// it has now been delivered. The caller escalates wording from delivery 2:
// byte-identical corrective results feed identical-call loops, which is what
// the doom-loop detector in runToolLoop later terminates as a safety event.
func (s *toolSearchStore) noteCorrective(key string) int {
	if s == nil {
		return 1
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.corrections == nil {
		s.corrections = map[string]int{}
	}
	s.corrections[key]++
	return s.corrections[key]
}

// loadedToolsMarkerPrefix tags tool results that delivered tool schemas: the
// appended line lists the tools the result just made callable.
//
// Cross-process persistence (issue #480 follow-up): the eval milk-tui adapter
// runs one milk subprocess per turn, so an in-memory loaded set dies with the
// process — without this marker the next turn re-refused tools the model was
// already taught ("it is now loaded" contradicted one turn later), which
// taught small models that refusals are terminal. Run seeds the fresh store
// from this marker in the session history (seedFromHistory), so the loaded
// set lives as long as the session does.
const loadedToolsMarkerPrefix = "loaded_tools:"

var loadedToolsRe = regexp.MustCompile(`loaded_tools:\s*([a-zA-Z0-9_.,\-]+)`)

// parseLoadedTools extracts the marker lines' tool names from a message
// content. Deliberately unanchored: the marker sits inside toolResult JSON
// where newlines are escaped, and it must survive head/tail result trimming
// (it is appended last, inside the kept tail).
func parseLoadedTools(content string) []string {
	matches := loadedToolsRe.FindAllStringSubmatch(content, -1)
	var out []string
	for _, m := range matches {
		for _, n := range strings.Split(m[1], ",") {
			if n != "" {
				out = append(out, n)
			}
		}
	}
	return out
}

// seedFromHistory re-derives the loaded set from the session history's
// schema-delivering results. Idempotent; called at every Run's wire assembly.
func (s *toolSearchStore) seedFromHistory(msgs []Message) {
	if s == nil {
		return
	}
	for _, m := range msgs {
		if m.Role != "tool" {
			continue
		}
		s.markLoaded(parseLoadedTools(m.Content)...)
	}
}

// seedFromCalls marks every tool the history shows as already called as
// loaded. Used once, when tool_search engages on a session that already ran
// with full schemas on the wire.
func (s *toolSearchStore) seedFromCalls(msgs []Message) {
	if s == nil {
		return
	}
	for _, m := range msgs {
		if m.Role != "assistant" {
			continue
		}
		for _, tc := range m.ToolCalls {
			s.markLoaded(tc.Function.Name)
		}
	}
}

// setWireInfo records the per-session wire shape (prompt line, stub count).
// The tools array is constant between tool-set changes, and is rewritten on
// every Run's wire assembly; ReshapeCacheWarm's prompt re-render reads
// promptLine and must stay byte-exact with Run's.
func (s *toolSearchStore) setWireInfo(line string, stubs int) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.line = line
	s.stubs = stubs
}

// sysPromptLine returns the tool_search policy line for the system
// prompt. Classic layout, and the small context profile in either layout
// (ADR-0113): otherwise the stable layout rides the line in the
// <milk-context> block (turnContextBlock) and keeps the system prompt
// byte-constant, so config-dependent text never enters the cacheable
// prefix and the model never sees the policy twice. Under the small profile
// the per-turn copy measurably displaced the turn's own work on a 4B model
// (record_memory on a "keep these notes" turn: 3/10 with the line in the
// block, 10/10 with it in the system prompt), and the line is fixed for the
// session anyway (engagement is decided once).
func (a *Agent) sysPromptLine() string {
	if a.promptLayoutClassic || a.smallContext {
		return a.toolSearch.promptLine()
	}
	return ""
}

func (s *toolSearchStore) promptLine() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.line
}

func (s *toolSearchStore) counts() (stubs, loads int) {
	if s == nil {
		return 0, 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stubs, s.loads
}

// toolSearchRuntime is the dispatch-time state of one tool-search-enabled
// turn: it travels in the context (the WithTurnContext pattern) so only the
// Run path is intercepted — background jobs (RunBackgroundTask) build their
// tool lists elsewhere and never carry it.
type toolSearchRuntime struct {
	pinned   map[string]bool           // pin set incl. config extras
	deferred map[string]map[string]any // name → pre-diet full entry ({"type":"function",…})
	docs     []toolSearchDoc           // search index, name-sorted
	store    *toolSearchStore          // session loaded set
	tier     string                    // tool_description_tier for echoed schemas
}

type toolSearchKey struct{}

func withToolSearch(ctx context.Context, rt *toolSearchRuntime) context.Context {
	return context.WithValue(ctx, toolSearchKey{}, rt)
}

func toolSearchFromContext(ctx context.Context) *toolSearchRuntime {
	rt, _ := ctx.Value(toolSearchKey{}).(*toolSearchRuntime)
	return rt
}

// effectiveToolSearchStubCap resolves the configured stub cap: 0 →
// config.DefaultToolSearchStubCap, negative → no stubs at all.
func effectiveToolSearchStubCap(configured int) int {
	switch {
	case configured < 0:
		return 0
	case configured == 0:
		return config.DefaultToolSearchStubCap
	default:
		return configured
	}
}

// effectiveToolSearchMinSavings resolves the configured engagement threshold:
// 0 → config.DefaultToolSearchMinSavings, negative → -1 (always engage).
func effectiveToolSearchMinSavings(configured int) int {
	switch {
	case configured < 0:
		return -1
	case configured == 0:
		return config.DefaultToolSearchMinSavings
	default:
		return configured
	}
}

// toolSearchNetSavings estimates how many bytes of tools array deferring would
// save: the deferred tools' wire entries (post-diet) minus the stubs that would
// replace them (those within the stub cap; beyond-cap tools vanish entirely)
// minus the tool_search tool. Negative when stubs are no smaller than the
// schemas they replace, as at the lean tier.
func toolSearchNetSavings(byName map[string]map[string]any, deferred, stubbed []string, preDietByName map[string]map[string]any) int {
	size := func(v any) int { b, _ := json.Marshal(v); return len(b) }
	full := 0
	for _, n := range deferred {
		full += size(byName[n])
	}
	stubs := 0
	for _, n := range stubbed {
		stubs += size(toolSearchStubEntry(n, preDietByName[n]))
	}
	return full - stubs - size(toolSearchSchema())
}

// toolSearchAuto reports whether deferred-tool handling runs for this agent:
// an omitted tool_search means "auto" (the documented default, issue #480),
// only an explicit "off" (or any other non-auto value) disables it. Run gates
// applyToolSearch on this, so the default really is auto.
func (a *Agent) toolSearchAuto() bool {
	mode := strings.TrimSpace(a.toolSearchMode)
	return mode == "" || strings.EqualFold(mode, "auto")
}

// applyToolSearch is the wire assembly (design §3.1): run after the tool-
// description diet, it replaces every non-pinned tool with its stub (up to
// the stub cap), inserts the tool_search schema, and returns the dispatch
// runtime for the turn (nil when tool_search is off — the input list is then
// returned unchanged, byte-for-byte status quo). preDiet is the same tool
// list before applyToolDescDiet; the search index and validation read the
// full schemas from it. The input slices are never mutated.
//
// ruleText (small context profile only, else "") selects the slim pin set.
func (a *Agent) applyToolSearch(wire, preDiet []map[string]any, history []Message, ruleText string) ([]map[string]any, *toolSearchRuntime) {
	mode := strings.TrimSpace(a.toolSearchMode)
	if mode == "" {
		// Default (issue #480 flip): omitted = "auto". Explicit "off" opts
		// out and keeps the byte-for-byte full-schema wire; any other value
		// falls back to "off" (config.Validate warns about it).
		mode = "auto"
	}
	if !strings.EqualFold(mode, "auto") {
		return wire, nil
	}
	preDietByName := make(map[string]map[string]any, len(preDiet))
	for _, e := range preDiet {
		preDietByName[toolName(e)] = e
	}
	pin := toolSearchPinSetWith(a.toolSearchPin, a.toolSearchUnpin)
	if a.smallContext && ruleText != "" {
		names := make([]string, 0, len(wire))
		for _, e := range wire {
			names = append(names, toolName(e))
		}
		pin = slimPinSet(names, ruleText, a.toolSearchPin, a.toolSearchUnpin)
	}
	var pinnedEntries []map[string]any
	var deferredNames []string
	for _, e := range wire {
		n := toolName(e)
		if n == toolSearchToolName {
			continue // defensive: never double-insert
		}
		if toolSearchDeferred(n, pin) {
			deferredNames = append(deferredNames, n)
		} else {
			pinnedEntries = append(pinnedEntries, e)
		}
	}
	if len(deferredNames) == 0 {
		// Nothing deferred this run: clear any stale wire info so the prompt
		// line never outlives the deferred set (nil-safe).
		a.toolSearch.setWireInfo("", 0)
		return wire, nil
	}
	sort.Strings(deferredNames) // deterministic stub order: stable by name

	stubCap := effectiveToolSearchStubCap(a.toolSearchStubCap)
	stubbed := deferredNames
	beyondCap := 0
	if len(stubbed) > stubCap {
		beyondCap = len(stubbed) - stubCap
		stubbed = stubbed[:stubCap]
	}

	// Engagement threshold: "auto" only rewrites the wire when it is estimated
	// to pay. Decided once per session and kept (see decideEngage).
	if a.toolSearch == nil {
		a.toolSearch = newToolSearchStore()
	}
	minSavings := effectiveToolSearchMinSavings(a.toolSearchMinSavings)
	engaged, saving, changed := a.toolSearch.decideEngage(minSavings, strings.Join(deferredNames, ","), func() int {
		byName := make(map[string]map[string]any, len(wire))
		for _, e := range wire {
			byName[toolName(e)] = e
		}
		return toolSearchNetSavings(byName, deferredNames, stubbed, preDietByName)
	})
	if changed {
		a.logInfo("tool_search engagement decided",
			"model", a.model, "agent", a.logRole(), "engaged", engaged,
			"estimated_saving_bytes", saving, "min_saving_bytes", minSavings, "deferred", len(deferredNames))
	}
	if !engaged {
		a.toolSearch.setWireInfo("", 0)
		return wire, nil
	}

	out := make([]map[string]any, 0, len(pinnedEntries)+1+len(stubbed))
	out = append(out, pinnedEntries...)
	out = append(out, toolSearchSchema())
	for _, n := range stubbed {
		out = append(out, toolSearchStubEntry(n, preDietByName[n]))
	}

	rt := &toolSearchRuntime{
		pinned:   pin,
		deferred: make(map[string]map[string]any, len(deferredNames)),
		store:    a.toolSearch,
		tier:     a.toolDescTier,
	}
	if rt.store == nil {
		rt.store = newToolSearchStore()
		a.toolSearch = rt.store
	}
	rt.store.seedFromHistory(history)
	if changed && len(history) > 0 {
		// Engaging mid-session (a server connected, or a resumed session):
		// tools the model already called while their full schemas were on the
		// wire have been taught — loading them again would only cost a
		// corrective round trip.
		rt.store.seedFromCalls(history)
	}
	docs := make([]toolSearchDoc, 0, len(deferredNames))
	for _, n := range deferredNames {
		entry := preDietByName[n]
		if entry == nil {
			continue
		}
		rt.deferred[n] = entry
		docs = append(docs, toolSearchDoc{name: n, text: toolSearchText(entry)})
	}
	rt.docs = docs
	rt.store.setWireInfo(toolSearchPromptLine(len(deferredNames), beyondCap, toolSearchCategories(deferredNames)), len(stubbed))
	return out, rt
}

// toolSearchPromptLine renders the one prompt line of the tool_search policy
// (design §3.5): how many tools are deferred, how to load them, the
// categories present (one word each), and — past the stub cap — how many
// exist beyond the listing. Empty when nothing is deferred.
func toolSearchPromptLine(deferred, beyondCap int, categories []string) string {
	if deferred == 0 {
		return ""
	}
	line := fmt.Sprintf("%d tools deferred (MCP, plugins, rarely used). Use tool_search(query) to load schemas; all deferred tools are callable once their schema is known.", deferred)
	if len(categories) > 0 {
		line += " Categories: " + strings.Join(categories, ", ") + "."
	}
	if beyondCap > 0 {
		line += fmt.Sprintf(" %d tools deferred beyond listing — find them with tool_search.", beyondCap)
	}
	return line
}

// toolSearchCategories lists the categories present among the deferred
// names, one word each, deduplicated and sorted (Anthropic's category-hint
// best practice, design §3.5).
func toolSearchCategories(deferredNames []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range deferredNames {
		c := toolSearchCategory(n)
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	sort.Strings(out)
	return out
}

func toolSearchCategory(name string) string {
	switch {
	case strings.HasPrefix(name, "mcp_"):
		return "mcp"
	case strings.HasPrefix(name, "agent_"):
		return "plugin"
	}
	switch name {
	case "http_request", "web_fetch", "http_get":
		return "network"
	case "start_workflow":
		return "workflow"
	case "export_session", "get_context_stats", "search_signals":
		return "observability"
	case "kill_bash", "delete_file", "move_file", "open_file", "skill":
		return "files"
	case "send_background_agent":
		return "background"
	case "ask_user", "escalate":
		return "interaction"
	}
	return "misc"
}

// toolSearchStubEntry builds a deferred tool's wire stub: name + first
// description sentence (≤ toolSearchStubDescMax bytes, word-boundary
// truncated with "…") + the fixed "— deferred: run tool_search(…)"
// directive, over an open schema ({"type":"object"} +
// additionalProperties: true) so no provider-level shape validation blocks a
// call. The full entry stays within toolSearchStubEntryMax bytes.
func toolSearchStubEntry(name string, full map[string]any) map[string]any {
	return map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        name,
			"description": toolSearchStubDescription(name, full),
			"parameters": map[string]any{
				"type":                 "object",
				"properties":           map[string]any{},
				"additionalProperties": true,
			},
		},
	}
}

// stubSuffix is the fixed directive appended to every stub excerpt.
func stubSuffix(name string) string {
	return " — deferred: run tool_search('" + name + "') for its schema before first use"
}

func toolSearchStubDescription(name string, full map[string]any) string {
	fn, _ := full["function"].(map[string]any)
	desc, _ := fn["description"].(string)
	excerpt := truncateAtWord(firstSentence(desc), toolSearchStubDescMax)
	suffix := stubSuffix(name)
	// Enforce the full-entry budget: shrink the excerpt (never the
	// directive) while the entry would exceed toolSearchStubEntryMax.
	for entryLen(name, excerpt+suffix) > toolSearchStubEntryMax && excerpt != "" {
		excerpt = truncateAtWord(excerpt, len([]rune(excerpt))*4/5-1)
	}
	return excerpt + suffix
}

// entryLen is the serialized size of the stub entry for name+description.
func entryLen(name, description string) int {
	b, _ := json.Marshal(toolSearchStubEntryRaw(name, description))
	return len(b)
}

func toolSearchStubEntryRaw(name, description string) map[string]any {
	return map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        name,
			"description": description,
			"parameters": map[string]any{
				"type":                 "object",
				"properties":           map[string]any{},
				"additionalProperties": true,
			},
		},
	}
}

// firstSentence returns the description's first sentence (up to and
// including the first "." at a boundary, or the first line when the text is
// not sentence-punctuated).
func firstSentence(s string) string {
	s = strings.TrimSpace(s)
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\n':
			return strings.TrimSpace(s[:i])
		case '.':
			if i+1 == len(s) || s[i+1] == ' ' {
				return strings.TrimSpace(s[:i+1])
			}
		}
	}
	return s
}

// truncateAtWord caps s at max bytes on a rune boundary, cutting back to the
// last space and appending "…" when a cut happened.
func truncateAtWord(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	cut := s[:max]
	// Stay on a rune boundary.
	for len(cut) > 0 && !isRuneStart(cut[len(cut)-1]) {
		cut = cut[:len(cut)-1]
	}
	if i := strings.LastIndexByte(cut, ' '); i > 0 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,;:(") + "…"
}

// isRuneStart reports whether b can start a UTF-8 rune (not a continuation).
func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// toolSearchText is a tool's search text: its description plus its
// parameters' names and descriptions, recursively resolving local $refs
// (pi's schemaText, tool-search.ts). The name is not included — the ranker
// reads it from the name field.
func toolSearchText(entry map[string]any) string {
	fn, _ := entry["function"].(map[string]any)
	var parts []string
	if d, _ := fn["description"].(string); strings.TrimSpace(d) != "" {
		parts = append(parts, d)
	}
	if params, ok := fn["parameters"]; ok {
		collectSchemaText(params, params, &parts, map[string]bool{})
	}
	return strings.Join(parts, " ")
}

// collectSchemaText appends the description and property-name text of a
// schema fragment, following local $refs into root once each (seen is keyed
// by the $ref string — schemas are plain maps, which cannot key a set).
func collectSchemaText(schema, root any, parts *[]string, seen map[string]bool) {
	m, ok := schema.(map[string]any)
	if !ok {
		return
	}
	if ref, ok := m["$ref"].(string); ok && !seen[ref] {
		seen[ref] = true
		if target := resolveSchemaRef(ref, root); target != nil {
			collectSchemaText(target, root, parts, seen)
		}
	}
	if d, ok := m["description"].(string); ok && strings.TrimSpace(d) != "" {
		*parts = append(*parts, d)
	}
	if props, ok := m["properties"].(map[string]any); ok {
		keys := make([]string, 0, len(props))
		for k := range props {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			*parts = append(*parts, k)
			collectSchemaText(props[k], root, parts, seen)
		}
	}
	collectSchemaText(m["items"], root, parts, seen)
	for _, key := range []string{"anyOf", "oneOf", "allOf"} {
		if variants, ok := m[key].([]any); ok {
			for _, v := range variants {
				collectSchemaText(v, root, parts, seen)
			}
		}
	}
}

// resolveSchemaRef resolves a local JSON-pointer $ref ("#/$defs/Foo") inside
// root. Remote or malformed refs resolve to nil and are skipped.
func resolveSchemaRef(ref string, root any) any {
	if !strings.HasPrefix(ref, "#") {
		return nil
	}
	path := strings.TrimPrefix(ref, "#")
	if path == "" || path == "/" {
		return root
	}
	cur := root
	for _, seg := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		seg = strings.ReplaceAll(strings.ReplaceAll(seg, "~1", "/"), "~0", "~")
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur, ok = m[seg]
		if !ok {
			return nil
		}
	}
	return cur
}

// tieredFunctionSchema returns the "function" submap of a full entry with
// the agent's tool_description_tier applied (search results and schema
// echoes honor the same diet as the wire).
func tieredFunctionSchema(entry map[string]any, tier string) map[string]any {
	dieted := applyToolDescDiet([]map[string]any{entry}, tier)
	if len(dieted) == 0 {
		return map[string]any{}
	}
	fn, _ := dieted[0]["function"].(map[string]any)
	return fn
}

// interceptToolSearch is the dispatch-time interception (issue #480),
// called at the top of dispatchOneTool when the turn carries a
// toolSearchRuntime. handled=false means "fall through to normal dispatch":
// pinned/loaded/unknown tools, and guess-safe deferred tools whose args
// validated (they are marked loaded and executed normally).
func (a *Agent) interceptToolSearch(ctx context.Context, rt *toolSearchRuntime, tc toolCall) (toolCallOutcome, bool) {
	name := tc.Function.Name
	if name == toolSearchToolName {
		result := a.runToolSearch(ctx, rt, tc.Function.Arguments)
		return toolCallOutcome{msg: Message{Role: "tool", Content: result, ToolCallID: tc.ID}, soft: true}, true
	}
	if rt.pinned[name] || rt.store.has(name) {
		return toolCallOutcome{}, false
	}
	entry, deferred := rt.deferred[name]
	if !deferred {
		return toolCallOutcome{}, false
	}
	if guessSafeTools[name] {
		if err := validateToolArgs(entry, tc.Function.Arguments); err != nil {
			attempt := rt.store.noteCorrective("echo:" + name + "\x00" + tc.Function.Arguments)
			result := toolSearchSchemaEcho(name, entry, rt.tier, err, attempt)
			obs.Inc(ctx, inferenceScope, "milk.tools.tool_search_schema_echoes",
				attribute.String("name", name))
			return toolCallOutcome{msg: Message{Role: "tool", Content: result, ToolCallID: tc.ID}, soft: true}, true
		}
		rt.store.markLoaded(name) // valid read: execute + mark loaded
		return toolCallOutcome{}, false
	}
	// Corrective refusal (re-verify-1 finding): refuse the guessed
	// mutating call, but teach inline — echo the tier'd schema and mark
	// the tool loaded so the very next call can proceed without a search
	// round trip. The guess-safe property is preserved: the guessed call
	// never executed, and the model now holds the real semantics.
	fn := tieredFunctionSchema(entry, rt.tier)
	schemaJSON, _ := json.Marshal(fn)
	body := fmt.Sprintf("%s did not run. It is now loaded: call %s again — unchanged arguments are fine — and it will execute.\n\n%s is deferred and state-changing — it must not run on guessed arguments. %s\n\n%s schema above; read the semantics, then re-call with correct arguments.\n%s %s", name, name, name, schemaJSON, name, loadedToolsMarkerPrefix, name)
	result := toolResult{Error: body}.String()
	obs.Inc(ctx, inferenceScope, "milk.tools.tool_search_refusals",
		attribute.String("name", name))
	rt.store.markLoaded(name)
	return toolCallOutcome{msg: Message{Role: "tool", Content: result, ToolCallID: tc.ID}, soft: true}, true
}

// runToolSearch executes the tool_search tool: BM25 over the deferred tools'
// metadata, full schemas (tier'd) in the result text, returned matches
// marked loaded. Never an error for "nothing found".
func (a *Agent) runToolSearch(ctx context.Context, rt *toolSearchRuntime, argsJSON string) string {
	var args map[string]any
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return toolResult{Error: "invalid arguments: " + err.Error()}.String()
	}
	query, _ := args["query"].(string)
	if strings.TrimSpace(query) == "" {
		return toolResult{Error: "query must not be empty"}.String()
	}
	attempt := rt.store.noteCorrective("search:" + query)
	limit := toolSearchDefaultLimit
	if raw, ok := args["limit"]; ok && raw != nil {
		f, isNum := raw.(float64)
		if !isNum || f != float64(int(f)) || f <= 0 {
			return toolResult{Error: "limit must be a positive integer"}.String()
		}
		limit = int(f)
		if limit > toolSearchMaxLimit {
			limit = toolSearchMaxLimit
		}
	}
	obs.Inc(ctx, inferenceScope, "milk.tools.tool_search_calls")
	ranked := rankToolSearchDocs(query, rt.docs)
	if len(ranked) == 0 {
		return "No matching tools found."
	}
	top := ranked
	if len(top) > limit {
		top = top[:limit]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Loaded %d tools:\n", len(top))
	for _, name := range top {
		fn := tieredFunctionSchema(rt.deferred[name], rt.tier)
		first := firstDescriptionLine(fn)
		marker := ""
		if rt.store.has(name) {
			marker = " (already loaded)"
		}
		fmt.Fprintf(&b, "- %s — %s%s\n", name, first, marker)
		if schemaJSON, err := json.Marshal(fn); err == nil {
			fmt.Fprintf(&b, "schema: %s\n", schemaJSON)
		}
	}
	if rest := ranked[len(top):]; len(rest) > 0 {
		fmt.Fprintf(&b, "Also matched: %s\n", strings.Join(rest, ", "))
	}
	rt.store.markLoaded(top...)
	outStr := b.String()
	if attempt >= 2 {
		outStr = fmt.Sprintf("NOTE: you already ran this exact search (attempt %d). The matches are below — CALL one of them now instead of searching again.\n\n%s", attempt, outStr)
	}
	outStr += "\n" + loadedToolsMarkerPrefix + " " + strings.Join(top, ",")
	return toolResult{Output: outStr}.String()
}

// firstDescriptionLine is the one-line summary of a schema's description.
func firstDescriptionLine(fn map[string]any) string {
	desc, _ := fn["description"].(string)
	if i := strings.IndexByte(desc, '\n'); i >= 0 {
		desc = desc[:i]
	}
	if d := strings.TrimSpace(desc); d != "" {
		return d
	}
	return "(no description)"
}

// validateToolArgs checks emitted arguments against the real schema: valid
// JSON object, every required parameter present, no unknown parameters when
// the schema declares properties (design §3.2's guess-safe gate).
func validateToolArgs(entry map[string]any, argsJSON string) error {
	var args map[string]any
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return fmt.Errorf("arguments must be a JSON object: %v", err)
	}
	fn, _ := entry["function"].(map[string]any)
	params, _ := fn["parameters"].(map[string]any)
	for _, req := range stringSlice(params["required"]) {
		if _, ok := args[req]; !ok {
			return fmt.Errorf("missing required parameter %q", req)
		}
	}
	if props, ok := params["properties"].(map[string]any); ok {
		for k := range args {
			if _, has := props[k]; !has {
				return fmt.Errorf("unknown parameter %q", k)
			}
		}
	}
	return nil
}

// stringSlice normalizes a schema "required" value ([]string in built-in
// schemas, []any after a JSON round trip).
func stringSlice(v any) []string {
	switch n := v.(type) {
	case []string:
		return n
	case []any:
		out := make([]string, 0, len(n))
		for _, e := range n {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// toolSearchSchemaEcho is the canonical corrective path (design §3.2): a
// validation failure returns the tier'd full schema plus the one-line fix
// hint — it covers guess-wrong args and schema text lost to compaction.
// Repeats of the same wrong args escalate (attempt N) instead of returning
// byte-identical text — identical results feed identical-call loops.
func toolSearchSchemaEcho(name string, entry map[string]any, tier string, problem error, attempt int) string {
	fn := tieredFunctionSchema(entry, tier)
	schemaJSON, _ := json.Marshal(fn)
	note := ""
	if attempt >= 2 {
		note = fmt.Sprintf("ATTEMPT %d — identical arguments as your previous call; repeating them cannot change this result. Fix the arguments against the schema below, run tool_search(\"%s\") first, or skip this step and continue.\n\n", attempt, name)
	}
	return toolResult{Error: fmt.Sprintf("%s%s: %v\n\n%s\n\n%s schema above; fix the arguments and call again.", note, name, problem, schemaJSON, name)}.String()
}
