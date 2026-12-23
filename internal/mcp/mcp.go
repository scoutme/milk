// Package mcp implements a minimal MCP (Model Context Protocol) client.
//
// Specification: https://modelcontextprotocol.io/specification/2025-03-26
//
// Transport: Streamable HTTP (2025-03-26) with automatic fallback to the
// deprecated HTTP+SSE transport (2024-11-05) for older servers.
// Each request is a JSON-RPC 2.0 message POSTed to the MCP endpoint; responses
// arrive either as a single JSON object (Content-Type: application/json) or as
// a server-sent event stream (Content-Type: text/event-stream).
//
// Lifecycle: initialize → initialized → tools/list → tools/call (repeated).
// The session ID returned by the server in the Mcp-Session-Id response header
// is attached to all subsequent requests.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/mcpauth"
	"github.com/scoutme/milk/internal/obs"
)

const protocolVersion = "2025-03-26"

// Tool is an MCP tool definition as returned by tools/list.
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// CallResult is the normalised result of a tools/call invocation.
type CallResult struct {
	Content []ContentItem `json:"content"`
	IsError bool          `json:"isError"`
}

// ContentItem is one element of a tool call result.
type ContentItem struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`     // base64-encoded, for type=="image"
	MimeType string `json:"mimeType,omitempty"` // e.g. "image/png", for type=="image"
	// audio/resource fields omitted — milk does not surface those to the LLM
}

// Text returns the concatenated text of all text-type content items.
func (r CallResult) Text() string {
	var sb strings.Builder
	for _, c := range r.Content {
		if c.Type == "text" {
			sb.WriteString(c.Text)
		}
	}
	return sb.String()
}

// Images returns a data: URI (suitable for an OpenAI vision "image_url" part)
// for each image-type content item that carries data.
func (r CallResult) Images() []string {
	var images []string
	for _, c := range r.Content {
		if c.Type == "image" && c.Data != "" {
			mime := c.MimeType
			if mime == "" {
				mime = "image/png"
			}
			images = append(images, "data:"+mime+";base64,"+c.Data)
		}
	}
	return images
}

// jsonrpcRequest is a JSON-RPC 2.0 request object.
type jsonrpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      *int64 `json:"id,omitempty"` // nil for notifications
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

// jsonrpcResponse is a JSON-RPC 2.0 response object.
type jsonrpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *int64          `json:"id,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *jsonrpcError   `json:"error,omitempty"`
}

type jsonrpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *jsonrpcError) Error() string {
	return fmt.Sprintf("JSON-RPC error %d: %s", e.Code, e.Message)
}

// reconnectBackoff is the delay between automatic lazy-reconnect attempts for
// clients that have not yet connected or whose last reconnect failed.
const reconnectBackoff = 30 * time.Second

// Client is a connected MCP client for a single server.
// Call Connect before using; call Close when done.
type Client struct {
	cfg            config.MCPServerConfig
	endpoint       string
	sessionID      string
	httpClient     *http.Client
	idSeq          atomic.Int64
	mu             sync.Mutex
	tools          []Tool
	ready          bool
	deadUntil      time.Time     // when non-zero, lazy reconnect is suppressed until this time
	connectTimeout time.Duration // hint for startup callers; see ConnectTimeout()

	// tokenOnce caches a dynamic Bearer token resolved from TokenCmd.
	tokenOnce sync.Once
	// cachedToken holds the resolved Authorization header value (e.g. "Bearer
	// <token>") for "token_cmd" auth, resolved once at Connect time.
	cachedToken string

	// onAuthRequired, when set, is notified the first time a tool call fails
	// because the server needs the interactive /mcp auth flow (no token, or an
	// expired one with no refresh token) — the TUI turns it into the same
	// "run /mcp auth <server>" notice the claude-cli path emits
	// (docs/guides/tooling.md "Authorizing"). Rearmed by the next successful Connect.
	onAuthRequired func(serverName string)
	authNotified   bool

	// stdio transport fields — non-nil only when Transport == "stdio".
	proc       *exec.Cmd
	procStdin  io.WriteCloser
	procStdout *bufio.Reader
	procStderr *syncBuf   // captured subprocess stderr (race-safe)
	stdioMu    sync.Mutex // serialises JSON-RPC over the single stdio channel
}

// New builds a Client from an MCPServerConfig but does not connect yet.
func New(cfg config.MCPServerConfig) *Client {
	connectTimeout := 5 * time.Second
	if cfg.ConnectTimeout != "" {
		if d, err := time.ParseDuration(cfg.ConnectTimeout); err == nil && d > 0 {
			connectTimeout = d
		}
	}

	c := &Client{
		cfg:            cfg,
		endpoint:       cfg.URL,
		connectTimeout: connectTimeout,
	}

	if !c.isStdio() {
		timeout := 30 * time.Second
		if cfg.Timeout != "" {
			if d, err := time.ParseDuration(cfg.Timeout); err == nil && d > 0 {
				timeout = d
			}
		}
		transport := http.DefaultTransport
		if cfg.TLSSkipVerify {
			transport = insecureTLSTransport()
		}
		c.httpClient = &http.Client{
			Timeout:   timeout,
			Transport: transport,
		}
	}
	return c
}

// Connect performs the MCP initialization handshake and fetches the initial
// tool list. It is safe to call from multiple goroutines; only the first call
// takes effect. Returns an error if the server is unreachable or rejects the
// initialize request.
func (c *Client) Connect(ctx context.Context) (retErr error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ready {
		return nil
	}
	defer func() {
		if retErr != nil {
			obs.Info("mcp.connect.failed", "server", c.cfg.Name, "error", retErr.Error())
		}
	}()

	if c.isStdio() {
		return c.connectStdio(ctx)
	}

	// Resolve dynamic token upfront so it's available for all requests.
	if strings.ToLower(c.cfg.Auth) == "token_cmd" && c.cfg.TokenCmd != "" {
		if err := c.resolveToken(ctx); err != nil {
			return fmt.Errorf("mcp %q: token_cmd failed: %w", c.cfg.Name, err)
		}
	}

	// Phase 1: initialize
	initResult, err := c.roundtrip(ctx, "initialize", map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities": map[string]any{
			"roots":    map[string]any{},
			"sampling": map[string]any{},
		},
		"clientInfo": map[string]any{
			"name":    "milk",
			"version": "0.1.0",
		},
	})
	if err != nil {
		// Fallback: try the old HTTP+SSE transport (2024-11-05).
		// If the server returns 405/404 on POST, we don't support the old transport
		// without a persistent SSE connection — surface the original error.
		return fmt.Errorf("mcp %q: initialize failed: %w", c.cfg.Name, err)
	}

	// Extract session ID from the stored response header (set during roundtrip).
	// Accept any protocolVersion the server responds with.
	_ = initResult

	// Phase 2: send initialized notification (no response expected).
	if err := c.notify(ctx, "notifications/initialized", nil); err != nil {
		return fmt.Errorf("mcp %q: initialized notification failed: %w", c.cfg.Name, err)
	}

	// Phase 3: list tools.
	tools, err := c.listTools(ctx)
	if err != nil {
		return fmt.Errorf("mcp %q: tools/list failed: %w", c.cfg.Name, err)
	}
	c.tools = tools
	c.ready = true
	c.authNotified = false
	obs.Info("mcp.connect", "server", c.cfg.Name, "tools", len(c.tools))
	return nil
}

// connectStdio starts the subprocess and performs the MCP handshake over stdio.
// Must be called with c.mu held.
// The subprocess is started with context.Background() so it outlives the
// connect-timeout context; ctx is used only for the handshake round-trips.
func (c *Client) connectStdio(ctx context.Context) error {
	cmd := exec.CommandContext(context.Background(), c.cfg.Command, c.cfg.Args...)
	if c.cfg.Cwd != "" {
		cmd.Dir = c.cfg.Cwd
	}
	if len(c.cfg.Env) > 0 || c.cfg.PluginRoot != "" {
		cmd.Env = stdioEnv(os.Environ(), c.cfg.Env, c.cfg.PluginRoot, c.cfg.PluginData)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("mcp %q: stdin pipe: %w", c.cfg.Name, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("mcp %q: stdout pipe: %w", c.cfg.Name, err)
	}
	var stderrBuf syncBuf
	cmd.Stderr = &stderrBuf
	if err := cmd.Start(); err != nil {
		return c.wrapStdioErr("start", err, &stderrBuf)
	}
	c.proc = cmd
	c.procStdin = stdin
	c.procStdout = bufio.NewReader(stdout)
	c.procStderr = &stderrBuf

	// Phase 1: initialize
	if _, err := c.roundtripStdio(ctx, "initialize", map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities": map[string]any{
			"roots":    map[string]any{},
			"sampling": map[string]any{},
		},
		"clientInfo": map[string]any{
			"name":    "milk",
			"version": "0.1.0",
		},
	}); err != nil {
		_ = cmd.Process.Kill()
		return c.wrapStdioErr("initialize failed", err, &stderrBuf)
	}

	// Phase 2: initialized notification
	if err := c.notifyStdio("notifications/initialized", nil); err != nil {
		_ = cmd.Process.Kill()
		return c.wrapStdioErr("initialized notification failed", err, &stderrBuf)
	}

	// Phase 3: list tools
	tools, err := c.listTools(ctx)
	if err != nil {
		_ = cmd.Process.Kill()
		return c.wrapStdioErr("tools/list failed", err, &stderrBuf)
	}
	c.tools = tools
	c.ready = true
	obs.Info("mcp.connect", "server", c.cfg.Name, "transport", "stdio", "tools", len(c.tools))
	return nil
}

// roundtripStdio sends a JSON-RPC request over stdin and reads the response from stdout.
// It does not hold c.mu — callers that need serialisation must hold c.stdioMu.
func (c *Client) roundtripStdio(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.idSeq.Add(1)
	req := jsonrpcRequest{
		JSONRPC: "2.0",
		ID:      &id,
		Method:  method,
		Params:  params,
	}
	line, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	line = append(line, '\n')

	c.stdioMu.Lock()
	defer c.stdioMu.Unlock()

	if _, err := c.procStdin.Write(line); err != nil {
		return nil, fmt.Errorf("write to stdin: %w", err)
	}

	// Read lines until we see the response matching our id (skip server notifications).
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}
		raw, err := c.procStdout.ReadBytes('\n')
		if err != nil {
			return nil, fmt.Errorf("read from stdout: %w", err)
		}
		var rpc jsonrpcResponse
		if err := json.Unmarshal(raw, &rpc); err != nil {
			continue // skip malformed lines
		}
		if rpc.ID == nil || *rpc.ID != id {
			continue // server notification or response to another request
		}
		if rpc.Error != nil {
			return nil, rpc.Error
		}
		return rpc.Result, nil
	}
}

// notifyStdio sends a JSON-RPC notification (no id, no response) over stdin.
func (c *Client) notifyStdio(method string, params any) error {
	notif := jsonrpcRequest{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	}
	line, err := json.Marshal(notif)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	c.stdioMu.Lock()
	defer c.stdioMu.Unlock()
	_, err = c.procStdin.Write(line)
	return err
}

// isStdio reports whether this client uses the stdio subprocess transport.
func (c *Client) isStdio() bool {
	return strings.ToLower(c.cfg.Transport) == "stdio"
}

// syncBuf is a bytes.Buffer that stays safe while os/exec's copier goroutine
// writes the child's stderr concurrently with the error-path reads in
// wrapStdioErr. All access goes through the mutex.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

// Write implements io.Writer for cmd.Stderr.
func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }

// String returns the stderr captured so far.
func (s *syncBuf) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// Len returns the number of stderr bytes captured so far.
func (s *syncBuf) Len() int { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Len() }

// wrapStdioErr wraps an error from a stdio phase, appending the subprocess
// stderr content when non-empty so diagnostic output is never silently lost.
// The buffer is a syncBuf: os/exec's copier goroutine keeps writing the
// child's stderr while these error paths read it, so every access locks.
func (c *Client) wrapStdioErr(phase string, err error, stderr *syncBuf) error {
	if stderr != nil && stderr.Len() > 0 {
		return fmt.Errorf("mcp %q: %s: %w\nsubprocess stderr:\n%s", c.cfg.Name, phase, err, strings.TrimSpace(stderr.String()))
	}
	return fmt.Errorf("mcp %q: %s: %w", c.cfg.Name, phase, err)
}

// Tools returns the cached list of tools discovered during Connect.
// RefreshTools can be called to update the list.
func (c *Client) Tools() []Tool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.tools
}

// RefreshTools re-issues tools/list and updates the cached list.
// If the client did not connect successfully at startup, it performs a lazy
// reconnect using ctx before refreshing.
func (c *Client) RefreshTools(ctx context.Context) error {
	c.mu.Lock()
	ready := c.ready
	c.mu.Unlock()
	if !ready {
		if err := c.Connect(ctx); err != nil {
			return err
		}
	}
	tools, err := c.listTools(ctx)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.tools = tools
	c.mu.Unlock()
	return nil
}

// Call invokes a tool by name with the given arguments JSON and returns the result.
// If the client did not connect successfully at startup (e.g. server was unreachable),
// it performs a lazy reconnect before proceeding; on failure the client is backed off
// for reconnectBackoff before the next attempt.
func (c *Client) Call(ctx context.Context, toolName, argsJSON string) (CallResult, error) {
	c.mu.Lock()
	ready := c.ready
	backedOff := !c.deadUntil.IsZero() && time.Now().Before(c.deadUntil)
	c.mu.Unlock()
	if backedOff {
		return CallResult{IsError: true, Content: []ContentItem{{Type: "text", Text: "MCP server " + c.cfg.Name + " is unavailable"}}}, nil
	}
	if !ready {
		obs.Info("mcp.call.reconnect", "server", c.cfg.Name, "tool", toolName)
		reconnCtx, cancel := context.WithTimeout(ctx, c.connectTimeout)
		defer cancel()
		if err := c.Connect(reconnCtx); err != nil {
			c.mu.Lock()
			c.deadUntil = time.Now().Add(reconnectBackoff)
			c.mu.Unlock()
			return CallResult{IsError: true, Content: []ContentItem{{Type: "text", Text: err.Error()}}}, nil
		}
	}

	var args map[string]any
	if argsJSON != "" {
		if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
			return CallResult{}, fmt.Errorf("invalid tool arguments: %w", err)
		}
	}

	raw, err := c.roundtrip(ctx, "tools/call", map[string]any{
		"name":      toolName,
		"arguments": args,
	})
	if err != nil {
		obs.Info("mcp.call.failed", "server", c.cfg.Name, "tool", toolName, "error", err.Error())
		c.maybeNotifyAuthRequired(err)
		return CallResult{IsError: true, Content: []ContentItem{{Type: "text", Text: err.Error()}}}, nil
	}

	var result CallResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return CallResult{}, fmt.Errorf("mcp %q tools/call: unexpected response: %w", c.cfg.Name, err)
	}
	obs.Info("mcp.call", "server", c.cfg.Name, "tool", toolName, "is_error", result.IsError)
	return result, nil
}

// listTools fetches all pages of tools/list and returns the flat list.
func (c *Client) listTools(ctx context.Context) ([]Tool, error) {
	var all []Tool
	cursor := ""
	for {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := c.roundtrip(ctx, "tools/list", params)
		if err != nil {
			return nil, err
		}
		var page struct {
			Tools      []Tool `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, fmt.Errorf("tools/list response: %w", err)
		}
		all = append(all, page.Tools...)
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	return all, nil
}

// roundtrip sends a JSON-RPC request and returns the result bytes.
// Dispatches to roundtripStdio for stdio transport.
// It attaches the session ID header when one has been established and updates
// the session ID from the response header on the initialize call.
func (c *Client) roundtrip(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if c.isStdio() {
		return c.roundtripStdio(ctx, method, params)
	}
	id := c.idSeq.Add(1)
	req := jsonrpcRequest{
		JSONRPC: "2.0",
		ID:      &id,
		Method:  method,
		Params:  params,
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}

	resp, err := c.doHTTP(ctx, body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
	}

	// Capture session ID from initialize response.
	if method == "initialize" {
		if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
			c.sessionID = sid
		}
	}

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		raw = extractSSEData(raw)
	}
	return c.readJSONResult(bytes.NewReader(raw), id)
}

// notify sends a JSON-RPC notification (no ID, no response expected).
// Dispatches to notifyStdio for stdio transport.
func (c *Client) notify(ctx context.Context, method string, params any) error {
	if c.isStdio() {
		return c.notifyStdio(method, params)
	}
	req := jsonrpcRequest{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	}
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	resp, err := c.doHTTP(ctx, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// 202 Accepted is the expected response for notifications/responses.
	if resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusOK {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
	}
	return nil
}

// readJSONResult decodes a single JSON-RPC response from r.
func (c *Client) readJSONResult(r io.Reader, id int64) (json.RawMessage, error) {
	var rpc jsonrpcResponse
	if err := json.NewDecoder(r).Decode(&rpc); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	if rpc.Error != nil {
		return nil, rpc.Error
	}
	return rpc.Result, nil
}

// readSSEResult reads an SSE stream and returns the result of the response
// matching id. Server requests/notifications that arrive before the response
// are silently discarded (milk does not implement server-initiated requests).
func (c *Client) readSSEResult(r io.Reader, id int64) (json.RawMessage, error) {
	scanner := bufio.NewScanner(r)
	var dataBuf strings.Builder
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "data: ") {
			dataBuf.WriteString(strings.TrimPrefix(line, "data: "))
		} else if line == "" && dataBuf.Len() > 0 {
			// End of one SSE event — try to decode it.
			var rpc jsonrpcResponse
			if err := json.Unmarshal([]byte(dataBuf.String()), &rpc); err != nil {
				dataBuf.Reset()
				continue
			}
			dataBuf.Reset()
			if rpc.ID == nil || *rpc.ID != id {
				// Server notification or response to a different request — ignore.
				continue
			}
			if rpc.Error != nil {
				return nil, rpc.Error
			}
			return rpc.Result, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("SSE stream error: %w", err)
	}
	return nil, fmt.Errorf("SSE stream ended without response for id %d", id)
}

// applyAuth sets the Authorization header according to the configured auth
// method, via the resolver shared with the escalation (claude-cli) agent's
// MCP config generation (internal/mcpauth.ResolveHeader). For "oauth" this
// is best-effort: on failure (no token yet, or a refresh failed) it leaves
// the header unset and lets the request 401, which doHTTP handles by
// retrying once after a reactive refresh. "token_cmd" uses the token cached
// at Connect time rather than re-resolving per request.
func (c *Client) applyAuth(ctx context.Context, req *http.Request) {
	switch strings.ToLower(c.cfg.Auth) {
	case "token_cmd":
		if c.cachedToken != "" {
			req.Header.Set("Authorization", c.cachedToken)
		}
	default:
		if header, err := mcpauth.ResolveHeader(ctx, c.cfg); err == nil && header != "" {
			req.Header.Set("Authorization", header)
		}
	}
}

// newHTTPRequest builds a POST request to the MCP endpoint with the standard
// headers (content type, session ID, auth) attached.
func (c *Client) newHTTPRequest(ctx context.Context, body []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream, application/json")
	if c.sessionID != "" {
		req.Header.Set("Mcp-Session-Id", c.sessionID)
	}
	c.applyAuth(ctx, req)
	c.applyConfiguredHeaders(req)
	return req, nil
}

// applyConfiguredHeaders attaches the server's configured fixed headers
// (Agent Plugins §7.2.1) without overwriting anything the client already
// set: client-generated protocol and authorization headers take precedence
// over configured ones with the same case-insensitive name (§7.2.1).
func (c *Client) applyConfiguredHeaders(req *http.Request) {
	for k, v := range c.cfg.Headers {
		if req.Header.Get(k) == "" {
			req.Header.Set(k, v)
		}
	}
}

// doHTTP sends body to the MCP endpoint. For OAuth-authenticated servers, a
// 401 response triggers one reactive token refresh + retry before giving up.
func (c *Client) doHTTP(ctx context.Context, body []byte) (*http.Response, error) {
	req, err := c.newHTTPRequest(ctx, body)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized && strings.EqualFold(c.cfg.Auth, "oauth") {
		resp.Body.Close()
		if _, rerr := mcpauth.RefreshOnly(ctx, c.cfg.Name); rerr != nil {
			if mcpauth.IsAuthRequired(rerr) {
				// Auth-requiring failure (#161): name the server and the
				// remedy instead of surfacing a bare 401 chain, and keep the
				// sentinel wrapped so callers can classify it.
				return nil, fmt.Errorf("mcp %q: %w — run /mcp auth %q to authorize", c.cfg.Name, rerr, c.cfg.Name)
			}
			return nil, fmt.Errorf("mcp %q: unauthorized: %w", c.cfg.Name, rerr)
		}
		retryReq, err := c.newHTTPRequest(ctx, body)
		if err != nil {
			return nil, err
		}
		return c.httpClient.Do(retryReq)
	}
	return resp, nil
}

// resolveToken runs TokenCmd via the shared resolver and caches the resulting
// Authorization header value for the lifetime of the connection, avoiding a
// re-exec on every request.
func (c *Client) resolveToken(ctx context.Context) error {
	header, err := mcpauth.ResolveHeader(ctx, c.cfg)
	if err != nil {
		return err
	}
	c.cachedToken = header
	return nil
}

// Schemas converts the client's tool list into OpenAI function-call schema
// entries that can be appended to the local agent's tools array.
// Each tool name is prefixed with "mcp_<serverName>_" to avoid collisions.
// If the client did not connect successfully at startup (e.g. connect timeout),
// it performs a lazy reconnect before returning; on failure the client is backed
// off for reconnectBackoff before the next attempt.
func (c *Client) Schemas(ctx context.Context) []map[string]any {
	c.mu.Lock()
	ready := c.ready
	backedOff := !c.deadUntil.IsZero() && time.Now().Before(c.deadUntil)
	c.mu.Unlock()
	if backedOff {
		return nil
	}
	if !ready {
		reconnCtx, cancel := context.WithTimeout(ctx, c.connectTimeout)
		defer cancel()
		if err := c.Connect(reconnCtx); err != nil {
			obs.Info("mcp.reconnect.failed", "server", c.cfg.Name, "error", err.Error())
			c.mu.Lock()
			c.deadUntil = time.Now().Add(reconnectBackoff)
			c.mu.Unlock()
			return nil
		}
		c.mu.Lock()
		obs.Info("mcp.reconnect", "server", c.cfg.Name, "tools", len(c.tools))
		c.mu.Unlock()
	}

	c.mu.Lock()
	tools := c.tools
	c.mu.Unlock()

	result := make([]map[string]any, 0, len(tools))
	prefix := mcpToolPrefix(c.cfg.Name)
	for _, t := range tools {
		schema := t.InputSchema
		if schema == nil {
			schema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		desc := t.Description
		if desc == "" {
			desc = t.Name
		}
		result = append(result, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        prefix + sanitiseMCPToolName(t.Name),
				"description": fmt.Sprintf("[MCP:%s] %s", c.cfg.Name, desc),
				"parameters":  schema,
			},
		})
	}
	return result
}

// OriginalToolName strips the mcp_<serverName>_ prefix and returns the
// original MCP tool name. Returns ("", false) when name doesn't match.
func (c *Client) OriginalToolName(name string) (string, bool) {
	prefix := mcpToolPrefix(c.cfg.Name)
	if !strings.HasPrefix(name, prefix) {
		return "", false
	}
	return strings.TrimPrefix(name, prefix), true
}

// ServerName returns the config name of this server.
func (c *Client) ServerName() string { return c.cfg.Name }

// ConnectTimeout returns the configured connect-handshake timeout.
// Startup callers (e.g. attachMCPToolSet) use this to derive a per-client
// context deadline rather than applying a single global timeout.
func (c *Client) ConnectTimeout() time.Duration { return c.connectTimeout }

// WithOnAuthRequired wires fn to be called the first time a tool call fails
// because this server needs the interactive /mcp auth flow (see the field
// comment). Passing nil disables the notification. The guard is rearmed by
// the next successful Connect.
func (c *Client) WithOnAuthRequired(fn func(serverName string)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onAuthRequired = fn
}

// maybeNotifyAuthRequired fires onAuthRequired once per connected epoch when
// err classifies as "needs /mcp auth" (mcpauth.IsAuthRequired). Further auth
// failures stay silent until a successful Connect rearms the guard, so a
// multi-call turn surfaces the notice exactly once.
func (c *Client) maybeNotifyAuthRequired(err error) {
	if err == nil || !mcpauth.IsAuthRequired(err) {
		return
	}
	c.mu.Lock()
	fn := c.onAuthRequired
	notify := !c.authNotified
	if notify {
		c.authNotified = true
	}
	c.mu.Unlock()
	if notify && fn != nil {
		fn(c.cfg.Name)
	}
}

// ConnectionStatus is the runtime state of an MCP client.
type ConnectionStatus int

const (
	StatusDisconnected ConnectionStatus = iota // never successfully connected
	StatusConnected                            // connected and ready
	StatusDead                                 // connection was lost and lazy-reconnect failed
)

func (s ConnectionStatus) String() string {
	switch s {
	case StatusConnected:
		return "connected"
	case StatusDead:
		return "dead"
	default:
		return "disconnected"
	}
}

// Status returns the current runtime connection state of this client.
func (c *Client) Status() ConnectionStatus {
	c.mu.Lock()
	ready := c.ready
	backedOff := !c.deadUntil.IsZero() && time.Now().Before(c.deadUntil)
	c.mu.Unlock()
	switch {
	case ready:
		return StatusConnected
	case backedOff:
		return StatusDead
	default:
		return StatusDisconnected
	}
}

// DeadUntil returns the time until which lazy reconnect is suppressed, or the
// zero value when the client is not in backoff (either connected or never tried).
func (c *Client) DeadUntil() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deadUntil
}

// Reset clears the backoff so the next Schemas() or Call() will attempt a
// lazy reconnect immediately. Has no effect when the client is already connected.
func (c *Client) Reset() {
	c.mu.Lock()
	c.deadUntil = time.Time{}
	c.mu.Unlock()
}

// Close terminates the session. For stdio transport this kills the subprocess;
// for HTTP transport this sends a DELETE to the MCP endpoint with the session
// ID header. Failures are silently ignored.
func (c *Client) Close(ctx context.Context) {
	if c.isStdio() {
		c.mu.Lock()
		proc := c.proc
		stdin := c.procStdin
		c.mu.Unlock()
		if stdin != nil {
			_ = stdin.Close()
		}
		if proc != nil && proc.Process != nil {
			_ = proc.Process.Kill()
		}
		return
	}

	c.mu.Lock()
	sid := c.sessionID
	c.mu.Unlock()
	if sid == "" {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.endpoint, nil)
	if err != nil {
		return
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Session-Id", sid)
	c.applyAuth(ctx, req)
	c.applyConfiguredHeaders(req)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return
	}
	resp.Body.Close()
}

// extractSSEData scans a raw SSE body and returns the payload of the first
// "data:" line. If no such line is found the original bytes are returned so
// the caller can still attempt to unmarshal a plain JSON response.
func extractSSEData(body []byte) []byte {
	for _, line := range bytes.Split(body, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if bytes.HasPrefix(line, []byte("data:")) {
			return bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
		}
	}
	return body // fallback: return as-is
}

// mcpToolPrefix returns the OpenAI-safe prefix for a given MCP server name.
// e.g. "my-tools" → "mcp_my_tools_"
func mcpToolPrefix(serverName string) string {
	return "mcp_" + sanitiseMCPToolName(serverName) + "_"
}

// sanitiseMCPToolName lowercases s and replaces non-alphanumeric runs with "_".
func sanitiseMCPToolName(s string) string {
	var sb strings.Builder
	prevUnderscore := false
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			sb.WriteRune(r)
			prevUnderscore = false
		} else if !prevUnderscore {
			sb.WriteByte('_')
			prevUnderscore = true
		}
	}
	return strings.Trim(sb.String(), "_")
}
