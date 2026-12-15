package obs

import (
	"io"
	"log/slog"
	"sync"
	"testing"
)

// The -race detector caught concurrent SetLogger swaps racing log calls (CI
// run 49229184693: internal/agent/local tests swapping the capture logger
// while background goroutines logged). milkLogger is an atomic.Pointer now;
// this test pins that the swap and the log paths may run concurrently.
func TestSetLoggerConcurrentWithLogging(t *testing.T) {
	old := milkLogger.Load()
	t.Cleanup(func() { milkLogger.Store(old) })

	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				Info("concurrent info", "i", i)
				Warn("concurrent warn", "i", i)
				Debug("concurrent debug")
				LogPayload("endpoint", nil)
				_ = Logger()
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 500; i++ {
			SetLogger(discard)
			SetLogger(nil)
		}
	}()
	wg.Wait()
}
