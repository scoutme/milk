package main

import (
	"fmt"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"charm.land/bubbles/v2/progress"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	rw "github.com/mattn/go-runewidth"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/obs"
	"github.com/scoutme/milk/internal/session"
	"github.com/scoutme/milk/internal/workflow"
)

func (m *model) headerBar() string {
	frame := 8 // static peak (bright gold) when idle
	if m.busy {
		frame = m.spinnerFrame
	}
	logo := headerLogo(frame)
	taglinePlain := taglineText()
	tagline := dim(taglinePlain)

	// A model can render before a session is bound (tests, early startup):
	// the bars degrade to empty session info instead of crashing — the mouse
	// hit-testing measures these rows, so they must be safe to call anytime.
	sessID := ""
	var totalPrompt, totalCompletion, totalCacheRead, totalCacheCreation int64
	if m.st != nil && m.st.sess != nil {
		sessID = m.st.sess.ID
		for _, u := range m.st.sess.TokensSnapshot() {
			totalPrompt += u.Prompt
			totalCompletion += u.Completion
			totalCacheRead += u.CacheRead
			totalCacheCreation += u.CacheCreation
		}
	}
	if len(sessID) > 8 {
		sessID = sessID[:8]
	}
	sessLabel := fmt.Sprintf("sess:%s (total:↑%s↓%s)", sessID, formatTokenCount(totalPrompt), formatTokenCount(totalCompletion))
	if cacheActivity := totalCacheRead + totalCacheCreation; cacheActivity > 0 {
		// Denominator is total input tokens (fresh prompt + cacheRead +
		// cacheCreation), not just cacheRead+cacheCreation — otherwise a provider
		// that never reports cacheCreation (e.g. OpenAI-style automatic caching)
		// would always show 100% whenever cacheRead > 0, regardless of how much
		// genuinely-fresh input there was.
		hitPct := int(100 * float64(totalCacheRead) / float64(totalPrompt+cacheActivity))
		sessLabel += fmt.Sprintf(" cache:%d%%", hitPct)
	}
	const repoURL = "github.com/scoutme/milk"
	// The running version rides the header's identity group: bold against
	// the dim context so it reads at a glance, yellow for metadata-less
	// source builds ("dev" is a warning, not a release). It survives the
	// narrow-width degradation below — a version only visible on wide
	// terminals is a version bug reports can't quote.
	vStyled := bold(version)
	if version == "dev" {
		vStyled = boldYellow(version)
	}
	// The command palette key rides beside /help in every variant: a
	// shortcut nobody can discover is a shortcut that doesn't exist. It
	// mirrors /help's styling per skin (dim in the classic skin, accent
	// in supermilk) so the two hints read as one pair, and it survives
	// the narrow-width degradation below with the version.
	paletteHint := "ctrl+o palette"
	rightFull := dim(repoURL+" ") + vStyled + dim("  "+sessLabel+"  "+paletteHint+"  /help")
	rightFulPlain := repoURL + " " + version + "  " + sessLabel + "  " + paletteHint + "  /help"
	rightShort := vStyled + dim("  "+sessLabel+"  "+paletteHint+"  /help")
	rightShortPlain := version + "  " + sessLabel + "  " + paletteHint + "  /help"
	if th.skin {
		// The supermilk skin paints its own right group — and it must
		// cover the narrow variant too: the classic short fallback would
		// otherwise silently dim the hints (pre-/help behavior) on any
		// terminal too tight for the full variant. Modern's group never
		// carried the repo URL, so both variants share one string.
		modernRight := vStyled + dim("  "+sessLabel+"  ") + colorize(paletteHint, tkAccent.sgrFg()) + dim("  ") + colorize("/help", tkAccent.sgrFg())
		rightFull = modernRight
		rightShort = modernRight
		rightFulPlain = version + "  " + sessLabel + "  " + paletteHint + "  /help"
		rightShortPlain = rightFulPlain
	}

	logoPlain := ansi.Strip(logo)
	available := m.width - 2
	rightPart, rightPlain := rightFull, rightFulPlain
	if available < len(logoPlain)+2+len(taglinePlain)+2+len(rightFulPlain) {
		rightPart, rightPlain = rightShort, rightShortPlain
	}
	left := " " + logo + "  " + tagline
	leftPlain := " " + logoPlain + "  " + taglinePlain
	gap := max(available-len(leftPlain)-len(rightPlain), 1)
	bar := left + strings.Repeat(" ", gap) + rightPart + " "
	if isTTY {
		bar = tintChrome(bar, chromeHeaderFg.sgrFg(), chromeHeaderBg.sgrBg())
		return styleHeaderBar.Width(m.width).Render(bar)
	}
	return bar
}

// statusBar renders the one-line status bar.
func (m *model) statusBar() string {
	tokenStr := m.statusTokens()
	// When a permission prompt is active, avoid dim() — its ANSI reset (\033[0m)
	// kills the yellow background that styleStatusBarPerm sets.
	isPerm := m.pendingPerm != nil
	sessRole := ""
	if m.st != nil && m.st.sess != nil {
		sessRole = sessionRole(m.st.sess.State)
	}
	rolePart := "role:" + sessRole
	agentPart := "agent:" + m.statusAgent()
	if !isPerm {
		rolePart = dim(rolePart)
		agentPart = dim("agent:") + m.statusAgent()
	}
	if th.skin {
		roleName := strings.ToLower(sessRole)
		rolePart = "● " + roleName
		agentPart = "· " + m.statusAgent()
		if !isPerm {
			rolePart = colorize("●", tkAccent.sgrFg()) + dim(" "+roleName)
			agentPart = dim("· ") + m.statusAgent()
		}
	}
	left := fmt.Sprintf(" %s  %s%s", rolePart, agentPart, tokenStr)
	right := ""
	if m.updateInstalling {
		pct := ""
		if m.updateTotal > 0 {
			pct = fmt.Sprintf(" %d%%", 100*m.updateProgress/m.updateTotal)
		}
		right += yellow("⬆ updating" + pct + " ")
	} else if m.pendingUpdate != nil {
		right += yellow("⬆ " + m.pendingUpdate.Tag + " available — /update install ")
	}
	if isPerm {
		right += m.statusCwd() + " "
	} else {
		if th.skin && m.width >= 110 {
			right += dim("Alt+↑/↓ history  ·  Ctrl+C exit  ·  ")
		}
		right += dim(m.statusCwd() + " ")
	}
	if m.credRefreshing {
		left += dim(" [refreshing " + m.credLabel + " credentials…]")
	} else if m.credStatus != "" {
		if m.credOK {
			left += dim(" [" + m.credLabel + " creds: " + m.credStatus + "]")
		} else {
			left += yellow(" [" + m.credLabel + " creds failed: " + m.credStatus + "]")
		}
	}
	if n := len(m.pendingAttachments); n > 0 {
		left += dim(fmt.Sprintf(" [%d attached]", n))
	}
	// Session permission mode (issue #302): a session left on allow-all must
	// not be forgotten — it answers every tool ask silently.
	if m.st != nil {
		if mode := m.st.permOverridesNow().sessionMode; mode.decided() {
			left += yellow(" [perms: " + mode.label() + "]")
		}
	}
	if m.agents.backgroundMgr != nil {
		if n := m.agents.backgroundMgr.ActiveCount(); n > 0 {
			left += dim(" [» " + pluralize(n, "background agent") + " running]")
		}
	}
	if m.st != nil {
		m.st.steerMu.Lock()
		n := len(m.st.queuedPrompts)
		m.st.steerMu.Unlock()
		if n > 0 {
			left += dim(fmt.Sprintf(" [» %d queued]", n))
		}
	}
	if m.workflowRunning {
		left += dim(" [» " + workflowStatusLabel(m.workflowState) + "]")
	}
	// Timed-answer countdown for a pending ask (ADR-0052): a background
	// ask's deadline, or a foreground prompt's remote-timeout fuse.
	if m.pendingPerm != nil && !m.pendingPerm.autoAt.IsZero() {
		rem := time.Until(m.pendingPerm.autoAt).Round(time.Second)
		if rem < 0 {
			rem = 0
		}
		if m.pendingPerm.freeText {
			left += yellow(fmt.Sprintf(" [question pending — %s]", autoNoteQuestion(rem)))
		} else {
			act := "deny"
			if m.pendingPerm.autoDefault == "y" {
				act = "allow"
			}
			left += yellow(fmt.Sprintf(" [permission pending — auto-%s in %s]", act, rem))
		}
	}
	if m.quitPending {
		if m.workflowRunning {
			left += yellow(" [workflow running — ctrl+c again to exit and cancel it · /workflow cancel stops only it]")
		} else {
			left += yellow(" [press ctrl+c again to exit]")
		}
	} else if m.loopInterrupt {
		label := m.loopInterruptLabel
		if label == "" {
			label = "loop"
		}
		left += yellow(" [⚠ " + label + " — auto-interrupted]")
	} else if m.loopWarning != "" {
		left += yellow(" [" + m.loopWarning + "]")
	} else if m.busyHint != "" {
		left += yellow(" [" + m.busyHint + "]")
	} else if m.copyFeedback != "" {
		left += green(" [" + m.copyFeedback + "]")
	} else if m.taSelAnchor >= 0 && m.taSelEnd >= 0 && m.taSelAnchor != m.taSelEnd {
		n := len([]rune(m.taSelText()))
		left += yellow(fmt.Sprintf(" [%d chars selected — ctrl+c copy · ctrl+x cut · del delete · type to replace]", n))
	} else if m.attachActive() && m.attachSelAnchorLine >= 0 && m.attachSelDragging {
		// Attach view on screen: report ITS selection, not the hidden
		// transcript's (issue #207 — the status bar used to announce
		// transcript line numbers for text the user couldn't see).
		var selStatus string
		if m.attachSelText != "" {
			selStatus = yellow(fmt.Sprintf(" [%d chars — ctrl+c / right-click to copy]", len([]rune(m.attachSelText))))
		} else {
			selStatus = yellow(fmt.Sprintf(" [selecting attached view: line %d col %d — release to end]", m.attachSelAnchorLine+1, m.attachSelAnchorCol+1))
		}
		left += selStatus
	} else if m.attachActive() && m.attachSelAnchorLine >= 0 {
		hint := " [attached selection — ctrl+click to extend · ctrl+c / right-click to copy · esc to clear]"
		if m.attachSelText != "" {
			hint = fmt.Sprintf(" [%d chars selected (attached) — ctrl+click to extend · ctrl+c / right-click to copy · esc to clear]", len([]rune(m.attachSelText)))
		}
		left += yellow(hint)
	} else if !m.attachActive() && m.selAnchorLine >= 0 && m.selDragging {
		var selStatus string
		if m.selText != "" {
			selStatus = yellow(fmt.Sprintf(" [%d chars — ctrl+c / right-click to copy]", len([]rune(m.selText))))
		} else {
			selStatus = yellow(fmt.Sprintf(" [selecting: line %d col %d — release to end]", m.selAnchorLine+1, m.selAnchorCol+1))
		}
		left += selStatus
	} else if !m.attachActive() && m.transcriptSelActive() {
		hint := " [transcript selection — shift/ctrl+arrows or ctrl+click to extend · ctrl+c / right-click to copy · esc to clear]"
		if m.selText != "" {
			hint = fmt.Sprintf(" [%d chars selected — shift/ctrl+arrows or ctrl+click to extend · ctrl+c / right-click to copy · esc to clear]", len([]rune(m.selText)))
		}
		left += yellow(hint)
	} else if m.panelSelAnchorLine >= 0 && m.panelSelDragging {
		var selStatus string
		if m.panelSelText != "" {
			selStatus = yellow(fmt.Sprintf(" [%d chars — ctrl+c / right-click to copy]", len([]rune(m.panelSelText))))
		} else {
			selStatus = yellow(" [selecting panel text — release to end]")
		}
		left += selStatus
	} else if m.panelSelAnchorLine >= 0 {
		hint := " [panel selection — ctrl+click to extend · ctrl+c / right-click to copy · esc to clear]"
		if m.panelSelText != "" {
			hint = fmt.Sprintf(" [%d chars selected (panel) — ctrl+click to extend · ctrl+c / right-click to copy · esc to clear]", len([]rune(m.panelSelText)))
		}
		left += yellow(hint)
	}
	// Truncate right (cwd) if it alone exceeds terminal width
	{
		maxRight := m.width - 2 // leave at least 1 char for left + gap
		if maxRight < 1 {
			maxRight = 1
		}
		plainRight := ansi.Strip(right)
		if rw.StringWidth(plainRight) > maxRight {
			runes := []rune(plainRight)
			w := 0
			start := len(runes)
			for i := len(runes) - 1; i >= 0; i-- {
				cw := rw.RuneWidth(runes[i])
				if w+cw > maxRight-1 { // -1 for the "…" prefix
					break
				}
				w += cw
				start = i
			}
			right = dim("…" + string(runes[start:]) + " ")
		}
	}
	rightWidth := rw.StringWidth(ansi.Strip(right))
	leftWidth := rw.StringWidth(ansi.Strip(left))
	maxLeftWidth := m.width - rightWidth - 1
	if maxLeftWidth < 1 {
		maxLeftWidth = 1
	}
	if leftWidth > maxLeftWidth {
		// truncate left to maxLeftWidth visual chars, preserving dim styling
		plain := ansi.Strip(left)
		runes := []rune(plain)
		w := 0
		cut := 0
		for i, r := range runes {
			cw := rw.RuneWidth(r)
			if w+cw > maxLeftWidth {
				break
			}
			w += cw
			cut = i + 1
		}
		left = dim(string(runes[:cut]))
		leftWidth = w
	}
	gap := max(m.width-leftWidth-rightWidth, 1)
	bar := left + strings.Repeat(" ", gap) + right
	if isTTY {
		if m.pendingPerm != nil {
			return styleStatusBarPerm.Width(m.width).MaxWidth(m.width).Render(bar)
		}
		bar = tintChrome(bar, chromeStatusBg.sgrBg())
		return styleStatusBar.Width(m.width).MaxWidth(m.width).Render(bar)
	}
	return bar
}

// workflowStatusLabel is the status-bar text for a running workflow: its name
// and, once known, the role currently working.
func workflowStatusLabel(st *workflow.State) string {
	if st == nil || st.WorkflowName == "" {
		return "workflow running"
	}
	label := "workflow " + st.WorkflowName + " running"
	if st.Role != "" && st.Role != "starting" && st.Role != "done" {
		label += " · " + st.Role
	}
	return label
}

func (m *model) statusAgent() string {
	if m.ptyPane != nil {
		frame := yellow(bold(spinnerFrames[m.spinnerFrame%len(spinnerFrames)]))
		cmd := m.ptyPane.shellCmd
		if len(cmd) > 40 {
			cmd = cmd[:37] + "…"
		}
		hint := dim("keys forwarded · Ctrl+C = ^C · Ctrl+C ×2 = force-kill · Ctrl+D = EOF")
		if n := m.ptyPane.scrolledLines(); n > 0 {
			hint += dim(fmt.Sprintf("  · scrolled ↑%d (wheel down to follow)", n))
		}
		return frame + " " + dim("[sh: "+cmd+"]") + "  " + hint
	}
	if m.searching {
		label := "reverse-i-search"
		if m.searchForward {
			label = "forward-i-search"
		}
		return dim("(" + label + ")`" + m.searchQuery.String() + "'")
	}
	agent := dim(agentLabel(m.st))
	if m.pendingPerm != nil {
		lbl := m.pendingPerm.label
		if lbl == "" {
			lbl = "[allow?]"
		}
		// Don't use dim() here — its ANSI reset kills the yellow background
		// that styleStatusBarPerm sets.
		return "? " + agentLabel(m.st) + " " + lbl
	}
	if m.attached != nil {
		// The attach view's own "── attached: … ──" header line (attach.go)
		// scrolls out of sight with the rest of the buffer — this status-bar
		// copy is the one that stays visible regardless of scroll position.
		// Below pendingPerm (above): a permission prompt is still the more
		// urgent thing to surface if both are somehow true at once.
		label := m.attached.label
		if len(label) > 40 {
			label = label[:37] + "…"
		}
		return dim("[attached: "+label+"]") + "  " + yellow("[Esc to detach]")
	}
	if m.busy {
		frame := yellow(bold(spinnerFrames[m.spinnerFrame%len(spinnerFrames)]))
		pulsed := pulse(agentLabel(m.st), m.spinnerFrame)
		if m.activeToolUse != "" {
			return frame + " " + pulsed + dim(" ["+m.activeToolUse+"]")
		}
		return frame + " " + pulsed
	}
	return agent
}

// ctxIdentity is the (agent name, model, window) triple a ctx numerator was
// measured under. ctx:x/y may only ever divide a numerator by the window it
// was actually measured against (issue #429) — both sides must come from the
// same triple, so this struct is the provenance stamp they compare. The
// window field is the *resolved* one (explicit context_window_tokens, else
// the models.dev lookup), so an edit of either source counts as an identity
// change and forces the pair to re-measure before it may display again.
type ctxIdentity struct {
	agent  string
	model  string
	window int
}

// ctxIdentityFor resolves the identity requests for role run under in cfg —
// the agent config's name and model plus the context window the request will
// be trimmed to. dispatchAgent stamps this per role at every turn dispatch
// (stampTurnCtxIdentity); the ctx gate in statusTokens compares the stamp
// against a fresh resolution: equality proves the displayed numerator was
// measured against the displayed window.
func ctxIdentityFor(cfg config.Config, role string) ctxIdentity {
	var ac config.AgentConfig
	if role == "escalation" {
		ac = cfg.EscalationAgentConfig()
	} else {
		ac = cfg.ActiveAgent()
	}
	return ctxIdentity{agent: ac.Name, model: ac.Model, window: cfg.AgentContextWindowTokens(ac)}
}

// stampTurnCtxIdentity pins, per role, the ctxIdentity the dispatched turn's
// requests will be measured under (issue #429). When a role's identity
// changed since the last dispatch — /agent switch, --agent, an agent or
// window config edit — its role-keyed last-request slot is dropped: without
// this, a first turn that fails before reporting usage would leave the
// previous agent's recorded request to be shown against the new agent's
// window, which is exactly the mispairing this prevents. The idle ctx
// fallback is gated on the same stamp in statusTokens.
func (m *model) stampTurnCtxIdentity() {
	if m.st == nil {
		return
	}
	if m.turnCtxIdentity == nil {
		m.turnCtxIdentity = map[string]ctxIdentity{}
	}
	for _, role := range []string{"primary", "escalation"} {
		id := ctxIdentityFor(m.st.cfg, role)
		if m.turnCtxIdentity[role] != id {
			obs.ClearRequestInput(role)
		}
		m.turnCtxIdentity[role] = id
	}
}

// statusTokens returns the token counter fragment for the status bar.
// While busy: shows live streamed char count as a proxy for in-progress output.
// While idle: "in:X out:Y  last in:X out:Y" — session totals + last turn real tokens.
func (m *model) statusTokens() string {
	role := m.activeTokenRole()

	if !m.busy {
		m.lastTokenRole = role
	}

	var prompt, completion int64
	switch role {
	case "escalation":
		prompt, completion = m.escalationPrompt, m.escalationComp
	default:
		prompt, completion = m.primaryPrompt, m.primaryCompletion
	}

	lastPrompt := m.lastTurnPrompt[role]
	lastCompletion := m.lastTurnCompletion[role]

	var parts []string
	parts = append(parts, fmt.Sprintf("↑%s↓%s", formatTokenCount(prompt), formatTokenCount(completion)))
	if m.busy {
		estimatedOut := int64(math.Round(float64(m.currentTurnChars) * 0.25))
		estimatedIn := int64(math.Round(float64(m.currentTurnInputChars) * 0.25))
		parts = append(parts, fmt.Sprintf("↑~%s↓~%s", formatTokenCount(estimatedIn), formatTokenCount(estimatedOut)))
		// Live decode-rate estimate: the output estimate above divided by the
		// time since the first streamed output token. Nothing sensible to show
		// during prefill — turnFirstOutputAt is still zero then.
		if !m.turnFirstOutputAt.IsZero() {
			if elapsed := time.Since(m.turnFirstOutputAt).Seconds(); elapsed > 0.5 {
				parts = append(parts, fmt.Sprintf("%.0f tok/s", float64(estimatedOut)/elapsed))
			}
		}
	} else if lastPrompt+lastCompletion > 0 {
		frag := fmt.Sprintf("(last:↑%s↓%s)", formatTokenCount(lastPrompt), formatTokenCount(lastCompletion))
		// Real measured throughput of the last turn (provider-reported or
		// stream-timed — see local.StreamTiming / claude's duration_api_ms),
		// shown only when at least one request actually reported timing.
		if lt := m.lastTurnTiming[role]; lt.decodeSec > 0 && lastCompletion > 0 {
			frag += fmt.Sprintf(" · %.0f tok/s", float64(lastCompletion)/lt.decodeSec)
			if lt.reqs > 0 {
				frag += fmt.Sprintf(" · ttft %.1fs", lt.ttftSec/float64(lt.reqs))
			}
		}
		parts = append(parts, frag)
	}
	if role == "escalation" {
		// Same fresh-prompt-inclusive denominator as headerBar's cache:NN% — see
		// the comment there for why cacheRead+cacheCreation alone is wrong.
		if cacheActivity := m.escalationCacheRead + m.escalationCacheCreation; cacheActivity > 0 {
			hitPct := int(100 * float64(m.escalationCacheRead) / float64(prompt+cacheActivity))
			if m.escalationCacheCreation > 0 {
				parts = append(parts, fmt.Sprintf("cache:%s/%s(%d%%)",
					formatTokenCount(m.escalationCacheRead),
					formatTokenCount(m.escalationCacheCreation),
					hitPct))
			} else {
				parts = append(parts, fmt.Sprintf("cache:%s(%d%%)",
					formatTokenCount(m.escalationCacheRead),
					hitPct))
			}
		}
	}
	// ctx:x/y should reflect the actual conversation size (what the model
	// sees in a single request), not the cumulative session total which grows
	// without bound across turns. When idle, use the input size of the most
	// recent single request (a tool-loop turn re-sends the whole conversation
	// on every request, so summing the turn's requests multiplies the size by
	// the request count). Providers that don't report per request fall back to
	// the turn's token delta. When busy, statusContextPressure already
	// switches to the live char-based estimate.
	//
	// Both sources are keyed by role alone, so they survive an /agent switch
	// while the window resolves for the newly active agent immediately —
	// exactly the mispairing issue #429 reports (the previous agent's last
	// request divided by the new agent's window). The pair is therefore only
	// read when the identity stamped at dispatch (turnCtxIdentity) still
	// matches the active one; until the active agent serves a request of its
	// own the fragment is suppressed rather than shown cross-agent. The busy
	// path is a live estimate of the in-flight turn and needs no gate.
	var perTurnInput int64
	if m.st != nil {
		ident := ctxIdentityFor(m.st.cfg, role)
		if m.turnCtxIdentity[role] == ident {
			perTurnInput = obs.SessionLastRequestInput(role)
			if perTurnInput <= 0 {
				perTurnInput = lastPrompt + m.lastTurnCacheRead[role] + m.lastTurnCacheCreate[role]
			}
		}
	}
	if ctxFragment := m.statusContextPressure(role, perTurnInput); ctxFragment != "" {
		// Appended last and deliberately NOT run through the outer dim() below:
		// dim/yellow/red all end with the same ANSI reset, so a colored fragment
		// nested inside dim's string would have its own reset kill the dim state
		// for anything after it — safe only because nothing follows this in the
		// join. Kept as its own trailing, separately-composed segment instead of
		// relying on that ordering staying true forever.
		return "  " + dim(strings.Join(parts, "  ")) + "  " + ctxFragment
	}
	return "  " + dim(strings.Join(parts, "  "))
}

// contextPressureHighPct/CriticalPct are the thresholds at which the
// ctx:x/y status-bar fragment shifts from dim (normal) to yellow (high) to
// red (critical) — mirroring the loop-detection warning's use of yellow for
// "pay attention" state, extended with a red tier since context exhaustion
// (unlike a loop) has a hard failure mode once the trim budget can no longer
// fit the system prompt and tools. Thresholds are evaluated against the exact
// percentage even though the displayed label always shows raw counts, not a
// rounded percentage.
const (
	contextPressureHighPct     = 75
	contextPressureCriticalPct = 90
)

// statusContextPressure returns a "ctx:x/y" fragment (or bare "ctx:x" when no
// context window is configured) showing how much of the active agent's
// context window the current conversation is using — live-estimated while busy
// (mirrors the ↑~/↓~ estimate above it), the last turn's real input tokens
// while idle. The numerator includes cached tokens (cacheRead +
// cacheCreation) since they occupy context window space.
//
// Always shows the "x/y" pair rather than switching between a percentage and
// an absolute count depending on whether the percentage would round to a
// meaningful number — a single format that stays informative at any window
// size (a 1M-token window makes a rounded percentage meaningless below ~10k
// tokens, but "77/1.0M" is still legible) is simpler than two formats that
// look identical to the ↑/↓ token counts already on the line in the case
// they were meant to complement. Returns "" only when there's no usable
// numerator yet.
func (m *model) statusContextPressure(role string, promptTokens int64) string {
	if m.st == nil {
		return ""
	}
	// Same resolver the dispatch stamp uses (ctxIdentityFor), so the window
	// here can never drift from the one the numerator's identity was pinned
	// against (issue #429).
	window := ctxIdentityFor(m.st.cfg, role).window

	numerator := promptTokens
	if m.busy {
		numerator = int64(math.Round(float64(m.currentTurnInputChars) * 0.25))
	}
	if numerator <= 0 {
		return ""
	}

	if window <= 0 {
		// No context window configured — nothing to divide by. Still show
		// the absolute size so the indicator is useful for self-regulation.
		return dim(fmt.Sprintf("ctx:%s", formatTokenCount(numerator)))
	}

	pct := int(100 * float64(numerator) / float64(window))
	label := fmt.Sprintf("ctx:%s/%s", formatTokenCount(numerator), formatTokenCount(int64(window)))
	switch {
	case pct >= contextPressureCriticalPct:
		label = red(label)
	case pct >= contextPressureHighPct:
		label = yellow(label)
	default:
		label = dim(label)
	}
	// The meter is a glance aid; the numbers stay the source of truth, so it
	// only shows when the bar is wide enough not to crowd them out.
	if m.width >= contextMeterMinWidth {
		return contextMeter(pct) + " " + label
	}
	return label
}

// contextMeterMinWidth is the terminal width from which the ctx fragment
// gets a fill meter in front of its numbers.
const contextMeterMinWidth = 130

const contextMeterCells = 8

// contextMeterBar is the shared meter: fill color follows the same
// thresholds as the ctx label (dim, yellow at 75%, red at 90%).
var contextMeterBar = progress.New(
	progress.WithWidth(contextMeterCells),
	progress.WithoutPercentage(),
	progress.WithFillCharacters('▰', '▱'),
	progress.WithColorFunc(func(total, _ float64) color.Color {
		switch {
		case total*100 >= contextPressureCriticalPct:
			return lipgloss.Color("1")
		case total*100 >= contextPressureHighPct:
			return lipgloss.Color("3")
		default:
			return lipgloss.Color("8")
		}
	}),
)

// contextMeter renders pct (clamped to 0-100) as a short fill meter.
func contextMeter(pct int) string {
	return contextMeterBar.ViewAs(float64(min(max(pct, 0), 100)) / 100)
}

// activeTokenRole returns "escalation" or "primary" reflecting which agent will
// handle (or is handling) the current turn. Mirrors agentLabel priority order.
func (m *model) activeTokenRole() string {
	st := m.st
	if st == nil {
		return "primary"
	}
	if st.activeFallbackTarget == "escalation" {
		return "escalation"
	}
	if st.activeFallbackTarget == "primary" {
		return "primary"
	}
	if st.stickyEscalate || st.forceEscalate || st.autoStickyEscalate {
		return "escalation"
	}
	if st.stickyPrimary || st.forcePrimary {
		return "primary"
	}
	if st.sess != nil && (st.sess.State == session.StateEscalation || st.sess.State == session.StateEscalationWaiting) {
		return "escalation"
	}
	return "primary"
}

// formatTokenCount formats a token count compactly: <1000 → exact, ≥1000 → "1.2k".
func formatTokenCount(n int64) string {
	switch {
	case n < 1000:
		return fmt.Sprintf("%d", n)
	case n < 1000000:
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	default:
		return fmt.Sprintf("%.1fM", float64(n)/1000000)
	}
}

// sessionRole maps session state to the human-readable role shown in the status bar.
func sessionRole(s session.State) string {
	switch s {
	case session.StateLocal:
		return "PRIMARY"
	case session.StateEscalation:
		return "ESCALATION"
	case session.StateEscalationWaiting:
		return "ESCALATION_WAITING"
	default:
		return "ROUTING"
	}
}

func agentLabel(st *interactiveState) string {
	if st == nil {
		return "local"
	}
	localName := st.cfg.ActiveAgent().Name
	if localName == "" {
		localName = "local"
	}
	escalationName := st.cfg.EscalationAgentConfig().Name
	if escalationName == "" {
		escalationName = "escalation"
	}
	switch {
	case st.activeFallbackTarget == "escalation":
		return escalationName + " (fallback)"
	case st.activeFallbackTarget == "primary":
		return localName + " (fallback)"
	case st.stickyEscalate:
		return escalationName + " (pinned)"
	case st.autoStickyEscalate:
		return escalationName + " (sticky)"
	case st.forceEscalate:
		return escalationName + " (forced)"
	case st.stickyPrimary:
		return localName + " (pinned)"
	case st.forcePrimary:
		return localName + " (forced)"
	case st.sess != nil && (st.sess.State == session.StateEscalation || st.sess.State == session.StateEscalationWaiting):
		return escalationName
	default:
		return localName
	}
}

func (m *model) statusCwd() string {
	if m.st == nil {
		return ""
	}
	cwd := m.st.cwd
	if home, err := os.UserHomeDir(); err == nil {
		if rel, err := filepath.Rel(home, cwd); err == nil && !strings.HasPrefix(rel, "..") {
			return "~/" + filepath.ToSlash(rel)
		}
	}
	return cwd
}
