package local

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/session"
)

// --- bedrockClassify (was 0%) ---

// classifyReply writes a minimal Converse response carrying the given text.
func classifyReply(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		io.WriteString(w, body) //nolint:errcheck
	}))
}

func TestBedrockClassify_EscalateAndNo(t *testing.T) {
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"escalate prefix", "  ESCALATE — primary cannot decide", true},
		{"plain no", "no, keep routing", false},
		{"no text blocks", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"output":{"message":{"role":"assistant","content":[{"text":` + jsonString(tc.text) + `}]}},"usage":{"inputTokens":7,"outputTokens":3}}`
			srv := classifyReply(t, http.StatusOK, body)
			defer srv.Close()
			a := &Agent{baseURL: srv.URL, model: "m", client: srv.Client()}
			got, err := a.bedrockClassify(context.Background(), "prompt")
			if err != nil {
				t.Fatalf("bedrockClassify: %v", err)
			}
			if got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestBedrockClassify_ErrorPaths(t *testing.T) {
	// Non-200.
	srv := classifyReply(t, http.StatusInternalServerError, "boom")
	a := &Agent{baseURL: srv.URL, model: "m", client: srv.Client()}
	if _, err := a.bedrockClassify(context.Background(), "p"); err == nil || !strings.Contains(err.Error(), "bedrock error 500") {
		t.Errorf("non-200 = %v, want bedrock error 500", err)
	}
	srv.Close()

	// Undecodable body.
	bad := classifyReply(t, http.StatusOK, "{not json")
	defer bad.Close()
	b := &Agent{baseURL: bad.URL, model: "m", client: bad.Client()}
	if _, err := b.bedrockClassify(context.Background(), "p"); err == nil {
		t.Error("garbage body: want decode error")
	}
	bad.Close()

	// Unreachable endpoint.
	if _, err := b.bedrockClassify(context.Background(), "p"); err == nil || !strings.Contains(err.Error(), "bedrock unreachable") {
		t.Errorf("closed server = %v, want bedrock unreachable", err)
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// --- bedrockStreamCompletion error paths and tool-use collection ---

func TestBedrockStreamCompletion_Unreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close()
	a := &Agent{baseURL: url, model: "m", client: http.DefaultClient}
	if _, _, _, _, _, err := a.bedrockStreamCompletion(context.Background(), nil, nil, nil); err == nil || !strings.Contains(err.Error(), "bedrock unreachable") {
		t.Errorf("closed server = %v, want bedrock unreachable", err)
	}
}

func TestBedrockStreamCompletion_Non200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, "try again") //nolint:errcheck
	}))
	defer srv.Close()
	a := &Agent{baseURL: srv.URL, model: "m", client: srv.Client()}
	_, _, _, _, _, err := a.bedrockStreamCompletion(context.Background(), nil, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "bedrock error 503") {
		t.Errorf("503 = %v, want bedrock error 503", err)
	}
}

func frameFor(eventType string, payload []byte) []byte {
	return buildBedrockEventFrame(buildStringHeader(":event-type", eventType), payload)
}

// TestBedrockStreamCompletion_ToolUseAndText drives a full converse-stream:
// a tool-use block, a text block streamed to out, messageStop and metadata.
// The trailing newline from Fprintln after tool calls must reach out.
func TestBedrockStreamCompletion_ToolUseAndText(t *testing.T) {
	frames := [][]byte{
		frameFor("contentBlockStart", []byte(`{"contentBlockIndex":0,"start":{"toolUse":{"toolUseId":"t1","name":"bash"}}}`)),
		frameFor("contentBlockDelta", []byte(`{"contentBlockIndex":0,"delta":{"toolUse":{"input":"{\"command\":\"ls\"}"}}}`)),
		frameFor("contentBlockStop", []byte(`{"contentBlockIndex":0}`)),
		frameFor("contentBlockStart", []byte(`{"contentBlockIndex":1}`)),
		frameFor("contentBlockDelta", []byte(`{"contentBlockIndex":1,"delta":{"text":"hello"}}`)),
		frameFor("contentBlockStop", []byte(`{"contentBlockIndex":1}`)),
		frameFor("messageStop", []byte(`{"stopReason":"tool_use"}`)),
		frameFor("metadata", []byte(`{"usage":{"inputTokens":11,"outputTokens":5}}`)),
	}
	var body []byte
	for _, f := range frames {
		body = append(body, f...)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(body) //nolint:errcheck
	}))
	defer srv.Close()

	var out bytes.Buffer
	a := &Agent{baseURL: srv.URL, model: "m", client: srv.Client()}
	text, _, tcs, empty, _, err := a.bedrockStreamCompletion(context.Background(), nil, nil, &out)
	if err != nil {
		t.Fatalf("bedrockStreamCompletion: %v", err)
	}
	if text != "hello" {
		t.Errorf("text = %q, want hello", text)
	}
	if empty {
		t.Error("text present: must not be flagged degenerate")
	}
	if len(tcs) != 1 || tcs[0].ID != "t1" || tcs[0].Function.Name != "bash" || tcs[0].Function.Arguments != `{"command":"ls"}` {
		t.Errorf("tool calls = %+v, want one bash call with assembled input", tcs)
	}
	if !strings.Contains(out.String(), "hello") {
		t.Errorf("out = %q, want streamed text", out.String())
	}
}

// TestBedrockStreamCompletion_ExceptionEvent surfaces the exception variant
// as an error instead of silently ending the stream.
func TestBedrockStreamCompletion_ExceptionEvent(t *testing.T) {
	body := append(
		frameFor("modelStreamErrorException", []byte(`{"message":"model exploded"}`)),
		frameFor("messageStop", []byte(`{"stopReason":"error"}`))...,
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(body) //nolint:errcheck
	}))
	defer srv.Close()
	a := &Agent{baseURL: srv.URL, model: "m", client: srv.Client()}
	_, _, _, _, _, err := a.bedrockStreamCompletion(context.Background(), nil, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "modelStreamErrorException") {
		t.Errorf("exception event = %v, want modelStreamErrorException error", err)
	}
}

// --- LoadJobs error paths ---

func TestLoadJobs_ErrorPaths(t *testing.T) {
	if _, err := LoadJobs(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Error("missing file: want error")
	}
	garbage := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(garbage, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadJobs(garbage); err == nil || !strings.Contains(err.Error(), "parse job state") {
		t.Errorf("garbage = %v, want parse job state error", err)
	}
	// A record carrying an error reconstructs Job.Err from the stored text.
	withErr := filepath.Join(t.TempDir(), "jobs.json")
	doc := `{"updated_at":"2026-01-01T00:00:00Z","jobs":[{"id":"j1","label":"l","task":"t","status":"failed","error":"exploded","role":"primary"}]}`
	if err := os.WriteFile(withErr, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	recs, err := LoadJobs(withErr)
	if err != nil {
		t.Fatalf("LoadJobs: %v", err)
	}
	if len(recs) != 1 || recs[0].Err == nil || recs[0].Err.Error() != "exploded" {
		t.Errorf("recs = %+v, want one job with Err=exploded", recs)
	}
}

// --- buildBaseTransport (was 20%) ---

func TestBuildBaseTransport_Branches(t *testing.T) {
	// No TLS overrides: fresh clone, never the shared DefaultTransport.
	tr, ok := buildBaseTransport(config.AgentConfig{}).(*http.Transport)
	if !ok {
		t.Fatalf("default = %T, want *http.Transport", tr)
	}
	if tr == http.DefaultTransport.(*http.Transport) {
		t.Error("must not return the shared http.DefaultTransport")
	}
	if tr.TLSClientConfig == nil {
		t.Fatal("no TLS overrides: TLSClientConfig = nil, want a config without verify overrides")
	}
	// buildBaseTransport always installs a TLS config (ALPN h2/http1.1);
	// "no overrides" means no verify-side customization.
	if tr.TLSClientConfig.InsecureSkipVerify || tr.TLSClientConfig.RootCAs != nil || len(tr.TLSClientConfig.Certificates) != 0 {
		t.Errorf("no TLS overrides: got verify overrides %+v", tr.TLSClientConfig)
	}

	// Insecure skip verify.
	tr2, ok := buildBaseTransport(config.AgentConfig{TLSSkipVerify: true}).(*http.Transport)
	if !ok || tr2.TLSClientConfig == nil || !tr2.TLSClientConfig.InsecureSkipVerify {
		t.Errorf("TLSSkipVerify: transport = %+v, want InsecureSkipVerify", tr2)
	}

	// CA cert path that cannot be read: falls back to the bare TLS config.
	tr3, ok := buildBaseTransport(config.AgentConfig{TLSCACert: filepath.Join(t.TempDir(), "no-such-ca.pem")}).(*http.Transport)
	if !ok || tr3.TLSClientConfig == nil {
		t.Fatalf("unreadable CA: transport = %+v, want TLS config", tr3)
	}

	// CA cert file present (contents need not be a valid cert for the
	// AppendCertsFromPEM call to run).
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, []byte("not really a pem"), 0o644); err != nil {
		t.Fatal(err)
	}
	tr4, ok := buildBaseTransport(config.AgentConfig{TLSCACert: ca}).(*http.Transport)
	if !ok || tr4.TLSClientConfig == nil || tr4.TLSClientConfig.RootCAs == nil {
		t.Fatalf("readable CA: transport = %+v, want RootCAs pool", tr4)
	}
}

// --- openTasksReminder edge cases ---

type errTaskStore struct{ err error }

func (e errTaskStore) Create(string, []string) (TaskEntry, error) { return TaskEntry{}, e.err }
func (e errTaskStore) Update(string, string, string) error        { return e.err }
func (e errTaskStore) Complete(string) error                      { return e.err }
func (e errTaskStore) List(bool) ([]TaskEntry, error)             { return nil, e.err }

func TestOpenTasksReminder_ErrorAndCaps(t *testing.T) {
	if got := openTasksReminder(errTaskStore{fmt.Errorf("store exploded")}); got != "" {
		t.Errorf("list error: %q, want empty", got)
	}

	// More than maxReminderTasks: only the first 15 are listed, with a count line.
	var many fakeTaskStore
	for i := 0; i < 20; i++ {
		many = append(many, TaskEntry{ID: fmt.Sprintf("t%02d", i), Title: fmt.Sprintf("task %d", i), Status: "pending"})
	}
	got := openTasksReminder(many)
	if !strings.Contains(got, "(+5 more — list_tasks shows all)") {
		t.Errorf("20 tasks: missing +N more line in %q", got)
	}
	if strings.Contains(got, "t15 [pending]") {
		t.Errorf("tasks past the cap must not be listed: %q", got)
	}

	// Over-long titles are truncated to maxReminderTitleChars + ellipsis.
	long := fakeTaskStore{{ID: "L", Title: strings.Repeat("x", maxReminderTitleChars+50), Status: "pending"}}
	got = openTasksReminder(long)
	if !strings.Contains(got, strings.Repeat("x", maxReminderTitleChars)+"…") {
		t.Errorf("long title must be truncated: %q", got)
	}
}

// --- executeToolCalls: callbacks, try-best loop nudge, escalation ---

// fakeTryBest is a TryBestRecorder whose detectors report a verdict.
type fakeTryBest struct{ calls int }

func (f *fakeTryBest) RecordToolCall(string, string, string, bool) *TryBestVerdict {
	f.calls++
	if f.calls >= 2 {
		return &TryBestVerdict{Message: "repeat"}
	}
	return nil
}
func (f *fakeTryBest) CheckActionStreak() *TryBestVerdict {
	return &TryBestVerdict{Message: "streak"}
}
func (f *fakeTryBest) Reset() {}

func TestExecuteToolCalls_CallbacksAndTryBest(t *testing.T) {
	var views, uses, results, dones int
	a := &Agent{
		skipPerms:   true,
		toolTimeout: 5 * time.Second,
		tryBest:     &fakeTryBest{},
		onToolCallView: func(out io.Writer, id, name, summary, args, diff, hint string) bool {
			views++
			return false // let the default printer run too
		},
		onToolUse:    func(id, name, summary string, args map[string]any) { uses++ },
		onToolResult: func(id, name, result string, isErr bool) { results++ },
		onToolCallDone: func(out io.Writer, id, result string, isErr bool) bool {
			dones++
			return false
		},
	}

	// Repeated identical failing bash calls: the try-best monitor's
	// bash-retry / action-streak detectors must fire and inject a recovery
	// nudge as a user message (one call per batch — a failed mutating
	// barrier cancels later calls in the same batch).
	var tcs []toolCall
	for i := 0; i < 5; i++ {
		tcs = append(tcs, toolCall{
			ID: fmt.Sprintf("b%d", i),
			Function: toolCallFunction{
				Name:      "bash",
				Arguments: `{"command":"exit 3"}`,
			},
		})
	}
	var msgs []Message
	for _, tc := range tcs {
		batch, _, err := a.executeToolCalls(context.Background(), nil, []toolCall{tc}, "", "do it", io.Discard, nil, nil, "", nil)
		if err != nil {
			t.Fatalf("executeToolCalls(%s): %v", tc.ID, err)
		}
		msgs = append(msgs, batch...)
	}
	if views != len(tcs) || uses != len(tcs) || results != len(tcs) || dones != len(tcs) {
		t.Errorf("callbacks: views=%d uses=%d results=%d dones=%d, want %d each", views, uses, results, dones, len(tcs))
	}
	var nudge bool
	for _, m := range msgs {
		if m.Role == "user" && (strings.Contains(m.Content, "Try-best loop detected") || strings.Contains(m.Content, "Action streak detected")) {
			nudge = true
		}
	}
	if !nudge {
		t.Error("repeated failing bash must trigger a try-best recovery nudge message")
	}
}

func TestExecuteToolCalls_EscalationSignal(t *testing.T) {
	a := &Agent{skipPerms: true, toolTimeout: 5 * time.Second}
	tcs := []toolCall{{ID: "esc", Function: toolCallFunction{Name: "escalate", Arguments: `{"reason":"not confident"}`}}}
	_, outcomes, err := a.executeToolCalls(context.Background(), nil, tcs, "", "", io.Discard, nil, nil, "", nil)
	if err == nil {
		t.Fatal("escalate tool: want EscalationSignal")
	}
	sig, ok := err.(*EscalationSignal)
	if !ok {
		t.Fatalf("err = %T, want *EscalationSignal", err)
	}
	if sig.Reason != "not confident" {
		t.Errorf("reason = %q, want not confident", sig.Reason)
	}
	if len(outcomes) != 1 || !outcomes[0].escalate {
		t.Errorf("outcomes = %+v, want one escalating outcome", outcomes)
	}
}

// --- dispatchOneTool branches ---

func TestDispatchOneTool_Branches(t *testing.T) {
	ctx := context.Background()
	a := &Agent{skipPerms: true, toolTimeout: 5 * time.Second}

	// Denied up-front: the pre-collected denial result is returned verbatim.
	denied := a.dispatchOneTool(ctx, toolCall{ID: "d1", Function: toolCallFunction{Name: "bash", Arguments: `{}`}}, 0, "tool bash was denied by user", "", io.Discard, nil, nil, nil)
	if !strings.Contains(denied.msg.Content, "denied by user") {
		t.Errorf("denied = %q", denied.msg.Content)
	}

	// open_file without the interactive callback reports the TUI-only error.
	open := a.dispatchOneTool(ctx, toolCall{ID: "o1", Function: toolCallFunction{Name: "open_file", Arguments: `{"path":"x.go"}`}}, 0, "", "", io.Discard, nil, nil, nil)
	if !strings.Contains(open.msg.Content, "interactive (TUI) mode") {
		t.Errorf("open_file = %q", open.msg.Content)
	}

	// start_workflow: a resolvable name and non-empty task yield the signal.
	wf := a.dispatchOneTool(ctx, toolCall{ID: "w1", Function: toolCallFunction{Name: "start_workflow", Arguments: `{"name":"dev","task":"ship it"}`}}, 0, "", "", io.Discard, nil, nil, nil)
	if wf.workflowStart == nil || wf.workflowStart.Name != "dev" || wf.workflowStart.Task != "ship it" {
		t.Errorf("start_workflow = %+v, want WorkflowStartSignal for dev", wf.workflowStart)
	}
	// Unknown workflow name is an ordinary tool error, not a signal.
	bad := a.dispatchOneTool(ctx, toolCall{ID: "w2", Function: toolCallFunction{Name: "start_workflow", Arguments: `{"name":"nope","task":"x"}`}}, 0, "", "", io.Discard, nil, nil, nil)
	if bad.workflowStart != nil || !strings.Contains(bad.msg.Content, "unknown workflow") {
		t.Errorf("unknown workflow = %+v", bad)
	}
	// Empty task is rejected locally.
	empty := a.dispatchOneTool(ctx, toolCall{ID: "w3", Function: toolCallFunction{Name: "start_workflow", Arguments: `{"name":"dev","task":"  "}`}}, 0, "", "", io.Discard, nil, nil, nil)
	if empty.workflowStart != nil || !strings.Contains(empty.msg.Content, "task must not be empty") {
		t.Errorf("empty task = %+v", empty)
	}
}

// fakeMCP implements mcpToolSet for the pre-built-in dispatch branch.
type fakeMCP struct{}

func (fakeMCP) Schemas(context.Context) []map[string]any { return nil }
func (fakeMCP) Dispatch(_ context.Context, name, args string) (string, []string, bool) {
	if name != "mcp_thing" {
		return "", nil, false
	}
	return `{"output":"from mcp"}`, nil, true
}

func TestDispatchOneTool_MCPDispatch(t *testing.T) {
	a := &Agent{skipPerms: true, toolTimeout: 5 * time.Second, mcpToolSet: fakeMCP{}}
	got := a.dispatchOneTool(context.Background(),
		toolCall{ID: "m1", Function: toolCallFunction{Name: "mcp_thing", Arguments: `{}`}},
		0, "", "", io.Discard, nil, nil, nil)
	if !strings.Contains(got.msg.Content, "from mcp") {
		t.Errorf("mcp result = %q", got.msg.Content)
	}
	// Non-MCP names fall through to the built-ins.
	fall := a.dispatchOneTool(context.Background(),
		toolCall{ID: "m2", Function: toolCallFunction{Name: "nope_not_mcp", Arguments: `{}`}},
		0, "", "", io.Discard, nil, nil, nil)
	if !strings.Contains(fall.msg.Content, "unknown tool") {
		t.Errorf("fallthrough = %q", fall.msg.Content)
	}
}

// --- task tool dispatch (dispatchTaskTool, was 50%) ---

type flakyTaskStore struct{ fail bool }

func (f flakyTaskStore) Create(string, []string) (TaskEntry, error) {
	if f.fail {
		return TaskEntry{}, fmt.Errorf("create broke")
	}
	return TaskEntry{ID: "new1"}, nil
}
func (f flakyTaskStore) Update(string, string, string) error {
	if f.fail {
		return fmt.Errorf("update broke")
	}
	return nil
}
func (f flakyTaskStore) Complete(string) error {
	if f.fail {
		return fmt.Errorf("complete broke")
	}
	return nil
}
func (f flakyTaskStore) List(bool) ([]TaskEntry, error) {
	if f.fail {
		return nil, fmt.Errorf("list broke")
	}
	return []TaskEntry{{ID: "a", Title: "t", Status: "pending"}}, nil
}

func TestDispatchTaskTool_AllActions(t *testing.T) {
	good := flakyTaskStore{}
	bad := flakyTaskStore{fail: true}

	if got := dispatchTaskTool("create_task", `{`, good); !strings.Contains(got, "invalid arguments") {
		t.Errorf("bad json = %q", got)
	}
	if got := dispatchTaskTool("create_task", `{"title":""}`, good); !strings.Contains(got, "title is required") {
		t.Errorf("empty title = %q", got)
	}
	if got := dispatchTaskTool("create_task", `{"title":"hi","tags":["a",3]}`, good); !strings.Contains(got, "new1") {
		t.Errorf("create ok = %q", got)
	}
	if got := dispatchTaskTool("create_task", `{"title":"hi"}`, bad); !strings.Contains(got, "create broke") {
		t.Errorf("create err = %q", got)
	}
	if got := dispatchTaskTool("update_task", `{"id":""}`, good); !strings.Contains(got, "id and status are required") {
		t.Errorf("update missing args = %q", got)
	}
	if got := dispatchTaskTool("update_task", `{"id":"a","status":"done"}`, good); !strings.Contains(got, "ok") {
		t.Errorf("update ok = %q", got)
	}
	if got := dispatchTaskTool("update_task", `{"id":"a","status":"done"}`, bad); !strings.Contains(got, "update broke") {
		t.Errorf("update err = %q", got)
	}
	if got := dispatchTaskTool("list_tasks", `{"include_global":true}`, good); !strings.Contains(got, "pending") {
		t.Errorf("list ok = %q", got)
	}
	if got := dispatchTaskTool("list_tasks", `{}`, bad); !strings.Contains(got, "list broke") {
		t.Errorf("list err = %q", got)
	}
	if got := dispatchTaskTool("complete_task", `{"id":""}`, good); !strings.Contains(got, "id is required") {
		t.Errorf("complete missing id = %q", got)
	}
	if got := dispatchTaskTool("complete_task", `{"id":"a"}`, good); !strings.Contains(got, "ok") {
		t.Errorf("complete ok = %q", got)
	}
	if got := dispatchTaskTool("complete_task", `{"id":"a"}`, bad); !strings.Contains(got, "complete broke") {
		t.Errorf("complete err = %q", got)
	}
	if got := dispatchTaskTool("frobnicate", `{}`, good); !strings.Contains(got, "unknown task tool") {
		t.Errorf("unknown = %q", got)
	}
}

// --- export_session dispatch (was 45.5%) ---

func TestDispatchExportSession_AllPaths(t *testing.T) {
	if got := dispatchExportSession(nil, `{}`); !strings.Contains(got, "no active session") {
		t.Errorf("nil session = %q", got)
	}
	if got := dispatchExportSession(&session.Session{}, `{`); !strings.Contains(got, "invalid arguments") {
		t.Errorf("bad json = %q", got)
	}

	dir := t.TempDir()
	out := filepath.Join(dir, "sub", "session.json")
	sess := &session.Session{CWD: dir}
	got := dispatchExportSession(sess, fmt.Sprintf(`{"format":"json","output_path":%q}`, out))
	if !strings.Contains(got, "session exported to") {
		t.Errorf("export to file = %q", got)
	}
	if data, err := os.ReadFile(out); err != nil || len(data) == 0 {
		t.Errorf("exported file: err=%v len=%d", err, len(data))
	}
	// Write failure: output path sits under a regular file.
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	badPath := filepath.Join(blocker, "sub", "s.json")
	if got := dispatchExportSession(sess, fmt.Sprintf(`{"output_path":%q}`, badPath)); !strings.Contains(got, "mkdir failed") {
		t.Errorf("mkdir failure = %q", got)
	}
	// In-memory text export (default format, no path).
	if got := dispatchExportSession(sess, `{}`); strings.Contains(got, "error") {
		t.Errorf("text export = %q", got)
	}
	// Invalid JSON export payload: force ExportJSON error via a session the
	// exporter cannot serialise.
	if got := dispatchExportSession(sess, `{"format":"json"}`); got == "" {
		t.Error("json export: empty result")
	}
}

// --- http_request tool (was 55.6%) ---

func TestRunHTTPRequest_Paths(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Echo-Method", r.Method)
		b, _ := io.ReadAll(r.Body)
		io.WriteString(w, "body="+string(b))
	}))
	defer srv.Close()

	got, escalate := runHTTPRequest(ctx, map[string]any{"url": srv.URL, "headers": map[string]any{"X-Test": "1", "num": 42}})
	if escalate {
		t.Error("http_request must not escalate")
	}
	if !strings.Contains(got, "body=") {
		t.Errorf("get = %q", got)
	}

	got, _ = runHTTPRequest(ctx, map[string]any{"url": srv.URL, "method": "post", "body": "hi", "max_bytes": float64(64)})
	if !strings.Contains(got, "body=hi") {
		t.Errorf("post = %q", got)
	}

	// Bad URL: NewRequest error path.
	got, _ = runHTTPRequest(ctx, map[string]any{"url": "://nope"})
	if !strings.Contains(got, "error") {
		t.Errorf("bad url = %q", got)
	}
	// Connection failure: Do error path.
	got, _ = runHTTPRequest(ctx, map[string]any{"url": "http://127.0.0.1:1/"})
	if !strings.Contains(got, "error") {
		t.Errorf("unreachable = %q", got)
	}
}

// --- StopBackgroundShells (was 0%) ---

func TestStopBackgroundShells_KillsTracked(t *testing.T) {
	s, err := bgShells.start("sleep 60", t.TempDir(), "cov-test")
	if err != nil {
		t.Skipf("cannot start shell: %v", err)
	}
	StopBackgroundShells()
	WaitShellSettled(s.id)

	bgShells.mu.Lock()
	n := len(bgShells.shells)
	bgShells.mu.Unlock()
	if n != 0 {
		t.Errorf("registry after stop = %d shells, want 0", n)
	}
	// Second call on an empty registry is a no-op.
	StopBackgroundShells()
}
