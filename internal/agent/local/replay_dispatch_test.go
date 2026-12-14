package local

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/session"
)

// stubReplayIter serves canned results and records the names it was asked
// for — the minimal ReplayIterator for dispatch tests.
type stubReplayIter struct {
	results []string
	names   []string
	n       int
}

func (s *stubReplayIter) Next(name string) (string, bool) {
	if s.n >= len(s.results) {
		return "", false
	}
	r := s.results[s.n]
	s.names = append(s.names, name)
	s.n++
	return r, true
}

// A replayed call must be answered from the recording and the real tool must
// never run: write_file would create the file if dispatch fell through, so
// the file's absence proves the zero-LLM, zero-side-effect contract.
func TestReplayDispatch_AnsweredWithoutExecuting(t *testing.T) {
	it := &stubReplayIter{results: []string{"RECORDED-RESULT"}}
	agent := (&Agent{}).WithReplayIterator(it)

	path := filepath.Join(t.TempDir(), "must-not-exist.txt")
	tc := toolCall{ID: "c1", Function: toolCallFunction{
		Name:      "write_file",
		Arguments: `{"path":` + strconv.Quote(path) + `,"content":"x"}`,
	}}
	out := agent.dispatchOneTool(context.Background(), tc, 0, "", "", io.Discard, &session.Session{}, nil, nil)

	if out.msg.Content != "RECORDED-RESULT" {
		t.Errorf("content = %q, want the recorded result", out.msg.Content)
	}
	if !out.soft {
		t.Error("replayed results must be soft: no sibling cancellation, no duplicate/doom tracking (a repeat in the recording must dispatch)")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("replay executed the real tool: stat=%v", err)
	}
	if len(it.names) != 1 || it.names[0] != "write_file" {
		t.Errorf("iterator saw %v, want [write_file]", it.names)
	}
}

// An exhausted recording must not fall through to execution either — the
// call gets an explicit replay error instead of touching the workspace.
func TestReplayDispatch_ExhaustedNeverExecutes(t *testing.T) {
	agent := (&Agent{}).WithReplayIterator(&stubReplayIter{})

	path := filepath.Join(t.TempDir(), "must-not-exist.txt")
	tc := toolCall{ID: "c2", Function: toolCallFunction{
		Name:      "write_file",
		Arguments: `{"path":` + strconv.Quote(path) + `,"content":"x"}`,
	}}
	out := agent.dispatchOneTool(context.Background(), tc, 0, "", "", io.Discard, &session.Session{}, nil, nil)

	if !strings.Contains(out.msg.Content, "[replay: no recorded result for write_file]") {
		t.Errorf("content = %q, want the replay exhaustion message", out.msg.Content)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("replay executed the real tool after exhaustion: stat=%v", err)
	}
}
