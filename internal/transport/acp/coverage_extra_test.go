package acp

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/agent/local"
	"github.com/scoutme/milk/internal/workflow"
)

func TestBlockConstructorsAndMarkers(t *testing.T) {
	a := AudioBlock("QUJD", "audio/wav")
	if a.Type != "audio" || a.Data != "QUJD" || a.MimeType != "audio/wav" {
		t.Errorf("AudioBlock = %+v", a)
	}
	r := ResourceLinkBlock(Resource{URI: "file:///x", Name: "x"})
	if r.Type != "resource_link" || r.Resource == nil || r.Resource.URI != "file:///x" {
		t.Errorf("ResourceLinkBlock = %+v", r)
	}
	ti := TerminalItem(TerminalID("term-1"))
	if ti.Type != "terminal" || ti.TerminalID == nil || *ti.TerminalID != "term-1" {
		t.Errorf("TerminalItem = %+v", ti)
	}
	// NOTE: AudioBlock/ResourceLinkBlock/TerminalItem are content/terminal
	// variants, NOT SessionUpdate variants — they deliberately do not carry
	// the isSessionUpdate marker (the SessionUpdate union covers the
	// session/update notification payloads only).
}

func TestChunkAndStateConstructors(t *testing.T) {
	m := AgentMessageChunk("msg-1", "hello")
	if m.SessionUpdate != "agent_message_chunk" || m.Content.Text != "hello" {
		t.Errorf("AgentMessageChunk = %+v", m)
	}
	th := AgentThoughtChunk("msg-1", "thinking")
	if th.SessionUpdate != "agent_thought_chunk" || th.Content.Text != "thinking" {
		t.Errorf("AgentThoughtChunk = %+v", th)
	}
	m.isSessionUpdate()
	th.isSessionUpdate()

	running := RunningState()
	if running.State != SessionStateRunning || running.StopReason != "" {
		t.Errorf("RunningState = %+v", running)
	}
	idle := IdleState(StopReasonEndTurn)
	if idle.State != SessionStateIdle || idle.StopReason != StopReasonEndTurn {
		t.Errorf("IdleState = %+v", idle)
	}
	ra := RequiresActionState()
	if ra.State != SessionStateRequiresAction {
		t.Errorf("RequiresActionState = %+v", ra)
	}
	running.isSessionUpdate()
	idle.isSessionUpdate()
	ra.isSessionUpdate()
}

func TestPermissionOutcomeAllow(t *testing.T) {
	opts := []PermissionOption{
		{OptionID: "once", Kind: PermissionAllowOnce},
		{OptionID: "always", Kind: PermissionAllowAlways},
		{OptionID: "deny", Kind: PermissionRejectOnce},
	}
	if !(PermissionOutcome{OptionID: "once"}).Allow(opts) {
		t.Error("allow_once must be an allow kind")
	}
	if !(PermissionOutcome{OptionID: "always"}).Allow(opts) {
		t.Error("allow_always must be an allow kind")
	}
	if (PermissionOutcome{OptionID: "deny"}).Allow(opts) {
		t.Error("reject must not be an allow kind")
	}
	if (PermissionOutcome{OptionID: "ghost"}).Allow(opts) {
		t.Error("unknown option must not be an allow kind")
	}
	if (PermissionOutcome{}).Allow(nil) {
		t.Error("no options must not allow")
	}
}

func TestACPHostNotifyStateAndPermission(t *testing.T) {
	fc := &fakeConn{}
	h := NewACPHost(fc, "sess-1")

	h.Notify(NotificationExt(NotificationPayload{ID: "x", Body: "b"}))
	h.State(IdleState(StopReasonEndTurn))
	if n := fc.sent(); len(n) != 2 || n[1].Method != MethodSessionUpdate {
		t.Fatalf("notifications = %+v", n)
	}

	// v2 selected outcome.
	fc.respond = func(method string, params any) (any, error) {
		return RequestPermissionResponse{Outcome: RequestPermissionOutcome{Outcome: "selected", OptionID: "once"}}, nil
	}
	out, err := h.RequestPermission(context.Background(), PermissionRequest{Title: "t", Options: []PermissionOption{{OptionID: "once"}}})
	if err != nil || out.OptionID != "once" || out.Cancelled {
		t.Fatalf("selected: (%+v, %v)", out, err)
	}

	// v2 cancelled outcome.
	fc.respond = func(method string, params any) (any, error) {
		return RequestPermissionResponse{Outcome: RequestPermissionOutcome{Outcome: "cancelled"}}, nil
	}
	out, err = h.RequestPermission(context.Background(), PermissionRequest{Title: "t"})
	if err != nil || !out.Cancelled || out.Outcome != "cancelled" {
		t.Fatalf("cancelled: (%+v, %v)", out, err)
	}

	// Transport error → cancelled + error.
	fc.respond = func(method string, params any) (any, error) { return nil, errors.New("boom") }
	if out, err := h.RequestPermission(context.Background(), PermissionRequest{Title: "t"}); err == nil || !out.Cancelled {
		t.Fatalf("error path: (%+v, %v)", out, err)
	}

	// v1 wire shape (ToolCall synthesized when no ToolCallID).
	h.V1 = true
	fc.respond = func(method string, params any) (any, error) {
		return RequestPermissionResponse{Outcome: RequestPermissionOutcome{Outcome: "selected", OptionID: "a"}}, nil
	}
	if out, err := h.RequestPermission(context.Background(), PermissionRequest{Title: "title", ToolCallID: ""}); err != nil || out.OptionID != "a" {
		t.Fatalf("v1: (%+v, %v)", out, err)
	}
	reqs := fc.requested()
	last := reqs[len(reqs)-1]
	body := jsonBody(t, last.Params)
	if body["sessionId"] == nil || body["toolCall"] == nil {
		t.Fatalf("v1 params missing toolCall: %v", body)
	}
}

func TestMapperUpdatesPlanTerminalCommands(t *testing.T) {
	m := Mapper{Session: "s1"}
	ns := m.Updates(AgentMessageChunk("m", "hi"), RunningState())
	if len(ns) != 2 {
		t.Fatalf("Updates = %d notifications", len(ns))
	}
	for _, n := range ns {
		if n.Method != MethodSessionUpdate || n.JSONRPC != "2.0" {
			t.Errorf("notification = %+v", n)
		}
	}

	plan := m.WorkflowPlan(&workflow.State{WorkflowName: "wf", Sprint: 1}, false)
	if plan.Method != MethodSessionUpdate {
		t.Errorf("WorkflowPlan method = %q", plan.Method)
	}
	term := m.Terminal(AgentMessageChunk("m", "term output"))
	if term.Method != MethodSessionUpdate {
		t.Errorf("Terminal method = %q", term.Method)
	}
	cmds := m.Commands([]AvailableCommand{{Name: "think", Description: "d"}})
	if cmds.Method != MethodSessionUpdate {
		t.Errorf("Commands method = %q", cmds.Method)
	}
}

func TestBackgroundJobCallBranches(t *testing.T) {
	running := BackgroundJobCall(local.Job{ID: "j1", Label: "task", Task: "do it", Model: "m", Role: "local", Status: local.JobRunning})
	if running.Status != ToolCallInProgress || running.RawOutput != nil {
		t.Errorf("running job = %+v", running)
	}
	done := BackgroundJobCall(local.Job{ID: "j2", Label: "t", Status: local.JobCompleted, Result: "ok"})
	if done.Status != ToolCallCompleted {
		t.Errorf("completed status = %q", done.Status)
	}
	if done.RawOutput == nil {
		t.Error("completed job must carry a result")
	}
	failed := BackgroundJobCall(local.Job{ID: "j3", Label: "t", Status: local.JobFailed, Err: errors.New("nope")})
	if failed.Status != ToolCallFailed || failed.RawOutput == nil {
		t.Errorf("failed job = %+v", failed)
	}
	unknown := BackgroundJobCall(local.Job{ID: "j4", Label: "t", Status: local.JobStatus("mystery")})
	if unknown.Status != ToolCallPending {
		t.Errorf("unknown status = %q, want pending", unknown.Status)
	}
}

func TestConfigStateSetThinkAndValidate(t *testing.T) {
	c := NewConfigState([]SessionConfigOption{ThinkOption(true)}, nil)
	if err := c.SetThink(false); err != nil {
		t.Fatalf("SetThink: %v", err)
	}
	opts := c.Options()
	if len(opts) != 1 || opts[0].CurrentValue != false {
		t.Errorf("options after SetThink = %+v", opts)
	}
	if _, ok := opts[0].BoolValue(); !ok {
		t.Error("BoolValue must report ok for a boolean option")
	}

	// SelectValue: string and value-id forms, plus the miss. It reads
	// CurrentValue only (the Options list is display data).
	sel := SessionConfigOption{Type: ConfigTypeSelect, Options: []SessionConfigSelectOption{{Value: "a"}}}
	sel.CurrentValue = "a"
	if v, ok := sel.SelectValue(); !ok || v != "a" {
		t.Errorf("SelectValue string form = (%q, %v)", v, ok)
	}
	sel.CurrentValue = SessionConfigValueID("b")
	if v, ok := sel.SelectValue(); !ok || v != "b" {
		t.Errorf("SelectValue value-id form = (%q, %v)", v, ok)
	}
	sel.CurrentValue = 42
	if _, ok := sel.SelectValue(); ok {
		t.Error("non-string SelectValue must report !ok")
	}

	// validateConfigValue error branches.
	boolOpt := SessionConfigOption{ConfigID: ConfigIDThink, Type: ConfigTypeBoolean}
	if err := validateConfigValue(boolOpt, SetSessionConfigOptionRequest{Type: "id"}); err == nil {
		t.Error("boolean with type id must fail")
	}
	if err := validateConfigValue(boolOpt, SetSessionConfigOptionRequest{Type: "boolean", Value: "nope"}); err == nil {
		t.Error("boolean with non-bool value must fail")
	}
	selOpt := SessionConfigOption{ConfigID: ConfigIDAgent, Type: ConfigTypeSelect, Options: []SessionConfigSelectOption{{Value: "a"}}}
	if err := validateConfigValue(selOpt, SetSessionConfigOptionRequest{Type: "boolean", Value: true}); err == nil {
		t.Error("select with type boolean must fail")
	}
	if err := validateConfigValue(selOpt, SetSessionConfigOptionRequest{Type: "id", Value: "zz"}); err == nil {
		t.Error("select with undeclared value must fail")
	}
	if err := validateConfigValue(selOpt, SetSessionConfigOptionRequest{Type: "id", Value: "a"}); err != nil {
		t.Errorf("select with declared value: %v", err)
	}
	// toValueID default branch + normalizeConfigValue select branch.
	if got := toValueID(7); got != "7" {
		t.Errorf("toValueID(7) = %q", got)
	}
	if got := normalizeConfigValue(selOpt, SetSessionConfigOptionRequest{Value: SessionConfigValueID("a")}); got != "a" {
		t.Errorf("normalize select = %v", got)
	}
	if got := normalizeConfigValue(boolOpt, SetSessionConfigOptionRequest{Value: true}); got != true {
		t.Errorf("normalize boolean = %v", got)
	}
}

func TestSetThinkUsesSetterAndReportsErrors(t *testing.T) {
	called := false
	c := NewConfigState([]SessionConfigOption{ThinkOption(true)}, map[SessionConfigID]ConfigSetter{
		ConfigIDThink: func(v any) error { called = true; return nil },
	})
	if err := c.SetThink(true); err != nil {
		t.Fatalf("SetThink: %v", err)
	}
	if !called {
		t.Error("setter not invoked")
	}
	// Setter error propagates.
	c2 := NewConfigState([]SessionConfigOption{ThinkOption(true)}, map[SessionConfigID]ConfigSetter{
		ConfigIDThink: func(v any) error { return errors.New("setter failed") },
	})
	if err := c2.SetThink(true); err == nil || !strings.Contains(err.Error(), "setter failed") {
		t.Errorf("setter error = %v", err)
	}
}
