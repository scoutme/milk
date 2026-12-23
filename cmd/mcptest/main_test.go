package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

// fakeMCP answers JSON-RPC by method — main() hardcodes its MCP URL, so the
// only way to drive it offline is to stand in for http.DefaultTransport,
// which mcp.New captures at construction (cfg.TLSSkipVerify is false here).
type fakeMCP struct{}

func (fakeMCP) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodDelete {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	var rpc struct {
		ID     *int64          `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(body, &rpc); err != nil {
		return nil, err
	}
	resp := func(status int, payload string) *http.Response {
		h := make(http.Header)
		h.Set("Content-Type", "application/json")
		if rpc.Method == "initialize" {
			h.Set("Mcp-Session-Id", "fake-session")
		}
		return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(payload))}
	}
	switch rpc.Method {
	case "initialize":
		return resp(http.StatusOK, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","serverInfo":{"name":"fake","version":"1"}}}`), nil
	case "notifications/initialized":
		return resp(http.StatusAccepted, ""), nil
	case "tools/list":
		return resp(http.StatusOK, `{"jsonrpc":"2.0","id":3,"result":{"tools":[{"name":"solve_task","description":"d","inputSchema":{"type":"object"}}]}}`), nil
	case "tools/call":
		inner := `{"text":"tipi di libretti","confidence":0.9,"confidence_band":"high","sources":[{"source_id":"s1","score":0.8}]}`
		innerJSON, _ := json.Marshal(inner)
		return resp(http.StatusOK, `{"jsonrpc":"2.0","id":4,"result":{"content":[{"type":"text","text":`+string(innerJSON)+`}]}}`), nil
	default:
		return resp(http.StatusOK, `{"jsonrpc":"2.0","id":0,"result":{}}`), nil
	}
}

// errMCP fails every request, so ConnectAll errors and main() takes its
// FAIL branch.
type errMCP struct{}

func (errMCP) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("transport deliberately broken")
}

// captureMain runs main() with os.Stdout swapped for a pipe and returns
// what it printed. main() returns normally on every path (no os.Exit).
func captureMain(t *testing.T) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = old }()
	main()
	w.Close()
	buf := make([]byte, 1<<16)
	n, _ := r.Read(buf)
	r.Close()
	return string(buf[:n])
}

// Full in-process flow: initialize → initialized → tools/list → tools/call,
// unwrapped and printed by main().
func TestMainSuccess(t *testing.T) {
	old := http.DefaultTransport
	http.DefaultTransport = fakeMCP{}
	defer func() { http.DefaultTransport = old }()

	out := captureMain(t)
	for _, want := range []string{
		"Answer: tipi di libretti",
		"Confidence: 0.9",
		"Band: high",
		"- s1 (score: 0.8)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

// An unreachable server: ConnectAll fails and main() reports FAIL without
// panicking or hanging.
func TestMainConnectFailure(t *testing.T) {
	old := http.DefaultTransport
	http.DefaultTransport = errMCP{}
	defer func() { http.DefaultTransport = old }()

	out := captureMain(t)
	if !strings.Contains(out, "FAIL:") {
		t.Errorf("want FAIL report, got:\n%s", out)
	}
}
