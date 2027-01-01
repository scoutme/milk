package main

// Platform noun tables — per-GOOS data (editors, file openers, config paths)
// kept separate from the logic that consumes it. Every table is keyed by GOOS
// and carries a "" default entry used for any GOOS not listed; goosEntry is
// the single lookup. The nouns live here and the conditions in the callers
// reduce to one lookup each (the design the editor list used to inline as an
// if/else on runtime.GOOS).

import (
	"path/filepath"
	"runtime"
)

// goosEntry returns table[goos], falling back to the "" default entry.
func goosEntry[T any](table map[string]T, goos string) T {
	if v, ok := table[goos]; ok {
		return v
	}
	return table[""]
}

// defaultEditorsByGOOS is the built-in editor candidate list per GOOS:
// $EDITOR/$VISUAL first everywhere, then a platform fallback editor. A
// configured config_editors list replaces the whole candidate list.
var defaultEditorsByGOOS = map[string][]string{
	"":        {"$EDITOR", "$VISUAL", "nano", "vim", "vi"},
	"windows": {"$EDITOR", "$VISUAL", "notepad"},
}

// defaultEditorsFor resolves the built-in candidate list for goos.
func defaultEditorsFor(goos string) []string {
	return goosEntry(defaultEditorsByGOOS, goos)
}

// fileOpener is one candidate for opening a path in the desktop environment:
// bin plus the arguments that precede the path. fileOpenerCandidates appends
// the path last — every platform's opener takes it as the final argument.
type fileOpener struct {
	bin  string
	args []string
}

// fileOpenersByGOOS is the platform file-opener list in try-order (Windows
// tries rundll32 first and falls back to cmd start).
var fileOpenersByGOOS = map[string][]fileOpener{
	"":        {{bin: "xdg-open"}},
	"darwin":  {{bin: "open"}},
	"windows": {{bin: "rundll32", args: []string{"url.dll,FileProtocolHandler"}}, {bin: "cmd", args: []string{"/c", "start", ""}}},
}

// fileOpenerCandidates builds the ready-to-exec opener candidates for goos
// with path appended as the final argument.
func fileOpenerCandidates(goos, path string) []fileOpener {
	table := goosEntry(fileOpenersByGOOS, goos)
	out := make([]fileOpener, 0, len(table))
	for _, o := range table {
		args := append(append([]string(nil), o.args...), path)
		out = append(out, fileOpener{bin: o.bin, args: args})
	}
	return out
}

// claudeDesktopRelByGOOS is Claude Desktop's config path below home per GOOS,
// as path segments so filepath.Join produces native separators.
var claudeDesktopRelByGOOS = map[string][]string{
	"":        {".config", "Claude", "claude_desktop_config.json"},
	"darwin":  {"Library", "Application Support", "Claude", "claude_desktop_config.json"},
	"windows": {"AppData", "Roaming", "Claude", "claude_desktop_config.json"},
}

// claudeDesktopConfigPath is Claude Desktop's config file for this OS. It is
// always derived from home (not %APPDATA%) so a sandboxed home sandboxes the
// scan with it.
func claudeDesktopConfigPath(home string) string {
	rel := goosEntry(claudeDesktopRelByGOOS, runtime.GOOS)
	return filepath.Join(append([]string{home}, rel...)...)
}
