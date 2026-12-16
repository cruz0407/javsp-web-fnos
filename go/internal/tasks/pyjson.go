package tasks

import (
	"javsp-go/internal/contracts/pyjson"
)

// This file is the thin tasks facade over the canonical Python-compatible JSON
// codec in javsp-go/internal/contracts/pyjson (shared with httpsrv). The
// encoder rules (insertion order, ensure_ascii=False, CPython float repr,
// U+2028/U+2029 left raw) live there; tasks keeps its historical names and
// error-returning signatures so callers and tests stay unchanged.

// JSONPair / OrderedObject provide deterministic insertion-order JSON output
// (Python dicts preserve insertion order; Go maps do not). Callers build
// OrderedObject values for payloads whose bytes must match Python.
type JSONPair = pyjson.JSONPair

// OrderedObject encodes pairs in slice order.
type OrderedObject = pyjson.OrderedObject

// DumpJSON encodes compact JSON byte-compatible with Python
// json.dumps(value, ensure_ascii=False, separators=(',',':')) for ordered
// values (maps are emitted with sorted keys). OrderedObject preserves order.
func DumpJSON(value any) (string, error) { return pyjson.EncodeString(value) }

// DumpJSONPretty encodes JSON with indent=2, ensure_ascii=False and no trailing
// newline, matching storage._write_json.
func DumpJSONPretty(value any) (string, error) { return pyjson.EncodePrettyString(value) }

// DumpBytes encodes compact JSON bytes.
func DumpBytes(value any) ([]byte, error) { return pyjson.Encode(value) }
