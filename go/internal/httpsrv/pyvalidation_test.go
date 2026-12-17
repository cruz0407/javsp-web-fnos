package httpsrv

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// TestValidateBatchIDs locks the D4 pydantic shapes for retry/clear batch.
func TestValidateBatchIDs(t *testing.T) {
	cases := []struct {
		body string
		want string
	}{
		{`{"ids":[]}`, `{"detail":[{"type":"too_short","loc":["body","ids"],"msg":"List should have at least 1 item after validation, not 0","input":[],"ctx":{"field_type":"List","min_length":1,"actual_length":0}}]}`},
		{`{}`, `{"detail":[{"type":"missing","loc":["body","ids"],"msg":"Field required","input":{}}]}`},
		{`{"ids":"x"}`, `{"detail":[{"type":"list_type","loc":["body","ids"],"msg":"Input should be a valid list","input":"x"}]}`},
		{`{"ids":[1]}`, `{"detail":[{"type":"string_type","loc":["body","ids",0],"msg":"Input should be a valid string","input":1}]}`},
	}
	for _, c := range cases {
		r := httptest.NewRequest("POST", "/x", strings.NewReader(c.body))
		body, items, ok := DecodeBodyOrdered(r)
		var got string
		if !ok {
			got = dumpValidation(items)
		} else {
			_, errs := ValidateBatchIDs(body)
			got = dumpValidation(errs)
		}
		if got != c.want {
			t.Errorf("body %s:\n got %s\nwant %s", c.body, got, c.want)
		}
	}
	// valid ids pass
	r := httptest.NewRequest("POST", "/x", strings.NewReader(`{"ids":["a","b"]}`))
	body, _, ok := DecodeBodyOrdered(r)
	if !ok {
		t.Fatal("valid body rejected")
	}
	ids, errs := ValidateBatchIDs(body)
	if len(errs) != 0 || len(ids) != 2 || ids[0] != "a" {
		t.Fatalf("ids=%v errs=%v", ids, errs)
	}
}

func dumpValidation(items []ValidationErrorItem) string {
	list := make([]any, 0, len(items))
	for _, item := range items {
		list = append(list, item.ordered())
	}
	return string(DumpJSON(NewOrderedMap().Set("detail", list)))
}

// TestDecodeBodyOrderedJSONInvalid checks the json_invalid position/message.
func TestDecodeBodyOrderedJSONInvalid(t *testing.T) {
	r := httptest.NewRequest("POST", "/x", strings.NewReader(`{bad`))
	_, items, ok := DecodeBodyOrdered(r)
	if ok {
		t.Fatal("expected failure")
	}
	got := dumpValidation(items)
	want := `{"detail":[{"type":"json_invalid","loc":["body",1],"msg":"JSON decode error","input":{},"ctx":{"error":"Expecting property name enclosed in double quotes"}}]}`
	if got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
}
