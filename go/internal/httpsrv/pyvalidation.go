package httpsrv

import (
	"io"
	"net/http"
	"strconv"
	"strings"

	"javsp-go/internal/contracts/pyjson"
)

// Pydantic-style request validation errors (FastAPI RequestValidationError).
//
// Python validates every JSON body/query model with pydantic v2 and answers
// 422 with {"detail":[{type,loc,msg,input[,ctx]},...]} (the errors() dict order,
// without the docs url FastAPI strips). The helpers below reproduce the exact
// item shapes observed against fastapi 0.165 / pydantic 2.14 so the Go handlers
// byte-match the Python 422 payloads.

// ValidationErrorItem is one pydantic error dict. Ctx is omitted when nil.
type ValidationErrorItem struct {
	Type  string
	Loc   []any
	Msg   string
	Input any
	Ctx   *OrderedMap
}

func (e ValidationErrorItem) ordered() *OrderedMap {
	out := NewOrderedMap().
		Set("type", e.Type).
		Set("loc", e.Loc).
		Set("msg", e.Msg).
		Set("input", e.Input)
	if e.Ctx != nil {
		out.Set("ctx", e.Ctx)
	}
	return out
}

// WithLoc returns the item with its location set (helpers build items without
// a location so callers can attach body/query/path prefixes).
func (e ValidationErrorItem) WithLoc(loc []any) ValidationErrorItem {
	e.Loc = loc
	return e
}

// WriteValidationErrors answers 422 with the FastAPI RequestValidationError
// shape: {"detail":[items...]} in the given order.
func WriteValidationErrors(w http.ResponseWriter, items []ValidationErrorItem) {
	list := make([]any, 0, len(items))
	for _, item := range items {
		list = append(list, item.ordered())
	}
	WriteJSON(w, http.StatusUnprocessableEntity, NewOrderedMap().Set("detail", list))
}

// bodyLoc prefixes a model field location with "body" (FastAPI's loc tuple).
func bodyLoc(parts ...any) []any {
	loc := make([]any, 0, len(parts)+1)
	loc = append(loc, "body")
	loc = append(loc, parts...)
	return loc
}

// ErrMissing mirrors pydantic "missing" (Field required). input is the object
// the field was missing from (the whole body for a top-level field).
func ErrMissing(loc []any, input any) ValidationErrorItem {
	return ValidationErrorItem{Type: "missing", Loc: loc, Msg: "Field required", Input: input}
}

// ErrBodyMissing mirrors the empty-body case for a required model:
// {"type":"missing","loc":["body"],"msg":"Field required","input":null}.
func ErrBodyMissing() ValidationErrorItem {
	return ErrMissing([]any{"body"}, nil)
}

// ErrTooShort mirrors list/string min_length violations.
func ErrTooShort(loc []any, input any, minLength, actual int, fieldType string) ValidationErrorItem {
	return ValidationErrorItem{
		Type: "too_short", Loc: loc,
		Msg:   "List should have at least " + strconv.Itoa(minLength) + " item" + plural(minLength) + " after validation, not " + strconv.Itoa(actual),
		Input: input,
		Ctx: NewOrderedMap().
			Set("field_type", fieldType).
			Set("min_length", minLength).
			Set("actual_length", actual),
	}
}

// ErrTooLong mirrors list/string max_length violations.
func ErrTooLong(loc []any, input any, maxLength, actual int, fieldType string) ValidationErrorItem {
	return ValidationErrorItem{
		Type: "too_long", Loc: loc,
		Msg:   "List should have at most " + strconv.Itoa(maxLength) + " item" + plural(maxLength) + " after validation, not " + strconv.Itoa(actual),
		Input: input,
		Ctx: NewOrderedMap().
			Set("field_type", fieldType).
			Set("max_length", maxLength).
			Set("actual_length", actual),
	}
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// ErrListType mirrors "Input should be a valid list".
func ErrListType(loc []any, input any) ValidationErrorItem {
	return ValidationErrorItem{Type: "list_type", Loc: loc, Msg: "Input should be a valid list", Input: input}
}

// ErrStringType mirrors "Input should be a valid string".
func ErrStringType(loc []any, input any) ValidationErrorItem {
	return ValidationErrorItem{Type: "string_type", Loc: loc, Msg: "Input should be a valid string", Input: input}
}

// ErrDictType mirrors "Input should be a valid dictionary or object to extract
// fields from" (model_attributes_type), e.g. a non-JSON content type body.
func ErrDictType(loc []any, input any) ValidationErrorItem {
	return ValidationErrorItem{
		Type: "model_attributes_type", Loc: loc,
		Msg: "Input should be a valid dictionary or object to extract fields from", Input: input,
	}
}

// ErrDictField mirrors a dict-typed field violation (dict_type).
func ErrDictField(loc []any, input any) ValidationErrorItem {
	return ValidationErrorItem{Type: "dict_type", Loc: loc, Msg: "Input should be a valid dictionary", Input: input}
}

// ErrBoolParsing mirrors "Input should be a valid boolean, unable to interpret
// input".
func ErrBoolParsing(loc []any, input any) ValidationErrorItem {
	return ValidationErrorItem{
		Type: "bool_parsing", Loc: loc,
		Msg: "Input should be a valid boolean, unable to interpret input", Input: input,
	}
}

// ErrIntParsing mirrors "Input should be a valid integer, unable to parse
// string as an integer".
func ErrIntParsing(loc []any, input any) ValidationErrorItem {
	return ValidationErrorItem{
		Type: "int_parsing", Loc: loc,
		Msg: "Input should be a valid integer, unable to parse string as an integer", Input: input,
	}
}

// ErrIntType mirrors "Input should be a valid integer".
func ErrIntType(loc []any, input any) ValidationErrorItem {
	return ValidationErrorItem{Type: "int_type", Loc: loc, Msg: "Input should be a valid integer", Input: input}
}

// ErrExtraForbidden mirrors extra="forbid" models.
func ErrExtraForbidden(loc []any, input any) ValidationErrorItem {
	return ValidationErrorItem{
		Type: "extra_forbidden", Loc: loc,
		Msg: "Extra inputs are not permitted", Input: input,
	}
}

// ErrLiteral mirrors Literal[...] violations: expected is the quoted list
// (e.g. "'film' or 'actor'").
func ErrLiteral(loc []any, input any, expected string) ValidationErrorItem {
	return ValidationErrorItem{
		Type: "literal_error", Loc: loc,
		Msg: "Input should be " + expected, Input: input,
		Ctx: NewOrderedMap().Set("expected", expected),
	}
}

// ErrJSONInvalid mirrors FastAPI's json.JSONDecodeError wrapper:
// loc ["body", charPos], ctx.error = the JSONDecodeError.msg text.
func ErrJSONInvalid(pos int, msg string) ValidationErrorItem {
	return ValidationErrorItem{
		Type: "json_invalid", Loc: []any{"body", pos},
		Msg: "JSON decode error", Input: NewOrderedMap(),
		Ctx: NewOrderedMap().Set("error", msg),
	}
}

// ErrStringTooShort mirrors string min_length violations.
func ErrStringTooShort(loc []any, input any, minLength, actual int) ValidationErrorItem {
	return ValidationErrorItem{
		Type: "string_too_short", Loc: loc,
		Msg:   "String should have at least " + strconv.Itoa(minLength) + " character" + plural(minLength),
		Input: input,
		Ctx:   NewOrderedMap().Set("min_length", minLength),
	}
}

// ErrStringTooLong mirrors string max_length violations.
func ErrStringTooLong(loc []any, input any, maxLength, actual int) ValidationErrorItem {
	return ValidationErrorItem{
		Type: "string_too_long", Loc: loc,
		Msg:   "String should have at most " + strconv.Itoa(maxLength) + " character" + plural(maxLength),
		Input: input,
		Ctx:   NewOrderedMap().Set("max_length", maxLength),
	}
}

// ErrGreaterThan mirrors int/float gt constraints.
func ErrGreaterThan(loc []any, input any, gt any) ValidationErrorItem {
	return ValidationErrorItem{
		Type: "greater_than", Loc: loc,
		Msg: "Input should be greater than " + pyNumberText(gt), Input: input,
		Ctx: NewOrderedMap().Set("gt", gt),
	}
}

// ErrLessThan mirrors int/float lt constraints.
func ErrLessThan(loc []any, input any, lt any) ValidationErrorItem {
	return ValidationErrorItem{
		Type: "less_than", Loc: loc,
		Msg: "Input should be less than " + pyNumberText(lt), Input: input,
		Ctx: NewOrderedMap().Set("lt", lt),
	}
}

func pyNumberText(v any) string {
	switch n := v.(type) {
	case int:
		return strconv.Itoa(n)
	case int64:
		return strconv.FormatInt(n, 10)
	case float64:
		return pyjson.FormatFloat(n)
	default:
		return ""
	}
}

// DecodeBodyOrdered reads a required JSON object body with FastAPI's error
// shapes: empty body -> missing(body), malformed JSON -> json_invalid at the
// scanner position, non-object -> model_attributes_type. ok=false means the
// caller should write the returned items as a 422.
func DecodeBodyOrdered(r *http.Request) (*OrderedMap, []ValidationErrorItem, bool) {
	data, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return nil, []ValidationErrorItem{ErrBodyMissing()}, false
	}
	if strings.TrimSpace(string(data)) == "" {
		return nil, []ValidationErrorItem{ErrBodyMissing()}, false
	}
	parsed, parseErr := pyjson.ParseJSON(data)
	if parseErr != nil {
		pos, msg := pyjson.JSONDecodeMessage(data)
		return nil, []ValidationErrorItem{ErrJSONInvalid(pos, msg)}, false
	}
	obj, isObj := parsed.(*OrderedMap)
	if !isObj || obj == nil {
		return nil, []ValidationErrorItem{ErrDictType([]any{"body"}, parsed)}, false
	}
	return obj, nil, true
}

// ValidateBatchIDs mirrors BatchRetryBody/BatchClearBody (ids: list[str]
// min_length=1 max_length=50). Length constraints take precedence over item
// validation (pydantic reports too_short/too_long without item errors).
func ValidateBatchIDs(body *OrderedMap) ([]string, []ValidationErrorItem) {
	raw, exists := body.Get("ids")
	if !exists {
		return nil, []ValidationErrorItem{ErrMissing([]any{"body", "ids"}, body)}
	}
	list, isList := raw.([]any)
	if !isList {
		return nil, []ValidationErrorItem{ErrListType([]any{"body", "ids"}, raw)}
	}
	if len(list) < 1 {
		return nil, []ValidationErrorItem{ErrTooShort([]any{"body", "ids"}, raw, 1, len(list), "List")}
	}
	if len(list) > 50 {
		return nil, []ValidationErrorItem{ErrTooLong([]any{"body", "ids"}, raw, 50, len(list), "List")}
	}
	ids := make([]string, 0, len(list))
	errs := []ValidationErrorItem{}
	for i, entry := range list {
		text, isStr := entry.(string)
		if !isStr {
			errs = append(errs, ErrStringType([]any{"body", "ids", i}, entry))
			continue
		}
		ids = append(ids, text)
	}
	if len(errs) > 0 {
		return nil, errs
	}
	return ids, nil
}

// ParsePyBool mirrors pydantic v2 lax bool coercion for query/form strings:
// true/false/yes/no/on/off/1/0/t/f/y/n (case-insensitive, surrounding
// whitespace stripped by the query parser already).
func ParsePyBool(value string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "true", "yes", "on", "1", "t", "y":
		return true, true
	case "false", "no", "off", "0", "f", "n":
		return false, true
	}
	return false, false
}

// PyBoolFromAny mirrors pydantic v2 lax bool coercion for JSON values:
// bool passes; int/float 0/1 pass; strings use ParsePyBool; anything else is
// a bool_type/bool_parsing error.
func PyBoolFromAny(value any) (bool, ValidationErrorItem, bool) {
	switch v := value.(type) {
	case bool:
		return v, ValidationErrorItem{}, true
	case int:
		if v == 0 || v == 1 {
			return v == 1, ValidationErrorItem{}, true
		}
		return false, ValidationErrorItem{Type: "bool_parsing", Msg: "Input should be a valid boolean, unable to interpret input", Input: value}, false
	case int64:
		if v == 0 || v == 1 {
			return v == 1, ValidationErrorItem{}, true
		}
		return false, ValidationErrorItem{Type: "bool_parsing", Msg: "Input should be a valid boolean, unable to interpret input", Input: value}, false
	case float64:
		if v == 0 || v == 1 {
			return v == 1, ValidationErrorItem{}, true
		}
		return false, ValidationErrorItem{Type: "bool_parsing", Msg: "Input should be a valid boolean, unable to interpret input", Input: value}, false
	case string:
		if parsed, ok := ParsePyBool(v); ok {
			return parsed, ValidationErrorItem{}, true
		}
		return false, ErrBoolParsing(nil, value), false
	case pyjson.Number:
		if parsed, err := strconv.ParseFloat(string(v), 64); err == nil {
			if parsed == 0 || parsed == 1 {
				return parsed == 1, ValidationErrorItem{}, true
			}
		}
		return false, ValidationErrorItem{Type: "bool_parsing", Msg: "Input should be a valid boolean, unable to interpret input", Input: value}, false
	default:
		return false, ValidationErrorItem{Type: "bool_type", Msg: "Input should be a valid boolean", Input: value}, false
	}
}

// PyIntFromAny mirrors pydantic v2 lax int coercion for JSON values: int and
// bool (0/1) pass; float with zero fraction passes; strings parse as int
// (decimal, surrounding whitespace allowed); anything else is int_type.
func PyIntFromAny(value any) (int, ValidationErrorItem, bool) {
	switch v := value.(type) {
	case bool:
		if v {
			return 1, ValidationErrorItem{}, true
		}
		return 0, ValidationErrorItem{}, true
	case int:
		return v, ValidationErrorItem{}, true
	case int64:
		return int(v), ValidationErrorItem{}, true
	case float64:
		if v == float64(int64(v)) {
			return int(v), ValidationErrorItem{}, true
		}
		return 0, ValidationErrorItem{Type: "int_from_float", Msg: "Input should be a valid integer, got a number with a fractional part", Input: value}, false
	case string:
		trimmed := strings.TrimSpace(v)
		if parsed, err := strconv.Atoi(trimmed); err == nil {
			return parsed, ValidationErrorItem{}, true
		}
		return 0, ErrIntParsing(nil, value), false
	case pyjson.Number:
		literal := string(v)
		if parsed, err := strconv.Atoi(literal); err == nil {
			return parsed, ValidationErrorItem{}, true
		}
		if f, err := strconv.ParseFloat(literal, 64); err == nil && f == float64(int64(f)) {
			return int(f), ValidationErrorItem{}, true
		}
		if _, err := strconv.ParseFloat(literal, 64); err == nil {
			return 0, ValidationErrorItem{Type: "int_from_float", Msg: "Input should be a valid integer, got a number with a fractional part", Input: value}, false
		}
		return 0, ErrIntParsing(nil, value), false
	default:
		return 0, ErrIntType(nil, value), false
	}
}
