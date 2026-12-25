package tools

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/Edu963/kith/internal/config"
)

// Regression: Call read s.session after ensure released the lock, so a
// concurrent call resetting the session after a transport error left it
// calling CallTool on nil (a panic). Calls may fail here; they must not panic.
func TestCallConcurrentWithSessionReset(t *testing.T) {
	cfg := config.Tools{CallTimeout: 5 * time.Second, Servers: []config.ToolServer{{Name: "gh", Transport: "stdio"}}}
	m := NewWithConnectors(cfg, map[string]Connector{"gh": inMemory(nil)}, "test", nil)
	defer func() { _ = m.Close() }()
	s := m.byName["gh"]
	tool := Tool{Server: "gh", Name: "search_issues"}
	ctx := context.Background()

	stop := make(chan struct{})
	var resets sync.WaitGroup
	resets.Add(1)
	go func() { // what a failed concurrent call does
		defer resets.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			s.mu.Lock()
			if s.session != nil {
				_ = s.session.Close()
				s.session = nil
			}
			s.mu.Unlock()
			time.Sleep(100 * time.Microsecond)
		}
	}()
	var calls sync.WaitGroup
	for range 8 {
		calls.Add(1)
		go func() {
			defer calls.Done()
			for range 25 {
				_, _ = m.Call(ctx, tool, json.RawMessage(`{"query":"x"}`))
			}
		}()
	}
	calls.Wait()
	close(stop)
	resets.Wait()

	if _, err := m.Call(ctx, tool, json.RawMessage(`{"query":"x"}`)); err != nil {
		t.Fatalf("call after resets stopped: %v", err)
	}
}
