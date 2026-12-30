package main

// Transcript dumps (/dump) and `milk tuitester` share one human-editable
// file format: metadata header lines, then the display-form input (what
// wrappedTranscript colorizes — replayable through the real pipeline), then
// the bytes the TUI actually painted (the as-printed reference). A file
// without the dump header is treated as a plain transcript: the whole file
// is the input, so a hand-written or hand-trimmed transcript loads too.
//
//	tuitester parses, humans edit, the renderer reruns — transcript bugs
//	investigable after the fact instead of only while they happen.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/scoutme/milk/internal/config"
)

const (
	dumpFileHeader   = "# milk-transcript-dump v1"
	dumpInputMark    = "<<<milk-input>>>"
	dumpRenderedMark = "<<<milk-rendered>>>"
)

// transcriptDumpBytes serializes a dump: header, "# key: value" metadata
// lines, input section, rendered section. Each section's content ends with
// a newline so the marker that follows always starts its own line (parse
// finds markers only at line starts, so transcript content can never be
// mistaken for one mid-line).
func transcriptDumpBytes(meta [][2]string, input, rendered string) []byte {
	var b strings.Builder
	b.WriteString(dumpFileHeader + "\n")
	for _, kv := range meta {
		fmt.Fprintf(&b, "# %s: %s\n", kv[0], kv[1])
	}
	b.WriteString(dumpInputMark + "\n")
	b.WriteString(ensureTrailingNewline(input))
	b.WriteString(dumpRenderedMark + "\n")
	b.WriteString(ensureTrailingNewline(rendered))
	return []byte(b.String())
}

func ensureTrailingNewline(s string) string {
	if s == "" || strings.HasSuffix(s, "\n") {
		return s
	}
	return s + "\n"
}

// findDumpMarkerLine locates a line consisting exactly of mark, starting the
// scan at from. It returns the marker's line start and the offset of the
// content that follows the marker's newline (or EOF). A marker matched
// mid-line (content that merely contains the text) does not count.
func findDumpMarkerLine(s, mark string, from int) (lineStart, contentStart int, ok bool) {
	search := from
	for { // every exit returns inside: Index miss, or a line-start match
		i := strings.Index(s[search:], mark)
		if i < 0 {
			return 0, 0, false
		}
		ls := search + i
		atLineStart := ls == 0 || s[ls-1] == '\n'
		end := ls + len(mark)
		atLineEnd := end == len(s) || s[end] == '\n'
		if atLineStart && atLineEnd {
			if end < len(s) && s[end] == '\n' {
				end++
			}
			return ls, end, true
		}
		search = ls + 1
	}
}

// parseTranscriptDump reads a dump (or a plain transcript file). Files that
// start with the dump header must carry the input marker; anything else is
// taken verbatim as the input with no metadata — the hand-edited-file case.
func parseTranscriptDump(data []byte) (meta map[string]string, input, rendered string, err error) {
	s := string(data)
	if !strings.HasPrefix(s, dumpFileHeader) {
		return nil, s, "", nil
	}
	ls, inStart, ok := findDumpMarkerLine(s, dumpInputMark, 0)
	if !ok {
		return nil, "", "", errors.New("dump header without an input marker line")
	}
	meta = map[string]string{}
	for _, line := range strings.Split(s[:ls], "\n") {
		if !strings.HasPrefix(line, "# ") {
			continue
		}
		if k, v, found := strings.Cut(strings.TrimPrefix(line, "# "), ": "); found {
			meta[k] = v
		}
	}
	if rls, rStart, found := findDumpMarkerLine(s, dumpRenderedMark, inStart); found {
		return meta, s[inStart:rls], s[rStart:], nil
	}
	return meta, s[inStart:], "", nil
}

// handleDumpCmd implements /dump [path]: write the transcript as the TUI
// holds it — display-form input plus the as-painted render — to a file for
// later inspection (milk tuitester), defaulting under the state root's
// dumps/ directory.
func (m model) handleDumpCmd(arg string) model {
	path := strings.TrimSpace(arg)
	if path == "" {
		dir, err := config.Dir()
		if err != nil {
			m.appendTranscript(milkTag() + " dump failed: " + err.Error() + "\n")
			return m
		}
		path = filepath.Join(dir, "dumps", "transcript-"+time.Now().Format("20060102-150405")+".txt")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		m.appendTranscript(milkTag() + " dump failed: " + err.Error() + "\n")
		return m
	}
	input, _ := m.transcriptDisplayAt()
	rendered := m.wrappedTranscript()
	sessID, cwd := "", ""
	if m.st != nil {
		cwd = m.st.cwd
		if m.st.sess != nil {
			sessID = m.st.sess.ID
		}
	}
	meta := [][2]string{
		{"version", version},
		{"commit", commit},
		{"time", time.Now().Format(time.RFC3339)},
		{"session", sessID},
		{"cwd", cwd},
		{"colorize", string(m.colorizeMode)},
		{"theme", th.name},
		{"width", strconv.Itoa(m.vpWidth())},
		{"tool_blocks", strconv.Itoa(len(m.toolBlocks))},
		{"think_blocks", strconv.Itoa(len(m.thinkBlocks))},
	}
	if err := os.WriteFile(path, transcriptDumpBytes(meta, input, rendered), 0o644); err != nil {
		m.appendTranscript(milkTag() + " dump failed: " + err.Error() + "\n")
		return m
	}
	m.appendTranscript(milkTag() + " transcript dumped to " + path +
		"  (re-render it with: milk tuitester " + path + ")\n")
	return m
}
