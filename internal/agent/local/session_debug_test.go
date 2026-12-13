package local

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/obs"
)

// TestLogDebugCtx_Sess_StampSessionID: turn-path debug lines must carry the
// session id — logDebugCtx takes it from ctx, logDebugSess from the threaded
// parameter (the SSE scanner has no ctx), and plain logDebug stays unchanged
// (never an invented id). The derive-from-session tooling reads milk.log for
// per-turn timing and needs these attributable in a multi-session log.
func TestLogDebugCtx_Sess_StampSessionID(t *testing.T) {
	var buf bytes.Buffer
	restore := captureMilkLog(&buf)
	t.Cleanup(restore)

	a := &Agent{model: "m"}

	a.logDebugCtx(obs.ContextWithSessionID(context.Background(), "sess-dbg"), "ctx debug", "k", "v")
	a.logDebugCtx(context.Background(), "ctx debug no session", "k", "v")
	a.logDebugSess("sess-thr", "threaded debug", "k", "v")
	a.logDebug("plain debug", "k", "v")

	lines := map[string]string{}
	for _, line := range strings.Split(buf.String(), "\n") {
		for _, msg := range []string{"ctx debug", "ctx debug no session", "threaded debug", "plain debug"} {
			if strings.Contains(line, `msg="`+msg+`"`) || strings.Contains(line, "msg="+msg+" ") {
				lines[msg] = line
			}
		}
	}

	if line := lines["ctx debug"]; !strings.Contains(line, "session_id=sess-dbg") {
		t.Errorf("ctx debug must stamp session_id from ctx, got %q", line)
	}
	if line := lines["threaded debug"]; !strings.Contains(line, "session_id=sess-thr") {
		t.Errorf("threaded debug must stamp session_id from the parameter, got %q", line)
	}
	if line := lines["ctx debug no session"]; strings.Contains(line, "session_id") {
		t.Errorf("ctx without a session must not invent one, got %q", line)
	}
	if line := lines["plain debug"]; strings.Contains(line, "session_id") {
		t.Errorf("plain logDebug must stay unchanged, got %q", line)
	}
}
