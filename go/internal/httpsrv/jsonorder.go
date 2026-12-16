package httpsrv

import (
	"javsp-go/internal/contracts/pyjson"
)

// This file is the thin httpsrv facade over the canonical Python-compatible
// JSON codec in javsp-go/internal/contracts/pyjson (shared with tasks). The
// order-preserving object type and every serialisation rule live there; httpsrv
// keeps the historical names so handlers and tests stay unchanged.

// OrderedMap is a JSON object that preserves insertion order like a CPython
// dict (alias of pyjson.OrderedMap).
type OrderedMap = pyjson.OrderedMap

// jsonNumber keeps a numeric literal from a parsed payload so re-serialisation
// reproduces Python's number formatting exactly (int vs float spelling).
type jsonNumber = pyjson.Number

// rawJSON embeds an already-serialised JSON fragment in DumpJSON output.
type rawJSON = pyjson.RawJSON

// NewOrderedMap returns an empty ordered object.
func NewOrderedMap() *OrderedMap { return pyjson.NewOrderedMap() }

// Truthy mirrors Python truthiness for values that appear in task records.
func Truthy(v any) bool { return pyjson.Truthy(v) }

// DumpJSON serialises a value like Python json.dumps(ensure_ascii=False,
// separators=(",", ":")). Supported Go values: *OrderedMap, map[string]any
// (sorted keys for determinism), []any, []string, []*OrderedMap, string, bool,
// nil, int/int64/int32, float64 (Python float repr), json.Number and jsonNumber.
func DumpJSON(v any) []byte { return pyjson.Dump(v) }

// ParseJSON decodes JSON into an order-preserving value tree. Numbers stay as
// jsonNumber literals so serialising the tree reproduces the input spelling.
func ParseJSON(data []byte) (any, error) { return pyjson.ParseJSON(data) }
