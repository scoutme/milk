package config

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// ApplyLocalOverlay merges a project-local config overlay (raw JSON bytes)
// over the loaded global config and returns the effective config.
//
// Semantics are JSON Merge Patch (RFC 7386) — the shape the docs have always
// promised ("deep-merged; unset fields keep inheriting from global"):
//
//   - keys absent from the overlay inherit the global value;
//   - keys present replace the global value, recursively for objects
//     (a partial "otel" block patches, never resets, the global block);
//   - an explicit null clears the field (back to its zero value);
//   - scalars and non-object values replace wholesale.
//
// The agents and mcp_servers arrays are the one deliberate deviation: RFC 7386
// would replace the whole array, but a project overlay typically restates ONE
// agent entry (often partially), and wholesale replacement reset every
// unmentioned field to a code default — the class of footgun behind issue
// #475 (an overlay-added agent invisible to /agent switch) and the tool_search
// smoke that silently lost its overlay settings. Both arrays therefore merge
// name-wise: same-name entries merge recursively, overlay-only entries append,
// global-only entries keep. An explicit null on an entry clears it.
//
// The overlay is applied at every load site (LoadWithLocalIn and the config
// file watcher), so hot reloads and cold starts see identical semantics.
// DeepMerge, the older typed merge, is no longer on any load path — see its
// doc comment.
func ApplyLocalOverlay(global Config, localData []byte) (Config, error) {
	gJSON, err := json.Marshal(global)
	if err != nil {
		return global, fmt.Errorf("marshaling global config: %w", err)
	}
	base, err := decodeOverlayJSON(gJSON)
	if err != nil {
		return global, fmt.Errorf("marshaling global config: %w", err)
	}
	patch, err := decodeOverlayJSON(localData)
	if err != nil {
		return global, err
	}
	mergedJSON, err := json.Marshal(mergePatch(base, patch))
	if err != nil {
		return global, fmt.Errorf("applying local overlay: %w", err)
	}
	// Unmarshal into a zero Config, NOT a copy of global and NOT defaults():
	// the patched document already carries every non-defaulted global value
	// (it is built from global's own marshaled content), while encoding/json
	// leaves scalar fields untouched when it meets an explicit null — only a
	// zero base makes "null clears" actually clear. Re-applying defaults()
	// here would reintroduce the very contamination this function exists to
	// prevent.
	var merged Config
	if err := json.Unmarshal(mergedJSON, &merged); err != nil {
		return global, fmt.Errorf("applying local overlay: %w", err)
	}
	return merged, nil
}

// decodeOverlayJSON parses one overlay document with number preservation, so
// numeric literals round-trip exactly (no float64 reformatting of large token
// counts). Trailing content after the top-level value is rejected, matching
// encoding/json.Unmarshal's strictness that load paths relied on before.
func decodeOverlayJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, fmt.Errorf("invalid character after top-level JSON value")
	}
	return v, nil
}

// mergePatch implements RFC 7386 JSON Merge Patch with name-wise array
// merging for agents and mcp_servers (see ApplyLocalOverlay).
func mergePatch(dst, src any) any {
	sm, srcIsObj := src.(map[string]any)
	if !srcIsObj {
		// Scalars, arrays (other keys), and null replace wholesale
		// (null → nil, which unmarshals to the field's zero value).
		return src
	}
	dm, _ := dst.(map[string]any)
	out := make(map[string]any, len(dm)+len(sm))
	for k, v := range dm {
		out[k] = v
	}
	for k, v := range sm {
		if k == "agents" || k == "mcp_servers" {
			out[k] = mergeNamedArray(dm[k], v)
			continue
		}
		out[k] = mergePatch(dm[k], v)
	}
	return out
}

// mergeNamedArray merges two JSON arrays of {"name": …} objects name-wise:
// same-name entries merge recursively, overlay-only entries append,
// global-only entries keep. Values that aren't arrays of objects fall back to
// replace semantics (the overlay value wins) instead of erroring.
func mergeNamedArray(dst, src any) any {
	srcArr, ok := src.([]any)
	if !ok {
		return src
	}
	dstArr, ok := dst.([]any)
	if !ok {
		return srcArr
	}
	idx := make(map[string]int, len(dstArr))
	for i, e := range dstArr {
		if m, isObj := e.(map[string]any); isObj {
			if n, isStr := m["name"].(string); isStr {
				if _, dup := idx[n]; !dup {
					idx[n] = i
				}
			}
		}
	}
	out := make([]any, len(dstArr), len(dstArr)+len(srcArr))
	copy(out, dstArr)
	for _, e := range srcArr {
		m, isObj := e.(map[string]any)
		if !isObj {
			out = append(out, e)
			continue
		}
		n, _ := m["name"].(string)
		if i, hit := idx[n]; hit {
			// Merge against out[i] (not dstArr[i]) so repeated same-name
			// overlay entries accumulate instead of clobbering each other.
			out[i] = mergePatch(out[i], m)
			continue
		}
		out = append(out, e)
	}
	return out
}
