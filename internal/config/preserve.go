package config

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
)

// writeConfigFilePreserving locks the path, re-injects config keys the running
// Config type does not know about (see PreserveUnknownKeys), then writes.
//
// This is the typed save path (Save, SaveLocalIn): a config file written by a
// NEWER milk version keeps its unknown keys when an older version loads and
// re-saves it — forward compatibility for the one file users hand-edit.
//
// Deliberately NOT used by: SaveEmptyConfigIn (bootstraps a fresh file —
// nothing exists to preserve), the init wizard's rebuild (a destructive reset
// is the documented intent), or the bookkeeping patch (already map-based: it
// never drops keys, and refuses to write over an unparsable file).
//
// The prev read happens under the same lock as the write (no TOCTOU window
// against another process's save).
func writeConfigFilePreserving(path string, data []byte, kind string, withBackup bool) error {
	release, err := lockConfig(path)
	if err != nil {
		emitSaveEvent(SaveEvent{Kind: "refused", Path: path, Bytes: len(data), Err: err})
		return err
	}
	defer release()
	if prev, err := os.ReadFile(path); err == nil {
		data = PreserveUnknownKeys(prev, data, Config{})
	}
	return writeConfigFileLocked(path, data, kind, withBackup)
}

// PreserveUnknownKeys merges the keys prev carries that the marshaled value of
// sample does not define (by json tag) into typed and returns the result.
// It is the round-trip guarantee behind the config/session stability promise:
// keys written by a version that knew them survive a load/save cycle on a
// version that does not.
//
// Semantics:
//
//   - Known keys always come from typed. Absence in typed stays absence, so
//     deleting a known field or entry still persists — the invariant today's
//     typed-only saves have. Unknown keys are only ever ADDED from prev.
//   - Unknown keys are preserved recursively: plain nested objects (a future
//     sub-key of a known block) and, within known object arrays with a "name"
//     field (agents, mcp_servers), only for same-name matched entries. An
//     entry the current value no longer has is a deletion and must not
//     resurrect.
//   - Fields whose kind is not struct or struct-slice (scalars, maps, slices
//     of scalars) are typed-truth wholesale: their contents are known data,
//     not unknown keys.
//   - When prev carries no unknown key, typed is returned byte-for-byte
//     (file layout and key order unchanged) — the common case.
//   - Unparsable, empty, or non-object prev is ignored: a typed save always
//     succeeds (unlike the bookkeeping patch, which refuses to write over an
//     unparsable file).
//
// Numbers round-trip exactly (UseNumber — no float64 reformatting). When
// unknown keys ARE present, the result is re-marshaled, so that file's key
// order becomes alphabetical (encoding/json map ordering); fast-path files
// keep the struct field order they had.
func PreserveUnknownKeys(prev, typed []byte, sample any) []byte {
	prevM := decodeNumberedObject(prev)
	if prevM == nil {
		return typed
	}
	typedM := decodeNumberedObject(typed)
	if typedM == nil {
		return typed
	}
	if injectUnknownKeys(typedM, prevM, reflect.TypeOf(sample)) == 0 {
		return typed
	}
	out, err := json.MarshalIndent(typedM, "", "  ")
	if err != nil {
		return typed
	}
	return out
}

// decodeNumberedObject parses a JSON object with number preservation, or nil
// for empty, unparsable, or non-object input. Trailing content after the
// top-level value rejects the document (same strictness load paths rely on).
//
// Logic twin of overlay.go's decodeOverlayJSON — this branch deliberately
// carries its own copy to stay independent of the config-overlay branch;
// collapse the two once both are on main.
func decodeNumberedObject(data []byte) map[string]any {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil
	}
	if dec.More() {
		return nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	return m
}

// injectUnknownKeys copies prev keys that typ (a struct type) does not define
// into typed, recursing into struct fields and name-matched struct-array
// entries. Returns how many unknown keys were added.
func injectUnknownKeys(typed, prev map[string]any, typ reflect.Type) int {
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct {
		return 0
	}
	added := 0
	for pk, pv := range prev {
		ft, known := jsonFieldByTag(typ, pk)
		if !known {
			if _, present := typed[pk]; !present {
				typed[pk] = pv
				added++
			}
			continue
		}
		ftType := ft.Type
		if ftType.Kind() == reflect.Pointer {
			ftType = ftType.Elem()
		}
		switch ftType.Kind() {
		case reflect.Struct:
			tm, tok := typed[pk].(map[string]any)
			pm, pok := pv.(map[string]any)
			if tok && pok {
				added += injectUnknownKeys(tm, pm, ftType)
			}
		case reflect.Slice:
			elem := ftType.Elem()
			if elem.Kind() == reflect.Pointer {
				elem = elem.Elem()
			}
			if elem.Kind() != reflect.Struct {
				continue // known slice of non-structs: typed truth
			}
			ta, tok := typed[pk].([]any)
			pa, pok := pv.([]any)
			if tok && pok {
				added += injectUnknownNamed(ta, pa, elem)
			}
		}
	}
	return added
}

// injectUnknownNamed walks two arrays of {"name": …} objects and recurses into
// same-name matched pairs. prev entries without a match are a deletion of a
// known field's content and are never resurrected.
func injectUnknownNamed(typedArr, prevArr []any, elem reflect.Type) int {
	idx := make(map[string]map[string]any, len(typedArr))
	for _, e := range typedArr {
		m, ok := e.(map[string]any)
		if !ok {
			continue
		}
		if n, ok := m["name"].(string); ok {
			if _, dup := idx[n]; !dup {
				idx[n] = m
			}
		}
	}
	added := 0
	for _, e := range prevArr {
		m, ok := e.(map[string]any)
		if !ok {
			continue
		}
		n, ok := m["name"].(string)
		if !ok {
			continue
		}
		if tm, hit := idx[n]; hit {
			added += injectUnknownKeys(tm, m, elem)
		}
	}
	return added
}

// jsonFieldByTag finds the struct field whose json tag (or, untaged, field
// name) matches key. Unexported fields are skipped — encoding/json never
// serializes them, so a raw key matching one is unknown to the document.
func jsonFieldByTag(typ reflect.Type, key string) (reflect.StructField, bool) {
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		if !f.IsExported() {
			continue
		}
		name := strings.Split(f.Tag.Get("json"), ",")[0]
		if name == "-" {
			continue
		}
		if name == "" {
			name = f.Name
		}
		if name == key {
			return f, true
		}
	}
	return reflect.StructField{}, false
}
