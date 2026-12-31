package local

import (
	"errors"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/workflow"
)

// withEmptyWorkflowRegistry swaps the loadWorkflowRegistry seam so the
// registry is empty (no built-ins, no user files) for the duration of fn.
func withEmptyWorkflowRegistry(t *testing.T, fn func()) {
	t.Helper()
	orig := loadWorkflowRegistry
	t.Cleanup(func() { loadWorkflowRegistry = orig })
	loadWorkflowRegistry = func() (*workflow.Registry, []error) {
		return &workflow.Registry{}, nil
	}
	fn()
}

func startWorkflowNameProp(t *testing.T, tools []map[string]any) map[string]any {
	t.Helper()
	for _, s := range tools {
		if toolName(s) != "start_workflow" {
			continue
		}
		fn, _ := s["function"].(map[string]any)
		params, _ := fn["parameters"].(map[string]any)
		props, _ := params["properties"].(map[string]any)
		prop, _ := props["name"].(map[string]any)
		return prop
	}
	t.Fatal("start_workflow tool not found in schemas()")
	return nil
}

// TestSchemas_StartWorkflowEmptyRegistryOmitsEnum is the regression for the
// strict-server 500: an empty "enum" is invalid JSON Schema (draft 6+:
// "enum must be a non-empty array") and strict OpenAI-compatible backends
// (llama.cpp's) reject the ENTIRE request, making the agent unusable. With
// no workflows registered the enum key must be absent, and the description
// must say so.
func TestSchemas_StartWorkflowEmptyRegistryOmitsEnum(t *testing.T) {
	withEmptyWorkflowRegistry(t, func() {
		tools := schemas(nil, "", nil, nil, nil, nil)
		prop := startWorkflowNameProp(t, tools)
		if _, has := prop["enum"]; has {
			t.Errorf("empty registry must omit the enum key, got %v", prop["enum"])
		}
		for _, s := range tools {
			if toolName(s) != "start_workflow" {
				continue
			}
			fn, _ := s["function"].(map[string]any)
			desc, _ := fn["description"].(string)
			if !strings.Contains(desc, "No workflows are currently registered.") {
				t.Errorf("description must state the empty registry, got %q", desc)
			}
		}
	})
}

// TestSchemas_StartWorkflowEnumPresentWhenRegistryNonEmpty mirrors the
// regression from the other side: with names registered, the enum must be
// there and match the registry.
func TestSchemas_StartWorkflowEnumPresentWhenRegistryNonEmpty(t *testing.T) {
	orig := loadWorkflowRegistry
	t.Cleanup(func() { loadWorkflowRegistry = orig })
	// The real registry on any machine with the embedded definitions has the
	// built-ins; use it rather than fabricating one (Registry's map is private).
	loadWorkflowRegistry = workflow.LoadRegistry
	reg, _ := workflow.LoadRegistry()
	if len(reg.Names()) == 0 {
		t.Skip("no workflows registered on this machine — nothing to assert")
	}
	tools := schemas(nil, "", nil, nil, nil, nil)
	prop := startWorkflowNameProp(t, tools)
	enum, ok := prop["enum"].([]string)
	if !ok {
		t.Fatalf("non-empty registry must set the enum, got %T %v", prop["enum"], prop["enum"])
	}
	if len(enum) != len(reg.Names()) {
		t.Errorf("enum %v != registry %v", enum, reg.Names())
	}
}

// TestWorkflowRegistryNames_LoadErrorsDoNotBreakSchema verifies registry
// load errors are tolerated (the schema still builds from whatever loaded)
// and logged — the dispatch-path log never fires when a strict server
// rejects the request before any tool call, so the schema-build path is the
// only place the failure becomes visible.
func TestWorkflowRegistryNames_LoadErrorsDoNotBreakSchema(t *testing.T) {
	orig := loadWorkflowRegistry
	t.Cleanup(func() { loadWorkflowRegistry = orig })
	loadWorkflowRegistry = func() (*workflow.Registry, []error) {
		return &workflow.Registry{}, []error{errors.New("built-in dev.yaml: validate: stages required")}
	}
	if got := workflowRegistryNames(); len(got) != 0 {
		t.Errorf("want empty names under a failed load, got %v", got)
	}
}

// TestSanitizeEmptyEnums pins the hardening pass: empty enum arrays of
// either element type are dropped at any nesting depth, non-empty enums and
// every other key survive untouched.
func TestSanitizeEmptyEnums(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"emptyStrings": map[string]any{"type": "string", "enum": []string{}},
			"emptyAny":     map[string]any{"type": "string", "enum": []any{}},
			"kept":         map[string]any{"type": "string", "enum": []string{"a"}},
			"keptAny":      map[string]any{"type": "string", "enum": []any{"a", "b"}},
			"other":        map[string]any{"const": ""},
		},
		"anyItems": []any{
			map[string]any{"enum": []string{}},
			map[string]any{"enum": []string{"x"}},
		},
		"mapItems": []map[string]any{
			{"enum": []string{}},
		},
	}
	out := sanitizeEmptyEnums(schema).(map[string]any)
	props := out["properties"].(map[string]any)
	for _, gone := range []string{"emptyStrings", "emptyAny"} {
		m := props[gone].(map[string]any)
		if _, has := m["enum"]; has {
			t.Errorf("%s: empty enum survived", gone)
		}
		if m["type"] != "string" {
			t.Errorf("%s: sibling keys must survive, got %v", gone, m)
		}
	}
	for _, kept := range []string{"kept", "keptAny"} {
		m := props[kept].(map[string]any)
		if _, has := m["enum"]; !has {
			t.Errorf("%s: non-empty enum was dropped", kept)
		}
	}
	anyItems := out["anyItems"].([]any)
	if _, has := anyItems[0].(map[string]any)["enum"]; has {
		t.Error("empty enum inside []any item survived")
	}
	if _, has := anyItems[1].(map[string]any)["enum"]; !has {
		t.Error("non-empty enum inside []any item was dropped")
	}
	mapItems := out["mapItems"].([]map[string]any)
	if _, has := mapItems[0]["enum"]; has {
		t.Error("empty enum inside nested []map[string]any survived")
	}
	if out["type"] != "object" {
		t.Error("non-schema keys must survive")
	}
}

// TestSchemas_NoEmptyEnumAnywhere is the end-to-end invariant on the real
// schema output: whatever the registry state and whatever the tool source,
// no outgoing schema may carry an empty enum — strict servers 500 on those.
func TestSchemas_NoEmptyEnumAnywhere(t *testing.T) {
	withEmptyWorkflowRegistry(t, func() {
		tools := schemas(nil, "/tmp", nil, nil, nil, nil)
		var walk func(v any, path string)
		walk = func(v any, path string) {
			switch node := v.(type) {
			case map[string]any:
				for k, val := range node {
					if k == "enum" {
						switch arr := val.(type) {
						case []any:
							if len(arr) == 0 {
								t.Errorf("empty enum at %s.%s", path, k)
							}
						case []string:
							if len(arr) == 0 {
								t.Errorf("empty enum at %s.%s", path, k)
							}
						}
					}
					walk(val, path+"."+k)
				}
			case []any:
				for _, val := range node {
					walk(val, path)
				}
			case []map[string]any:
				for _, val := range node {
					walk(val, path)
				}
			}
		}
		walk(tools, "tools")
	})
}
