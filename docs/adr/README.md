# Architecture Decision Records

* [1. Go + Cobra CLI](0001-go-cobra-cli.md)
* [2. Single llama.cpp Instance for Routing and Coding](0002-single-llama-instance.md)
* [3. Claude via CLI Subprocess, not Direct API](0003-claude-cli-subprocess.md)
* [4. Context Handoff via --append-system-prompt](0004-context-handoff-append-system-prompt.md)
* [5. Session Storage as JSON Files Indexed by cwd](0005-session-json-files.md)
* [6. CLAUDE_WAITING State for Turn-Level Routing](0006-claude-waiting-state.md)
* [7. Local Model Self-Escalation via Function Call](0007-self-escalation-via-function-call.md)
* [8. Branching Strategy and Conventional Commits](0008-branching-strategy.md)
* [9. Router Signal Extractor and Weighted Scorer](0009-router-signal-scorer.md)
* [10. Interactive REPL Mode](0010-interactive-repl-mode.md) *(superseded by 14)*
* [11. Claude Pipe-Only Mode with Stdin Disconnect](0011-claude-pipe-only-mode.md)
* [12. Claude Tool and Directory Permission Handling](0012-claude-permission-handling.md)
* [13. Structured Permission Prompts via --permission-prompt-tool stdio](0013-structured-permission-prompts.md)
* [14. Full TUI with bubbletea viewport+textarea](0014-full-tui-bubbletea.md) *(partially superseded by 19)*
* [15. TUI-native permission prompts via blocking goroutine + channel](0015-tui-permission-prompts.md)
* [16. Memory System: Percept Store with NREM Consolidation](0016-memory-system-percept-store.md)
* [17. OpenTelemetry-native Observability with File Exporters](0017-opentelemetry-observability.md)
* [18. Streaming Tool-Format Detector for Multi-Model Compatibility](0018-streaming-tool-format-detector.md)
* [19. TUI Input History Persistence and Turn Cancellation](0019-tui-input-history-and-turn-cancellation.md)
* [20. Memory System Refinements: Reachable Promotion and User-Stated Facts](0020-memory-system-refinements.md)
* [21. Memory TUI Panel and Interactive Management Commands](0021-memory-tui-panel-and-management.md)
* [22. Claude Percept Skill: Nonce Tags, Consumer Hints, and Bidirectional Memory](0022-claude-percept-skill-nonce-tags.md)
* [23. AWS Credential Injection for Bedrock-backed Claude Subprocess](0023-aws-credential-injection.md)
* [24. TUI Selection, Copy/Paste, and Welcome Screen](0024-tui-selection-copy-paste-welcome-screen.md)
* [25. Memory Decay Constant Re-tuning](0025-memory-decay-constant-retuning.md)
* [26. Tool-Usage UI: Inline ⚙ Hint Line](0026-tool-usage-ui-hint.md)
* [27. Remote Inference Authentication Transports](0027-remote-inference-auth.md)
* [28. Multi-Provider Local-Agent Configuration](0028-multi-provider-local-agent-config.md) *(superseded by 30)*
* [29. Summary Bricks for Escalation Context](0029-summary-bricks-escalation-context.md)
* [30. Agent Flavours: Unified Config and Escalation Refactor](0030-agent-flavours-unified-config.md)
* [31. Local Agent Percept Writing, Dynamic Consumer Hints, and CurrentNeed Early-Exit Fallback](0031-local-percept-writing-and-dynamic-consumer-hints.md)
* [32. Returning Fresh-Start on Stale Context](0032-returning-fresh-start-on-stale-context.md)
* [33. Unified TurnRunner Interface for Agent Dispatch](0033-unified-turn-runner-interface.md)
* [34. Agent as Tool](0034-agent-as-tool.md)
* [35. Stream-closed Pre-flight Denial Detection and Retry](0035-stream-closed-pre-flight-denial-handling.md)
* [36. MCP stdio Subprocess Transport](0036-mcp-stdio-subprocess-transport.md)
* [37. Experimental Permission Management](0037-experimental-permission-management.md)
* [38. Move user-turn AddTurn to after Execute](0038-dispatch-addturn-after-execute.md)
* [39. Native Workflow Engine](0039-native-workflow-engine.md)
* [40. Log Rotation and Simplification](0040-log-rotation-and-simplification.md)
* [41. Time-Based CurrentNeed Expiry](0041-stale-currentneed-expiry.md)
* [42. Preserve `reasoning_content` Across Multi-Turn Tool Calls](0042-preserve-reasoning-content.md)
* [43. Background Sub-Agents for the Local Agent's Tool Loop](0043-background-subagents.md)
* [44. Side-Panel Auto-Open, Shortcut Hints, and Alternating Background](0044-panel-auto-open-and-styling.md)
* [45. Local Project-Level Config Overrides (.milk/)](0045-local-config-overrides.md)
* [46. Interactive Attach to the Claude CLI Escalation Session](0046-interactive-attach-claude-cli.md)
* [47. Live-Attach View for Background Jobs and Workflows](0047-live-background-transcript-view.md)
* [48. Notification Toasts: Displaced, Timestamped, Dismissable Events](0048-notification-toasts.md)
* [49. Machine-Readable Wire Contract: ACP v2 Embedding + Batch JSONL](0049-machine-readable-wire-contract.md)
* [50. Batch `stream-json` JSONL Contract (§6 Catalog + §8.3 Conventions)](0050-batch-stream-json-contract.md)
* [51. ACP Conversation Views Can Rebind Store Sessions](0051-acp-conversation-view-rebinding.md)
* [52. Three-Source Permission Asks with a Timed Answer for Background Work](0052-background-permission-timed-answer.md)
* [53. Memory Weight Model v2: Reinforcement, Wired Edges, Recency](0053-memory-weight-model.md)
* [54. Docs Information Architecture: Published/Internal Split](0054-docs-information-architecture.md)
* [55. The Implicit Claude Default Is Never Reached Without Approval](0055-explicit-claude-fallback.md)
* [56. Stale Global Percepts Are Archived by Session Time](0056-archive-stale-global-percepts.md)
* [57. @-File Completion Reads a Cached Candidate Index](0057-at-file-candidate-index.md)
* [58. Layered context reduction ladder](0058-layered-context-reduction-ladder.md)
* [59. Panel Manual Override Resets When Content Finalizes](0059-panel-override-reset-on-finalization.md)
* [60. Milk Injects the Current Date into Every Agent Context](0060-inject-current-date.md)
* [61. Idle Tip Line Below the TUI Input](0061-idle-tip-line.md)
* [62. Tool batches execute under a barrier model](0062-tool-batch-barrier-dispatch.md)
* [63. Background shells: lifecycle, permissions, cleanup](0063-background-shells.md)
* [64. Background shells in the TUI and ACP: one merged background surface](0064-background-shell-surface.md)
* [65. Confirmation-aware routing: "proceed/go ahead" routes on the confirmed content](0065-confirmation-aware-routing.md)
* [66. Project tree and git graph panels](0066-project-tree-and-git-graph-panels.md)
* [67. Thinking as a first-class view: out-of-band think blocks with fold containers](0067-thinking-first-class-view.md)
* [68. Background jobs get a soft deadline before the hard timeout](0068-background-job-soft-deadline.md)
* [69. Full-row diff backgrounds: the surface painter reused for +/- rows](0069-full-row-diff-backgrounds.md)
* [70. Quiet tool styling: italic + code, no bold, in the Telegram view](0070-quiet-tool-styling.md)
* [71. Shared workflow board + the `team` workflow](0071-shared-workflow-board.md)
* [72. Self-contained wrapped rows: one SGR tracker instead of per-feature patches](0072-self-contained-wrapped-rows.md)
* [73. Team live-run fixes: dataflow fan-out scheduling, board-driven item gating, retry reopen](0073-team-live-run-fixes.md)
* [74. Multimodal input over ACP: prompt content blocks ride the TUI's attachment path](0074-acp-multimodal-input.md)
* [75. Tool & status marker glyph: ⚙ → » (font-safe single cell)](0075-tool-status-marker-glyph.md)
* [76. Bubble Tea v2 UI modernization: v2 stack, background detection, overlays, key registry](0076-bubbletea-v2-ui-modernization.md)
* [77. TUI skins: the neutral original look and the opt-in supermilk theme](0077-tui-skins.md) *(code-defined skins — superseded in part by 107: the look survives as the `look` enum, theme definition moved to JSON data)*
* [78. Persisted panel state: `remember_panel_state` and the content-driven memory panel](0078-persisted-panel-state.md)
* [79. Tabbed panel docking: one shared slot when the theme draws tabs](0079-tabbed-panel-slot.md)
* [80. Thinking-block click mapping: one measured layout, one deterministic render](0080-thinking-click-mapping.md)
* [81. project_map: heuristic multi-language outlines, ranked pruning, persistent index](0081-project-map-tool.md)
* [82. Tasks panel in-place expansion (memory-panel parity)](0082-tasks-panel-in-place-expansion.md)
* [83. Busy-input disposition: Enter queues, Ctrl+Enter forks](0083-busy-input-disposition.md)
* [84. Session changeset in the files panel: dispatch trace + `git status`, rendered glyphs](0084-session-changeset-files-panel.md)
* [85. Eval experiment files, fresh sandboxed runs, and metric budgets](0085-eval-experiment-sandbox-budgets.md)
* [86. Eval version matrix: compare milk versions side by side](0086-eval-version-matrix.md)
* [87. Panel auto-open master switch](0087-panel-auto-open-master-switch.md)
* [88. TUI render-loop performance: viewport fork + render caches](0088-tui-render-loop-performance.md)
* [89. Side-panel width budget: recency-ranked panels over a 40-col floor](0089-side-panel-width-budget.md)
* [90. Memory consolidation v3: running-time decay and evidence-gated promotion](0090-memory-consolidation-v3.md) *(weighing/reinforcement superseded by 91)*
* [91. Memory consolidation v4: derived weights, echo-proof corroboration, supersession and durability](0091-memory-consolidation-v4.md)
* [92. Memory consolidation v5: confidence × activation, producer-aware forgetting, engram stability, contradiction resolution](0092-memory-consolidation-v5.md) *(proposed — not implemented; v4 still governs)*
* [93. Escalation context parity: summary as index, transcript as ground truth](0093-escalation-context-parity.md) *(amends 29 for the local hand-off path)*
* [94. Goal-aware history trim: the superseded ask is not pinned](0094-goal-aware-history-trim.md) *(amends 32's 2026-10-29 update)*
* [95. Panel content events: per-event notifications, edge-based layout](0095-panel-content-events.md) *(amends 59's finalization rule for state panels)*
* [96. Width-budget overflow tabs: hidden panels surface on the rightmost panel](0096-width-budget-overflow-tabs.md) *(completes 89's discovery gap)*
* [98. One Panel Layout for Every Theme: the hybrid budget everywhere](0098-one-panel-layout-every-theme.md) *(supersedes 79's docking; extends 96 to every theme + `max_shown_panels`)*
* [99. Showcase Runs: one manifest, two runners — calibrated recording first](0099-showcase-runs.md) *(converges #387 at the definition; `demo/showcase.yaml` → tmux calibration → vhs)*
* [100. Background Shell Completion Delivery: spawn registers the interest](0100-background-shell-completion-delivery.md) *(every finished shell delivers a completion notice and wakes a follow-up — jobs' pattern for shells; the earlier `await` opt-in was removed by its amendment, the failure net is subsumed)*
* [101. Config write safety: atomic, backed-up, guarded, attributable](0101-config-write-safety.md) *(#404 incident — persist guard, backup = previous content, bookkeeping patch, consent by construction)*
* [102. Tool-call fold containers: full input and output per call](0102-tool-call-fold-containers.md) *(the tool-side sibling of ADR-0067 — out-gated view callbacks, shared fold surface, disjoint header patterns, workflow hint translation)*
* [103. Keyboard focus for side panels](0103-keyboard-panel-focus.md) *(issue #412 — focus as one model field, shift+pgup/pgdn rotation incl. main, paging follows focus, click-to-focus, self-healing accessor, theme-declared tint + #367-style input dim)*
* [104. Agent Plugins support](0104-agent-plugins-v1.md) *(the whole plugin theme — conformant Agent Plugins 1.0.0 loading: plugin.json/mcp.json validation with §4.1 containment, Agent Skills via the progressive-disclosure `skill` tool, runtime MCP seam (`SetPluginMCPServers`, never persisted), `dev.milkai.milk` extension namespace; plus client-owned distribution: Claude-format `marketplace.json` interchange, no-clone HTTPS fetching with extraction filter + `ref`/`sha` pins, shim generation for non-portable packages, `add`/`marketplace add`/`install`/`update`/`remove` UX, trust-by-user posture)*
* [105. PTY pane force-kill escape: double Ctrl+C](0105-pty-pane-force-kill.md) *(bang mode — the pane forwards every key, so a child swallowing `^C` trapped the user with no way back to milk; a second Ctrl+C within 2s SIGKILLs the process group, eager teardown + identity-guarded waiter message)*
* [106. Additive `config init` + harness import](0106-additive-init-and-harness-import.md) *(`/config init` now merges into the existing config — MCP servers, routing rules, permissions survive a re-run; `/config init rebuild` keeps the destructive rebuild and reports what it reset. Plus read-only import of other harnesses' MCP servers and provider keys: Claude Code/Desktop `mcpServers` and settings `env` maps, origin-tagged, picked explicitly — `/mcp import` outside the wizard)*
* [107. Themes as data — JSON theme files over `internal/theme`](0107-themes-as-data.md) *(supersedes 77's code-defined skins: a theme is a JSON overlay on a common palette basis with `extends` and derivations, a `chrome` block for the surfaces one palette slot cannot serve, drop-in discovery builtin → user → project; declared colours must be *rendered* — `text` inks the prose, `base` grounds the view and the terminal; carousel + builder preview through one activation path)*
* [108. Mid-turn steering — queued input reaches the running turn](0108-mid-turn-steering.md) *(amends 83: plain prompt text drains from the busy queue into the RUNNING turn at its next model-request boundary — after a tool round, or as a same-turn continuation when the streaming response ends — with FIFO steerable-prefix order, flush-parity echo, budget-guarded popping and promotion as the universal fallback; TUI + Telegram, ACP parity shipped in #446)*
* [109. Telegram delivery policy — harden first, then pace](0109-telegram-delivery-policy.md) *(#439/#449: escMD backslash + codeText spans so escaping is lossless, typed send outcomes with plain-text fallback and flood summaries (no silent drops), verification retries over #388's one-shot, token-bucket pacing at the published Bot API limits (1/s per chat, 20/min groups, 25/s global) and one shared penalty gate for send/edit/typing, poll backoff + gap honesty)*
* [110. Multi-root panels — one root list, two views](0110-multi-root-panels.md) *(#501: /root + `+ add root…` row manage up to 4 workspace roots (session cwd + 3) rendered side by side in the files/git panels; `r<idx>:`-qualified row ids and expansion keys only in multi-root mode so single-root output stays byte-identical; folder-bound persistence behind remember_panel_state with rel/abs encoding; parallel per-root fetch on the 3s tick; changeset/auto-open stay cwd-scoped)*
* [111. Cross-session memory lookup and user-stated producer](0111-cross-session-memory-lookup-and-user-producer.md) *(`get_memory` spans global + this session + same-project sibling sessions, labelled `other session`; an explicit remember request in the turn's prompt forces `record_memory` `producer: user` so the fact graduates to global; found by the long-session benchmark where 2 of 3 runs lost a backlog the agent had recorded as session-scoped inference)*
* [112. Append-only history projection — replay turns as they went over the wire](0112-append-only-history-projection.md) *(the agent's own turns are replayed byte-identical to what the live loop sent — `Turn.Sent` user message with its `<milk-context>` block, `reasoning_content` on trail steps and the final reply, capture caps above the live limits — and trail retention compacts by hysteresis (expand until 160 KB, collapse oldest to 64 KB, newest 2 always kept) instead of sliding every turn, so each turn's first request extends the previous turn's last one and extend-only prompt caches keep hitting)*
* [113. Small context profile — fit the prompt, the tools and the trails to the window](0113-small-context-profile.md) *(`context_profile` auto-selects `small` for windows of 64K tokens or less: `lean` prompt keeping the memory guidance, `tool_search` always engaged with no stubs and only the core, memory and rule-named tools on the wire; `tool_search_min_savings` and trail-replay hysteresis scale with the window; `escalate` and `start_workflow` are removed where nothing could serve them)*
* [114. Detached teammate — spawn a second milk instance from a workflow step](0114-detached-teammate.md) *(a `detached:` workflow stage execs a second milk instance into its own process group, sync within the run: delegation contract in, stream-json result + `teammate cost: N tokens` out of the `teammates/` inbox; no tool schema, no daemon, no peer messaging — orphan cleanup out of scope)*
* [115. Final replies are replayed without their reasoning](0115-final-reply-reasoning-not-replayed.md) *(amends 112: an own final reply goes back as content only — its reasoning restated tool outputs that compacted or tool-less turns no longer carry, teaching the model to claim actions with no tool call (5/5 fabricated vs 8/8 tool calls on a recorded turn); cache-neutral because the reply was output, never part of a request; tool steps keep their reasoning)*
* [116. Find bar — ctrl+f searches the transcript, panels and attached views](0116-find-bar.md) *(one bar, three scopes resolved at open (focused panel > attached view > transcript): matches underline with the current one reverse-video, panel scope filters rows through a display→raw keep map; per-rune case folding so offsets survive (strings.ToLower's İ special case shifts them); retires the ctrl+u/ctrl+f paging aliases — the embedded shell keeps both as readline keys)*
* [117. State bundles — `milk state export|import` moves memory and sessions between machines](0117-state-bundles.md) *(gzip tar mirroring the state-root layout under a versioned manifest.json with SHA-256 per member; import merges never clobbers — sessions by UUID, percepts by ID (force takes only strictly newer), archive appended deduplicated, index.json regenerated from cwd fields; config excluded by default in both directions, `--remap-cwd` fixes cross-machine paths; tier 1 of #599, live sync deferred and will reuse this format)*
