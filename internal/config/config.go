package config

import (
	"crypto/md5"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/scoutme/milk/internal/loop"
	"github.com/scoutme/milk/internal/modelsdev"
)

// LocalConfigDir is the name of the per-project config directory relative to
// the active directory. When present, its config.json is deep-merged over the
// global config.
const LocalConfigDir = ".milk"

// LocalConfigPath returns the absolute path to the local config file for the
// process working directory — the wrapper hosts use when no session directory
// is in scope (CLI one-shots). See LocalConfigPathIn.
func LocalConfigPath() (string, error) { return LocalConfigPathIn("") }

// LocalConfigPathIn resolves the project-local config (.milk/config.json)
// against dir — the *currently selected* directory (the bound session's cwd),
// NOT a fixed default: project-local config follows the session, so resuming a
// session stored under another directory — or an ACP session whose client
// chose its own workspace dir — merges that directory's local config. An empty
// dir falls back to the process working directory.
func LocalConfigPathIn(dir string) (string, error) {
	base := dir
	if base == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("resolving cwd for local config: %w", err)
		}
		base = cwd
	}
	return filepath.Join(base, LocalConfigDir, "config.json"), nil
}

// HasLocalConfig reports whether a local config file exists in the process
// working directory. Used to decide whether to show the scope prompt. See
// HasLocalConfigIn for the session-aware form.
func HasLocalConfig() bool { return HasLocalConfigIn("") }

// HasLocalConfigIn reports whether dir has a project-local config file (see
// LocalConfigPathIn for the empty-dir rule).
func HasLocalConfigIn(dir string) bool {
	p, err := LocalConfigPathIn(dir)
	if err != nil {
		return false
	}
	_, err = os.Stat(p)
	return err == nil
}

// SaveLocal writes the given Config as the local (.milk/config.json) config
// file for the process working directory. See SaveLocalIn.
func SaveLocal(cfg Config) error { return SaveLocalIn(cfg, "") }

// SaveLocalIn writes the local config under dir (see LocalConfigPathIn for
// the empty-dir rule), creating the directory if needed. Unlike Save(), this
// does NOT write the backup — local configs are project-scoped and don't need
// the global recovery mechanism. Writes are atomic, lock-serialized and
// subject to the persist guard (#404).
func SaveLocalIn(cfg Config, dir string) error { return saveLocalIn(cfg, dir, false) }

// SaveLocalInForced is SaveLocalIn for explicit recovery paths (the init
// wizard rebuilding a config after a failed load); a successful write clears
// the persist guard.
func SaveLocalInForced(cfg Config, dir string) error { return saveLocalIn(cfg, dir, true) }

func saveLocalIn(cfg Config, dir string, force bool) error {
	p, err := LocalConfigPathIn(dir)
	if err != nil {
		return err
	}
	if err := persistAllowed(cfg, force); err != nil {
		emitSaveEvent(SaveEvent{Kind: "refused", Path: p, Err: err})
		return err
	}
	d := filepath.Dir(p)
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := writeConfigFilePreserving(p, data, "saved", false); err != nil {
		return err
	}
	if force {
		setPersistGuard(false) // the forced write put a real config on disk
	}
	return nil
}

// ErrConfigFileExists is returned by SaveEmptyConfigIn when the target config
// file already exists: an empty init is a bootstrap, never a reset.
var ErrConfigFileExists = errors.New("config file already exists")

// SaveEmptyConfigIn writes a minimal empty-object config ("{}") at the given
// scope — "local" → <dir>/.milk/config.json (see LocalConfigPathIn for the
// empty-dir rule), anything else → the state root's config.json — and returns
// the path written. It is the no-wizard bootstrap for a project-local override
// (ADR-0045 §4a): an empty local config overrides nothing, so every field
// keeps inheriting from the global config until commands (or the user) fill
// it in. Refuses to touch an existing file (ErrConfigFileExists) — this
// creates, never overwrites. The write is atomic and lock-serialized, and
// clears the persist guard (#404): an explicit bootstrap puts a real config
// on disk, like the init wizard's rebuild.
func SaveEmptyConfigIn(scope, dir string) (string, error) {
	var p string
	if scope == "local" {
		var err error
		if p, err = LocalConfigPathIn(dir); err != nil {
			return "", err
		}
	} else {
		d, err := Dir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(d, "config.json")
	}
	if _, err := os.Stat(p); err == nil {
		return p, ErrConfigFileExists
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return p, err
	}
	if err := writeConfigFile(p, []byte("{}\n"), "created", false); err != nil {
		return p, err
	}
	setPersistGuard(false)
	return p, nil
}

// DeepMerge merges src into dst using the following rules:
//   - Scalar fields in src overwrite dst when non-zero (int != 0, string != "", bool == true)
//   - Pointer fields in src overwrite dst when non-nil
//   - Slice fields in src replace dst entirely (except MCPServers and Agents which merge by name)
//   - Nested structs are merged recursively
//
// The merge is applied in-place to dst and dst is returned.
//
// Deprecated: file-overlay load paths use ApplyLocalOverlay (JSON Merge
// Patch), which distinguishes keys the overlay does not set from keys set to
// a zero value — typed zero-cannot-explain semantics cannot, and the
// difference is what made partial overlays reset fields instead of inheriting
// them (issue #475). DeepMerge remains only for typed callers and its tests;
// never reintroduce it at a load site.
func DeepMerge(dst, src Config) Config {
	// Scalar overrides
	if src.Agent != "" {
		dst.Agent = src.Agent
	}
	if src.EscalationAgent != "" {
		dst.EscalationAgent = src.EscalationAgent
	}
	if src.PrimaryAlternative != "" {
		dst.PrimaryAlternative = src.PrimaryAlternative
	}
	if src.EscalationAlternative != "" {
		dst.EscalationAlternative = src.EscalationAlternative
	}
	if src.Colorization != "" {
		dst.Colorization = src.Colorization
	}
	if src.ContextBudgetChars != 0 {
		dst.ContextBudgetChars = src.ContextBudgetChars
	}
	if src.MemoryReinjectionTurns != 0 {
		dst.MemoryReinjectionTurns = src.MemoryReinjectionTurns
	}
	if src.MemoryReinjectionBytes != 0 {
		dst.MemoryReinjectionBytes = src.MemoryReinjectionBytes
	}
	if src.PerceptInjectMax != 0 {
		dst.PerceptInjectMax = src.PerceptInjectMax
	}
	if src.PerceptInjectMaxBytes != 0 {
		dst.PerceptInjectMaxBytes = src.PerceptInjectMaxBytes
	}
	if src.PerceptInjectMinW != 0 {
		dst.PerceptInjectMinW = src.PerceptInjectMinW
	}
	if src.PerceptStoreMax != 0 {
		dst.PerceptStoreMax = src.PerceptStoreMax
	}
	if src.LocalMemoryResultMaxBytes != 0 {
		dst.LocalMemoryResultMaxBytes = src.LocalMemoryResultMaxBytes
	}
	if src.LocalToolResultMaxBytes != 0 {
		dst.LocalToolResultMaxBytes = src.LocalToolResultMaxBytes
	}
	if src.LocalMemoryReinjectionTurns != 0 {
		dst.LocalMemoryReinjectionTurns = src.LocalMemoryReinjectionTurns
	}
	if src.LocalMemoryReinjectionBytes != 0 {
		dst.LocalMemoryReinjectionBytes = src.LocalMemoryReinjectionBytes
	}
	if src.LocalContextBudgetChars != 0 {
		dst.LocalContextBudgetChars = src.LocalContextBudgetChars
	}
	if src.LocalMaxToolIterations != 0 {
		dst.LocalMaxToolIterations = src.LocalMaxToolIterations
	}
	if src.ReturningFreshStartLocalTurns != 0 {
		dst.ReturningFreshStartLocalTurns = src.ReturningFreshStartLocalTurns
	}
	if src.NeedExpiryHours != 0 {
		dst.NeedExpiryHours = src.NeedExpiryHours
	}
	if src.MaxBackgroundAgents != 0 {
		dst.MaxBackgroundAgents = src.MaxBackgroundAgents
	}
	if src.BackgroundAgent != "" {
		dst.BackgroundAgent = src.BackgroundAgent
	}
	if src.BackgroundAgentTimeoutMinutes != 0 {
		dst.BackgroundAgentTimeoutMinutes = src.BackgroundAgentTimeoutMinutes
	}

	// Bool overrides (true = override)
	if src.DebugCLILog {
		dst.DebugCLILog = true
	}
	if src.DebugLocalLog {
		dst.DebugLocalLog = true
	}
	if src.DebugSubprocessLog {
		dst.DebugSubprocessLog = true
	}
	if src.AWSAuthRefresh {
		dst.AWSAuthRefresh = true
	}
	if src.ExperimentalPermissionManagement {
		dst.ExperimentalPermissionManagement = true
	}
	if src.ExperimentalLazyHistoryManagement {
		dst.ExperimentalLazyHistoryManagement = true
	}
	if src.DirectBash {
		dst.DirectBash = true
	}

	// String overrides ("" = unset — never clobbers the base it merges into)
	if src.Theme != "" {
		dst.Theme = src.Theme
	}
	if src.ThinkFoldDefault != "" {
		dst.ThinkFoldDefault = src.ThinkFoldDefault
	}

	// Pointer overrides
	if src.ShowReasoning != nil {
		dst.ShowReasoning = src.ShowReasoning
	}
	if src.ShowTips != nil {
		dst.ShowTips = src.ShowTips
	}
	if src.QueueWhileBusy != nil {
		dst.QueueWhileBusy = src.QueueWhileBusy
	}
	if src.Animations != nil {
		dst.Animations = src.Animations
	}
	if src.CopyOnSelect != nil {
		dst.CopyOnSelect = src.CopyOnSelect
	}
	if src.RememberPanelState != nil {
		dst.RememberPanelState = src.RememberPanelState
	}
	if src.MaxShownPanels != 0 {
		dst.MaxShownPanels = src.MaxShownPanels
	}
	if src.ConfigConsent != "" {
		dst.ConfigConsent = src.ConfigConsent
	}
	if src.PanelAutoOpen != nil {
		dst.PanelAutoOpen = src.PanelAutoOpen
	}
	if src.StickyEscalation != nil {
		dst.StickyEscalation = src.StickyEscalation
	}
	if src.PerceptRelevanceGate != nil {
		dst.PerceptRelevanceGate = src.PerceptRelevanceGate
	}
	if src.UpdateCheck != nil {
		dst.UpdateCheck = src.UpdateCheck
	}
	if src.ACPResume != nil {
		dst.ACPResume = src.ACPResume
	}
	if src.UpdateChannel != "" {
		dst.UpdateChannel = src.UpdateChannel
	}
	if src.UpdateSkippedVersion != "" {
		dst.UpdateSkippedVersion = src.UpdateSkippedVersion
	}
	if src.UpdateLastCheck != "" {
		dst.UpdateLastCheck = src.UpdateLastCheck
	}

	if src.ShellHistoryCmd != "" {
		dst.ShellHistoryCmd = src.ShellHistoryCmd
	}

	// Slice overrides (replace when non-nil)
	if src.ConfigEditors != nil {
		dst.ConfigEditors = src.ConfigEditors
	}
	if src.DirectBashAllow != nil {
		dst.DirectBashAllow = src.DirectBashAllow
	}
	if src.ShellBinaries != nil {
		dst.ShellBinaries = src.ShellBinaries
	}
	if src.AgentTools != nil {
		dst.AgentTools = src.AgentTools
	}

	// Rules — deep merge sub-struct
	dst.Rules = mergeRules(dst.Rules, src.Rules)

	// Otel — deep merge sub-struct
	dst.Otel = mergeOtel(dst.Otel, src.Otel)

	// LoopDetection — pointer sub-struct override
	if src.LoopDetection != nil {
		dst.LoopDetection = src.LoopDetection
	}

	// RemoteOversight — pointer sub-struct override
	if src.RemoteOversight != nil {
		dst.RemoteOversight = src.RemoteOversight
	}

	// Permissions — pointer sub-struct override
	if src.Permissions != nil {
		dst.Permissions = src.Permissions
	}

	// MCPServers — merge by name
	if src.MCPServers != nil {
		dst.MCPServers = mergeMCPServers(dst.MCPServers, src.MCPServers)
	}

	// Agents — merge by name
	if src.Agents != nil {
		dst.Agents = mergeAgents(dst.Agents, src.Agents)
	}

	return dst
}

func mergeRules(dst, src Rules) Rules {
	if src.EscalateAboveTokens != 0 {
		dst.EscalateAboveTokens = src.EscalateAboveTokens
	}
	if src.LocalBelowTokens != 0 {
		dst.LocalBelowTokens = src.LocalBelowTokens
	}
	if src.EscalateThreshold != 0 {
		dst.EscalateThreshold = src.EscalateThreshold
	}
	if src.LocalThreshold != 0 {
		dst.LocalThreshold = src.LocalThreshold
	}
	if src.LocalVerbWeight != 0 {
		dst.LocalVerbWeight = src.LocalVerbWeight
	}
	if src.EscalateVerbWeight != 0 {
		dst.EscalateVerbWeight = src.EscalateVerbWeight
	}
	if src.PathRefWeight != 0 {
		dst.PathRefWeight = src.PathRefWeight
	}
	if src.CodeBlockWeight != 0 {
		dst.CodeBlockWeight = src.CodeBlockWeight
	}
	if src.OpenQuestionWeight != 0 {
		dst.OpenQuestionWeight = src.OpenQuestionWeight
	}
	if src.ClassifierFallback != "" {
		dst.ClassifierFallback = src.ClassifierFallback
	}
	if src.EscalateKeywords != nil {
		dst.EscalateKeywords = src.EscalateKeywords
	}
	if src.LocalVerbs != nil {
		dst.LocalVerbs = src.LocalVerbs
	}
	if src.EscalateVerbs != nil {
		dst.EscalateVerbs = src.EscalateVerbs
	}
	if src.OpenQuestionPrefixes != nil {
		dst.OpenQuestionPrefixes = src.OpenQuestionPrefixes
	}
	if src.ConfirmationPhrases != nil {
		dst.ConfirmationPhrases = src.ConfirmationPhrases
	}
	if src.ConfirmationNewScopeMarkers != nil {
		dst.ConfirmationNewScopeMarkers = src.ConfirmationNewScopeMarkers
	}
	return dst
}

func mergeOtel(dst, src OtelConfig) OtelConfig {
	if src.Enabled != dst.Enabled {
		// Only override if explicitly set; false is zero-value so we
		// check the parent struct instead — Otel overrides always apply.
		dst.Enabled = src.Enabled
	}
	if src.LogLevel != "" {
		dst.LogLevel = src.LogLevel
	}
	if src.LogFormat != "" {
		dst.LogFormat = src.LogFormat
	}
	if src.LogContext {
		dst.LogContext = true
	}
	if src.Traces != dst.Traces {
		dst.Traces = src.Traces
	}
	if src.Metrics != dst.Metrics {
		dst.Metrics = src.Metrics
	}
	if src.WarnMB != 0 {
		dst.WarnMB = src.WarnMB
	}
	if src.MaxMB != 0 {
		dst.MaxMB = src.MaxMB
	}
	if src.MetricsFlushMinutes != 0 {
		dst.MetricsFlushMinutes = src.MetricsFlushMinutes
	}
	if src.DebugLogMaxBytes != 0 {
		dst.DebugLogMaxBytes = src.DebugLogMaxBytes
	}
	if src.DebugLogMaxFiles != 0 {
		dst.DebugLogMaxFiles = src.DebugLogMaxFiles
	}
	return dst
}

// mergeMCPServers merges two MCP server lists by name: entries in src with a
// matching name in dst replace the dst entry; new names are appended.
func mergeMCPServers(dst, src []MCPServerConfig) []MCPServerConfig {
	idx := make(map[string]int, len(dst))
	for i, s := range dst {
		idx[s.Name] = i
	}
	for _, s := range src {
		if i, ok := idx[s.Name]; ok {
			dst[i] = s
		} else {
			dst = append(dst, s)
		}
	}
	return dst
}

// mergeAgents merges two agent lists by name, same logic as mergeMCPServers.
func mergeAgents(dst, src []AgentConfig) []AgentConfig {
	idx := make(map[string]int, len(dst))
	for i, a := range dst {
		idx[a.Name] = i
	}
	for _, a := range src {
		if i, ok := idx[a.Name]; ok {
			dst[i] = a
		} else {
			dst = append(dst, a)
		}
	}
	return dst
}

type Rules struct {
	// Hard thresholds (conclusive)
	EscalateAboveTokens int      `json:"escalate_above_tokens"`
	EscalateKeywords    []string `json:"escalate_keywords"`
	LocalBelowTokens    int      `json:"local_below_tokens"`

	// Weighted scoring (soft signals)
	// Score >= EscalateThreshold → conclusive escalation
	// Score <= LocalThreshold    → conclusive local
	// Otherwise                  → inconclusive (LLM classifier)
	EscalateThreshold int `json:"escalate_threshold"`
	LocalThreshold    int `json:"local_threshold"`

	// Per-signal weights (positive = escalate, negative = local)
	LocalVerbWeight    int `json:"local_verb_weight"`
	EscalateVerbWeight int `json:"escalate_verb_weight"`
	PathRefWeight      int `json:"path_ref_weight"`
	CodeBlockWeight    int `json:"code_block_weight"`
	OpenQuestionWeight int `json:"open_question_weight"`

	// Configurable fallback when rules are inconclusive
	// "local" = call local LLM classifier; "claude" = escalate directly
	ClassifierFallback string `json:"classifier_fallback"`

	// Keyword lists (overridable)
	LocalVerbs    []string `json:"local_verbs"`
	EscalateVerbs []string `json:"escalate_verbs"`

	// OpenQuestionPrefixes is the list of prompt-opening words/phrases that
	// trigger the open-question soft signal (score += open_question_weight).
	// Matching is case-insensitive and anchored to the start of the trimmed prompt.
	// Add language-specific or domain-specific prefixes here to extend coverage.
	OpenQuestionPrefixes []string `json:"open_question_prefixes"`

	// ConfirmationPhrases is the lexicon of "proceed/go ahead" style
	// confirmation phrases (issue #263). A prompt that starts with one is
	// routed on the confirmed content instead of its bare text. Matching is
	// word-exact and case-insensitive; longest phrase wins. Empty falls back
	// to DefaultConfirmationPhrases.
	ConfirmationPhrases []string `json:"confirmation_phrases"`

	// ConfirmationNewScopeMarkers marks an agent question as proposing NEW
	// scope ("want me to also rename X?") rather than asking to continue the
	// pending task ("shall I proceed?"). A bare confirmation answering such a
	// question routes on the question itself, not the pending task. Empty
	// falls back to DefaultConfirmationNewScopeMarkers.
	ConfirmationNewScopeMarkers []string `json:"confirmation_new_scope_markers"`
}

// DefaultOpenQuestionPrefixes is the built-in fallback used when
// Rules.OpenQuestionPrefixes is empty (e.g. configs written before this field existed).
var DefaultOpenQuestionPrefixes = []string{
	// English
	"what", "why", "how", "when", "where", "who", "which",
	"could you", "can you", "would you", "should", "is it",
	"are there", "do you", "does",
	// Italian
	"cosa", "come", "perché", "quando", "dove", "chi", "quale", "quali",
	"potresti", "puoi", "dovresti", "è possibile", "ci sono", "sai",
}

// DefaultConfirmationPhrases is the built-in fallback used when
// Rules.ConfirmationPhrases is empty. Phrases are matched word-exact at the
// start of the prompt (longest first); several may chain
// ("yes, go ahead and do it"), and anything left over is the confirmed
// scope the router routes on.
var DefaultConfirmationPhrases = []string{
	// English
	"go ahead", "go on", "proceed", "continue", "carry on",
	"do it", "do that", "make it so", "ship it", "land it",
	"implement it", "apply it", "go for it", "let's do it", "let's go",
	"let's proceed", "sounds good", "sound good", "that sounds good",
	"sgtm", "lgtm", "looks good", "that works", "works for me",
	"yes", "yeah", "yep", "yup", "y", "ok", "okay", "sure",
	"right", "correct", "exactly", "affirmative", "yes please",
	"good to go", "all good",
	// Italian
	"procedi", "vai avanti", "avanti", "continua", "fallo", "fai pure",
	"vai", "sì", "certo", "va bene", "perfetto", "esatto", "d'accordo",
	"giusto",
}

// DefaultConfirmationNewScopeMarkers is the built-in fallback used when
// Rules.ConfirmationNewScopeMarkers is empty. Single words match on word
// boundaries, multi-word markers as substrings.
var DefaultConfirmationNewScopeMarkers = []string{
	// English
	"also", "too", "as well", "additionally", "in addition",
	"while you're at it", "another thing",
	// Italian
	"anche", "inoltre",
}

// DefaultMaxPayloadBytes is the default maximum HTTP request body size for
// local LLM agents. This is conservative (900KB) to stay safely under
// typical reverse proxy limits (1MB default for nginx/openresty).
// When the marshaled chatRequest exceeds this limit, message history is
// trimmed further before sending.
const DefaultMaxPayloadBytes = 900 * 1024

// DefaultPayloadTrimCompactionThreshold is how many times in a row a single
// turn's per-request payload-size trim (DefaultMaxPayloadBytes) must fire
// before milk reaches for a one-shot summarizing compaction of the turn's
// own accumulated history, instead of continuing to only hard-drop oldest
// content on every subsequent request. See internal/agent/local.Agent's
// compactForPayloadSize and docs/internal/plans/escalation-and-context-enhancements-plan.md
// Track B Phase 2.
const DefaultPayloadTrimCompactionThreshold = 3

// DefaultEscalateAfterRecoveries is how many loop-recovery events (summed
// across the duplicate-tool-call, reasoning n-gram, loop-streak, and
// text-loop detectors) within a single turn force an escalation to the
// configured escalation agent instead of letting the recovery ladder keep
// nudging the same (already-struggling) model. Deliberately a starting
// guess from exactly one real session (5 recoveries in 16 minutes, see
// docs/internal/analysis/session-2026-10-01-primary-overload-analysis.md) rather than a
// well-tuned value — intended to be revisited once milk.loop.recovery
// (Track B Phase 1) has data across more sessions. See
// docs/internal/plans/escalation-and-context-enhancements-plan.md Track A Phase 3.
const DefaultEscalateAfterRecoveries = 4

// DefaultToolSearchStubCap is the default AgentConfig.ToolSearchStubCap: how
// many deferred tools get a wire stub when tool_search is "auto" (issue #480).
const DefaultToolSearchStubCap = 60

// DefaultToolDescriptionTier is the tier an agent runs when
// AgentConfig.ToolDescriptionTier is empty or unknown.
const DefaultToolDescriptionTier = "lean"

// EffectiveToolDescriptionTier resolves an agent's configured tier: the
// three valid values (any case) pass through, anything else — including the
// empty string — is DefaultToolDescriptionTier.
func EffectiveToolDescriptionTier(configured string) string {
	switch t := strings.ToLower(strings.TrimSpace(configured)); t {
	case "full", "compact", "lean":
		return t
	}
	return DefaultToolDescriptionTier
}

// DefaultToolSearchMinSavings is the default AgentConfig.ToolSearchMinSavings:
// the estimated net payload saving, in bytes, below which tool_search "auto"
// leaves the wire untouched (about 2k tokens). Measured: with only milk's own
// built-ins deferred the saving is ~2.8 KB at the full description tier and
// negative at lean, and tool_search cost the same as off (full) or slightly
// more (lean); at MCP scale (150 tools) it is ~39 KB and the payload shrinks
// by half. The value between those is a judgement, not a measurement.
const DefaultToolSearchMinSavings = 8192

// SmallContextWindowTokens is the largest context window context_profile
// "auto" treats as small (ADR-0113): at 64K tokens milk's standard wire
// (~5K tokens of system prompt and tool schemas) is already ~8% of the
// window before any work, and the models served at these windows are the
// ones a 30-tool menu distracts most.
const SmallContextWindowTokens = 65536

// AgentSmallContext reports whether the agent runs the "small" context
// profile: context_profile "small", or "auto"/"" with a known window of at
// most SmallContextWindowTokens.
func (c Config) AgentSmallContext(a AgentConfig) bool {
	switch strings.ToLower(strings.TrimSpace(a.ContextProfile)) {
	case "small":
		return true
	case "standard":
		return false
	}
	w := c.AgentContextWindowTokens(a)
	return w > 0 && w <= SmallContextWindowTokens
}

// AgentToolSearchMinSavings is the effective engagement threshold for
// tool_search "auto" (bytes of estimated saving): the explicit
// tool_search_min_savings when set; -1 (always engage) under the small
// context profile; otherwise DefaultToolSearchMinSavings scaled down for
// windows under 128K tokens, so the tools array is weighed against the
// window it competes for (1/64 of the window's ~4 bytes per token).
func (c Config) AgentToolSearchMinSavings(a AgentConfig) int {
	if a.ToolSearchMinSavings != 0 {
		return a.ToolSearchMinSavings
	}
	if c.AgentSmallContext(a) {
		return -1
	}
	if w := c.AgentContextWindowTokens(a); w > 0 {
		return max(min(DefaultToolSearchMinSavings, w*4/64), 1)
	}
	return DefaultToolSearchMinSavings
}

// Trail replay hysteresis defaults (ADR-0112) and their window scaling
// (ADR-0113): expanded tool trails may take at most 2/5 of the message-history
// budget before the oldest compact, down to 2/5 of that again.
const (
	DefaultTrailReplayHighBytes = 160 << 10
	DefaultTrailReplayLowBytes  = 64 << 10
)

// AgentTrailReplayBytes returns the trail replay hysteresis for the agent:
// High = min(160 KB, 2/5 of the message budget), Low = 2/5 of High. A
// disabled or unknown budget keeps the defaults.
func (c Config) AgentTrailReplayBytes(a AgentConfig) (high, low int) {
	budget := c.AgentMessageBudget(a)
	if budget <= 0 {
		return DefaultTrailReplayHighBytes, DefaultTrailReplayLowBytes
	}
	high = min(DefaultTrailReplayHighBytes, budget*2/5)
	low = min(DefaultTrailReplayLowBytes, high*2/5)
	return high, low
}

// OtelConfig controls OpenTelemetry signal collection and file management.
type OtelConfig struct {
	Enabled             bool   `json:"enabled"`
	LogLevel            string `json:"log_level"`   // minimum log level: DEBUG | INFO | WARN | ERROR (default INFO)
	LogFormat           string `json:"log_format"`  // "text" (default, human-readable), "json" (structured), "pretty" (colored, for tail -f / less -R), "off" (disabled)
	LogContext          bool   `json:"log_context"` // when true, log the full serialised request payload on each inference call
	Traces              bool   `json:"traces"`
	Metrics             bool   `json:"metrics"`
	WarnMB              int    `json:"warn_mb"`                        // warn when any otel file exceeds this (0 = off)
	MaxMB               int    `json:"max_mb"`                         // hard cap, disable otel when exceeded (0 = off)
	MetricsFlushMinutes int    `json:"metrics_flush_minutes"`          // periodic flush interval (0 = 24h periodic; a final export always runs at session end)
	PreDebugLogLevel    string `json:"pre_debug_log_level,omitempty"`  // saved by debug enable; restored by debug disable
	PreDebugLogFormat   string `json:"pre_debug_log_format,omitempty"` // saved by debug enable (which switches to "pretty"); restored by debug disable
	DebugLogMaxBytes    int64  `json:"debug_log_max_bytes"`            // per-file cap, default 104857600 (100 MB)
	DebugLogMaxFiles    int    `json:"debug_log_max_files"`            // rotated files to keep, default 5
}

// AgentConfig holds configuration for a single agent backend.
// Multiple backends can be listed under agents; the active one is
// selected by name via the agent field (defaults to the first non-cli entry).
//
// Provider values:
//
//	"" or "local"  — plain HTTP, no auth (OpenAI-compat inference server)
//	"bedrock"      — AWS SigV4 signing, native Converse API
//	"claude-cli"   — Claude Code CLI subprocess (not an HTTP backend)
//	anything else  — Bearer token via APIKey or TokenCmd
type AgentConfig struct {
	Name string `json:"name"` // display name, used as selector key

	URL   string `json:"url,omitempty"`   // base URL of the inference server (unused for claude-cli)
	Model string `json:"model,omitempty"` // model name or ARN (unused for claude-cli)

	// Provider selects the backend type / auth transport.
	Provider string `json:"provider,omitempty"`

	// APIKey is a Bearer token / API key used when Provider is not "", "local", "bedrock", or "claude-cli".
	APIKey string `json:"api_key,omitempty"`

	// APIKeyEnv names an environment variable holding the key, resolved when
	// the agent is built. It keeps the secret out of config.json: the setup
	// wizard writes this instead of a discovered key's value. APIKey wins
	// when both are set.
	APIKeyEnv string `json:"api_key_env,omitempty"`

	// TokenCmd is a shell command whose stdout is used as the Bearer token,
	// evaluated once at startup. Takes precedence over APIKey when non-empty.
	// Example: "gh auth token --hostname myorg.ghe.com"
	TokenCmd string `json:"token_cmd,omitempty"`

	// Headers are extra HTTP headers injected on every request (e.g. "api-key" for Azure,
	// "HTTP-Referer" for OpenRouter).
	Headers map[string]string `json:"headers,omitempty"`

	// ChatPath overrides the inference endpoint path (default "/v1/chat/completions").
	ChatPath string `json:"chat_path,omitempty"`

	// APIFormat selects the wire protocol format for HTTP agents.
	// "" or "chat_completions" — OpenAI Chat Completions API (default)
	// "responses"             — OpenAI Responses API (/v1/responses)
	APIFormat string `json:"api_format,omitempty"`

	// TLSSkipVerify disables TLS certificate verification. Use only for dev/self-signed certs.
	TLSSkipVerify bool `json:"tls_skip_verify,omitempty"`
	// TLSCACert is a path to a PEM-encoded CA cert for private/self-signed endpoints.
	TLSCACert string `json:"tls_ca_cert,omitempty"`

	// AWS credentials for Provider = "bedrock".
	AWSRegion  string `json:"aws_region,omitempty"`
	AWSKeyID   string `json:"aws_key_id,omitempty"`
	AWSSecret  string `json:"aws_secret,omitempty"`
	AWSToken   string `json:"aws_token,omitempty"`   // optional session token
	AWSService string `json:"aws_service,omitempty"` // default "bedrock"
	// AWSRefreshCmd is a credential_process-compatible command whose JSON output
	// (AccessKeyId / SecretAccessKey / SessionToken) is used to refresh expired
	// STS session tokens mid-request.
	AWSRefreshCmd string `json:"aws_refresh_cmd,omitempty"`
	// PromptCaching enables AWS Bedrock's explicit cachePoint prompt caching for
	// Provider = "bedrock" only: an extra {"cachePoint":{"type":"default"}} block
	// is appended to the end of the Converse API system array. Opt-in and off by
	// default because sending a cachePoint block to a model or region that
	// doesn't support prompt caching is a hard API error, not a graceful no-op.
	//
	// EXPERIMENTAL: implemented and unit-tested against AWS's documented
	// Converse API contract, but not exercised against a real Bedrock endpoint
	// (no Bedrock agent was available during development). See docs/guides/providers.md.
	PromptCaching bool `json:"prompt_caching,omitempty"`

	// Vision declares that this agent's model accepts image input (an
	// "image_url" content part). Opt-in and off by default: sending an image
	// part to an endpoint that doesn't support vision is a hard API error
	// ("No endpoints found that support image input"), not a graceful no-op.
	// Gates the automatic image attached when an MCP tool result contains one
	// (e.g. a screenshot); does not affect the user-initiated /attach path.
	Vision bool `json:"vision,omitempty"`

	// RunCmd is an optional shell command that starts the inference server when
	// it is not already reachable. milk runs this command in the background on
	// startup (and on-demand when the agent is first used) if a Ping to the URL
	// fails. Only meaningful for HTTP-based local providers.
	// Example: "llama-server -m ~/models/qwen2.5-coder-7b-q4.gguf --port 8080 -ngl 99"
	RunCmd string `json:"run_cmd,omitempty"`

	// Fields for Provider = "claude-cli".
	// Bin is the path to the claude binary (default "claude").
	Bin string `json:"bin,omitempty"`
	// DangerouslySkipPermissions passes --dangerously-skip-permissions to the CLI.
	DangerouslySkipPermissions bool `json:"dangerously_skip_permissions,omitempty"`
	// AllowedTools is a list of tools pre-approved for this CLI agent.
	AllowedTools []string `json:"allowed_tools,omitempty"`
	// AddDirs is a list of extra directories to pass with --add-dir.
	AddDirs []string `json:"add_dirs,omitempty"`
	// SettingsJSON is an optional JSON object passed to the Claude CLI via
	// --settings. Accepts the same schema as Claude's settings.local.json
	// (e.g. {"env": {"KEY": "value"}}). Written to a temp file at invocation time.
	SettingsJSON json.RawMessage `json:"settings,omitempty"`

	// Fields for Provider = "subprocess".
	// ActionType selects the smolagents agent class: "code" (default) or "tool_calling".
	ActionType string `json:"action_type,omitempty"`
	// ModelType is the smolagents model backend class name (default "OpenAIModel").
	ModelType string `json:"model_type,omitempty"`
	// SmolagentTools is the list of built-in smolagents tool names to enable.
	SmolagentTools []string `json:"smolagent_tools,omitempty"`
	// MaxSteps caps the smolagents ReAct loop (default 15).
	MaxSteps int `json:"max_steps,omitempty"`
	// AuthorizedImports lists Python packages the CodeAgent may import.
	AuthorizedImports []string `json:"authorized_imports,omitempty"`

	// MCPServers is the list of MCP server names (from Config.MCPServers) that
	// this agent is allowed to use as tools. When empty, no MCP tools are exposed.
	MCPServers []string `json:"mcp_servers,omitempty"`

	// ExtraArgs holds raw CLI arguments appended verbatim to the subprocess command.
	// Used by aider-cli, subprocess, and any future external-process provider to pass provider-specific
	// flags without requiring dedicated config fields.
	ExtraArgs []string `json:"extra_args,omitempty"`

	// SystemPromptTier selects the verbosity level of the system prompt sent to
	// this agent. Valid values: "minimal", "standard" (default), "lean", "full".
	//   "minimal"  — role framing only; tool-use instructions and reasoning
	//                guidance sections are omitted.
	//   "standard" — current default behaviour (role framing + full tool rules).
	//   "lean"     — behavioral core only: tool discipline + completion-claim
	//                verification + conciseness; the MANDATORY protocol prose
	//                and tool-family guidance blocks are omitted (issue #462).
	//   "full"     — standard plus additional verbose guidance.
	// Empty string is treated as "standard".
	SystemPromptTier string `json:"system_prompt_tier,omitempty"`

	// ToolDescriptionTier selects how much of each tool schema's description
	// text this agent's requests carry (payload diet, issue #462). Valid
	// values: "lean" (default), "compact", "full".
	//   "full"    — verbatim descriptions (the pre-1.2 wire).
	//   "compact" — every description cut to its first sentence, capped at
	//               120 runes (contextreduce.CompactTools — the same
	//               compaction the context-reduction ladder applies under
	//               pressure, applied from the first request on).
	//   "lean"    — compact, plus parameter descriptions dropped entirely
	//               (names, types and required stay). Smallest payload;
	//               the default since arms-swapped A/Bs (2026-12): quality
	//               unchanged, 3–44% cheaper per scenario on every scenario of
	//               the benchmark, about 29% on a 7-turn session.
	// Empty string is treated as "lean" (see EffectiveToolDescriptionTier);
	// set "full" to keep verbatim descriptions. Applies to milk's own injected tool
	// schemas (incl. MCP tools) on HTTP agents — claude-cli/subprocess
	// providers manage their own tool schemas and ignore this.
	ToolDescriptionTier string `json:"tool_description_tier,omitempty"`

	// CacheAffinity opts this agent's requests into provider-side
	// session-keyed prompt caching (issue #509). Valid values: "off"
	// (default), "session".
	//   "off"     — no cache-affinity data; byte-for-byte status quo. Also
	//               the escape hatch for strict proxies that reject unknown
	//               body fields.
	//   "session" — stamp prompt_cache_key with the session ID on the
	//               OpenAI-compatible request paths (Completions and
	//               Responses). No-op on Bedrock native (its caching is
	//               prompt_caching/cachePoint) and claude-cli (Claude Code
	//               owns its requests).
	CacheAffinity string `json:"cache_affinity,omitempty"`

	// ToolSearch enables deferred tool schemas with on-demand loading
	// (issue #480). Valid values: "auto" (default), "off".
	//   "off"  — every registered tool ships its full schema on every
	//            request; byte-for-byte status quo. Explicit opt-out.
	//   "auto" — the core coding tools and every tool the prompt rules
	//            mandate stay pinned with full schemas; everything else
	//            (MCP, plugins, rarely used built-ins) is replaced on the
	//            wire by a small stub and its full schema is returned by the
	//            tool_search tool on demand. The wire tools array is
	//            byte-constant within a session, so prompt caches never
	//            break when a tool is loaded. Empty string is treated as
	//            "auto" (the default). HTTP agents only.
	ToolSearch string `json:"tool_search,omitempty"`

	// ToolSearchPin lists extra tool names to keep pinned (full schemas) in
	// addition to the implicit pin set (core coding tools + every tool the
	// prompt rules reference) when tool_search is "auto". Unknown names are
	// ignored by the wire assembly (they may belong to a backing store this
	// session doesn't have).
	ToolSearchPin []string `json:"tool_search_pin,omitempty"`

	// ToolSearchMinSavings is the engagement threshold for tool_search
	// "auto": the mode only rewrites the wire when deferring the non-pinned
	// tools is estimated to save at least this many bytes of tools array
	// (full schemas minus their stubs minus the tool_search tool itself).
	// Below it the wire stays byte-identical to "off", so a session with no
	// MCP servers does not pay discovery round trips for nothing. 0 means
	// DefaultToolSearchMinSavings (8192); a negative value always engages.
	// The estimate is re-made only when the deferred tool set changes
	// while not engaged (an MCP server connects mid-session — the tools
	// array changes that turn anyway); once engaged a session stays engaged.
	ToolSearchMinSavings int `json:"tool_search_min_savings,omitempty"`

	// ContextProfile tailors the wire to the model's context window
	// (ADR-0113). "auto" (default, "") picks "small" when the window is known
	// and at most SmallContextWindowTokens, else "standard". "small", for keys
	// the agent leaves unset: system_prompt_tier "lean" (memory guidance
	// kept), tool_search engaged regardless of the estimated saving, deferred
	// tools reachable by search only (no stubs), and only the core coding
	// tools, the memory tools and the tools the rendered rules name kept
	// pinned. Explicit system_prompt_tier, tool_search, tool_search_min_savings
	// and tool_search_stub_cap always win. "standard" keeps the
	// window-independent defaults.
	ContextProfile string `json:"context_profile,omitempty"`

	// ToolSearchUnpin lists rule-mandated tool names to defer (stub +
	// on-demand loading) instead of keeping their full schemas pinned, when
	// tool_search is "auto". The core coding tools (bash, read_file, edit_file,
	// …) can't be unpinned: entries naming them are ignored. A deferred
	// tool's first use costs one tool_search round trip (state-changing tools
	// are refused until loaded; the refusal echoes the schema). Only worth it
	// at the full tool_description_tier, where the schemas are larger than a
	// stub.
	ToolSearchUnpin []string `json:"tool_search_unpin,omitempty"`

	// ToolSearchStubCap bounds how many deferred tools get a wire stub
	// (name + first description sentence) when tool_search is "auto"; past
	// the cap a deferred tool is discoverable via tool_search only — at MCP
	// scale (hundreds of tools) even stubs re-create the tool-selection
	// clutter. Default DefaultToolSearchStubCap (60); 0 means the default,
	// a negative value means no stubs at all.
	ToolSearchStubCap int `json:"tool_search_stub_cap,omitempty"`

	// PromptLayout selects where per-turn dynamic context sits in this agent's
	// requests, for prompt-cache friendliness. Valid values: "stable"
	// (default), "classic".
	//   "stable"  — the system prompt, tools and settled history are the stable
	//               prefix and never change from turn to turn: the project
	//               orientation block, recalled percepts, the current goal and
	//               (escalation) the hand-off orientation ride in ONE
	//               <milk-context> block prepended to the new user message —
	//               after everything the provider can cache. The persisted user
	//               turn stays clean.
	//   "classic" — the pre-#471 layout: project orientation inside the system
	//               prompt, percepts and goal as leading system messages ahead
	//               of the conversation. Any change to them invalidates the
	//               cached conversation behind them.
	// Empty string is treated as "stable". HTTP agents only.
	PromptLayout string `json:"prompt_layout,omitempty"`

	// CacheWarming re-primes the provider's prompt cache while the session is
	// idle (issue #471): after a turn settles, the exact request prefix is
	// re-sent once with max_tokens=1 before provider-side prompt caches
	// expire, so the next turn reads the prefix from cache instead of
	// recomputing it. Valid values: "off" (default), "auto". Empty is
	// "off" — nothing changes until enabled. Meaningful on OpenAI-
	// compatible HTTP providers that discount cached prompt tokens (e.g.
	// MiMo's prompt_tokens_details.cached_tokens) and on provider "bedrock"
	// together with PromptCaching (the replay re-reads the cachePoint
	// prefixes; without them it is skipped); ignored elsewhere.
	CacheWarming string `json:"cache_warming,omitempty"`

	// ProjectMapContext selects how much pushed project-structure context
	// this agent's prompt carries around the project_map tool (ADR-0081).
	// Valid values: "minimal" (default), "off", "full"; boolean aliases
	// true (="full") and false (="off") are accepted.
	//   "minimal" — framing header (project identity, docs, build/config)
	//               plus the top-level directory shape, rebuilt per turn;
	//               symbols stay behind the project_map tool pull.
	//   "off"     — no pushed structure context; the project_map tool only.
	//   "full"    — a budgeted Aider-style map (files → symbols/signatures,
	//               degrading to fit max_chars) rebuilt every turn.
	// Empty string is treated as "minimal".
	ProjectMapContext ProjectMapMode `json:"project_map_context,omitempty"`

	// DisableProjectInstructions turns off loading the target repo's
	// AGENTS.md/CLAUDE.md into this agent's system/static context. Default:
	// false (enabled) — set true if a repo's instructions file is irrelevant
	// or wrong for this particular agent.
	DisableProjectInstructions bool `json:"disable_project_instructions,omitempty"`

	// DisableCompaction turns off the one-extra-inference-call summarization
	// step that runs when this agent's message history would otherwise be
	// hard-dropped for exceeding message_budget_chars/local_context_budget_chars
	// (see cmd/milk/main.go's trimLocalMessagesWithCompaction). Default: false
	// (enabled) — set true to skip the extra call's latency/cost and fall back
	// to a plain drop-oldest-first trim, e.g. for a model that summarizes
	// poorly or a provider Summarize doesn't support (Bedrock, Responses API —
	// those already fall back automatically, but the flag avoids even
	// attempting the call).
	DisableCompaction bool `json:"disable_compaction,omitempty"`

	// BashAllowedPatterns is a static, admin-configured allow-list of bash
	// command prefixes that never require a permission ask/grant for this
	// agent — a finer-grained alternative to a blanket "bash" grant (see
	// docs/internal/analysis/prompt-context-management-review.md §8 rec #8). Each entry is
	// matched against the tool call's actual "command" argument: an entry
	// ending in "*" matches by prefix (e.g. "git diff*" matches "git diff
	// --stat HEAD"); an entry with no "*" must match the whole command
	// exactly. A command that doesn't match any pattern here falls through
	// to the normal PermStore grant/ask flow unchanged — this only adds a
	// fast, safe pre-approval path, it never narrows what a plain "bash"
	// grant already allows.
	BashAllowedPatterns []string `json:"bash_allowed_patterns,omitempty"`

	// PostEditCommand is an optional shell command run after every successful
	// edit_file/write_file made through milk's own tool loop, with its output
	// appended to the tool result so the model sees formatter/compiler
	// feedback immediately (e.g. "gofmt -l .", "go vet ./...", "tsc
	// --noEmit"). Run in the session working directory with a 60s cap,
	// output truncated to 4 KB. Empty (the default) disables the check.
	PostEditCommand string `json:"post_edit_command,omitempty"`

	// ContextWindowTokens is the context window size of this agent's model in
	// tokens. When set and no explicit limits.message_budget_chars or
	// limits.max_tool_iterations override is configured, milk auto-derives
	// sensible defaults:
	//   MessageBudgetChars = ContextWindowTokens * 3  (75% of window × 4 chars/token)
	//   MaxToolIterations  = max(20, ContextWindowTokens/4096) — 40 when the window is unknown
	// Set to 0 (the default) to use the global config defaults instead.
	ContextWindowTokens int `json:"context_window_tokens,omitempty"`

	// ContextReduction configures the layered context-reduction pipeline for
	// this agent (trimming instructions, compacting and pruning tool output as
	// context pressure rises). Nil means the built-in defaults — see
	// AgentContextReduction, which resolves zero values and clamps thresholds.
	ContextReduction *ContextReductionConfig `json:"context_reduction,omitempty"`

	// Limits holds optional per-agent overrides for context caps and injection limits.
	// Nil fields fall back to the global Config defaults.
	Limits *AgentLimits `json:"limits,omitempty"`

	// Tools is an optional per-agent override/extension of Config.AgentTools.
	// An entry whose Agent name matches a global entry replaces it; new names are appended.
	Tools []AgentToolEntry `json:"tools,omitempty"`

	// Prompt is an optional inline system prompt prepended to this agent's default
	// system prompt on every turn. Supports {{milk:memory}}, {{milk:need}},
	// {{milk:escalation}}, and {{milk:tools}} placeholders.
	// When PromptFile is also set, PromptFile takes precedence.
	Prompt string `json:"prompt,omitempty"`

	// PromptFile is a path to a .md or .txt file whose contents are used as the
	// agent's custom system prompt. Takes precedence over Prompt when both are set.
	PromptFile string `json:"prompt_file,omitempty"`
}

// AgentToolEntry defines a peer agent that can be called as a tool by another agent.
type AgentToolEntry struct {
	Agent       string `json:"agent"`
	Description string `json:"description"`
	Enabled     *bool  `json:"enabled,omitempty"` // nil = true
}

// IsEnabled reports whether this tool entry is enabled.
// Returns true when Enabled is nil (default on) or explicitly true.
func (e AgentToolEntry) IsEnabled() bool {
	return e.Enabled == nil || *e.Enabled
}

// AgentLimits holds optional per-agent overrides for context caps and injection
// limits. A nil field means "use the global default from Config". All integer
// fields use pointer types with the following semantics: nil = use global
// default, negative (e.g. -1) = disabled/unlimited (resolves to 0), zero =
// use the built-in hardcoded default, positive = exact value.
//
// These mirror the global fields on Config but without the Local* prefix — the
// distinction was a legacy artefact of fixed role assignments. When set on an
// AgentConfig, they override the global value for that specific agent regardless
// of whether it is acting as primary or escalation.
type AgentLimits struct {
	// ContextBudgetChars overrides context_budget_chars for this agent.
	ContextBudgetChars *int `json:"context_budget_chars,omitempty"`
	// MessageBudgetChars overrides local_context_budget_chars (message history trim).
	MessageBudgetChars *int `json:"message_budget_chars,omitempty"`
	// MemoryReinjectionTurns overrides memory_reinjection_turns / local_memory_reinjection_turns.
	MemoryReinjectionTurns *int `json:"memory_reinjection_turns,omitempty"`
	// MemoryReinjectionBytes overrides memory_reinjection_bytes / local_memory_reinjection_bytes.
	MemoryReinjectionBytes *int `json:"memory_reinjection_bytes,omitempty"`
	// MemoryResultMaxBytes overrides local_memory_result_max_bytes.
	MemoryResultMaxBytes *int `json:"memory_result_max_bytes,omitempty"`
	// ToolResultMaxBytes overrides local_tool_result_max_bytes.
	ToolResultMaxBytes *int `json:"tool_result_max_bytes,omitempty"`
	// PerceptInjectMax overrides percept_inject_max.
	PerceptInjectMax *int `json:"percept_inject_max,omitempty"`
	// PerceptInjectMaxBytes overrides percept_inject_max_bytes.
	PerceptInjectMaxBytes *int `json:"percept_inject_max_bytes,omitempty"`
	// PerceptRelevanceGate overrides percept_relevance_gate.
	PerceptRelevanceGate *bool `json:"percept_relevance_gate,omitempty"`
	// MaxToolIterations overrides local_max_tool_iterations for this agent.
	MaxToolIterations *int `json:"max_tool_iterations,omitempty"`
	// ReturningFreshStartLocalTurns overrides returning_fresh_start_local_turns for
	// this agent. When non-zero, a ContextModeReturning escalation is downgraded to
	// a fresh start (no --resume) when this many local turns have elapsed since the
	// last escalation turn. Set to -1 to disable the turn-gap check for this agent.
	ReturningFreshStartLocalTurns *int `json:"returning_fresh_start_local_turns,omitempty"`

	// TurnTimeoutSecs overrides the per-turn timeout for this agent.
	// The global default is 10 minutes. Set higher for agents that run long
	// synchronous workflows (e.g. a claude-cli escalation agent doing multi-sprint work).
	// Set to -1 for no timeout.
	TurnTimeoutSecs *int `json:"turn_timeout_secs,omitempty"`

	// TurnRetries overrides how many *additional* attempts a failed turn
	// gets when the failure is a transient network error (issue #391:
	// HTTP/2 stream resets, TLS handshake timeouts, refused/reset dials,
	// temporary DNS — the same class for every retry loop). Semantics per
	// the AgentLimits convention: nil/0 = built-in default (2), negative =
	// disabled (the turn runs once, never retried), positive = exact.
	// Applies to standalone turns, workflow turns, tool-agent calls,
	// background jobs and the streaming request layer alike.
	TurnRetries *int `json:"turn_retries,omitempty"`

	// TurnRetryBackoffMaxSecs caps the exponential wait between retries
	// (issue #391: nominal 1s, 2s, 4s… hard cap; up to +25% jitter never
	// exceeds it). nil/0 = built-in default (30s), positive = exact.
	// Diverges from the negative-disables convention on purpose: there is
	// no "no backoff" mode — the wait between retries always exists.
	TurnRetryBackoffMaxSecs *int `json:"turn_retry_backoff_max_secs,omitempty"`

	// TurnDeadlineSecs is an opt-in wall-clock deadline for a turn (default:
	// off — 0 or -1). When set, milk asks the agent to wrap up with a final
	// summary at the deadline (milk-loop agents: a forced text-only closing
	// summary, the same mechanism as the iteration-budget wrap-up; external
	// process agents: a wrap-up notice, their loops cannot be steered) and
	// hard-stops the turn shortly after (see turnIdleWatch's grace) if it
	// does not end. This is a real bound on turn length — unlike
	// TurnTimeoutSecs, which only warns — so set it generously.
	TurnDeadlineSecs *int `json:"turn_deadline_secs,omitempty"`

	// ToolTimeoutSecs is the per-individual-tool timeout, independent of TurnTimeoutSecs.
	// After a tool runs for this duration its context is cancelled and the tool
	// call returns an error result to the model. Other tools in the same batch are
	// unaffected. Default: 120 s (2 min). Set to -1 for no per-tool limit.
	ToolTimeoutSecs *int `json:"tool_timeout_secs,omitempty"`

	// MaxPayloadBytes overrides the maximum HTTP request body size (bytes)
	// for this agent. When the marshaled chatRequest exceeds this limit,
	// message history is trimmed further before sending to avoid 413 errors
	// from reverse proxies (e.g. openresty/nginx).
	// Default: 900KB (conservative margin below typical 1MB proxy limits), or
	// ~4 bytes per context-window token when the window is larger than that.
	MaxPayloadBytes *int `json:"max_payload_bytes,omitempty"`

	// CompactionTriggerTokens overrides the prompt size (tokens, as reported by
	// the provider's usage on the previous request) at which a running turn
	// compacts its own history. Default: derived from the context window and
	// output limit (see AgentCompactionTriggerTokens). <= 0 disables the
	// token-based trigger, leaving only the payload-size one.
	CompactionTriggerTokens *int `json:"compaction_trigger_tokens,omitempty"`

	// PayloadTrimCompactionThreshold overrides how many consecutive
	// payload-size trims within a single turn trigger a one-shot
	// summarizing compaction instead of continuing to hard-drop oldest
	// content on every request. Default: DefaultPayloadTrimCompactionThreshold (3).
	PayloadTrimCompactionThreshold *int `json:"payload_trim_compaction_threshold,omitempty"`

	// EscalateAfterRecoveries overrides how many loop-recovery events within
	// a single turn force an escalation instead of continuing to nudge the
	// same model. Default: DefaultEscalateAfterRecoveries (4). <= 0 disables
	// this forced-escalation path (the crop/nudge/terminate ladder runs
	// exactly as before this feature existed).
	EscalateAfterRecoveries *int `json:"escalate_after_recoveries,omitempty"`

	// IncludedTools is a whitelist of tool names exposed to this agent. When
	// non-empty, only the listed names are included in the outgoing request
	// payload (applied to the base tool set before ExcludedTools).
	// Names must match exactly the tool function names (e.g. "bash", "read_file").
	IncludedTools []string `json:"included_tools,omitempty"`

	// ExcludedTools is a list of tool names to remove from the base tool set.
	// Applied after IncludedTools. Names must match exactly (e.g. "http_get").
	ExcludedTools []string `json:"excluded_tools,omitempty"`
}

// ContextReductionConfig holds the per-agent settings for the layered
// context-reduction ladder (issue #236): as context pressure (prompt usage ÷
// usable window, see AgentContextPressureDenominator) rises past each
// threshold, milk escalates from reducing the system-prompt/instructions
// layer, to compacting tool descriptions, to pruning the tool set to the
// tools observed in use — before the history-compaction layers are reached.
// Zero values mean "use the built-in default" — resolution and
// clamping live in AgentContextReduction, not in the loader.
type ContextReductionConfig struct {
	// Mode selects the ladder: "auto" (default when omitted) runs the
	// layered reductions; "off" disables them entirely. Any other value is a
	// config-load error (see UnmarshalJSON).
	Mode string `json:"mode,omitempty"` // "auto" (default when omitted) | "off"
	// InstructionThresholdPct is the context-pressure percentage at which
	// the instruction layer starts shrinking (system-prompt tier step-down,
	// optional guidance blocks dropped). Default 55.
	InstructionThresholdPct int `json:"instruction_threshold_pct,omitempty"` // default 55
	// ToolCompactThresholdPct is the percentage at which tool descriptions
	// are one-lined (and the instruction layer bottoms out). Default 65.
	ToolCompactThresholdPct int `json:"tool_compact_threshold_pct,omitempty"` // default 65
	// ToolPruneThresholdPct is the percentage at which the tool set is
	// pruned to the tools observed in use plus the protected ones. Default 75.
	ToolPruneThresholdPct int `json:"tool_prune_threshold_pct,omitempty"` // default 75
	// InstructionsTrimChars is how many characters of the project-instructions
	// (AGENTS.md/CLAUDE.md) block are kept when it is head+tail-trimmed.
	// Default 4000.
	InstructionsTrimChars int `json:"instructions_trim_chars,omitempty"` // default 4000
	// ProtectedTools names the tools that are never pruned regardless of use.
	// Default ["bash", "read_file"].
	ProtectedTools []string `json:"protected_tools,omitempty"` // default ["bash","read_file"]
}

// contextReductionMode values accepted in context_reduction.mode.
const (
	contextReductionModeAuto = "auto"
	contextReductionModeOff  = "off"
)

// UnmarshalJSON rejects unknown context_reduction.mode values at config-load
// time instead of silently falling back (the same spirit as the provider /
// system_prompt_tier value checks in Validate). Percentages and other knobs
// are deliberately not normalized here — AgentContextReduction owns defaults
// and clamping.
func (c *ContextReductionConfig) UnmarshalJSON(data []byte) error {
	type rawContextReduction ContextReductionConfig // strip methods to avoid recursion
	var raw rawContextReduction
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(raw.Mode)) {
	case "", contextReductionModeAuto, contextReductionModeOff:
	default:
		return fmt.Errorf("context_reduction: unknown mode %q (valid: %s, %s)", raw.Mode, contextReductionModeAuto, contextReductionModeOff)
	}
	*c = ContextReductionConfig(raw)
	return nil
}

// ProjectMapMode is the tri-state project_map_context mode (ADR-0081).
type ProjectMapMode string

// Values of ProjectMapMode. Empty means ProjectMapMinimal (the default).
const (
	// ProjectMapOff pushes no project-structure context: tool only.
	ProjectMapOff ProjectMapMode = "off"
	// ProjectMapMinimal pushes the framing header + top-level tree.
	ProjectMapMinimal ProjectMapMode = "minimal"
	// ProjectMapFull pushes a budgeted symbol map, Aider-style.
	ProjectMapFull ProjectMapMode = "full"
)

// UnmarshalJSON accepts the three mode strings plus the boolean aliases
// (true = full, false = off) and the "false"/"true" spellings, rejecting
// anything else at config-load time instead of silently falling back (the
// same spirit as the context_reduction.mode check above).
func (m *ProjectMapMode) UnmarshalJSON(data []byte) error {
	if strings.TrimSpace(string(data)) == "null" {
		*m = ProjectMapMinimal // explicit null = the default
		return nil
	}
	var b bool
	if err := json.Unmarshal(data, &b); err == nil {
		if b {
			*m = ProjectMapFull
		} else {
			*m = ProjectMapOff
		}
		return nil
	}
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return fmt.Errorf("project_map_context: want \"minimal\", \"off\", \"full\" (or true/false)")
	}
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "minimal":
		*m = ProjectMapMinimal
	case "off", "false", "none":
		*m = ProjectMapOff
	case "full", "true", "on":
		*m = ProjectMapFull
	default:
		return fmt.Errorf("project_map_context: unknown mode %q (valid: minimal, off, full — true/false accepted)", s)
	}
	return nil
}

// IsCLI reports whether this agent uses the Claude Code CLI backend.
func (a AgentConfig) IsCLI() bool {
	return strings.ToLower(strings.TrimSpace(a.Provider)) == "claude-cli"
}

// IsSubprocess reports whether this agent uses the generic subprocess provider.
func (a AgentConfig) IsSubprocess() bool {
	return strings.ToLower(strings.TrimSpace(a.Provider)) == "subprocess"
}

// IsAiderCLI reports whether this agent uses the aider-cli backend.
func (a AgentConfig) IsAiderCLI() bool {
	return strings.ToLower(strings.TrimSpace(a.Provider)) == "aider-cli"
}

// IsExternalProcess reports whether this agent runs as an external process (claude-cli, subprocess, or aider-cli).
func (a AgentConfig) IsExternalProcess() bool {
	return a.IsCLI() || a.IsSubprocess() || a.IsAiderCLI()
}

// defaultCLIAgent is the built-in claude-cli entry added when no agent
// named "claude" exists. It is never written to disk unless the user edits it.
func defaultCLIAgent() AgentConfig {
	return AgentConfig{
		Name:     "claude",
		Provider: "claude-cli",
		Bin:      "claude",
	}
}

// MCPServerConfig holds connection settings for one MCP server.
// MCP servers expose callable tools to agents; they are not agents themselves
// and are never used for routing, escalation, or conversation turns.
type MCPServerConfig struct {
	// Name is the unique identifier referenced from AgentConfig.MCPServers.
	Name string `json:"name"`

	// URL is the MCP endpoint (e.g. "http://localhost:3000/mcp").
	// For Streamable HTTP transport (2025-03-26) this is a single POST+GET endpoint.
	URL string `json:"url,omitempty"`

	// Transport selects the wire protocol. "http" (default) uses Streamable HTTP
	// with SSE fallback for older servers. "stdio" launches the server as a
	// subprocess and communicates over its stdin/stdout (newline-delimited JSON-RPC).
	Transport string `json:"transport,omitempty"`

	// Auth selects the authentication method.
	// "" or "none" — no auth (local servers)
	// "bearer"     — static Bearer token via APIKey
	// "token_cmd"  — dynamic token from TokenCmd stdout
	Auth string `json:"auth,omitempty"`

	// APIKey is the static Bearer token. Used when Auth == "bearer".
	APIKey string `json:"api_key,omitempty"`

	// TokenCmd is a shell command whose stdout is the Bearer token.
	// Takes precedence over APIKey when Auth == "token_cmd".
	TokenCmd string `json:"token_cmd,omitempty"`

	// ClientID is a pre-registered OAuth client ID. When set, dynamic client
	// registration (RFC 7591) is skipped. Used with Auth == "oauth".
	ClientID string `json:"oauth_client_id,omitempty"`

	// ClientSecret is the pre-registered OAuth client secret, for confidential
	// clients. Most MCP OAuth setups use public clients + PKCE and leave this
	// empty. Used with Auth == "oauth".
	ClientSecret string `json:"oauth_client_secret,omitempty"`

	// Scopes overrides the OAuth scope(s) requested during authorization.
	// When empty, milk requests no explicit scope parameter.
	Scopes []string `json:"oauth_scopes,omitempty"`

	// AuthTimeout bounds how long /mcp auth waits for the browser callback
	// (e.g. "5m"). Default: 5 minutes.
	AuthTimeout string `json:"oauth_auth_timeout,omitempty"`

	// Timeout is the per-request timeout (e.g. "30s"). Default: 30s.
	Timeout string `json:"timeout,omitempty"`

	// ConnectTimeout is the timeout for the initial MCP handshake (e.g. "5s"). Default: 5s.
	// If the server is unreachable at startup, the client will retry lazily on the first tool call.
	ConnectTimeout string `json:"connect_timeout,omitempty"`

	// Enabled controls whether this server is active. Default: true.
	// Set to false to temporarily disable without removing the entry.
	Enabled *bool `json:"enabled,omitempty"`

	// TLSSkipVerify disables TLS certificate verification for dev/self-signed certs.
	TLSSkipVerify bool `json:"tls_skip_verify,omitempty"`

	// Command is the executable path for stdio transport servers.
	// Only used when Transport == "stdio".
	Command string `json:"command,omitempty"`

	// Args are the command-line arguments passed to Command.
	// Only used when Transport == "stdio".
	Args []string `json:"args,omitempty"`

	// Env overlays the subprocess environment for stdio servers (§9.1 of the
	// Agent Plugins spec when the entry comes from a plugin: configured env
	// overlays the base environment). Same-name entries replace base values.
	Env map[string]string `json:"env,omitempty"`

	// Cwd is the subprocess working directory for stdio servers. Empty means
	// the client's default. Set by plugin loading after containment checks.
	Cwd string `json:"cwd,omitempty"`

	// Headers are fixed HTTP headers sent when connecting to a remote server
	// (Agent Plugins §7.2.1 remote variant). Client-generated headers
	// (protocol, auth) take precedence over same-name entries.
	Headers map[string]string `json:"headers,omitempty"`

	// PluginRoot and PluginData carry the Agent Plugins §9.1 reserved
	// variables for plugin-derived stdio servers: the launcher sets
	// PLUGIN_ROOT and PLUGIN_DATA into the subprocess environment after the
	// configured Env overlay, replacing same-name entries. Never persisted
	// (derived from the plugin install location at load time).
	PluginRoot string `json:"-"`
	PluginData string `json:"-"`

	// Origin names where the entry came from when it was imported from
	// another harness's config (e.g. "~/.claude.json"). Informational:
	// shown by /mcp list, never used to resolve anything.
	Origin string `json:"origin,omitempty"`
}

// IsEnabled reports whether this MCP server entry is enabled.
// Returns true when Enabled is nil (default on) or explicitly true.
func (m MCPServerConfig) IsEnabled() bool {
	return m.Enabled == nil || *m.Enabled
}

// IsOAuth reports whether this MCP server uses the native OAuth flow.
func (m MCPServerConfig) IsOAuth() bool {
	return strings.EqualFold(m.Auth, "oauth")
}

type Config struct {
	// Agent is the name of the active primary backend from Agents.
	// If empty, the first non-claude-cli entry is used.
	Agent  string        `json:"agent,omitempty"`
	Agents []AgentConfig `json:"agents,omitempty"`

	// MCPServers is the list of MCP tool-server endpoints available to agents.
	// Each agent opts in to specific servers by listing their names in
	// AgentConfig.MCPServers. Servers listed here but not referenced by any
	// agent are loaded but never connected.
	MCPServers []MCPServerConfig `json:"mcp_servers,omitempty"`

	// EscalationAgent selects which backend handles escalated turns.
	// Defaults to "claude" (the built-in claude-cli entry).
	// Set to the name of any agents entry to route escalated turns there.
	EscalationAgent string `json:"escalation_agent,omitempty"`

	// PrimaryAlternative and EscalationAlternative name optional role-parity
	// alternates (issue #596): agents that serve the SAME role while the
	// configured agent is unreachable — a real switch within the role, not a
	// level-shift. Both are optional; unset (the default) keeps today's
	// behavior exactly: an unavailable primary escalates, an unavailable
	// escalation drops to primary. When set and reachable, the alternate
	// serves the turn with the role, target and session pins unchanged, and
	// the configured agent resumes automatically on the next turn's
	// availability re-ping (no stickiness — recovery is per-turn).
	PrimaryAlternative    string `json:"primary_alternative,omitempty"`
	EscalationAlternative string `json:"escalation_alternative,omitempty"`

	// AgentTools is the global list of peer agents available as tools to all agents.
	// Per-agent entries in AgentConfig.Tools shadow or extend this list.
	AgentTools []AgentToolEntry `json:"agent_tools,omitempty"`

	// MaxBackgroundAgents bounds how many spawn_background_agent jobs (see
	// ADR-0043) may run concurrently per session, across however many turns
	// spawn them. Defaults to 3 when unset or non-positive.
	MaxBackgroundAgents int `json:"max_background_agents,omitempty"`

	// BackgroundAgent names the default agent for user-started background
	// jobs (/bg start, Ctrl+Enter while busy): an agent name, or the aliases
	// "primary" / "escalation". Empty keeps the built-in default — the
	// escalation agent's inference-server backend, else the primary's. The
	// TUI still asks per job (blank = this default); ACP uses it directly.
	BackgroundAgent string `json:"background_agent,omitempty"`

	// BackgroundAgentTimeoutMinutes bounds how long a single
	// spawn_background_agent job (ADR-0043) may run once it starts
	// executing before being terminated as failed. Defaults to 20 minutes
	// when unset or non-positive — generous on purpose, since loop
	// detection (not this timeout) is the primary defense against a job
	// that's actually stuck; this only needs to catch one that's still
	// making real progress but never finishing (see
	// internal/agent/local's defaultJobTimeout doc comment).
	BackgroundAgentTimeoutMinutes int `json:"background_agent_timeout_minutes,omitempty"`

	Rules Rules      `json:"rules"`
	Otel  OtelConfig `json:"otel"`

	// Colorization controls transcript syntax highlighting.
	// "off"      — no colorization
	// "fenced"   — fenced code blocks only
	// "balanced" — fenced blocks + inline Markdown (default)
	// "full"     — full Markdown render via glamour
	Colorization string `json:"colorization,omitempty"`

	// DebugCLILog writes every raw NDJSON line from the claude subprocess to
	// ~/.milk/claude_debug.ndjson.
	DebugCLILog bool `json:"debug_claude_code,omitempty"`

	// DebugLocalLog writes every raw SSE line from the local agent's HTTP
	// stream to ~/.milk/local_debug.log, including lines that are skipped or
	// fail to parse. Useful for diagnosing dropped tokens or unknown events.
	DebugLocalLog bool `json:"debug_local,omitempty"`

	// DebugSubprocessLog writes every raw stdout line from subprocess agents
	// (aider-cli, smolagent) to ~/.milk/subprocess_debug.log.
	DebugSubprocessLog bool `json:"debug_subprocess,omitempty"`

	// AWSAuthRefresh enables AWS credential injection for the claude subprocess.
	AWSAuthRefresh bool `json:"aws_auth_refresh,omitempty"`

	// ShowReasoning is the default for the ACP `think` session option: whether
	// thinking/reasoning tokens relay to ACP clients as agent_thought_chunk
	// updates (and are replayed in ACP history). The TUI always renders
	// reasoning as foldable think blocks (ADR-0067) — its fold state is
	// independent of this field.
	ShowReasoning *bool `json:"show_reasoning,omitempty"`

	// ThinkFoldDefault seeds the TUI's starting fold status for thinking
	// blocks (issue #278, ADR-0067): "" (unset) or "folded" is the default
	// and behaves exactly as before — blocks arrive folded, the
	// turn-boundary tidy runs; "expanded" makes blocks arrive open and
	// opts the tidy out from the start. It is a STARTING status only:
	// per-session fold actions (header click, Ctrl+T, /think expand|collapse)
	// still win for the rest of the session. Deliberately independent of
	// ShowReasoning — that stays the data-plane relay toggle and never
	// seeds TUI display.
	ThinkFoldDefault string `json:"think_fold_default,omitempty"`

	// Theme selects the TUI colour theme: ""/"off" (default, the original
	// look) or "supermilk". Switch live with /theme.
	Theme string `json:"theme,omitempty"`

	// ShowTips controls whether the TUI's idle tip line below the input is
	// shown (ADR-0061). Can be toggled live with /tips on|off.
	// unset (default) = shown; false = hidden.
	ShowTips *bool `json:"show_tips,omitempty"`

	// QueueWhileBusy controls the busy-input disposition of Enter (true by
	// default): while an agent turn runs, Enter queues the typed prompt —
	// steerable entries (plain prompt text) are delivered into the RUNNING
	// turn at its next model-request boundary (ADR-0108, issue #441), the
	// rest flush as the next turn. "queue_while_busy": false restores the
	// hint-only behavior (Ctrl+Enter forks to a background agent either way).
	QueueWhileBusy *bool `json:"queue_while_busy,omitempty"`

	// CopyOnSelect copies a mouse selection to the clipboard as soon as the
	// button is released, instead of waiting for a right-click or ctrl+c.
	// unset (default) = copy on release; false = keep the selection until
	// the user copies it.
	CopyOnSelect *bool `json:"copy_on_select,omitempty"`

	// RememberPanelState makes side-panel open/closed choices durable
	// (ADR-0078). A manual toggle is then a preference: persisted to
	// ~/.milk/panel-state.json, restored at startup, and never dropped by
	// content finalization (ADR-0059's expiry is the feature-off fallback).
	// Unset (default) = on; "remember_panel_state": false keeps panels
	// session-only.
	RememberPanelState *bool `json:"remember_panel_state,omitempty"`

	// MaxShownPanels caps how many side-panel columns the width budget
	// may show at once (ADR-0098): 0/absent = the width decides alone
	// (floor((width-40)/33)); "max_shown_panels": 1 keeps the one-column
	// experience — every open panel behind the rightmost column's tab
	// strip — while higher values narrow an ultrawide layout. Applies to
	// every theme (the supermilk port shares the same budget) and
	// hot-reloads like every other scalar (configReloadMsg).
	MaxShownPanels int `json:"max_shown_panels,omitempty"`

	// ConfigConsent selects how config self-writes behave when the process
	// failed to load a real config (#404): unset or "strict" (default)
	// refuses to persist a defaults()-derived config anywhere except the
	// init wizard's explicit forced path; "open" restores the legacy
	// permissive behavior. Background bookkeeping stamps
	// (update_last_check) go through the surgical re-read patch
	// (PatchBookkeeping) either way — they never snapshot memory to disk.
	ConfigConsent string `json:"config_consent,omitempty"`

	// PanelAutoOpen is the master switch for content-driven panel
	// auto-open (ADR-0087): with it on (the default) a side panel opens
	// itself when its content becomes active — a task is created, a
	// background job spawns, a workflow starts, percepts arrive — subject
	// to the per-panel manual override (ADR-0059/0078). "panel_auto_open": false makes panels open only on
	// an explicit /panel <name> toggle (or F1-F6); the TUI's
	// "/panel autoopen on|off" writes this key.
	PanelAutoOpen *bool `json:"panel_auto_open,omitempty"`

	// Animations turns the TUI's spring animations (side panels sliding in
	// and out, wheel scrolling with inertia) on or off. Unset = on.
	Animations *bool `json:"animations,omitempty"`

	// StickyEscalation controls whether the escalation agent is automatically
	// kept for subsequent turns after the router first escalates (without an
	// explicit /escalate command). true (default) — router-triggered escalations
	// are sticky until the user types /primary or Ctrl+C. false — routing is
	// re-evaluated every turn as before. Explicit /escalate commands always pin
	// regardless of this setting.
	StickyEscalation *bool `json:"sticky_escalation,omitempty"`

	// ContextBudgetChars is the maximum number of characters injected per
	// agent summary brick (last_local_summary / last_claude_summary) in the
	// escalation system prompt. Turns are included newest-first until the
	// budget is exhausted. The brick is a TL;DR index into the transcript,
	// which carries the tool evidence — keep this small. Default: 3000.
	ContextBudgetChars int `json:"context_budget_chars,omitempty"`

	// MemoryReinjectionTurns is the number of escalation turns after which the
	// memory/need instruction block is unconditionally re-injected, even when it
	// was already sent in a prior turn. Guards against agent-side context truncation.
	// Default: 20. Set to 0 to disable this threshold.
	MemoryReinjectionTurns int `json:"memory_reinjection_turns,omitempty"`

	// MemoryReinjectionBytes is the total bytes of escalation assistant output
	// after which the memory/need instruction block is unconditionally re-injected.
	// Default: 40000. Set to 0 to disable this threshold.
	MemoryReinjectionBytes int `json:"memory_reinjection_bytes,omitempty"`

	// PerceptInjectMax caps the number of percepts injected into the escalation
	// context per turn. Lowest-weight percepts are dropped when over budget.
	// Default: 25. Set to 0 for no limit.
	PerceptInjectMax int `json:"percept_inject_max,omitempty"`

	// PerceptInjectMaxBytes caps the total byte size of percept content injected
	// per turn. Lowest-weight percepts are dropped when over budget.
	// Default: 2048. Set to 0 for no limit.
	PerceptInjectMaxBytes int `json:"percept_inject_max_bytes,omitempty"`

	// PerceptInjectMinW is the injection weight floor: percepts with W below
	// it are never injected. They stay in the store for /memory and
	// archiving, but injection marks percepts used — without a floor a
	// prune-floor percept that keeps keyword-overlapping the prompt gets its
	// archive clock reset on every turn and can never become stale (issue
	// #375, verdict item 1). Recall already hides the same band via
	// get_memory's min_confidence (0.4), so this only brings injection in
	// line with recall.
	// Default: 0.30 (see PerceptInjectMinWeight — unset means 0.30 here).
	// Set a negative value to disable the floor.
	PerceptInjectMinW float64 `json:"percept_inject_min_weight,omitempty"`

	// PerceptStoreMax caps the total number of percepts in the global store.
	// After consolidation, lowest-weight non-core percepts are pruned to this limit.
	// Default: 0/unset → 200 (DefaultPerceptStoreMax, the size-cap backstop
	// from issue #375 — the store previously had no bound at all). Set a
	// negative value to disable the cap.
	PerceptStoreMax int `json:"percept_store_max,omitempty"`

	// PerceptRelevanceGate enables keyword-intersection filtering before injection:
	// percepts with zero token overlap with the current prompt are skipped.
	// Default: true. Set to false to disable.
	PerceptRelevanceGate *bool `json:"percept_relevance_gate,omitempty"`

	// LocalMemoryResultMaxBytes caps the byte size of memory tool results
	// (get_memory, list_memory) returned to the local agent per tool call.
	// Results are truncated to this limit before being appended to the
	// local context. Default: 2048. Set to 0 for no limit.
	LocalMemoryResultMaxBytes int `json:"local_memory_result_max_bytes,omitempty"`

	// LocalToolResultMaxBytes caps the byte size of any other tool result
	// (bash, read_file, …) appended to the local agent's context — unlike
	// memory tool results, these have no cap of their own and a single
	// verbose shell/build/test output can otherwise dominate a turn's
	// payload before the payload-size trim loop ever gets a chance to run.
	// Truncation keeps both ends (see truncateHeadAndTail) since shell/build
	// output's most important signal is typically at the end.
	// Default: 20000 (~5000 tokens). Set to 0 for no limit.
	LocalToolResultMaxBytes int `json:"local_tool_result_max_bytes,omitempty"`

	// LocalMemoryReinjectionTurns is the number of local agent turns after which
	// the memory/need instruction block is unconditionally re-appended to the
	// local agent's context. Mirrors memory_reinjection_turns for the escalation
	// path. Default: 20. Set to -1 to disable.
	LocalMemoryReinjectionTurns int `json:"local_memory_reinjection_turns,omitempty"`

	// LocalMemoryReinjectionBytes is the total bytes of local agent output
	// after which the memory/need instruction block is re-appended.
	// Default: 40000. Set to -1 to disable.
	LocalMemoryReinjectionBytes int `json:"local_memory_reinjection_bytes,omitempty"`

	// LocalContextBudgetChars is the maximum total character count of the
	// messages array passed to the local inference server per turn. When the
	// accumulated history exceeds this budget, the oldest user+assistant pairs
	// are dropped until it fits. Default: 24000. Set to 0 for no limit.
	LocalContextBudgetChars int `json:"local_context_budget_chars,omitempty"`

	// LocalMaxToolIterations caps the number of consecutive tool-call / response
	// cycles the local agent may execute before the turn is aborted with an error.
	// Default: 0 (unset — no global override; the per-agent resolution then
	// derives max(20, context_window_tokens/4096), or 40 when the window is
	// unknown). Set >0 to force a global cap; set to -1 for unlimited.
	LocalMaxToolIterations int `json:"local_max_tool_iterations,omitempty"`

	// ReturningFreshStartLocalTurns is the number of local-agent turns since the
	// last escalation turn after which a ContextModeReturning escalation is
	// downgraded to a fresh start (no --resume). The prior escalation session is
	// considered stale at that point; the re-orientation context files already
	// provide equivalent guidance. Default: 8. Set to 0 to disable the turn-gap
	// condition entirely (need-staleness check is unaffected).
	ReturningFreshStartLocalTurns int `json:"returning_fresh_start_local_turns,omitempty"`

	// NeedExpiryHours is the number of hours after which a CurrentNeed is
	// considered stale and cleared on session resume. Default: 24. Set to 0
	// to disable time-based expiry (needs persist until fulfilled or manually
	// cleared). See #134.
	NeedExpiryHours int `json:"need_expiry_hours,omitempty"`

	// RemoteOversight configures the remote oversight interface. When non-nil
	// and a backend is configured, agent turn notifications and permission
	// prompts are forwarded to the configured backend (e.g. Telegram).
	RemoteOversight *RemoteOversightConfig `json:"remote_oversight,omitempty"`

	// Permissions tunes how permission asks are answered — in particular the
	// timed answer that bounds background asks (ADR-0052). Nil = defaults
	// (360s deadline, deny).
	Permissions *PermissionsConfig `json:"permissions,omitempty"`
	Memory      *MemoryConfig      `json:"memory,omitempty"`

	// LoopDetection configures agent loop detection. When enabled, milk
	// monitors turns for signs of the agent looping (repeated responses,
	// high token velocity, echoing tool calls) and warns or interrupts.
	LoopDetection *LoopDetectionConfig `json:"loop_detection,omitempty"`

	// ConfigEditors is an ordered list of editor commands tried by
	// "milk config open" / "/config open". The first command found on
	// PATH is used. Entries may include "$EDITOR" or "$VISUAL" tokens
	// which are expanded at runtime. If omitted, the default list is:
	// ["$EDITOR", "$VISUAL", "nano", "vim", "vi"]
	// Example: ["code --wait", "$EDITOR", "nano"]
	ConfigEditors []string `json:"config_editors,omitempty"`

	// UpdateCheck controls whether milk checks GitHub for new releases on startup.
	// Default: true. Set to false to disable entirely.
	UpdateCheck *bool `json:"update_check,omitempty"`

	// ACPResume controls resume-by-default adoption over ACP (milk serve
	// --acp): when on (the default), session/new adopts the most-recent
	// stored session for the request's cwd instead of starting empty — the
	// TUI's --continue default mapped onto ACP. Set to false for strict
	// spec behavior (session/new always starts fresh); the per-request
	// escape hatch is _meta.milk.fresh: true. See docs/reference/spec.md's "ACP
	// session parity" note.
	ACPResume *bool `json:"acp_resume,omitempty"`

	// UpdateChannel selects which releases are considered: "stable" skips pre-releases,
	// "pre" includes them. Default: "pre" (all current releases are pre-releases).
	UpdateChannel string `json:"update_channel,omitempty"`

	// UpdateLastCheck is the RFC3339 timestamp of the last successful update check.
	// Used to throttle checks to at most once every 24 hours.
	UpdateLastCheck string `json:"update_last_check,omitempty"`

	// UpdateSkippedVersion holds a release tag (e.g. "v0.0.12") the user chose to skip.
	// The update badge is suppressed for this version until a newer one arrives.
	UpdateSkippedVersion string `json:"update_skipped_version,omitempty"`

	// ExperimentalPermissionManagement injects a system-prompt instruction into
	// claude-cli turns that tells Claude to stop and announce when a tool call
	// is denied with a "Stream closed" pre-flight error, rather than attempting
	// workarounds. Milk then grants the permission and respawns the turn via its
	// normal handleStreamClosedDenials path.
	// Default: false (opt-in, experimental).
	ExperimentalPermissionManagement bool `json:"experimental_permission_management,omitempty"`

	// ExperimentalLazyHistoryManagement changes how agent history is included in
	// context. When true, only the current agent's own turns and user turns are
	// included proactively. Other agents' turns are excluded — the model fetches
	// them on-demand via the get_session_context tool. Saves context budget,
	// especially for the local model.
	// Default: false (include all turns, current behavior).
	ExperimentalLazyHistoryManagement bool `json:"experimental_lazy_history_management,omitempty"`

	// DirectBash enables the direct shell-command shortcut: when a turn input
	// looks like a shell command (heuristic check), milk asks for confirmation
	// before running it locally instead of forwarding to an agent.
	// Default: false (opt-in).
	DirectBash bool `json:"direct_bash,omitempty"`

	// DirectBashAllow is a list of command names (first tokens) that skip the
	// confirmation prompt when DirectBash is enabled. Matching is case-insensitive
	// against the first whitespace-delimited token of the input.
	// Example: ["ls", "git", "docker"]
	DirectBashAllow []string `json:"direct_bash_allow,omitempty"`

	// ShellHistoryCmd overrides the command used to dump the shell history
	// that bang-mode ("!") input navigates and searches. Empty = per-$SHELL
	// incantation (bash/zsh/fish built in). Set it for custom setups (atuin,
	// nushell, exotic HISTFILE locations): the command must print bare
	// commands, one per line, on stdout.
	ShellHistoryCmd string `json:"shell_history_cmd,omitempty"`

	// ShellBinaries adds extra first-token names to the set recognised as
	// shell commands by the shell-detector heuristic. Useful for uncommon
	// binaries that aren't in the default known list.
	// Example: ["task", "just", "mage"]
	ShellBinaries []string `json:"shell_binaries,omitempty"`

	// DisableModelsDevLookup turns off the models.dev catalog fallback used
	// by AgentContextWindowTokens when an agent entry omits
	// context_window_tokens. Default: false (lookup enabled) — set true for
	// fully offline use, or if a matched value is wrong for a custom/
	// fine-tuned model sharing a name with a catalog entry.
	DisableModelsDevLookup bool `json:"disable_models_dev_lookup,omitempty"`
}

// RemoteOversightConfig holds settings for the remote oversight interface.
type RemoteOversightConfig struct {
	// Backend selects the transport. Currently only "telegram" is supported.
	Backend string `json:"backend,omitempty"`

	// Telegram holds Telegram-specific settings. Used when Backend == "telegram".
	Telegram *TelegramConfig `json:"telegram,omitempty"`

	// PermTimeoutSecs is how long to wait for a remote permission reply before
	// falling back to TimeoutAction. Default: 120 (2 minutes).
	PermTimeoutSecs int `json:"perm_timeout_secs,omitempty"`

	// TimeoutAction is the fallback when no remote reply arrives within
	// PermTimeoutSecs. One of "allow" or "deny". Default: "deny".
	TimeoutAction string `json:"timeout_action,omitempty"`

	// NotifyTools controls whether tool-use events are forwarded.
	// Default: true.
	NotifyTools *bool `json:"notify_tools,omitempty"`

	// BusyIndicator controls the remote busy status — Telegram's native
	// "typing…" chat action, re-sent while a turn runs and paused during
	// remote asks (issue #284). Not a message: nothing lands in history.
	// Default: true.
	BusyIndicator *bool `json:"busy_indicator,omitempty"`
}

// TelegramConfig holds Telegram Bot API settings.
type TelegramConfig struct {
	// Token is the bot token from @BotFather (e.g. "123456:ABC-DEF...").
	Token string `json:"token,omitempty"`
	// ChatID is the numeric chat/user ID to send messages to.
	ChatID int64 `json:"chat_id,omitempty"`
}

// LoopDetectionConfig controls agent loop detection. When Enabled is true,
// milk monitors turns for signs of the agent looping and warns or interrupts.
type LoopDetectionConfig struct {
	// Enabled turns on loop detection. Default: true.
	Enabled *bool `json:"enabled,omitempty"`

	// MaxConsecutiveSimilarResponses is how many consecutive near-identical
	// responses trigger the response-repetition signal. Default: 3.
	MaxConsecutiveSimilarResponses int `json:"max_consecutive_similar_responses,omitempty"`

	// ResponseSimilarityThreshold is the trigram Jaccard similarity above
	// which two responses are considered "similar". Default: 0.85.
	ResponseSimilarityThreshold *float64 `json:"response_similarity_threshold,omitempty"`

	// TokenVelocityWindowSeconds is the sliding window (in seconds) for
	// measuring token burn rate. Default: 60.
	TokenVelocityWindowSeconds int `json:"token_velocity_window_seconds,omitempty"`

	// TokenVelocityThreshold is the total tokens (input+output) consumed
	// within the window that triggers the velocity signal. Default: 300000.
	TokenVelocityThreshold *int64 `json:"token_velocity_threshold,omitempty"`

	// MaxSilentBurnTokens is the input-token count above which a turn with
	// near-zero output triggers the silent-burn signal. Default: 20000.
	MaxSilentBurnTokens *int64 `json:"max_silent_burn_tokens,omitempty"`

	// MaxConsecutiveTurnsWithoutUser is how many consecutive non-user turns
	// trigger the turn-flood signal. Default: 10.
	MaxConsecutiveTurnsWithoutUser int `json:"max_consecutive_turns_without_user,omitempty"`

	// ToolEchoThreshold is how many consecutive turns with identical tool
	// calls trigger the tool-echo signal. Default: 3.
	ToolEchoThreshold int `json:"tool_echo_threshold,omitempty"`

	// ChunkRepetitionThreshold is how many consecutive identical chunks
	// must appear to trigger the intra-turn chunk repetition signal. Default: 5.
	ChunkRepetitionThreshold int `json:"chunk_repetition_threshold,omitempty"`

	// ChunkWindowSize is the number of recent chunks kept in the sliding
	// window for intra-turn repetition detection. Default: 50.
	ChunkWindowSize int `json:"chunk_window_size,omitempty"`

	// ReasoningChunkFloodThreshold is how many reasoning chunks without any
	// content output or tool call trigger the intra-turn reasoning-chunk-flood
	// signal — both count as observable progress and reset the accumulation
	// (FeedChunk / FeedProgress). Default: 5000.
	ReasoningChunkFloodThreshold int `json:"reasoning_chunk_flood_threshold,omitempty"`

	// ReasoningChunkRepetitionThreshold is how many consecutive identical
	// reasoning/thinking chunks must appear to trigger the intra-turn
	// reasoning repetition signal. Default: 10 (2x ChunkRepetitionThreshold).
	ReasoningChunkRepetitionThreshold int `json:"reasoning_chunk_repetition_threshold,omitempty"`

	// ChunkRepetitionMinScatteredLength is the minimum chunk length (runes)
	// eligible for scattered-repeat detection: the same long chunk recurring
	// within the window without requiring adjacency. Default: 40.
	ChunkRepetitionMinScatteredLength int `json:"chunk_repetition_min_scattered_length,omitempty"`

	// ReasoningMaxConsecutiveSimilarResponses is how many consecutive
	// near-identical reasoning texts trigger the cross-turn reasoning
	// repetition signal. Default: 6 (2x MaxConsecutiveSimilarResponses).
	ReasoningMaxConsecutiveSimilarResponses int `json:"reasoning_max_consecutive_similar_responses,omitempty"`

	// AutoInterrupt causes high-confidence signals to cancel the running
	// turn automatically. Default: false (warn only).
	AutoInterrupt *bool `json:"auto_interrupt,omitempty"`
}

func defaults() Config {
	return Config{
		Colorization: "balanced",
		// Prepopulated (like Otel/Rules) so the generated config file shows
		// the knobs instead of hiding them behind code defaults — the values
		// here are exactly the ones the Perm* accessors fall back to.
		Permissions: &PermissionsConfig{
			BackgroundTimeoutSecs: 360,
			BackgroundDefault:     "deny",
			SafetyTimeoutSecs:     360,
			SafetyDefault:         "deny",
		},
		// Prepopulated (like Otel/Rules/Permissions) so the generated config
		// shows the memory weight-model knobs instead of hiding them behind
		// code defaults — the values here are exactly the ones the memory
		// package falls back to (ADR-0090).
		Memory: &MemoryConfig{
			SessionHalfLifeDays:    3,
			GlobalHalfLifeDays:     60,
			ReconfirmCap:           0.90,
			PromoteThreshold:       0.80,
			PromoteStableDays:      1,
			PruneThreshold:         0.20,
			RecencyBoost:           0.10,
			RecencyHalfLifeDays:    30,
			GlobalArchiveAfterDays: 14,
		},
		Otel: OtelConfig{
			Enabled:             true,
			LogLevel:            "INFO",
			Traces:              true,
			Metrics:             true,
			WarnMB:              50,
			MaxMB:               256,
			MetricsFlushMinutes: 5,
			DebugLogMaxBytes:    104857600,
			DebugLogMaxFiles:    5,
		},
		Rules: Rules{
			EscalateAboveTokens: 2000,
			EscalateKeywords:    []string{"refactor entire", "context brick", "memory panel", "panel memory"},
			LocalBelowTokens:    30,

			EscalateThreshold: 6,
			LocalThreshold:    -4,

			LocalVerbWeight:    -3,
			EscalateVerbWeight: 4,
			PathRefWeight:      -2,
			CodeBlockWeight:    -2,
			OpenQuestionWeight: 3,

			ClassifierFallback: "local",

			LocalVerbs: []string{
				// English
				"grep", "find", "list", "run", "read", "fix", "debug", "show", "cat", "ls",
				"check", "print", "count", "search", "add", "create", "write", "implement",
				"rename", "delete", "move",
				// Italian
				"aggiungi", "crea", "scrivi", "implementa", "rinomina", "elimina", "sposta",
				"cerca", "mostra", "controlla", "esegui", "leggi",
			},
			EscalateVerbs: []string{
				// English
				"architect", "design", "refactor", "explain why", "compare", "evaluate",
				"plan", "propose", "summarize", "review", "analyze", "describe",
				// Italian
				"progetta", "refactorizza", "spiega perché", "confronta", "valuta",
				"pianifica", "proponi", "riassumi", "revisiona", "analizza", "descrivi",
			},
			OpenQuestionPrefixes: []string{
				// English
				"what", "why", "how", "when", "where", "who", "which",
				"could you", "can you", "would you", "should", "is it",
				"are there", "do you", "does",
				// Italian
				"cosa", "come", "perché", "quando", "dove", "chi", "quale", "quali",
				"potresti", "puoi", "dovresti", "è possibile", "ci sono", "sai",
			},
			// Prepopulated like the other keyword lists so the generated
			// config shows the knobs (issue #263). Values are exactly what
			// the router falls back to when the field is empty.
			ConfirmationPhrases:         append([]string(nil), DefaultConfirmationPhrases...),
			ConfirmationNewScopeMarkers: append([]string(nil), DefaultConfirmationNewScopeMarkers...),
		},
	}
}

// ContextBudget returns the configured context budget in characters,
// falling back to 3000 when unset. The brick is a TL;DR index into the
// transcript (which now carries the tool evidence), not the evidence itself —
// the pre-parity default of 12000 duplicated the transcript instead.
func (c Config) ContextBudget() int {
	if c.ContextBudgetChars <= 0 {
		return 3000
	}
	return c.ContextBudgetChars
}

// EffectiveMaxBackgroundAgents returns the configured concurrent
// spawn_background_agent limit (see ADR-0043), falling back to 3 when unset
// or non-positive.
func (c Config) EffectiveMaxBackgroundAgents() int {
	if c.MaxBackgroundAgents <= 0 {
		return 3
	}
	return c.MaxBackgroundAgents
}

// EffectiveBackgroundAgentTimeout returns the configured per-job
// spawn_background_agent timeout (see ADR-0043), falling back to 20 minutes
// when unset or non-positive — must match internal/agent/local's
// defaultJobTimeout; config can't import that package (it would create an
// import cycle, since internal/agent/local already imports internal/config
// for AgentLimits), so the fallback is duplicated here rather than shared.
func (c Config) EffectiveBackgroundAgentTimeout() time.Duration {
	if c.BackgroundAgentTimeoutMinutes <= 0 {
		return 20 * time.Minute
	}
	return time.Duration(c.BackgroundAgentTimeoutMinutes) * time.Minute
}

// MemoryReinjectionTurnThreshold returns the escalation-turn interval for
// unconditional memory instruction re-injection, defaulting to 20.
// Returns 0 when the threshold is explicitly disabled.
func (c Config) MemoryReinjectionTurnThreshold() int {
	if c.MemoryReinjectionTurns < 0 {
		return 0
	}
	if c.MemoryReinjectionTurns == 0 {
		return 20
	}
	return c.MemoryReinjectionTurns
}

// MemoryReinjectionByteThreshold returns the escalation assistant output byte
// threshold for unconditional memory instruction re-injection, defaulting to 40000.
// Returns 0 when the threshold is explicitly disabled.
func (c Config) MemoryReinjectionByteThreshold() int {
	if c.MemoryReinjectionBytes < 0 {
		return 0
	}
	if c.MemoryReinjectionBytes == 0 {
		return 40000
	}
	return c.MemoryReinjectionBytes
}

// PerceptInjectMaxCount returns the max number of percepts to inject per turn,
// defaulting to 25. Returns 0 when explicitly disabled (unlimited).
func (c Config) PerceptInjectMaxCount() int {
	if c.PerceptInjectMax < 0 {
		return 0
	}
	if c.PerceptInjectMax == 0 {
		return 25
	}
	return c.PerceptInjectMax
}

// PerceptInjectMaxByteCount returns the max byte size of percept content to
// inject per turn, defaulting to 2048. Returns 0 when explicitly disabled.
func (c Config) PerceptInjectMaxByteCount() int {
	if c.PerceptInjectMaxBytes < 0 {
		return 0
	}
	if c.PerceptInjectMaxBytes == 0 {
		return 2048
	}
	return c.PerceptInjectMaxBytes
}

// DefaultPerceptStoreMax is the global-store size cap applied when
// percept_store_max is unset (0): the backstop from issue #375 so a long-lived
// store can never grow without bound (staleness-archiving removes stale
// percepts, but nothing capped a healthy, actively-used store). Far above any
// realistic store (the audited store held 74 percepts), so it only ever binds
// on runaway growth. Set percept_store_max to a negative value to disable.
const DefaultPerceptStoreMax = 200

// PerceptStoreSizeLimit returns the configured global store size cap.
// Unset (0) falls back to DefaultPerceptStoreMax; a negative value disables
// the cap (returns 0, which PruneGlobal treats as "no limit").
func (c Config) PerceptStoreSizeLimit() int {
	if c.PerceptStoreMax < 0 {
		return 0
	}
	if c.PerceptStoreMax == 0 {
		return DefaultPerceptStoreMax
	}
	return c.PerceptStoreMax
}

// PerceptRelevanceGateEnabled returns whether relevance-gating is active.
// Defaults to true when unset.
func (c Config) PerceptRelevanceGateEnabled() bool {
	if c.PerceptRelevanceGate == nil {
		return true
	}
	return *c.PerceptRelevanceGate
}

// PerceptInjectMinWeight returns the injection weight floor (PerceptInjectMinW):
// the configured value when set (negative clamps to 0 = no floor), 0.30 when
// unset — high enough to keep live session percepts injectable (a fresh
// primary fact sits at 0.7 and crosses 0.30 only after ~2 running days), low
// enough that nothing at the 0.20 prune floor passes.
func (c Config) PerceptInjectMinWeight() float64 {
	if c.PerceptInjectMinW == 0 {
		return 0.30
	}
	if c.PerceptInjectMinW < 0 {
		return 0
	}
	return c.PerceptInjectMinW
}

// LocalMemoryResultMaxByteCount returns the max byte size of memory tool results
// returned to the local agent per call, defaulting to 2048. Returns 0 when
// explicitly disabled (unlimited).
func (c Config) LocalMemoryResultMaxByteCount() int {
	if c.LocalMemoryResultMaxBytes < 0 {
		return 0
	}
	if c.LocalMemoryResultMaxBytes == 0 {
		return 2048
	}
	return c.LocalMemoryResultMaxBytes
}

// LocalToolResultMaxByteCount returns the max byte size of a non-memory tool
// result returned to the local agent per call, defaulting to 20000. Returns 0
// when explicitly disabled (unlimited).
func (c Config) LocalToolResultMaxByteCount() int {
	if c.LocalToolResultMaxBytes < 0 {
		return 0
	}
	if c.LocalToolResultMaxBytes == 0 {
		return 20000
	}
	return c.LocalToolResultMaxBytes
}

// LocalMemoryReinjectionTurnThreshold returns the local-turn interval for
// memory instruction re-injection, defaulting to 20. Returns 0 when disabled.
func (c Config) LocalMemoryReinjectionTurnThreshold() int {
	if c.LocalMemoryReinjectionTurns < 0 {
		return 0
	}
	if c.LocalMemoryReinjectionTurns == 0 {
		return 20
	}
	return c.LocalMemoryReinjectionTurns
}

// LocalMemoryReinjectionByteThreshold returns the local output byte threshold
// for memory instruction re-injection, defaulting to 40000. Returns 0 when disabled.
func (c Config) LocalMemoryReinjectionByteThreshold() int {
	if c.LocalMemoryReinjectionBytes < 0 {
		return 0
	}
	if c.LocalMemoryReinjectionBytes == 0 {
		return 40000
	}
	return c.LocalMemoryReinjectionBytes
}

// PermTimeoutDuration returns the configured remote permission timeout,
// defaulting to 120 seconds.
func (r *RemoteOversightConfig) PermTimeoutDuration() time.Duration {
	if r == nil || r.PermTimeoutSecs <= 0 {
		return 120 * time.Second
	}
	return time.Duration(r.PermTimeoutSecs) * time.Second
}

// TimeoutActionValue returns the configured timeout action ("allow" or "deny"),
// defaulting to "deny".
func (r *RemoteOversightConfig) TimeoutActionValue() string {
	if r == nil || r.TimeoutAction == "" {
		return "deny"
	}
	return r.TimeoutAction
}

// NotifyToolsEnabled returns whether tool notifications are enabled.
// Defaults to true.
func (r *RemoteOversightConfig) NotifyToolsEnabled() bool {
	if r == nil || r.NotifyTools == nil {
		return true
	}
	return *r.NotifyTools
}

// BusyIndicatorEnabled returns whether the remote busy indicator (Telegram's
// "typing…" chat action while a turn runs) is enabled. Defaults to true.
func (r *RemoteOversightConfig) BusyIndicatorEnabled() bool {
	if r == nil || r.BusyIndicator == nil {
		return true
	}
	return *r.BusyIndicator
}

// PermissionsConfig tunes how permission asks are answered (ADR-0052): the
// timed answer that bounds background asks. "Background" covers tool prompts
// from background jobs and workflow steps; "safety" covers the doom-loop
// gate's confirmations in unattended contexts. Both defaults are "deny" —
// safety_default: "allow" re-enables unattended runaway loops and is warned
// about at startup.
type PermissionsConfig struct {
	// BackgroundTimeoutSecs bounds how long a background tool ask waits for
	// a real answer before the timed default applies. Default: 360.
	BackgroundTimeoutSecs int `json:"background_timeout_secs,omitempty"`
	// BackgroundDefault is the timed answer for background tool asks:
	// "deny" (default) or "allow".
	BackgroundDefault string `json:"background_default,omitempty"`
	// SafetyTimeoutSecs bounds the doom-loop gate's unattended confirm.
	// Default: 360.
	SafetyTimeoutSecs int `json:"safety_timeout_secs,omitempty"`
	// SafetyDefault is the timed answer for unattended safety
	// confirmations: "deny" (default) or "allow".
	SafetyDefault string `json:"safety_default,omitempty"`
}

// PermBackgroundTimeout returns the deadline for background tool asks,
// defaulting to 360 seconds (enough to notice a prompt and answer it, short
// enough to not stall a long unattended task).
func (c Config) PermBackgroundTimeout() time.Duration {
	if c.Permissions == nil || c.Permissions.BackgroundTimeoutSecs <= 0 {
		return 360 * time.Second
	}
	return time.Duration(c.Permissions.BackgroundTimeoutSecs) * time.Second
}

// PermBackgroundAllow returns whether the timed answer for background tool
// asks is "allow". Defaults to false (deny).
func (c Config) PermBackgroundAllow() bool {
	return c.Permissions != nil && c.Permissions.BackgroundDefault == "allow"
}

// PermSafetyTimeout returns the deadline for unattended safety confirmations
// (the doom-loop gate), defaulting to 360 seconds.
func (c Config) PermSafetyTimeout() time.Duration {
	if c.Permissions == nil || c.Permissions.SafetyTimeoutSecs <= 0 {
		return 360 * time.Second
	}
	return time.Duration(c.Permissions.SafetyTimeoutSecs) * time.Second
}

// PermSafetyAllow returns whether the timed answer for unattended safety
// confirmations is "allow". Defaults to false (deny).
func (c Config) PermSafetyAllow() bool {
	return c.Permissions != nil && c.Permissions.SafetyDefault == "allow"
}

// MemoryConfig tunes the memory weight model (ADR-0090): the running-time
// decay half-lives, evidence-gated promotion, re-confirmation reinforcement,
// the rank-score recency factor, and the staleness archiving window. Zero
// fields fall back to the built-in defaults shown below; see
// docs/guides/operations.md ("Memory weight model") for what each knob does
// to a real corpus. Field names mirror the memory package's Params JSON tags.
type MemoryConfig struct {
	// SessionHalfLifeDays is the half-life, in milk running time (summed
	// over sessions), of a non-core session percept's weight. Default 3.
	SessionHalfLifeDays float64 `json:"session_half_life_days,omitempty"`
	// GlobalHalfLifeDays is the half-life, in milk running time, over which
	// a non-core (promoted) global percept's weight sinks toward
	// PruneThreshold. Default 60.
	GlobalHalfLifeDays float64 `json:"global_half_life_days,omitempty"`
	// ReconfirmCap caps corroboration-driven weight (non-core). Default 0.90.
	ReconfirmCap float64 `json:"reconfirm_cap,omitempty"`
	// PromoteThreshold is the weight at which session percepts graduate to
	// the global store (evidence-gated off the user/core fast path).
	// Default 0.80.
	PromoteThreshold float64 `json:"promote_threshold,omitempty"`
	// PromoteStableDays is how long, in milk running time, a non-fast-path
	// percept must have sat at/above PromoteThreshold before it graduates —
	// the durability gate: a boost burst cannot mint a fact. Default 1;
	// negative disables the gate.
	PromoteStableDays float64 `json:"promote_stable_days,omitempty"`
	// PruneThreshold is the weight at or below which session percepts are
	// culled (and below which global decay stops). Default 0.20.
	PruneThreshold float64 `json:"prune_threshold,omitempty"`
	// RecencyBoost is the maximum rank-score recency factor for a
	// just-updated percept (ordering only — never gates). Default 0.10.
	RecencyBoost float64 `json:"recency_boost,omitempty"`
	// RecencyHalfLifeDays is the age at which the recency factor halves.
	// Default 30.
	RecencyHalfLifeDays float64 `json:"recency_half_life_days,omitempty"`
	// GlobalArchiveAfterDays is how many days of cumulative milk running time
	// (summed over sessions) a non-core global percept may go unused — never
	// re-stated, recalled or injected — once decayed to prune_threshold before
	// it is moved to ~/.milk/memory/global-archive.jsonl (restorable with
	// /memory restore). Default 14; negative disables archiving.
	GlobalArchiveAfterDays float64 `json:"global_archive_after_days,omitempty"`
}

// LocalContextBudget returns the maximum total character count of the local
// agent's messages array, defaulting to 24000. Returns 0 when explicitly
// disabled (no limit).
func (c Config) LocalContextBudget() int {
	if c.LocalContextBudgetChars < 0 {
		return 0
	}
	if c.LocalContextBudgetChars == 0 {
		return 24000
	}
	return c.LocalContextBudgetChars
}

// --- Per-agent resolvers ---
// Each resolver accepts an AgentConfig and returns the effective value for that
// agent: the per-agent override when set, otherwise the global Config default.

// AgentContextBudget returns the summary-brick budget for the given agent,
// falling back to the global ContextBudget().
func (c Config) AgentContextBudget(a AgentConfig) int {
	if a.Limits != nil && a.Limits.ContextBudgetChars != nil {
		v := *a.Limits.ContextBudgetChars
		if v < 0 {
			return 0
		}
		return intOr(v, 3000)
	}
	return c.ContextBudget()
}

// AgentContextWindowTokens returns the context window size (in tokens) for the
// given agent. Falls back to a best-effort models.dev catalog lookup by the
// agent's model name when context_window_tokens isn't set (unless disabled
// via DisableModelsDevLookup); returns 0 when neither source has a value,
// meaning no token-budget auto-derivation will occur. Callers should use
// this value to auto-derive MessageBudgetChars and MaxToolIterations when
// the corresponding limits are not explicitly set.
func (c Config) AgentContextWindowTokens(a AgentConfig) int {
	if a.ContextWindowTokens > 0 {
		return a.ContextWindowTokens
	}
	if !c.DisableModelsDevLookup {
		if window, ok := modelsdev.Lookup(a.Model); ok {
			return window
		}
	}
	return 0
}

// AgentMessageBudget returns the message-history trim budget for the given agent,
// falling back (in order) to: explicit limits.message_budget_chars override,
// auto-derived value from context_window_tokens, global LocalContextBudget().
//
// Auto-derivation formula: ContextWindowTokens * 3
// (assumes ~4 chars/token and uses 75% of the window for history).
func (c Config) AgentMessageBudget(a AgentConfig) int {
	if a.Limits != nil && a.Limits.MessageBudgetChars != nil {
		v := *a.Limits.MessageBudgetChars
		if v < 0 {
			return 0
		}
		return intOr(v, 24000)
	}
	// Auto-derive from context_window_tokens when no explicit override.
	if ctw := c.AgentContextWindowTokens(a); ctw > 0 {
		return ctw * 3
	}
	return c.LocalContextBudget()
}

// AgentMaxPayloadBytes returns the maximum HTTP request body size (bytes)
// for the given agent, falling back to DefaultMaxPayloadBytes.
// A value of 0 disables the payload size check.
func (c Config) AgentMaxPayloadBytes(a AgentConfig) int {
	if a.Limits != nil && a.Limits.MaxPayloadBytes != nil {
		v := *a.Limits.MaxPayloadBytes
		if v < 0 {
			return 0
		}
		return v
	}
	// A fixed 900 KB sized for typical 1 MB reverse-proxy limits trims a
	// 1M-token model at ~20% of its window, so the cap follows the window:
	// an endpoint that serves N tokens must accept ~4 bytes per token.
	if ctw := c.AgentContextWindowTokens(a); ctw*4 > DefaultMaxPayloadBytes {
		return ctw * 4
	}
	return DefaultMaxPayloadBytes
}

// Compaction trigger shape, after OpenCode (window minus a reserve for the
// model's output) and MiMo-Code (a fraction of the usable window): compact
// at 85% of what is left once the output reserve is set aside, which leaves
// room for the next tool result (~12K tokens at the 50 KB cap) and the
// summary call.
const (
	compactionReserveDefaultTokens = 20000
	compactionReserveMaxTokens     = 32000
	compactionTriggerRatio         = 0.85
)

// contextOutputReserve returns the token reserve held back from the given
// context window for the model's own output: the models.dev output limit
// capped at compactionReserveMaxTokens (or compactionReserveDefaultTokens when
// the catalog has none), and never more than a quarter of the window. Shared
// by AgentCompactionTriggerTokens and AgentContextPressureDenominator so the
// two cannot drift apart.
func (c Config) contextOutputReserve(a AgentConfig, window int) int {
	reserve := compactionReserveDefaultTokens
	if !c.DisableModelsDevLookup {
		if l, ok := modelsdev.LookupLimit(a.Model); ok && l.Output > 0 {
			reserve = min(l.Output, compactionReserveMaxTokens)
		}
	}
	return min(reserve, window/4)
}

// AgentCompactionTriggerTokens returns the prompt size (tokens) at which a
// running turn should compact its own history, or 0 when unknown/disabled
// (no context window known — the payload-size trigger still applies).
// The output reserve is the models.dev output limit capped at 32K, or 20K
// when the catalog has none, and never more than a quarter of the window.
func (c Config) AgentCompactionTriggerTokens(a AgentConfig) int {
	if a.Limits != nil && a.Limits.CompactionTriggerTokens != nil {
		return max(*a.Limits.CompactionTriggerTokens, 0)
	}
	ctw := c.AgentContextWindowTokens(a)
	if ctw <= 0 {
		return 0
	}
	return int(float64(ctw-c.contextOutputReserve(a, ctw)) * compactionTriggerRatio)
}

// AgentContextReduction returns the effective layered context-reduction
// settings for the given agent: the per-agent context_reduction override when
// set, with zero values resolved to the built-in defaults (Mode "" → "auto",
// thresholds 55/65/75, InstructionsTrimChars 4000, ProtectedTools
// ["bash","read_file"]). Threshold percentages are clamped into 1..99 and
// ordered so InstructionThresholdPct <= ToolCompactThresholdPct <=
// ToolPruneThresholdPct (later thresholds are clamped up as needed). A nil
// agent behaves like a zero AgentConfig (all defaults).
func (c Config) AgentContextReduction(a *AgentConfig) ContextReductionConfig {
	var raw ContextReductionConfig
	if a != nil && a.ContextReduction != nil {
		raw = *a.ContextReduction
	}
	out := ContextReductionConfig{
		Mode:                    strings.ToLower(strings.TrimSpace(raw.Mode)),
		InstructionThresholdPct: raw.InstructionThresholdPct,
		ToolCompactThresholdPct: raw.ToolCompactThresholdPct,
		ToolPruneThresholdPct:   raw.ToolPruneThresholdPct,
		InstructionsTrimChars:   raw.InstructionsTrimChars,
	}
	if out.Mode == "" {
		out.Mode = contextReductionModeAuto
	}
	if out.InstructionThresholdPct == 0 {
		out.InstructionThresholdPct = 55
	}
	if out.ToolCompactThresholdPct == 0 {
		out.ToolCompactThresholdPct = 65
	}
	if out.ToolPruneThresholdPct == 0 {
		out.ToolPruneThresholdPct = 75
	}
	if out.InstructionsTrimChars == 0 {
		out.InstructionsTrimChars = 4000
	}
	clamp := func(v int) int { return min(max(v, 1), 99) }
	out.InstructionThresholdPct = clamp(out.InstructionThresholdPct)
	out.ToolCompactThresholdPct = clamp(out.ToolCompactThresholdPct)
	out.ToolPruneThresholdPct = clamp(out.ToolPruneThresholdPct)
	if out.ToolCompactThresholdPct < out.InstructionThresholdPct {
		out.ToolCompactThresholdPct = out.InstructionThresholdPct
	}
	if out.ToolPruneThresholdPct < out.ToolCompactThresholdPct {
		out.ToolPruneThresholdPct = out.ToolCompactThresholdPct
	}
	if len(raw.ProtectedTools) > 0 {
		out.ProtectedTools = append([]string(nil), raw.ProtectedTools...)
	} else {
		out.ProtectedTools = []string{"bash", "read_file"}
	}
	return out
}

// AgentContextPressureDenominator returns the usable context size (tokens)
// against which context pressure is measured: the context window minus the
// output reserve. The window resolves exactly like AgentContextWindowTokens
// (explicit context_window_tokens, else the models.dev lookup unless disabled)
// and the reserve exactly like AgentCompactionTriggerTokens's (shared helper),
// so pressure thresholds line up with the compaction trigger. Returns 0 when
// the window is unknown. A nil agent behaves like a zero AgentConfig.
func (c Config) AgentContextPressureDenominator(a *AgentConfig) int {
	var ac AgentConfig
	if a != nil {
		ac = *a
	}
	ctw := c.AgentContextWindowTokens(ac)
	if ctw <= 0 {
		return 0
	}
	return ctw - c.contextOutputReserve(ac, ctw)
}

// AgentPayloadTrimCompactionThreshold returns how many consecutive
// payload-size trims within a single turn trigger a one-shot summarizing
// compaction for the given agent, falling back to
// DefaultPayloadTrimCompactionThreshold. A value <= 0 disables the
// compaction fallback (the per-request hard-drop trim keeps running
// unmodified, same as before this feature existed).
func (c Config) AgentPayloadTrimCompactionThreshold(a AgentConfig) int {
	if a.Limits != nil && a.Limits.PayloadTrimCompactionThreshold != nil {
		return *a.Limits.PayloadTrimCompactionThreshold
	}
	return DefaultPayloadTrimCompactionThreshold
}

// AgentEscalateAfterRecoveries returns how many loop-recovery events within
// a single turn force an escalation for the given agent, falling back to
// DefaultEscalateAfterRecoveries. A value <= 0 disables forced escalation.
func (c Config) AgentEscalateAfterRecoveries(a AgentConfig) int {
	if a.Limits != nil && a.Limits.EscalateAfterRecoveries != nil {
		return *a.Limits.EscalateAfterRecoveries
	}
	return DefaultEscalateAfterRecoveries
}

// NeedExpiryHours returns the configured need expiry threshold in hours.
// Default: 24. Returns 0 to disable time-based expiry.
func (c Config) AgentNeedExpiryHours() int {
	if c.NeedExpiryHours > 0 {
		return c.NeedExpiryHours
	}
	return 24
}

// AgentMemoryReinjectionTurnThreshold returns the memory re-injection turn interval
// for the given agent, falling back to the appropriate global default.
// useLocalDefault selects which global field to fall back to (primary vs escalation).
func (c Config) AgentMemoryReinjectionTurnThreshold(a AgentConfig, useLocalDefault bool) int {
	if a.Limits != nil && a.Limits.MemoryReinjectionTurns != nil {
		v := *a.Limits.MemoryReinjectionTurns
		if v < 0 {
			return 0
		}
		return intOr(v, 20)
	}
	if useLocalDefault {
		return c.LocalMemoryReinjectionTurnThreshold()
	}
	return c.MemoryReinjectionTurnThreshold()
}

// AgentMemoryReinjectionByteThreshold returns the memory re-injection byte threshold
// for the given agent, falling back to the appropriate global default.
func (c Config) AgentMemoryReinjectionByteThreshold(a AgentConfig, useLocalDefault bool) int {
	if a.Limits != nil && a.Limits.MemoryReinjectionBytes != nil {
		v := *a.Limits.MemoryReinjectionBytes
		if v < 0 {
			return 0
		}
		return intOr(v, 40000)
	}
	if useLocalDefault {
		return c.LocalMemoryReinjectionByteThreshold()
	}
	return c.MemoryReinjectionByteThreshold()
}

// AgentReturningFreshStartLocalTurns returns the local-turn threshold after which
// a ContextModeReturning escalation is treated as a fresh start (no --resume),
// for the given agent. Falls back to the global ReturningFreshStartLocalTurns.
// Returns 0 when the turn-gap condition is disabled.
func (c Config) AgentReturningFreshStartLocalTurns(a AgentConfig) int {
	if a.Limits != nil && a.Limits.ReturningFreshStartLocalTurns != nil {
		v := *a.Limits.ReturningFreshStartLocalTurns
		if v < 0 {
			return 0
		}
		return intOr(v, 8)
	}
	return intOr(c.ReturningFreshStartLocalTurns, 8)
}

// AgentMemoryResultMaxByteCount returns the memory tool result size cap for the
// given agent, falling back to the global LocalMemoryResultMaxByteCount().
func (c Config) AgentMemoryResultMaxByteCount(a AgentConfig) int {
	if a.Limits != nil && a.Limits.MemoryResultMaxBytes != nil {
		v := *a.Limits.MemoryResultMaxBytes
		if v < 0 {
			return 0
		}
		return intOr(v, 2048)
	}
	return c.LocalMemoryResultMaxByteCount()
}

// AgentToolResultMaxByteCount returns the non-memory tool result size cap for
// the given agent: the explicit limits.tool_result_max_bytes, else the global
// local_tool_result_max_bytes, else ~10% of the context window (4–50 KB), else
// the 20000-byte built-in when the window is unknown.
func (c Config) AgentToolResultMaxByteCount(a AgentConfig) int {
	if a.Limits != nil && a.Limits.ToolResultMaxBytes != nil {
		v := *a.Limits.ToolResultMaxBytes
		if v < 0 {
			return 0
		}
		return intOr(v, 20000)
	}
	if c.LocalToolResultMaxBytes != 0 {
		return c.LocalToolResultMaxByteCount()
	}
	// Unset: derive from the window. OpenCode, MiMo-Code and Claude Code all
	// cap one tool result at roughly 50 KB / 30K chars regardless of model;
	// a small window can't afford that, so scale down to ~10% of it.
	if ctw := c.AgentContextWindowTokens(a); ctw > 0 {
		return min(max(ctw*4/10, minDerivedToolResultBytes), DefaultToolResultMaxBytes)
	}
	return c.LocalToolResultMaxByteCount()
}

// DefaultToolResultMaxBytes is the cap on one tool result when the agent's
// context window is large enough to afford it (see AgentToolResultMaxByteCount).
const DefaultToolResultMaxBytes = 50 * 1024

const minDerivedToolResultBytes = 4096

// AgentPerceptInjectMaxCount returns the percept injection count cap for the
// given agent, falling back to the global PerceptInjectMaxCount().
func (c Config) AgentPerceptInjectMaxCount(a AgentConfig) int {
	if a.Limits != nil && a.Limits.PerceptInjectMax != nil {
		v := *a.Limits.PerceptInjectMax
		if v < 0 {
			return 0
		}
		return intOr(v, 25)
	}
	return c.PerceptInjectMaxCount()
}

// AgentPerceptInjectMaxByteCount returns the percept injection byte cap for the
// given agent, falling back to the global PerceptInjectMaxByteCount().
func (c Config) AgentPerceptInjectMaxByteCount(a AgentConfig) int {
	if a.Limits != nil && a.Limits.PerceptInjectMaxBytes != nil {
		v := *a.Limits.PerceptInjectMaxBytes
		if v < 0 {
			return 0
		}
		return intOr(v, 2048)
	}
	return c.PerceptInjectMaxByteCount()
}

// AgentPerceptRelevanceGateEnabled returns whether relevance gating is active for
// the given agent, falling back to the global PerceptRelevanceGateEnabled().
func (c Config) AgentPerceptRelevanceGateEnabled(a AgentConfig) bool {
	if a.Limits != nil && a.Limits.PerceptRelevanceGate != nil {
		return *a.Limits.PerceptRelevanceGate
	}
	return c.PerceptRelevanceGateEnabled()
}

// AgentMaxToolIterations returns the tool-call chain limit for the given agent.
// Returns 0 to signal "unlimited" when the value resolves to negative.
// Default: 40 (built-in fallback — see the note on generous budgets below).
//
// When neither the per-agent limits.max_tool_iterations nor the global
// local_max_tool_iterations is explicitly set, the cap is auto-derived from
// the agent's context window as max(20, ContextWindowTokens/4096), so a
// capable model with a modest window (32k/64k) still gets a budget real
// multi-file tasks can finish in — the window only scales the cap upward
// from there. Context growth inside the loop is bounded separately
// (compaction_trigger_tokens, tool-result caps), so the iteration cap no
// longer needs to double as a context protector; the doom-loop gate and the
// turn timeout bound runaway loops. AgentIterationBudgetNotice reports when
// a milk-loop agent lands on the built-in fallback with nothing defined.
func (c Config) AgentMaxToolIterations(a AgentConfig) int {
	if a.Limits != nil && a.Limits.MaxToolIterations != nil {
		v := *a.Limits.MaxToolIterations
		if v < 0 {
			return 0 // unlimited
		}
		return intOr(v, 40)
	}
	if c.LocalMaxToolIterations < 0 {
		return 0 // unlimited
	}
	if c.LocalMaxToolIterations > 0 {
		return c.LocalMaxToolIterations
	}
	// Auto-derive from context_window_tokens when no explicit global override.
	if ctw := c.AgentContextWindowTokens(a); ctw > 0 {
		cap := ctw / 4096
		if cap < 20 {
			cap = 20
		}
		return cap
	}
	return 40 // built-in default: no known window — be generous, stay bounded
}

// AgentContextProfileNotice returns the session-start line for a milk-loop
// agent that "auto" put on the small context profile (ADR-0113), so a user
// whose small local model stops reaching for tasks or the board without being
// asked can see why, and how to turn it off. "" for external-process agents,
// the standard profile, and an explicit context_profile: "small" (the user
// chose it). Surfaces like AgentIterationBudgetNotice: a TUI session-start
// warning and an ACP notice chunk.
func (c Config) AgentContextProfileNotice(a AgentConfig, roleLabel string) string {
	if a.IsExternalProcess() || !c.AgentSmallContext(a) {
		return ""
	}
	if strings.EqualFold(strings.TrimSpace(a.ContextProfile), "small") {
		return ""
	}
	name := a.Name
	if name == "" {
		name = roleLabel
	}
	return fmt.Sprintf("agent %q has a %d-token context window, so it uses the small context profile: a lean prompt, the core and memory tools up front and the rest behind tool_search; set \"context_profile\": \"standard\" on the agent to turn it off",
		name, c.AgentContextWindowTokens(a))
}

// AgentIterationBudgetNotice returns a one-line suggestion for the user when
// a milk-loop agent (local HTTP / Bedrock / bearer-token — claude-cli and
// subprocess providers run their own tool loops and are skipped) has neither
// a known context window (context_window_tokens, or a models.dev catalog
// match) nor an explicit tool-iteration budget. Such an agent silently runs
// on AgentMaxToolIterations' built-in fallback, which cannot scale with the
// window, and nothing on screen says so. roleLabel ("primary", "escalation")
// names the agent when its config entry has no name. Returns "" when there is
// nothing to suggest: window known, budget forced (limits.max_tool_iterations
// or the global local_max_tool_iterations), or an agent that does not run
// milk's tool loop. Surfaces as a TUI session-start config warning and as an
// ACP session/new|resume notice chunk.
func (c Config) AgentIterationBudgetNotice(a AgentConfig, roleLabel string) string {
	if a.IsExternalProcess() {
		return ""
	}
	if a.Limits != nil && a.Limits.MaxToolIterations != nil {
		return ""
	}
	if c.LocalMaxToolIterations != 0 {
		return ""
	}
	if c.AgentContextWindowTokens(a) > 0 {
		return ""
	}
	name := a.Name
	if name == "" {
		name = roleLabel
	}
	return fmt.Sprintf("agent %q has no known context window — the tool-iteration budget falls back to %d; set context_window_tokens (budget then derives as max(20, window/4096)) or limits.max_tool_iterations (e.g. -1 = unlimited) to define it",
		name, c.AgentMaxToolIterations(a))
}

// TurnRetries resolves limits.turn_retries (issue #391): nil/0 = built-in
// default (2 — mirrored from workflow.MaxTurnRetries; the two are pinned
// equal by TestRetryPolicy_DefaultsMatchConfig in internal/workflow, since
// this package cannot import workflow to do it here), negative = disabled
// (0: the turn runs once), positive = exact. The policy's Max means
// "additional attempts", so the loop condition `attempt >= Max` honors an
// explicit 0 as "never retry".
func TurnRetries(l *AgentLimits) int {
	if l != nil && l.TurnRetries != nil {
		v := *l.TurnRetries
		if v < 0 {
			return 0 // disabled
		}
		if v > 0 {
			return v
		}
	}
	return 2 // built-in default == workflow.MaxTurnRetries
}

// TurnRetryBackoffMax resolves limits.turn_retry_backoff_max_secs (issue
// #391): nil/non-positive = the built-in 30s cap (==
// workflow.DefaultRetryBackoffMax), positive = exact seconds. Non-positive
// deliberately means "unset" rather than "disabled": the wait between
// retries always exists (see the field's comment).
func TurnRetryBackoffMax(l *AgentLimits) time.Duration {
	if l != nil && l.TurnRetryBackoffMaxSecs != nil {
		if v := *l.TurnRetryBackoffMaxSecs; v > 0 {
			return time.Duration(v) * time.Second
		}
	}
	return 30 * time.Second // == workflow.DefaultRetryBackoffMax
}

// AgentTurnTimeout returns the per-turn timeout for the given agent.
// Returns 0 when the agent has configured no timeout (-1). Default: 10 minutes.
func (c Config) AgentTurnTimeout(a AgentConfig) time.Duration {
	if a.Limits != nil && a.Limits.TurnTimeoutSecs != nil {
		v := *a.Limits.TurnTimeoutSecs
		if v < 0 {
			return 0 // no timeout
		}
		if v > 0 {
			return time.Duration(v) * time.Second
		}
	}
	return 10 * time.Minute
}

// AgentTurnDeadline returns the opt-in turn deadline for the given agent
// (limits.turn_deadline_secs). Returns 0 when unset or non-positive/-1: the
// deadline is off by default — a wall-clock bound must never become the new
// "stopped mid-fixes". When set, the turn is asked to wrap up gracefully at
// the deadline and hard-stopped only if it will not end (cmd/milk's
// turnIdleWatch).
func (c Config) AgentTurnDeadline(a AgentConfig) time.Duration {
	if a.Limits != nil && a.Limits.TurnDeadlineSecs != nil {
		v := *a.Limits.TurnDeadlineSecs
		if v <= 0 {
			return 0 // off (0 and -1 both mean "no deadline")
		}
		return time.Duration(v) * time.Second
	}
	return 0
}

// AgentToolTimeout returns the per-individual-tool timeout for the given agent.
// Returns 0 when set to -1 (no timeout). Default: 120 s.
func (c Config) AgentToolTimeout(a AgentConfig) time.Duration {
	if a.Limits != nil && a.Limits.ToolTimeoutSecs != nil {
		v := *a.Limits.ToolTimeoutSecs
		if v < 0 {
			return 0 // no per-tool timeout
		}
		if v > 0 {
			return time.Duration(v) * time.Second
		}
	}
	return 2 * time.Minute // default 2 min
}

// intOr returns v when v > 0, otherwise returns def.
func intOr(v, def int) int {
	if v > 0 {
		return v
	}
	return def
}

// ShowTipsEnabled reports whether the TUI's idle tip line is shown
// (true when unset — the tips are on by default; /tips off or
// "show_tips": false turns them off).
func (c Config) ShowTipsEnabled() bool {
	return c.ShowTips == nil || *c.ShowTips
}

// QueueWhileBusyEnabled reports whether Enter while an agent turn is running
// queues the typed prompt (steered into the running turn at its next
// model-request boundary when plain, else flushed as the next turn —
// ADR-0108; true when unset — "queue_while_busy": false restores the
// hint-only behavior).
func (c Config) QueueWhileBusyEnabled() bool {
	return c.QueueWhileBusy == nil || *c.QueueWhileBusy
}

// RememberPanelStateEnabled reports whether side-panel state management is
// durable (ADR-0078 as amended by ADR-0087): panel open/closed choices
// persist per folder and are restored at startup as *startup layout* —
// they never veto content-driven auto-open (true when unset;
// "remember_panel_state": false keeps panels session-only, nothing read or
// written).
func (c Config) RememberPanelStateEnabled() bool {
	return c.RememberPanelState == nil || *c.RememberPanelState
}

// PanelAutoOpenEnabled reports whether content-driven panel auto-open is
// active (ADR-0087). Unset (default) = on, matching the behaviour the TUI
// had before the master switch existed; "panel_auto_open": false opens
// panels only on an explicit toggle.
func (c Config) PanelAutoOpenEnabled() bool {
	return c.PanelAutoOpen == nil || *c.PanelAutoOpen
}

// ThinkFoldExpanded reports whether new thinking blocks in a session start
// expanded ("think_fold_default": "expanded"). Unset, "folded", or any
// other value is the folded default — blocks arrive folded, exactly as
// before (issue #278).
func (c Config) ThinkFoldExpanded() bool {
	return c.ThinkFoldDefault == "expanded"
}

// CopyOnSelectEnabled reports whether a finished mouse selection is copied
// to the clipboard immediately (true when unset — the default; an explicit
// false keeps the right-click/Ctrl+C flow).
func (c Config) CopyOnSelectEnabled() bool {
	return c.CopyOnSelect == nil || *c.CopyOnSelect
}

// AnimationsEnabled reports whether the TUI's spring animations run (true
// unless "animations": false is set).
func (c Config) AnimationsEnabled() bool {
	return c.Animations == nil || *c.Animations
}

// StickyEscalationEnabled returns true when router-triggered escalations
// should be kept sticky across turns (the default). Returns false only when
// explicitly disabled via sticky_escalation: false in config.
func (c Config) StickyEscalationEnabled() bool {
	if c.StickyEscalation == nil {
		return true
	}
	return *c.StickyEscalation
}

// EffectiveMCPServers returns the enabled MCPServerConfig entries for the named
// agent. It resolves the agent's MCPServers name list against the top-level
// MCPServers array, skipping unknown names and disabled entries.
func (c Config) EffectiveMCPServers(agentName string) []MCPServerConfig {
	// Find the agent's MCP server name list.
	var refs []string
	for _, ac := range c.effectiveAgents() {
		if strings.EqualFold(ac.Name, agentName) {
			refs = ac.MCPServers
			break
		}
	}

	// Build a fast lookup of top-level MCP server configs.
	byName := make(map[string]MCPServerConfig, len(c.MCPServers))
	for _, ms := range c.MCPServers {
		byName[strings.ToLower(ms.Name)] = ms
	}

	result := make([]MCPServerConfig, 0, len(refs))
	for _, ref := range refs {
		ms, ok := byName[strings.ToLower(ref)]
		if !ok || !ms.IsEnabled() {
			continue
		}
		result = append(result, ms)
	}
	// Runtime-provided plugin servers (set once at startup via
	// SetPluginMCPServers) join the effective list for every assigned agent;
	// they are derived from installed plugins and never persisted to config.
	if pluginMCPServers != nil {
		for _, ms := range pluginMCPServers(agentName) {
			if ms.IsEnabled() {
				result = append(result, ms)
			}
		}
	}
	return result
}

// pluginMCPServers, when set, appends plugin-derived MCP servers to every
// agent's effective list. The hook is process-wide and read-only after
// startup; it exists so installed plugins contribute servers without the
// entries ever being persisted into the user's config.json.
var pluginMCPServers func(agentName string) []MCPServerConfig

// SetPluginMCPServers installs the plugin server provider (called once by the
// host at startup, before agents are built). Passing nil clears it.
func SetPluginMCPServers(f func(agentName string) []MCPServerConfig) {
	pluginMCPServers = f
}

// PluginAgentSet is the runtime-provided plugin agent bundle (ADR-0104 Part
// III): synthesized entries for agents/*.md shipped by installed plugins,
// plus their default agent-as-tool exposure. Installed once at startup (and
// re-installed by /plugins hot reload); never persisted — a config save can
// never fossilize plugin content, the same contract as SetPluginMCPServers.
type PluginAgentSet struct {
	Agents []AgentConfig    // resolution: joins effectiveAgents under the collision rule (user config wins)
	Tools  []AgentToolEntry // exposure: seeds EffectiveToolAgents (plugin agents are exposed by default)
}

// pluginAgentSet, when set, contributes plugin-shipped agents to every
// resolution path. The hook is process-wide and read-only between reloads.
var pluginAgentSet func() PluginAgentSet

// SetPluginAgents installs the plugin agent provider (nil clears).
func SetPluginAgents(f func() PluginAgentSet) {
	pluginAgentSet = f
}

// IsPluginAgent reports whether name belongs to a runtime plugin agent —
// read-only surfaces (/agent list marker, ActiveAgent guard) use it to tell
// plugin-owned entries apart from editable config entries.
func IsPluginAgent(name string) bool {
	if pluginAgentSet == nil {
		return false
	}
	for _, a := range pluginAgentSet().Agents {
		if strings.EqualFold(a.Name, name) {
			return true
		}
	}
	return false
}

// pluginAgentsFiltered returns the plugin agents that do not collide with a
// user-configured entry (or the built-in claude) — user config always wins.
func pluginAgentsFiltered(c Config) []AgentConfig {
	if pluginAgentSet == nil {
		return nil
	}
	set := pluginAgentSet()
	if len(set.Agents) == 0 {
		return nil
	}
	has := func(n string) bool {
		for _, a := range c.Agents {
			if strings.EqualFold(a.Name, n) {
				return true
			}
		}
		return strings.EqualFold(n, "claude")
	}
	out := make([]AgentConfig, 0, len(set.Agents))
	for _, a := range set.Agents {
		if a.Name == "" || has(a.Name) {
			continue
		}
		out = append(out, a)
	}
	return out
}

// UpsertMCPServer normalises sc (auth="none" → "") and writes it into
// cfg.MCPServers: replacing the entry whose Name matches case-insensitively,
// or appending sc as a new entry. Returns true when an existing entry was
// replaced, false when sc was appended. This is the single implementation
// shared by the TUI wizard, the inline "/mcp add" command, and the headless
// "milk config mcp add" CLI subcommand — callers must not duplicate this
// dedup/normalisation logic.
func UpsertMCPServer(cfg *Config, sc MCPServerConfig) bool {
	if strings.EqualFold(sc.Auth, "none") {
		sc.Auth = ""
	}
	for i, existing := range cfg.MCPServers {
		if strings.EqualFold(existing.Name, sc.Name) {
			cfg.MCPServers[i] = sc
			return true
		}
	}
	cfg.MCPServers = append(cfg.MCPServers, sc)
	return false
}

// EffectiveToolAgents returns the merged list of peer-agent tool entries for the
// named caller agent. It starts with the global AgentTools list, applies
// per-agent overrides from the caller's Tools field (replacing global entries by
// name and appending new ones), then filters out:
//   - entries with Agent == callerName (cycle guard)
//   - entries whose Agent name is not found in effectiveAgents()
//   - entries where !IsEnabled()
func (c Config) EffectiveToolAgents(callerName string) []AgentToolEntry {
	// Plugin agents are exposed as tools by default (ADR-0104 Part III): seed
	// their synthesized entries first, then the global list. An explicit
	// global entry with the same agent name wins at seed time (config is
	// authoritative), so a name can never appear twice.
	result := make([]AgentToolEntry, 0, len(c.AgentTools)+4)
	if pluginAgentSet != nil {
		global := make(map[string]bool, len(c.AgentTools))
		for _, te := range c.AgentTools {
			global[strings.ToLower(te.Agent)] = true
		}
		for _, te := range pluginAgentSet().Tools {
			if te.Agent == "" || !te.IsEnabled() || global[strings.ToLower(te.Agent)] {
				continue
			}
			result = append(result, te)
		}
	}
	result = append(result, c.AgentTools...)

	// Find caller's per-agent config and apply overrides.
	for _, ac := range c.Agents {
		if !strings.EqualFold(ac.Name, callerName) {
			continue
		}
		for _, te := range ac.Tools {
			replaced := false
			for i, existing := range result {
				if strings.EqualFold(existing.Agent, te.Agent) {
					result[i] = te
					replaced = true
					break
				}
			}
			if !replaced {
				result = append(result, te)
			}
		}
		break
	}

	// Build a set of known agent names for fast lookup.
	effectiveNames := make(map[string]bool)
	for _, ac := range c.effectiveAgents() {
		effectiveNames[strings.ToLower(ac.Name)] = true
	}

	// Filter: cycle guard, unknown agents, disabled entries.
	filtered := result[:0:0]
	for _, te := range result {
		if strings.EqualFold(te.Agent, callerName) {
			continue // cycle guard
		}
		if !effectiveNames[strings.ToLower(te.Agent)] {
			continue // silently drop unknown agent names
		}
		if !te.IsEnabled() {
			continue
		}
		filtered = append(filtered, te)
	}
	return filtered
}

// effectiveAgents returns Agents with the built-in claude-cli entry appended
// if no entry named "claude" already exists. This ensures there is always a
// claude-cli agent available without requiring it to be in every config file.
func (c Config) effectiveAgents() []AgentConfig {
	out := append([]AgentConfig(nil), c.Agents...)
	// Runtime plugin agents (ADR-0104 Part III) join resolution — after user
	// entries so collision-losing plugins can never shadow config, and before
	// the implicit claude default.
	out = append(out, pluginAgentsFiltered(c)...)
	for _, a := range out {
		if strings.EqualFold(a.Name, "claude") {
			return out
		}
	}
	return append(out, defaultCLIAgent())
}

// AllAgents is the full resolution set: user config, runtime plugin agents,
// and the built-in claude-cli default — exactly what AgentByName and the
// tool-agent dispatcher resolve against.
func (c Config) AllAgents() []AgentConfig { return c.effectiveAgents() }

// ConfiguredAgents is the enumerable set: user config plus plugin agents,
// without the implicit claude default — what /agent list and completions
// offer. A plugin agent that collides with config is absent (config wins).
func (c Config) ConfiguredAgents() []AgentConfig {
	out := append([]AgentConfig(nil), c.Agents...)
	return append(out, pluginAgentsFiltered(c)...)
}

// ActiveAgent returns the resolved AgentConfig to use as the primary agent.
// When agent is set by name, any entry type is accepted — including subprocess
// providers (subprocess, aider-cli) — so they can be used as the primary.
// The fallback scan still skips subprocess entries so an unconfigured setup
// doesn't accidentally select one.
func (c Config) ActiveAgent() AgentConfig {
	agents := c.effectiveAgents()
	if c.Agent != "" {
		for _, a := range agents {
			if strings.EqualFold(a.Name, c.Agent) {
				return a // explicit name: always honour, even subprocess providers
			}
		}
	}
	for _, a := range agents {
		// A plugin agent can never become primary by fallback: it is a
		// plugin-owned runtime entry whose transport was cloned at install
		// (an explicit cfg.Agent name still honours it below).
		if !a.IsExternalProcess() && !IsPluginAgent(a.Name) {
			return a
		}
	}
	return AgentConfig{}
}

// AgentByName looks up an agent by name (case-insensitive), including the
// built-in claude-cli entry. Reports false if no agent with that name exists.
func (c Config) AgentByName(name string) (AgentConfig, bool) {
	for _, a := range c.effectiveAgents() {
		if strings.EqualFold(a.Name, name) {
			return a, true
		}
	}
	return AgentConfig{}, false
}

// EscalationAgentConfig returns the AgentConfig for the escalation backend.
// Defaults to the built-in claude-cli entry when EscalationAgent is empty or "claude".
func (c Config) EscalationAgentConfig() AgentConfig {
	name := strings.TrimSpace(c.EscalationAgent)
	if name == "" {
		name = "claude"
	}
	for _, a := range c.effectiveAgents() {
		if strings.EqualFold(a.Name, name) {
			return a
		}
	}
	// Named agent not found — fall back to claude-cli default.
	return defaultCLIAgent()
}

// EscalationAgentIsImplicit reports whether the escalation target is the
// built-in Claude CLI default that the user never asked for: no
// escalation_agent is set and no "claude" entry is configured, or
// escalation_agent names an agent that does not exist (EscalationAgentConfig
// then substitutes the default). Anything that would silently send a turn to
// it, rather than the user choosing so, must ask first.
func (c Config) EscalationAgentIsImplicit() bool {
	name := strings.TrimSpace(c.EscalationAgent)
	if strings.EqualFold(name, "claude") {
		return false // named by the user, even without a "claude" entry
	}
	if name == "" {
		name = "claude" // the default: only a configured claude entry counts
	}
	for _, a := range c.Agents {
		if strings.EqualFold(a.Name, name) {
			return false
		}
	}
	return true
}

// HasInferenceAgent reports whether the user has configured at least one
// non-claude-cli agent backend. Used by the TUI to decide whether to show
// setup hints.
func (c Config) HasInferenceAgent() bool {
	for _, a := range c.Agents {
		if !a.IsCLI() {
			return true
		}
	}
	return false
}

// CLIDebugLogPath returns the path for the Claude raw NDJSON debug log.
func CLIDebugLogPath() (string, error) {
	d, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, debugLogFilename("claude_debug.ndjson")), nil
}

// LocalDebugLogPath returns the path for the local agent raw SSE debug log.
func LocalDebugLogPath() (string, error) {
	d, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, debugLogFilename("local_debug.log")), nil
}

// SubprocessDebugLogPath returns the path for the subprocess agent raw stdout debug log.
func SubprocessDebugLogPath() (string, error) {
	d, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, debugLogFilename("subprocess_debug.log")), nil
}

var debugLogFilenamePrefix string

func debugLogFilename(name string) string {
	return debugLogFilenamePrefix + name
}

func SetDebugLogFilenamePrefixForTest(prefix string) func() {
	previous := debugLogFilenamePrefix
	debugLogFilenamePrefix = prefix
	return func() { debugLogFilenamePrefix = previous }
}

// rootOverride, when non-empty (SetRoot — the --config-root flag), replaces
// ~/.milk as milk's state root: config.json, sessions, memory, jobs, history,
// otel, mcp_oauth, servers … The project-local .milk/config.json is untouched
// (it merges from the working directory either way).
//
// rootMu guards the override: Dir() is read from every persistence path —
// including goroutines outliving the test that restores the root (a leaked
// ACP follow-up turn vs TestApplyConfigRoot's deferred SetRoot was a real
// DATA RACE reported by CI's -race leg, 2026-11-07). Readers copy under the
// lock and resolve paths outside it.
var (
	rootMu       sync.RWMutex
	rootOverride string
)

// SetRoot redirects milk's state root to root; empty restores the default
// (~/.milk, or $MILK_CONFIG_ROOT). Call before any config/store access.
// Returns the previous override so callers (tests) can restore it.
func SetRoot(root string) (previous string) {
	rootMu.Lock()
	defer rootMu.Unlock()
	previous = rootOverride
	rootOverride = root
	return previous
}

// Dir returns milk's state root: the SetRoot override, else $MILK_CONFIG_ROOT,
// else ~/.milk. Everything milk persists lives under this directory.
func Dir() (string, error) {
	rootMu.RLock()
	override := rootOverride
	rootMu.RUnlock()
	if override != "" {
		return filepath.Abs(override)
	}
	if env := strings.TrimSpace(os.Getenv("MILK_CONFIG_ROOT")); env != "" {
		return filepath.Abs(env)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".milk"), nil
}

// ConfigPathLabel returns the real path of the global (state-root) config.json
// for display — honors the SetRoot override, $MILK_CONFIG_ROOT and
// --config-root via Dir(), so a sandboxed root is never mislabeled as
// ~/.milk/config.json. Falls back to a bare "config.json" when the root
// cannot be resolved.
func ConfigPathLabel() string {
	d, err := Dir()
	if err != nil {
		return "config.json"
	}
	return filepath.Join(d, "config.json")
}

// DirLabel returns Dir() for display with home compression: "~/.milk" by
// default — byte-identical to the banner's long-standing wording — and an
// absolute path for any root outside home (e.g. "$MILK_CONFIG_ROOT=/tmp/x").
// Like ConfigPathLabel it honors SetRoot / --config-root, so a sandboxed
// root is never mislabeled as ~/.milk; unlike it, the label is the directory,
// which is what the setup banner prints. Falls back to a bare ".milk" when
// the root cannot be resolved (the unresolvable-home case — the same
// best-effort spirit as ConfigPathLabel's bare "config.json").
func DirLabel() string {
	d, err := Dir()
	if err != nil {
		return ".milk"
	}
	if home, herr := os.UserHomeDir(); herr == nil {
		if rel, rerr := filepath.Rel(home, d); rerr == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			return "~/" + filepath.ToSlash(rel)
		}
	}
	return d
}

// MCPOAuthDir returns the directory for MCP OAuth token storage (~/.milk/mcp_oauth).
func MCPOAuthDir() (string, error) {
	d, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "mcp_oauth"), nil
}

// ModelsDevCachePath returns the path to the cached models.dev catalog
// (~/.milk/models_dev.json), used by AgentContextWindowTokens's fallback.
func ModelsDevCachePath() (string, error) {
	d, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "models_dev.json"), nil
}

// OtelDir returns the directory for OTel signal files (~/.milk/otel).
func OtelDir() (string, error) {
	d, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "otel"), nil
}

// MilkLogPath returns the path for the milk log file (~/.milk/otel/milk.log).
func MilkLogPath() (string, error) {
	d, err := OtelDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "milk.log"), nil
}

// HistoryPath returns the readline history file path for the given cwd.
func HistoryPath(cwd string) (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	histDir := filepath.Join(dir, "history")
	if err := os.MkdirAll(histDir, 0o700); err != nil {
		return "", err
	}
	hash := fmt.Sprintf("%x", md5.Sum([]byte(cwd))) //nolint:gosec
	return filepath.Join(histDir, hash+".txt"), nil
}

// LoadWithLocal returns the global config, the local config (if any), and the
// merged result. The local config takes priority via DeepMerge. If no local
// config exists, merged == global. All three are returned so callers can
// display source annotations (config show --sources).
func LoadWithLocal() (global, local, merged Config, hasLocal bool, err error) {
	return LoadWithLocalIn("")
}

// LoadWithLocalIn is LoadWithLocal with the local config resolved against dir
// — the currently selected directory (see LocalConfigPathIn for the
// empty-dir rule). Global always comes from the state root; only the local
// overlay follows dir.
func LoadWithLocalIn(dir string) (global, local, merged Config, hasLocal bool, err error) {
	// Load global config (handles MILK_CONFIG env override, defaults, backup).
	merged, err = Load()
	if err != nil {
		return merged, Config{}, merged, false, err
	}
	global = merged

	// Check for local config.
	localPath, pathErr := LocalConfigPathIn(dir)
	if pathErr != nil {
		return global, Config{}, global, false, nil
	}
	localData, readErr := os.ReadFile(localPath)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			return global, Config{}, global, false, nil
		}
		return global, Config{}, global, false, fmt.Errorf("reading local config %s: %w", localPath, readErr)
	}

	local = defaults()
	if parseErr := json.Unmarshal(localData, &local); parseErr != nil {
		return global, Config{}, global, false, fmt.Errorf("parsing local config %s: %w", localPath, parseErr)
	}

	// Patch semantics (RFC 7386 + name-wise agents/mcp_servers): unset
	// overlay keys inherit global, set keys override, null clears. The raw
	// bytes carry present-vs-absent — typed DeepMerge cannot (see
	// ApplyLocalOverlay).
	merged, mergeErr := ApplyLocalOverlay(global, localData)
	if mergeErr != nil {
		return global, Config{}, global, false, fmt.Errorf("parsing local config %s: %w", localPath, mergeErr)
	}
	return global, local, merged, true, nil
}

// LoadMerged is a convenience wrapper that returns only the merged config.
// Equivalent to the old Load() behavior but with local overlay support.
func LoadMerged() (Config, error) {
	_, _, merged, _, err := LoadWithLocal()
	return merged, err
}

// LoadMergedIn is LoadMerged with the local overlay resolved against dir —
// the currently selected directory (bound session's cwd); empty = process
// cwd. This is the load every host entry point uses when a session dir is in
// scope.
func LoadMergedIn(dir string) (Config, error) {
	_, _, merged, _, err := LoadWithLocalIn(dir)
	return merged, err
}

func Load() (Config, error) {
	if p := os.Getenv("MILK_CONFIG"); p != "" {
		return LoadFrom(p)
	}
	dir, err := Dir()
	if err != nil {
		return defaults(), err
	}

	path := filepath.Join(dir, "config.json")
	if _, statErr := os.Stat(path); os.IsNotExist(statErr) {
		cfg := defaults()
		_ = Save(cfg)
		return cfg, nil
	}
	return LoadFrom(path)
}

// configBackupSuffix names the last-known-good copy of a config file,
// refreshed on a successful Save or parse that carries an effective change
// (see saveConfigBackup — bookkeeping-only differences don't count). If the primary
// file is later found corrupted — e.g. by a malformed automated edit —
// LoadFrom falls back to this backup instead of leaving milk unable to
// start.
const configBackupSuffix = ".bak"

// ErrConfigRecovered indicates the primary config file failed to parse but
// its backup (the last config that parsed successfully) was used instead.
// The returned Config is the backup's content and is safe to use — callers
// should surface Error() as a warning rather than treating this as fatal.
type ErrConfigRecovered struct {
	Path     string // path to the primary config file
	ParseErr error  // the original parse error on Path
}

func (e *ErrConfigRecovered) Error() string {
	return fmt.Sprintf("%s was invalid (%v) — recovered from backup; run \"milk config open\" to fix or replace it", e.Path, e.ParseErr)
}

func (e *ErrConfigRecovered) Unwrap() error { return e.ParseErr }

// LoadFrom loads a config from the given explicit path, merging over
// defaults. On a parse error it falls back to path's backup (see
// configBackupSuffix) before giving up, returning *ErrConfigRecovered
// rather than a hard error when the fallback succeeds.
func LoadFrom(path string) (Config, error) {
	cfg := defaults()
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, fmt.Errorf("loading config from %s: %w", path, err)
	}
	if parseErr := json.Unmarshal(data, &cfg); parseErr != nil {
		wrapped := fmt.Errorf("parsing config %s: %w", path, parseErr)
		if bakCfg, bakErr := loadConfigBackup(path); bakErr == nil {
			setPersistGuard(false) // recovered: real content in hand
			return bakCfg, &ErrConfigRecovered{Path: path, ParseErr: wrapped}
		}
		// Unparseable primary and no usable backup: defaults() below may be
		// handed to callers to run the session, but it must never find its
		// way back to disk (issue #404) — the persist guard refuses ordinary
		// saves until a real load or the init wizard's forced save clears it.
		setPersistGuard(true)
		return defaults(), wrapped
	}
	setPersistGuard(false)
	// Loads deliberately do NOT refresh the backup (#404): a refresh would
	// replace the last-known-good copy with whatever the current file holds
	// — including a wiped-but-valid one — at the very next start. Only the
	// writer snapshots the previous content (rotateConfigBackup).
	return cfg, nil
}

// loadConfigBackup reads and parses path's backup copy.
func loadConfigBackup(path string) (Config, error) {
	cfg := defaults()
	data, err := os.ReadFile(path + configBackupSuffix)
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// saveConfigBackup was removed in #404: the backup is no longer refreshed
// from loads (that let a wiped-but-valid file replace the last-known-good
// copy at the next start) nor written with the new bytes (a backup of what
// you just wrote restores nothing). See rotateConfigBackup in safety.go —
// the writer snapshots the previous content, and configsEquivalent decides
// whether a change is effective enough to churn the backup (#405).

// configBackupVolatileKeys are top-level config keys that carry bookkeeping,
// not user configuration: a change to them alone is not an effective change.
// Mirrors the TUI reload path, which ignores the same bookkeeping when
// deciding whether anything user-visible changed.
var configBackupVolatileKeys = []string{"update_last_check"}

// configsEquivalent reports whether two config documents are the same
// configuration, ignoring formatting, key order and configBackupVolatileKeys.
// Either side failing to parse as a JSON object is "not equivalent", so a
// corrupt backup is always replaced by a good file.
func configsEquivalent(a, b []byte) bool {
	var ma, mb map[string]any
	if json.Unmarshal(a, &ma) != nil || json.Unmarshal(b, &mb) != nil || ma == nil || mb == nil {
		return false
	}
	for _, k := range configBackupVolatileKeys {
		delete(ma, k)
		delete(mb, k)
	}
	return reflect.DeepEqual(ma, mb)
}

// ValidationWarning describes a configuration problem found at startup.
type ValidationWarning struct {
	Agent   string // agent name (empty = global)
	Message string
}

func (w ValidationWarning) String() string {
	if w.Agent == "" {
		return w.Message
	}
	return fmt.Sprintf("agent %q: %s", w.Agent, w.Message)
}

// knownProviders is the set of built-in provider strings (lowercased).
var knownProviders = map[string]bool{
	"":           true, // "" == local
	"local":      true,
	"bedrock":    true,
	"claude-cli": true,
	"aider-cli":  true,
	"subprocess": true,
}

// requiresURL returns true for providers that need an HTTP url.
func requiresURL(p string) bool {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "claude-cli", "aider-cli", "subprocess":
		return false
	default:
		return true
	}
}

// requiresAuth returns true for providers that need api_key or token_cmd.
func requiresAuth(p string) bool {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "", "local", "bedrock", "claude-cli", "aider-cli", "subprocess":
		return false
	default: // bearer or any custom bearer-style name
		return true
	}
}

// Validate checks the loaded configuration for common misconfigurations and
// returns a slice of human-readable warnings. It never hard-fails; the caller
// decides how to surface them (stderr at startup, TUI transcript, etc.).
func Validate(cfg Config) []ValidationWarning {
	var ws []ValidationWarning
	warn := func(agent, msg string) {
		ws = append(ws, ValidationWarning{Agent: agent, Message: msg})
	}

	effective := cfg.effectiveAgents()

	for _, a := range effective {
		p := strings.ToLower(strings.TrimSpace(a.Provider))

		// Unknown provider string (skip the built-in claude placeholder).
		if a.Name != "claude" || a.Provider != "" {
			if !knownProviders[p] {
				// custom bearer-style names are acceptable — only warn for obvious typos.
				// We can't distinguish "mybearer" from a typo without more context,
				// so we skip this check for non-empty unknown strings.
				_ = p
			}
		}

		// Both prompt and prompt_file set: prompt_file wins; warn so the user knows.
		if a.Prompt != "" && a.PromptFile != "" {
			warn(a.Name, "both prompt and prompt_file are set — prompt_file takes precedence")
		}

		// project_map_context values are rejected at unmarshal; warn on
		// anything that slipped through programmatically.
		switch a.ProjectMapContext {
		case "", ProjectMapOff, ProjectMapMinimal, ProjectMapFull:
		default:
			warn(a.Name, fmt.Sprintf("project_map_context %q is not a valid mode (valid: minimal, off, full — true/false accepted) — treating as minimal", a.ProjectMapContext))
		}

		// tool_description_tier is a plain string field; warn on typos so a
		// mistyped diet silently falling back to the default is visible.
		switch strings.ToLower(strings.TrimSpace(a.ToolDescriptionTier)) {
		case "", "full", "compact", "lean":
		default:
			warn(a.Name, fmt.Sprintf("tool_description_tier %q is not a valid tier (valid: full, compact, lean) — treating as lean", a.ToolDescriptionTier))
		}

		// cache_affinity is a plain string field; warn on typos so a
		// mistyped mode silently staying off is visible.
		switch strings.ToLower(strings.TrimSpace(a.CacheAffinity)) {
		case "", "off", "session":
		default:
			warn(a.Name, fmt.Sprintf("cache_affinity %q is not a valid mode (valid: off, session) — treating as off", a.CacheAffinity))
		}

		// tool_search is a plain string field; warn on typos so a mistyped
		// mode silently staying off is visible.
		switch strings.ToLower(strings.TrimSpace(a.ToolSearch)) {
		case "", "off", "auto":
		default:
			warn(a.Name, fmt.Sprintf("tool_search %q is not a valid mode (valid: off, auto) — treating as off", a.ToolSearch))
		}

		// tool_search_stub_cap is a plain int; a negative value is a
		// meaningful "no stubs" setting but almost always a typo, so warn.
		if a.ToolSearchStubCap < 0 {
			warn(a.Name, fmt.Sprintf("tool_search_stub_cap %d is negative — treating as 0 (no stubs, discoverable via tool_search only)", a.ToolSearchStubCap))
		}

		// system_prompt_tier is a plain string field; warn on typos so a mistyped
		// tier silently falling back to "standard" is visible.
		switch strings.ToLower(strings.TrimSpace(a.SystemPromptTier)) {
		case "", "minimal", "standard", "lean", "full":
		default:
			warn(a.Name, fmt.Sprintf("system_prompt_tier %q is not a valid tier (valid: minimal, standard, lean, full) — treating as standard", a.SystemPromptTier))
		}

		switch strings.ToLower(strings.TrimSpace(a.ContextProfile)) {
		case "", "auto", "small", "standard":
		default:
			warn(a.Name, fmt.Sprintf("context_profile %q is not valid (valid: auto, small, standard) — treating as auto", a.ContextProfile))
		}

		// prompt_layout is a plain string field; warn on typos so a mistyped
		// layout silently falling back to "stable" is visible.
		switch strings.ToLower(strings.TrimSpace(a.PromptLayout)) {
		case "", "stable", "classic":
		default:
			warn(a.Name, fmt.Sprintf("prompt_layout %q is not a valid layout (valid: stable, classic) — treating as stable", a.PromptLayout))
		}

		// cache_warming is a plain string field; warn on typos so a mistyped
		// mode silently staying off is visible.
		switch strings.ToLower(strings.TrimSpace(a.CacheWarming)) {
		case "", "off", "auto":
		default:
			warn(a.Name, fmt.Sprintf("cache_warming %q is not a valid mode (valid: off, auto) — treating as off", a.CacheWarming))
		}
		// On Bedrock the provider caches only up to explicit cachePoint
		// blocks (prompt_caching), so warming without it is a silent no-op.
		if strings.EqualFold(strings.TrimSpace(a.CacheWarming), "auto") &&
			strings.EqualFold(strings.TrimSpace(a.Provider), "bedrock") && !a.PromptCaching {
			warn(a.Name, "cache_warming \"auto\" has no effect on provider \"bedrock\" without prompt_caching: true — Bedrock caches nothing to keep warm")
		}

		// HTTP providers must have a url.
		if requiresURL(a.Provider) && a.URL == "" {
			warn(a.Name, fmt.Sprintf("url is required for provider %q — run /config init or edit config", providerDisplay(a.Provider)))
		}

		// Auth-requiring providers must have api_key, api_key_env or token_cmd.
		if requiresAuth(a.Provider) && a.APIKey == "" && a.APIKeyEnv == "" && a.TokenCmd == "" {
			warn(a.Name, fmt.Sprintf("provider %q requires api_key, api_key_env or token_cmd — run /config init or edit config", providerDisplay(a.Provider)))
		}
	}

	// Validate MCP server entries.
	mcpNames := make(map[string]bool, len(cfg.MCPServers))
	for _, ms := range cfg.MCPServers {
		if ms.Name == "" {
			warn("", "mcp_servers entry missing name")
			continue
		}
		if mcpNames[ms.Name] {
			warn("", fmt.Sprintf("mcp_servers: duplicate name %q", ms.Name))
		}
		mcpNames[ms.Name] = true
		isStdio := strings.ToLower(ms.Transport) == "stdio"
		if ms.URL == "" && !isStdio {
			warn("", fmt.Sprintf("mcp_servers %q: url is required", ms.Name))
		}
		if isStdio && ms.Command == "" {
			warn("", fmt.Sprintf("mcp_servers %q: command is required for stdio transport", ms.Name))
		}
		switch strings.ToLower(ms.Auth) {
		case "", "none", "bearer", "token_cmd", "oauth":
		default:
			warn("", fmt.Sprintf("mcp_servers %q: unknown auth %q (valid: none, bearer, token_cmd, oauth)", ms.Name, ms.Auth))
		}
		switch strings.ToLower(ms.Transport) {
		case "", "http", "stdio":
		default:
			warn("", fmt.Sprintf("mcp_servers %q: unknown transport %q (valid: http, stdio)", ms.Name, ms.Transport))
		}
	}

	// Validate per-agent MCP server references.
	for _, a := range effective {
		for _, ref := range a.MCPServers {
			if !mcpNames[ref] {
				warn(a.Name, fmt.Sprintf("mcp_servers reference %q not found in top-level mcp_servers list", ref))
			}
		}
	}

	// Validate agent selector resolves.
	if cfg.Agent != "" {
		found := false
		for _, a := range effective {
			if strings.EqualFold(a.Name, cfg.Agent) {
				found = true
				break
			}
		}
		if !found {
			warn("", fmt.Sprintf("agent %q not found in agents list — run /config init or edit config", cfg.Agent))
		}
	}

	// Validate escalation_agent selector resolves (when explicitly set).
	if cfg.EscalationAgent != "" && !strings.EqualFold(cfg.EscalationAgent, "claude") {
		found := false
		for _, a := range effective {
			if strings.EqualFold(a.Name, cfg.EscalationAgent) {
				found = true
				break
			}
		}
		if !found {
			warn("", fmt.Sprintf("escalation_agent %q not found in agents list — run /config init or edit config", cfg.EscalationAgent))
		}
	}

	// Validate the role-parity alternates resolve (when explicitly set).
	for _, alt := range []struct {
		key, name string
	}{
		{"primary_alternative", cfg.PrimaryAlternative},
		{"escalation_alternative", cfg.EscalationAlternative},
	} {
		if alt.name == "" {
			continue
		}
		found := false
		for _, a := range effective {
			if strings.EqualFold(a.Name, alt.name) {
				found = true
				break
			}
		}
		if !found {
			warn("", fmt.Sprintf("%s %q not found in agents list — run /config init or edit config", alt.key, alt.name))
		}
	}

	// Validate the timed-answer permission policy (ADR-0052).
	if cfg.Permissions != nil {
		p := cfg.Permissions
		if d := strings.TrimSpace(p.BackgroundDefault); d != "" && d != "allow" && d != "deny" {
			warn("", fmt.Sprintf("permissions.background_default %q invalid — use \"allow\" or \"deny\" (defaulting to deny)", d))
		}
		if d := strings.TrimSpace(p.SafetyDefault); d != "" && d != "allow" && d != "deny" {
			warn("", fmt.Sprintf("permissions.safety_default %q invalid — use \"allow\" or \"deny\" (defaulting to deny)", d))
		}
		if p.BackgroundTimeoutSecs < 0 {
			warn("", "permissions.background_timeout_secs is negative — using the default (360)")
		}
		if p.SafetyTimeoutSecs < 0 {
			warn("", "permissions.safety_timeout_secs is negative — using the default (360)")
		}
		if p.SafetyDefault == "allow" {
			warn("", "permissions.safety_default is \"allow\" — the doom-loop gate will let unattended loops continue without confirmation")
		}
	}

	return ws
}

func providerDisplay(p string) string {
	if p == "" {
		return "local"
	}
	return p
}

// ResolvedAPIKey is the Bearer key for this agent: the literal api_key, else
// the value of the environment variable api_key_env names ("" when neither
// yields one).
func (a AgentConfig) ResolvedAPIKey() string {
	if a.APIKey != "" {
		return a.APIKey
	}
	if a.APIKeyEnv != "" {
		return strings.TrimSpace(os.Getenv(a.APIKeyEnv))
	}
	return ""
}

// InitConfig builds a minimal valid Config from one primary agent entry and an
// optional escalation agent entry. It sets sensible defaults (rules, otel)
// and selects the primary agent by name. The result is ready to Save().
func InitConfig(primary AgentConfig, escalation *AgentConfig) Config {
	cfg := defaults()
	cfg.Agents = []AgentConfig{primary}
	cfg.Agent = primary.Name
	if escalation != nil {
		cfg.Agents = append(cfg.Agents, *escalation)
		cfg.EscalationAgent = escalation.Name
	}
	return cfg
}

// ACPResumeEnabled reports whether session/new adopts the most-recent stored
// session for its cwd over ACP (resume-by-default). On unless explicitly
// disabled — the TUI's --continue default, mirrored 1:1 (docs/reference/spec.md's "ACP
// session parity" note).
func (c Config) ACPResumeEnabled() bool {
	return c.ACPResume == nil || *c.ACPResume
}

// ShouldCheckUpdate returns true when the update check is enabled and at least
// 24 hours have passed since the last check.
func (c Config) ShouldCheckUpdate() bool {
	if c.UpdateCheck != nil && !*c.UpdateCheck {
		return false
	}
	if c.UpdateLastCheck == "" {
		return true
	}
	last, err := time.Parse(time.RFC3339, c.UpdateLastCheck)
	if err != nil {
		return true
	}
	return time.Since(last) >= 24*time.Hour
}

// UpdateCheckIncludePrerelease returns true when the update channel includes
// pre-release versions (default: true, since all current releases are pre-releases).
func (c Config) UpdateCheckIncludePrerelease() bool {
	return c.UpdateChannel != "stable"
}

// LoopDetection returns the loop.Config derived from the LoopDetection config
// section. When LoopDetection is nil, returns a default config with detection
// enabled.
func (c Config) LoopDetectionCfg() loop.Config {
	cfg := loop.Config{Enabled: true}
	if ld := c.LoopDetection; ld != nil {
		if ld.Enabled != nil {
			cfg.Enabled = *ld.Enabled
		}
		if ld.MaxConsecutiveSimilarResponses > 0 {
			cfg.MaxConsecutiveSimilarResponses = ld.MaxConsecutiveSimilarResponses
		}
		if ld.ResponseSimilarityThreshold != nil {
			cfg.ResponseSimilarityThreshold = *ld.ResponseSimilarityThreshold
		}
		if ld.TokenVelocityWindowSeconds > 0 {
			cfg.TokenVelocitySeconds = ld.TokenVelocityWindowSeconds
		}
		if ld.TokenVelocityThreshold != nil {
			cfg.TokenVelocityThreshold = *ld.TokenVelocityThreshold
		}
		if ld.MaxSilentBurnTokens != nil {
			cfg.MaxSilentBurnTokens = *ld.MaxSilentBurnTokens
		}
		if ld.MaxConsecutiveTurnsWithoutUser > 0 {
			cfg.MaxConsecutiveTurnsWithoutUser = ld.MaxConsecutiveTurnsWithoutUser
		}
		if ld.ToolEchoThreshold > 0 {
			cfg.ToolEchoThreshold = ld.ToolEchoThreshold
		}
		if ld.ChunkRepetitionThreshold > 0 {
			cfg.ChunkRepetitionThreshold = ld.ChunkRepetitionThreshold
		}
		if ld.ChunkWindowSize > 0 {
			cfg.ChunkWindowSize = ld.ChunkWindowSize
		}
		if ld.ReasoningChunkFloodThreshold > 0 {
			cfg.ReasoningChunkFloodThreshold = ld.ReasoningChunkFloodThreshold
		}
		if ld.ReasoningChunkRepetitionThreshold > 0 {
			cfg.ReasoningChunkRepetitionThreshold = ld.ReasoningChunkRepetitionThreshold
		}
		if ld.ChunkRepetitionMinScatteredLength > 0 {
			cfg.ChunkRepetitionMinScatteredLength = ld.ChunkRepetitionMinScatteredLength
		}
		if ld.ReasoningMaxConsecutiveSimilarResponses > 0 {
			cfg.ReasoningMaxConsecutiveSimilarResponses = ld.ReasoningMaxConsecutiveSimilarResponses
		}
		if ld.AutoInterrupt != nil {
			cfg.AutoInterrupt = *ld.AutoInterrupt
		}
	}
	return cfg
}

// SaveScope writes the config to the specified scope (process-cwd local
// default). See SaveScopeIn.
func SaveScope(cfg Config, scope string) error { return SaveScopeIn(cfg, scope, "") }

// SaveScopeIn writes the config to the specified scope, resolving the local
// scope against dir (the currently selected directory — see
// LocalConfigPathIn).
// scope = "global" writes to the state root's config.json (default).
// scope = "local"  writes to .milk/config.json under dir.
// Any other value falls back to global.
func SaveScopeIn(cfg Config, scope, dir string) error { return saveScopeIn(cfg, scope, dir, false) }

// SaveScopeInForced is SaveScopeIn for explicit recovery paths (init);
// see SaveForced.
func SaveScopeInForced(cfg Config, scope, dir string) error {
	return saveScopeIn(cfg, scope, dir, true)
}

func saveScopeIn(cfg Config, scope, dir string, force bool) error {
	if scope == "local" {
		if force {
			return SaveLocalInForced(cfg, dir)
		}
		return SaveLocalIn(cfg, dir)
	}
	if force {
		return SaveForced(cfg)
	}
	return Save(cfg)
}

func Save(cfg Config) error { return saveGlobal(cfg, false) }

// SaveForced bypasses the persist guard — for explicit recovery paths only
// (the init wizard rebuilding config after a failed load, #404). A
// successful write clears the guard: real config is back on disk.
func SaveForced(cfg Config) error { return saveGlobal(cfg, true) }

func saveGlobal(cfg Config, force bool) error {
	dir, err := Dir()
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "config.json")
	if err := persistAllowed(cfg, force); err != nil {
		emitSaveEvent(SaveEvent{Kind: "refused", Path: path, Err: err})
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := writeConfigFilePreserving(path, data, "saved", true); err != nil {
		return err
	}
	if force {
		setPersistGuard(false)
	}
	return nil
}

// StablePromptLayout reports whether this agent uses the cache-friendly
// "stable" prompt layout (the default): dynamic per-turn context rides the new
// user message instead of the system prompt and the leading history. Only
// "classic" opts out; unknown values fall back to stable (Validate warns).
func (a AgentConfig) StablePromptLayout() bool {
	return strings.ToLower(strings.TrimSpace(a.PromptLayout)) != "classic"
}
