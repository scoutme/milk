package mcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/mcp"
)

// fakeMCP is a minimal Streamable-HTTP MCP server with configurable quirks.
type fakeMCP struct {
	srv          *httptest.Server
	tools        []string
	initStatus   int
	notifyStatus int
	listErr      bool
	callPayload  map[string]string // tool name -> raw result JSON
	lastHeader   http.Header       // headers of the most recent JSON-RPC request
}

func newFakeMCP(t *testing.T) *fakeMCP {
	t.Helper()
	f := &fakeMCP{callPayload: map[string]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusOK)
			return
		}
		var req struct {
			ID     *int64          `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.lastHeader = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			if f.initStatus != 0 {
				w.WriteHeader(f.initStatus)
				fmt.Fprint(w, "boom")
				return
			}
			w.Header().Set("Mcp-Session-Id", "s1")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{}}`, *req.ID)
		case "notifications/initialized":
			if f.notifyStatus != 0 {
				w.WriteHeader(f.notifyStatus)
				return
			}
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			if f.listErr {
				fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"error":{"code":-1,"message":"nope"}}`, *req.ID)
				return
			}
			var sb strings.Builder
			for i, n := range f.tools {
				if i > 0 {
					sb.WriteByte(',')
				}
				fmt.Fprintf(&sb, `{"name":%q,"description":%q,"inputSchema":{"type":"object"}}`, n, n)
			}
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"tools":[%s]}}`, *req.ID, sb.String())
		case "tools/call":
			var p struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if raw, ok := f.callPayload[p.Name]; ok {
				fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":%s}`, *req.ID, raw)
				return
			}
			// A server that advertises tools rejects calls for names it
			// never listed — surface that as a JSON-RPC error (the client
			// must fold it into an IsError result, not an err).
			if len(f.tools) > 0 {
				listed := false
				for _, n := range f.tools {
					if n == p.Name {
						listed = true
						break
					}
				}
				if !listed {
					fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"error":{"code":-32601,"message":"unknown tool %s"}}`, *req.ID, p.Name)
					return
				}
			}
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"content":[{"type":"text","text":"ok"}]}}`, *req.ID)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func testCtx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestCallResultImagesAndText(t *testing.T) {
	r := mcp.CallResult{Content: []mcp.ContentItem{
		{Type: "text", Text: "hello"},
		{Type: "image", Data: "QUJD", MimeType: "image/jpeg"},
		{Type: "image", Data: "REVG"},
		{Type: "image"},
	}}
	if got := r.Text(); got != "hello" {
		t.Errorf("Text() = %q", got)
	}
	imgs := r.Images()
	if len(imgs) != 2 || imgs[0] != "data:image/jpeg;base64,QUJD" || imgs[1] != "data:image/png;base64,REVG" {
		t.Errorf("Images() = %v", imgs)
	}
}

func TestNewDurationsAndServerName(t *testing.T) {
	c := mcp.New(config.MCPServerConfig{Name: "a", URL: "http://127.0.0.1:1", ConnectTimeout: "2s", Timeout: "3s"})
	if c.ConnectTimeout() != 2*time.Second || c.ServerName() != "a" {
		t.Errorf("ConnectTimeout=%v ServerName=%q", c.ConnectTimeout(), c.ServerName())
	}
	c2 := mcp.New(config.MCPServerConfig{Name: "b", ConnectTimeout: "bogus"})
	if c2.ConnectTimeout() != 5*time.Second {
		t.Errorf("bad ConnectTimeout = %v", c2.ConnectTimeout())
	}
	_ = mcp.New(config.MCPServerConfig{Name: "c", TLSSkipVerify: true, Timeout: "x"})
	_ = mcp.New(config.MCPServerConfig{Name: "d", Transport: "stdio", Command: "sh"})
}

// TestStatusBackoffLifecycle drives Status/DeadUntil/Reset and the backed-off
// fast paths of Call/Schemas against an unreachable endpoint.
func TestStatusBackoffLifecycle(t *testing.T) {
	ctx := testCtx(t)
	c := mcp.New(config.MCPServerConfig{Name: "dead", URL: "http://127.0.0.1:1", ConnectTimeout: "500ms"})
	if c.Status() != mcp.StatusDisconnected || !c.DeadUntil().IsZero() {
		t.Fatalf("initial status=%v deadUntil=%v", c.Status(), c.DeadUntil())
	}
	if got := c.Schemas(ctx); got != nil {
		t.Fatalf("Schemas = %v", got)
	}
	if c.Status() != mcp.StatusDead || c.DeadUntil().IsZero() {
		t.Fatalf("after fail status=%v deadUntil=%v", c.Status(), c.DeadUntil())
	}
	res, err := c.Call(ctx, "t", "{}")
	if err != nil || !res.IsError || !strings.Contains(res.Text(), "is unavailable") {
		t.Fatalf("backed-off Call = %+v err=%v", res, err)
	}
	if got := c.Schemas(ctx); got != nil {
		t.Fatalf("backed-off Schemas = %v", got)
	}
	c.Reset()
	if !c.DeadUntil().IsZero() || c.Status() != mcp.StatusDisconnected {
		t.Fatalf("after Reset status=%v", c.Status())
	}
	res2, err := c.Call(ctx, "t", "{}")
	if err != nil || !res2.IsError || !strings.Contains(res2.Text(), "initialize failed") {
		t.Fatalf("retry Call = %+v err=%v", res2, err)
	}
}

func TestJSONRPCErrorSurface(t *testing.T) {
	f := newFakeMCP(t)
	f.tools = []string{"t1"}
	ctx := testCtx(t)
	c := mcp.New(config.MCPServerConfig{Name: "j", URL: f.srv.URL})
	if err := c.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if err := c.Connect(ctx); err != nil {
		t.Fatalf("second Connect: %v", err)
	}
	if _, err := c.Call(ctx, "t1", "{bad"); err == nil || !strings.Contains(err.Error(), "invalid tool arguments") {
		t.Fatalf("bad args err = %v", err)
	}
	// JSON-RPC error from the server (tools/call for unknown tool).
	res, err := c.Call(ctx, "missing-tool", "{}")
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Text(), "JSON-RPC error") {
		t.Fatalf("res = %+v", res)
	}
}

func TestInitializeFailureBranches(t *testing.T) {
	t.Run("bad-url", func(t *testing.T) {
		c := mcp.New(config.MCPServerConfig{Name: "x", URL: "://nope"})
		if err := c.Connect(testCtx(t)); err == nil || !strings.Contains(err.Error(), "initialize failed") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("http500", func(t *testing.T) {
		f := newFakeMCP(t)
		f.initStatus = 500
		c := mcp.New(config.MCPServerConfig{Name: "x", URL: f.srv.URL})
		if err := c.Connect(testCtx(t)); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("notify500", func(t *testing.T) {
		f := newFakeMCP(t)
		f.notifyStatus = 500
		c := mcp.New(config.MCPServerConfig{Name: "x", URL: f.srv.URL})
		if err := c.Connect(testCtx(t)); err == nil || !strings.Contains(err.Error(), "initialized notification failed") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("list-err", func(t *testing.T) {
		f := newFakeMCP(t)
		f.listErr = true
		c := mcp.New(config.MCPServerConfig{Name: "x", URL: f.srv.URL})
		if err := c.Connect(testCtx(t)); err == nil || !strings.Contains(err.Error(), "tools/list failed") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestRefreshToolsAndSchemas(t *testing.T) {
	f := newFakeMCP(t)
	f.tools = []string{"t1"}
	ctx := testCtx(t)
	c := mcp.New(config.MCPServerConfig{Name: "r", URL: f.srv.URL})
	schemas := c.Schemas(ctx) // lazy connect
	if len(schemas) != 1 {
		t.Fatalf("Schemas len = %d", len(schemas))
	}
	if err := c.RefreshTools(ctx); err != nil {
		t.Fatalf("RefreshTools: %v", err)
	}
	// Refresh on a client whose server is gone: lazy reconnect fails.
	f.srv.Close()
	c2 := mcp.New(config.MCPServerConfig{Name: "r2", URL: f.srv.URL, ConnectTimeout: "500ms"})
	if err := c2.RefreshTools(ctx); err == nil {
		t.Fatal("RefreshTools on dead server: want error")
	}
}

func TestStdioFailurePaths(t *testing.T) {
	ctx := testCtx(t)
	c := mcp.New(config.MCPServerConfig{Name: "m", Transport: "stdio", Command: "milk-no-such-mcp-binary-xyz"})
	err := c.Connect(ctx)
	if err == nil || !strings.Contains(err.Error(), "start") {
		t.Fatalf("err = %v, want start failure", err)
	}
	c.Close(ctx) // must be safe when the subprocess never started
}

func TestCloseHTTPSession(t *testing.T) {
	f := newFakeMCP(t)
	f.tools = []string{"t1"}
	ctx := testCtx(t)
	c := mcp.New(config.MCPServerConfig{Name: "cl", URL: f.srv.URL})
	if err := c.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	c.Close(ctx)
	// Never-connected client: Close is a no-op (no session id).
	mcp.New(config.MCPServerConfig{Name: "cl2", URL: f.srv.URL}).Close(ctx)
}

func TestConfiguredHeaders(t *testing.T) {
	var gotCT, gotExtra, gotSess string
	f := newFakeMCP(t)
	f.tools = []string{"t1"}
	// wrap handler to capture headers
	orig := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCT = r.Header.Get("Content-Type")
		gotExtra = r.Header.Get("X-Extra")
		gotSess = r.Header.Get("Mcp-Session-Id")
		orig.ServeHTTP(w, r)
	})
	ctx := testCtx(t)
	c := mcp.New(config.MCPServerConfig{
		Name:    "h",
		URL:     f.srv.URL,
		Headers: map[string]string{"X-Extra": "v1", "Content-Type": "text/plain"},
	})
	if err := c.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if gotExtra != "v1" {
		t.Errorf("X-Extra = %q", gotExtra)
	}
	if gotCT != "application/json" {
		t.Errorf("Content-Type = %q, client must win", gotCT)
	}
	if gotSess == "" {
		t.Error("Mcp-Session-Id missing on follow-up request")
	}
}

func TestToolSetAccessorsAndDispatch(t *testing.T) {
	fa := newFakeMCP(t)
	fa.tools = []string{"alpha", "weird", "img", "err"}
	fa.callPayload["weird"] = `{"content":[{"type":"text","text":"say \"hi\"\n\ttab \\ done"}]}`
	fa.callPayload["img"] = `{"content":[{"type":"image","data":"QUJD"}]}`
	fa.callPayload["err"] = `{"content":[{"type":"text","text":"tool broke"}],"isError":true}`
	ctx := testCtx(t)

	ts := mcp.NewToolSet([]*mcp.Client{mcp.New(config.MCPServerConfig{Name: "srv-a", URL: fa.srv.URL})})
	if err := ts.ConnectAll(ctx); err != nil {
		t.Fatalf("ConnectAll: %v", err)
	}
	defer ts.Close(ctx)

	if ts.Len() != 1 || len(ts.Clients()) != 1 {
		t.Fatalf("Len=%d Clients=%d", ts.Len(), len(ts.Clients()))
	}
	if st := ts.ServerStatus("SRV-A"); st != mcp.StatusConnected {
		t.Errorf("ServerStatus = %v", st)
	}
	if st := ts.ServerStatus("ghost"); st != mcp.StatusDisconnected {
		t.Errorf("unknown ServerStatus = %v", st)
	}
	if !ts.ResetServer("srv-a") || ts.ResetServer("ghost") {
		t.Error("ResetServer results wrong")
	}
	ts.ResetAll()
	ts.WithOnAuthRequired(func(string) {})
	schemas := ts.Schemas(ctx)
	if len(schemas) != 4 {
		t.Fatalf("Schemas len = %d", len(schemas))
	}

	// Dispatch: happy path, JSON-special chars (jsonQuote/jsonMarshalString),
	// image-only result, and tool-error result.
	out, _, ok := ts.Dispatch(ctx, "mcp_srv_a_alpha", "{}")
	if !ok || !strings.Contains(out, `"output":"ok"`) {
		t.Errorf("dispatch alpha = %q ok=%v", out, ok)
	}
	out, _, ok = ts.Dispatch(ctx, "mcp_srv_a_weird", "{}")
	if !ok || !strings.Contains(out, `\"hi\"`) || !strings.Contains(out, `\n`) || !strings.Contains(out, `\t`) || !strings.Contains(out, `\\`) {
		t.Errorf("dispatch weird = %q", out)
	}
	out, imgs, ok := ts.Dispatch(ctx, "mcp_srv_a_img", "{}")
	if !ok || len(imgs) != 1 || !strings.Contains(out, "image content") {
		t.Errorf("dispatch img = %q imgs=%v", out, imgs)
	}
	out, _, ok = ts.Dispatch(ctx, "mcp_srv_a_err", "{}")
	if !ok || !strings.Contains(out, `"error"`) {
		t.Errorf("dispatch err = %q", out)
	}
	if _, _, ok := ts.Dispatch(ctx, "mcp_other_nope", "{}"); ok {
		t.Error("dispatch unknown tool must miss")
	}
}
