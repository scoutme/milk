package gamma

import (
	"testing"
	"time"

	"example.com/teamhub/pkg/contract"
)

func TestAllDefensiveCopy(t *testing.T) {
	var l Log
	l.Add(LevelInfo, "one")
	all := l.All()
	all[0].Text = "mutated"
	if got := l.All()[0].Text; got != "one" {
		t.Fatalf("log mutated via All: %q", got)
	}
}

func TestFromEvent(t *testing.T) {
	e := FromEvent(contract.Event{Type: "boot", At: time.Now()})
	if e.Level != LevelInfo || e.Text != "boot" {
		t.Fatalf("entry = %+v", e)
	}
}
