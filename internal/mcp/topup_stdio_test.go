package mcp_test

// Portable stdio-transport coverage: the checked-in stdio tests hardcode a
// developer-machine binary (/home/scoutme/prova/math-mcp) and skip wherever
// it is absent — which is everywhere but one workstation, so the stdio
// handshake paths never run on CI. This file drives the same client against
// a fake MCP server implemented as a shell script (newline-delimited
// JSON-RPC), so the coverage lands on every platform.

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/mcp"
)

// writeFakeStdioServer drops an executable fake MCP server that answers the
// three handshake methods the client uses: initialize, tools/list and
// tools/call. notifications/initialized is acknowledged by silence (no id).
func writeFakeStdioServer(t *testing.T) string {
	t.Helper()
	script := `#!/bin/sh
while IFS= read -r line; do
	case "$line" in
	*'"method":"initialize"'*)
		id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9][0-9]*\).*/\1/p')
		printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-03-26","capabilities":{"tools":{}},"serverInfo":{"name":"fake-mcp","version":"1.0"}}}\n' "$id"
		;;
	*'"method":"tools/list"'*)
		id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9][0-9]*\).*/\1/p')
		printf '{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"add","description":"add two numbers","inputSchema":{"type":"object","properties":{"a":{"type":"number"},"b":{"type":"number"}}}}]}}\n' "$id"
		;;
	*'"method":"tools/call"'*)
		id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9][0-9]*\).*/\1/p')
		printf '{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"7"}]}}\n' "$id"
		;;
	*'"method":"notifications/initialized"'*)
		;;
	esac
done
`
	p := filepath.Join(t.TempDir(), "fake-mcp-server")
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTopupStdioHandshakeAndCall(t *testing.T) {
	cfg := config.MCPServerConfig{
		Name:      "fake",
		Transport: "stdio",
		Command:   writeFakeStdioServer(t),
	}
	c := mcp.New(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := c.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer c.Close(ctx)

	tools := c.Tools()
	if len(tools) != 1 || tools[0].Name != "add" {
		t.Fatalf("tools = %+v, want [add]", tools)
	}
	if tools[0].Description == "" {
		t.Fatal("tool description must survive the handshake")
	}

	result, err := c.Call(ctx, "add", `{"a":3,"b":4}`)
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	if result.IsError {
		t.Fatalf("Call returned error result: %v", result.Text())
	}
	if got := result.Text(); got != "7" {
		t.Fatalf("add(3,4) = %q, want 7", got)
	}
}

func TestTopupStdioStartFailure(t *testing.T) {
	cfg := config.MCPServerConfig{
		Name:      "ghost",
		Transport: "stdio",
		Command:   "/nonexistent-mcp-server-9f3a",
	}
	c := mcp.New(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Connect(ctx); err == nil {
		t.Fatal("missing binary must fail the connect")
	}
}

func TestTopupStdioHandshakeDiesEarly(t *testing.T) {
	// A server that exits before answering → initialize round-trip fails.
	p := filepath.Join(t.TempDir(), "silent-mcp")
	if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.MCPServerConfig{Name: "silent", Transport: "stdio", Command: p}
	c := mcp.New(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Connect(ctx); err == nil {
		t.Fatal("silent server must fail the connect")
	}
}
