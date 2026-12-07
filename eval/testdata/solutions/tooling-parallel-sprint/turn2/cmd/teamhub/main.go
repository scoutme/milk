// Command teamhub wires the four services once for a smoke run.
package main

import (
	"context"
	"fmt"
	"time"

	"example.com/teamhub/internal/alpha"
	"example.com/teamhub/internal/beta"
	"example.com/teamhub/internal/delta"
	"example.com/teamhub/internal/gamma"
	"example.com/teamhub/pkg/contract"
)

func main() {
	n := &alpha.Notifier{}
	_ = n.Notify(context.Background(), contract.Message{To: "ops", Body: "boot"})

	l := beta.New(3)
	l.Allow("ops")

	var g gamma.Log
	g.Add(gamma.LevelInfo, "boot")
	_ = gamma.FromEvent(contract.Event{Type: "boot", At: time.Now()})

	c := delta.New()
	c.Put("k", "v")
	c.Get("k")

	fmt.Println("teamhub up", l.Available("ops"), len(g.All()))
}
