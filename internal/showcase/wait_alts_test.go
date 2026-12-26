package showcase

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/scoutme/milk/internal/tmux"
)

// waitAlts is the dialect bridge for skin themes: status-bar waits must accept
// the skin rendering of the same state (supermilk/space print "● primary"
// where the standard bar prints "role:PRIMARY"), while transcript waits stay
// literal.
func TestWaitAlts(t *testing.T) {
	tests := []struct {
		wait string
		want []string
	}{
		{"role:PRIMARY", []string{"role:PRIMARY", "● primary"}},
		{"role:ESCALATION", []string{"role:ESCALATION", "● escalation"}},
		{"role:ROUTING", []string{"role:ROUTING", "● routing"}},
		{"marked done", []string{"marked done"}},
		{"working tree", []string{"working tree"}},
	}
	for _, tt := range tests {
		got := waitAlts(tt.wait)
		if len(got) != len(tt.want) {
			t.Fatalf("waitAlts(%q) = %q, want %q", tt.wait, got, tt.want)
		}
		for i := range got {
			if got[i] != tt.want[i] {
				t.Fatalf("waitAlts(%q) = %q, want %q", tt.wait, got, tt.want)
			}
		}
	}
}

// TestRunStep_WaitAbsent_TmuxPane executes the wait_absent branch against a
// real pane — the branch codecov's patch report flagged (runner.go's
// PollPaneNotContainsAny body ran only behind Calibrate's live gates, which
// skip on CI). tmux is the only gate: the CI ubuntu image ships it, so the
// line gets covered where the report is produced.
func TestRunStep_WaitAbsent_TmuxPane(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	sess := "showcase-wa-" + strconv.Itoa(os.Getpid())
	if err := tmux.NewSession(sess, 100, 30, t.TempDir()); err != nil {
		t.Fatalf("tmux session: %v", err)
	}
	t.Cleanup(func() { tmux.KillSession(sess) })
	base := &Options{Session: sess, Timeout: 5 * time.Second, Interval: 100 * time.Millisecond}
	beat := &Beat{ID: "wa"}

	// Never present on a fresh pane → satisfied on the first tick.
	if err := runStep(context.Background(), base, beat, &Step{WaitAbsent: "zz-showcase-absent-zz"}, nil); err != nil {
		t.Fatalf("wait_absent on a clean pane: %v", err)
	}

	// Present → the poll runs to the deadline and reports the documented
	// error (the other half of the same block).
	if err := tmux.SendKeys(sess, "zz-showcase-present-zz"); err != nil {
		t.Fatalf("send keys: %v", err)
	}
	if err := tmux.SendEnter(sess); err != nil {
		t.Fatalf("send enter: %v", err)
	}
	soon := *base
	soon.Timeout = 600 * time.Millisecond
	err := runStep(context.Background(), &soon, beat, &Step{WaitAbsent: "zz-showcase-present-zz"}, nil)
	if err == nil || !strings.Contains(err.Error(), "never left the pane") {
		t.Fatalf("err = %v, want the wait_absent timeout (\"never left the pane\")", err)
	}
}
